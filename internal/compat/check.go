package compat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// row is one line of the table, with the check for it.
type row struct {
	name      string
	extension bool   // name is also the one in Tus-Extension
	spec      string // what the protocol says
	expires   bool   // unfinished uploads have to expire
	run       func(t *T)
}

// How long the tester waits. All of this is far more than a server on the same machine needs.
var (
	patience     = 25 * time.Second // for an answer, and for anything that a server may do later
	checkTimeout = time.Minute      // who is still busy after that is only slow, so nothing can be said
	startTimeout = 20 * time.Second // until a server prints its URL
	expiry       = 3 * time.Second  // configured for the row that needs it
)

// T is a running check.
type T struct {
	verdict
	ctx           context.Context
	server        *server
	log           io.Writer
	began         time.Time
	headers       *verdict // about the headers of every answer
	refused       *verdict // about all HEAD requests without a result
	creations     *verdict // about all ordinary uploads, for the row "creation"
	single        []string // the ordinary uploads, neither partial nor final
	sized         []string // the uploads whose length was declared
	works, broken bool     // tells "core: PATCH" about a simple upload, and tells the later rows that it did not work
	last          answer
}

type stop struct{ err error } // ends a check. With an error, nothing can be said about the server at all

func (t *T) fatal(format string, a ...any)       { t.fail(format, a...); panic(stop{}) }
func (t *T) unsupported(format string, a ...any) { t.note(NotSupported, format, a...); panic(stop{}) }
func (t *T) notTested(format string, a ...any)   { t.note(NotTested, format, a...); panic(stop{}) }

// brokenIf is for an upload that is not as it must be. If not even a simple one works, a row does not come to what it is
// about, and only "core: HEAD" and "core: PATCH" accuse.
func (t *T) brokenIf(bad bool, format string, a ...any) {
	if bad && t.broken {
		t.notTested("not even a simple upload works: "+format, a...)
	} else if bad {
		t.fatal(format, a...)
	}
}

func (t *T) run(f func(*T)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = r.(stop).err // anything else is a bug here, and still ends the program
		}
	}()
	f(t)
	return nil
}

// do sends a request. h has names and values of headers. If the upload is locked, the server is still busy with the last
// request, and gets this one again. A server that does not answer ends the program.
func (t *T) do(method, url, body string, h ...string) answer {
	if !t.until(func() bool {
		if time.Since(t.began) > checkTimeout {
			t.notTested("the check was not done after %s", checkTimeout)
		}
		var err error
		if t.last, err = t.send(method, url, strings.NewReader(body), len(body), h...); err != nil {
			panic(stop{fmt.Errorf("no complete answer to %s: %w", method, err)})
		}
		return t.last.status != 423
	}) {
		t.notTested("%s still answered 423 after %s", method, patience)
	}
	return t.last
}

// conn hides errors of writing. A server may refuse a request before it has read all of it, and close the connection.
// Its answer can still be read then, and without an answer, reading fails, too.
type conn struct {
	net.Conn
	ended *atomic.Bool // by the server
}

func (c conn) Write(b []byte) (int, error) { c.Conn.Write(b); return len(b), nil }

func (c conn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		c.ended.Store(true)
	}
	return n, err
}

func (t *T) send(method, url string, body io.Reader, size int, h ...string) (answer, error) {
	ctx, cancel := context.WithTimeout(t.ctx, patience)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return answer{}, err
	}
	req.ContentLength = int64(size)
	if method != "OPTIONS" {
		req.Header.Set("Tus-Resumable", version)
	}
	for i := 0; i < len(h); i += 2 {
		req.Header.Set(h[i], h[i+1])
	}
	fmt.Fprintf(t.log, "\n%s %s (%d bytes)\n", method, url, size)
	writeHeader(t.log, req.Header)
	ended := &atomic.Bool{}
	if c, is := body.(*cut); is {
		ended = &c.ended
	}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, address)
		return conn{c, ended}, err
	}
	// Not a http.Client, because that follows redirects, or gives an error for a strange one.
	res, err := (&http.Transport{DisableKeepAlives: true, DialContext: dial}).RoundTrip(req)
	if err == nil {
		if res.StatusCode != 101 { // that has no end, and no timeout
			_, err = io.Copy(io.Discard, res.Body)
		}
		res.Body.Close()
	}
	if err != nil {
		fmt.Fprintf(t.log, "-> %v\n", err)
		return answer{}, err
	}
	fmt.Fprintf(t.log, "-> %d\n", res.StatusCode)
	writeHeader(t.log, res.Header)
	a := answer{res.StatusCode, res.Header}
	if method == "POST" && a.ok() && req.Header["Upload-Concat"] == nil {
		t.single = append(t.single, locate(t.server.url, a.combined("Location")))
	}
	if u := t.about(method, url, a); u != "" && a.ok() && req.Header["Upload-Length"] != nil {
		t.sized = append(t.sized, u)
	}
	t.judge(method, url, a, req.Header.Get("Tus-Resumable") == version)
	return a, nil
}

// about returns the URL of the upload that an answer is about. For a creation, it is the new one, or "".
func (t *T) about(method, url string, a answer) string {
	if method == "POST" && url == t.server.url {
		return locate(url, a.combined("Location"))
	}
	return url
}

// judge looks at the headers of every answer. They have rows of their own, so that one rare answer does not spoil all
// rows. ours tells whether the request had the version that is tested.
func (t *T) judge(method, url string, a answer, ours bool) {
	for _, f := range formats {
		t.headers.failIf(a.header[f.name] != nil && !f.valid(a.combined(f.name)), "%s answered with a wrong %s: %q", method, f.name, f.rule)
	}
	known := a.header["Upload-Length"] != nil || a.ok() && slices.Contains(t.sized, t.about(method, url, a))
	t.headers.failIf(known && a.header["Upload-Defer-Length"] != nil, "%s answered with Upload-Defer-Length, but the length is known: %q", method, "If the length of an upload is not deferred, this header MUST be omitted.")
	versions := a.items("Tus-Version")
	t.headers.failIf((versions != nil || method == "OPTIONS" && a.informs()) && !slices.Contains(versions, version), "%s answered without %s in Tus-Version", method, version)
	if method == "OPTIONS" {
		return
	}
	// A server that refuses another version can name any that it has. One without creation or termination may not know the
	// request, and then not its headers.
	unknown := (method == "POST" || method == "DELETE") && (a.status == 404 || a.status == 405 || a.status == 501)
	got := a.combined("Tus-Resumable")
	t.headers.failIf(!unknown && got != version && (ours || got == "" || versions != nil && !slices.Contains(versions, got)), "%s answered %d with Tus-Resumable %.50q instead of %s", method, a.status, got, version)
	// A server MUST NOT process a request with another version. So the rules for HEAD do not count if it refuses that.
	if method != "HEAD" || !a.ok() && !ours {
		return
	}
	t.headers.missIf(a.missing() && a.header["Upload-Offset"] != nil, "HEAD answered %d with Upload-Offset: %q", a.status, "If the resource is not found, the Server SHOULD return either the 404 Not Found, 410 Gone or 403 Forbidden status without the Upload-Offset header.")
	t.headers.failIf(a.ok() && a.header["Upload-Concat"] != nil && slices.Contains(t.single, url), "HEAD of an ordinary upload answered with Upload-Concat: %q", "It indicates whether the upload is either a partial or final upload.")
	about := map[bool]*verdict{true: t.headers, false: t.refused}[a.ok()]
	about.note(Supported, "seen") // without any such answer, nothing can be said
	about.failIf(!slices.ContainsFunc(a.items("Cache-Control"), func(s string) bool { return strings.EqualFold(s, "no-store") }), "HEAD answered %d without Cache-Control: no-store", a.status)
}

func writeHeader(log io.Writer, h http.Header) {
	var b strings.Builder
	h.Write(&b)
	io.WriteString(log, strings.ReplaceAll(b.String(), "\r\n", "\n"))
}

// sleep ends the check when the program is interrupted.
func (t *T) sleep(d time.Duration) {
	select {
	case <-time.After(d):
	case <-t.ctx.Done():
		panic(stop{t.ctx.Err()})
	}
}

// until waits for something that a server may do later, and tells whether it came.
func (t *T) until(ok func() bool) bool {
	for began := time.Now(); !ok(); t.sleep(100 * time.Millisecond) {
		if time.Since(began) > patience {
			return false
		}
	}
	return true
}

// advance repeats a step, which returns the new offset, until the end is reached. It gives up when there is no progress.
func (t *T) advance(offset, end int, step func(offset int) int) bool {
	for offset < end {
		before := offset
		if !t.until(func() bool { offset = step(offset); return offset > before }) {
			return false
		}
	}
	return true
}

func length(n int) []string { return []string{"Upload-Length", fmt.Sprint(n)} }

// create makes an ordinary upload. If that is not possible, there is nothing to check.
func (t *T) create(n int) (url string) {
	r := t.do("POST", t.server.url, "", length(n)...)
	if !r.ok() {
		t.notTested("no upload could be created, POST answered %d", r.status)
	}
	t.creations.created(r)
	return t.location(r)
}

// begun makes an upload for text, which has only the first 5 bytes. What a row does next must not harm them.
func (t *T) begun() (url string) {
	u := t.create(len(text))
	t.upload(u, 0, text[:5])
	return u
}

// extended makes an upload in a way that a server need not support. A 413 is no accusation if it can be about the size,
// of the upload or of the body. So an ordinary one is tried then. size is the length that the upload has at the end.
func (t *T) extended(what string, size int, body string, h ...string) (url string) {
	r := t.do("POST", t.server.url, body, h...)
	if r.status == 413 && (body != "" || !t.do("POST", t.server.url, "", length(size)...).ok()) {
		t.notTested("%s answered 413, so the limit of the server is too small for this", what)
	} else if !r.ok() {
		t.create(5) // or else it is not about this way
		t.unsupported("%s answered %d", what, r.status)
	}
	t.created(r)
	return t.location(r)
}

// created judges the answer to a successful creation.
func (v *verdict) created(r answer) {
	_, err := url.Parse(r.combined("Location"))
	v.failIf(r.status != 201, "POST answered %d instead of 201", r.status)
	v.failIf(err != nil || r.combined("Location") == "" || len(r.header["Location"]) > 1, "POST answered with Location %.50q instead of a URL", r.combined("Location"))
}

func (t *T) location(r answer) (url string) {
	u := locate(t.server.url, r.combined("Location"))
	if u == "" {
		t.notTested("the Location is not a plain path or URL of an upload directly below the creation URL")
	}
	return u
}

// partial makes a finished partial upload.
func (t *T) partial(data string, h ...string) (url string) {
	u := t.extended("creating a partial upload", len(data), "", append([]string{"Upload-Concat", "partial", "Upload-Length", fmt.Sprint(len(data))}, h...)...)
	t.upload(u, 0, data)
	t.offset(u, len(data), len(data), len(data))
	return u
}

func (t *T) concat(parts string, size int, h ...string) (url string) {
	return t.extended("creating a final upload", size, "", append([]string{"Upload-Concat", "final;" + parts}, h...)...)
}

// joined waits for a final upload, and checks it. A server may answer the POST before it has joined the parts. All
// answers to HEAD before that are judged at the end, when it is clear that this is no ordinary upload for the server.
func (t *T) joined(u, want string, seen ...answer) []answer {
	if !t.until(func() bool {
		seen = append(seen, t.head(u))
		return t.last.number("Upload-Offset") == len(want)
	}) && t.last.combined("Upload-Concat") == "" {
		t.unsupported("Upload-Concat was ignored")
	}
	for n, h := range seen {
		offset, length := h.combined("Upload-Offset"), h.combined("Upload-Length")
		t.missIf(offset != "" && n < len(seen)-1, "HEAD of a final upload answered with Upload-Offset %.50q before it was complete", offset)
		t.failIf(h.number("Upload-Length") != len(want), "HEAD of a final upload answered with Upload-Length %.50q, but the parts have %d bytes", length, len(want))
	}
	t.complete(u, want)
	return seen
}

func (t *T) patch(u string, offset int, data string, h ...string) answer {
	return t.do("PATCH", u, data, append([]string{"Content-Type", offsetType, "Upload-Offset", fmt.Sprint(offset)}, h...)...)
}

// upload sends data until the server has acknowledged all of it. h is only for the first request.
func (t *T) upload(u string, offset int, data string, h ...string) {
	t.uploadBy(offset, data, func(offset int, rest string) answer {
		r := t.patch(u, offset, rest, h...)
		h = nil
		return r
	})
}

// uploadBy does the same with any kind of request. So all data was really taken by requests of this kind.
func (t *T) uploadBy(from int, data string, send func(offset int, rest string) answer) {
	end := from + len(data)
	done := t.advance(from, end, func(offset int) int {
		r := send(offset, data[offset-from:])
		t.brokenIf(!r.ok(), "PATCH answered %d instead of 204", r.status)
		return t.acknowledged(r, offset, end)
	})
	t.brokenIf(!done, "the server takes no more data before offset %d", end)
}

// acknowledged returns the offset in the answer to a successful PATCH. A server may take only a part of the data.
func (t *T) acknowledged(r answer, from, to int) int {
	n := r.number("Upload-Offset")
	t.brokenIf(r.status != 204 || n < from || n > to, "PATCH answered %d with Upload-Offset %.50q instead of 204 with %d to %d", r.status, r.combined("Upload-Offset"), from, to)
	return n
}

// try sends the rest of a begun upload in a way that the server may refuse, and returns how much it has then. Whatever
// it does, the upload must stay intact.
func (t *T) try(h ...string) (answer, int) {
	u := t.begun()
	r := t.patch(u, 5, text[5:], h...)
	least, most := t.after(r, 5, len(text))
	stored := t.offset(u, least, most, len(text))
	t.finish(u, stored, text)
	return r, stored
}

// after returns how much an upload can have after an answer to PATCH. Only a refusal leaves that open.
func (t *T) after(r answer, from, to int) (least, most int) {
	if r.ok() {
		n := t.acknowledged(r, from, to)
		return n, n
	}
	return from, to
}

// head asks for an upload that must be there.
func (t *T) head(u string) answer {
	r := t.settled(u)
	t.brokenIf(!r.ok(), "HEAD answered %d", r.status)
	return r
}

// settled asks for an upload. A server that is still busy with the last request may refuse at first.
func (t *T) settled(u string) (r answer) {
	t.until(func() bool { r = t.do("HEAD", u, ""); return r.ok() || r.missing() })
	return r
}

func (t *T) offset(u string, least, most, size int) int { return t.has(t.head(u), least, most, size) }

// has returns the offset in an answer to HEAD. It is at least what was acknowledged before. Only bytes that were sent
// without an acknowledgement can be added to that. The length is the declared one, because a client takes an upload for complete when both are equal.
func (t *T) has(r answer, least, most, length int) int {
	n := r.number("Upload-Offset")
	t.brokenIf(n < least || n > most, "HEAD answered with Upload-Offset %.50q, but the upload must have %d to %d bytes", r.combined("Upload-Offset"), least, most)
	t.brokenIf(r.number("Upload-Length") != length, "HEAD answered with Upload-Length %.50q instead of %d", r.combined("Upload-Length"), length)
	return n
}

// finish checks that an upload is still exactly the first offset bytes of data. The bytes of an unfinished upload can be
// stored anywhere, so this sends the rest and compares all of it.
func (t *T) finish(u string, offset int, data string) {
	t.offset(u, offset, offset, len(data))
	t.upload(u, offset, data[offset:])
	t.complete(u, data)
}

// complete checks a finished upload, and its bytes. The server may still be writing them.
func (t *T) complete(u, want string) {
	t.offset(u, len(want), len(want), len(want))
	got, err := "", error(nil)
	same := t.until(func() bool { got, err = t.stored(u); return err == nil && got == want })
	t.brokenIf(!same, "the file of a finished upload has other bytes (%d instead of %d, missing: %t)", len(got), len(want), err != nil)
}

// stored returns the file of an upload. The only error is that there is none. The file can be anything, so this never
// waits or reads too much.
func (t *T) stored(u string) (string, error) {
	f, err := os.OpenFile(filepath.Join(t.server.dir, idOf(u)), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if os.IsNotExist(err) {
		return "", err
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Mode().IsRegular() { // fails also if the file could not be opened
		if b, err := io.ReadAll(io.LimitReader(f, 2*maxSize)); err == nil { // no upload here is that large
			return string(b), nil
		}
	}
	t.notTested("the file of an upload cannot be read, or is no ordinary file")
	return "", nil
}

// cut is a body that breaks off. What came before it has some time to arrive.
type cut struct {
	io.Reader
	ended atomic.Bool // the server was faster
}

var errCut = errors.New("cut")

func (c *cut) Read(b []byte) (int, error) {
	n, err := c.Reader.Read(b)
	if err == io.EOF {
		time.Sleep(300 * time.Millisecond)
		if err = errCut; c.ended.Load() {
			err = errors.New("the server closed the connection")
		}
	}
	return n, err
}

// interrupt sends a PATCH with the rest of data, and cuts the connection when it has sent the bytes before end.
func (t *T) interrupt(u, data string, offset, end int) {
	r, err := t.send("PATCH", u, &cut{Reader: strings.NewReader(data[offset:end])}, len(data)-offset, "Content-Type", offsetType, "Upload-Offset", fmt.Sprint(offset))
	if err == nil {
		t.notTested("the server answered %d before the connection was cut", r.status)
	} else if !errors.Is(err, errCut) {
		panic(stop{fmt.Errorf("no complete answer to PATCH: %w", err)})
	}
}

// resume completes an upload after a problem, like a client that does not give up, and tells whether that worked. The
// server may still be busy with the last request. Then it refuses, or stores more data later, so that the offset is old.
// most is the end of what it can have then. A 409 changes nothing about that, but bytes can be stored before other refusals.
func (t *T) resume(u string, offset, most int, data string) bool {
	done := t.advance(offset, len(data), func(offset int) int {
		if r := t.patch(u, offset, data[offset:]); r.ok() {
			return t.acknowledged(r, offset, len(data))
		} else if r.status != 409 {
			most = len(data)
		}
		if r := t.settled(u); r.ok() {
			return t.has(r, offset, max(offset, most), len(data))
		}
		return offset
	})
	if done {
		t.complete(u, data)
	}
	return done
}

// random returns reproducible bytes.
func random(size int) string {
	b := make([]byte, size)
	rand.New(rand.NewSource(1)).Read(b)
	return string(b)
}
