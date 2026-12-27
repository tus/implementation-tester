package compat

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// scripted is a correct tus server in memory. It records every request, and can do one thing wrong, see fault.
type scripted struct {
	url      string // to create uploads
	relative bool   // Location is a path
	http     http.Server
	slots    chan struct{} // so many requests are read at the same time

	mu       sync.Mutex
	open     int                // connections
	clock    int                // counts requests, answers and events, for their order
	file     string             // what the client should store
	stored   map[string]*stored // by URL
	created  int
	requests []*exchange
	fault    fault
	seen     int       // requests that the fault could be for
	happened int       // so often
	spent    int       // see tooMuch
	idle     int       // requests in a row that stored nothing
	moved    time.Time // of the last request, or when it was stored
}

// What a broken client sends must not fill the memory. An honest one needs far less: it could send 2,000 small requests. One
// that needs more, because its steps are tiny, is only "not tested".
const (
	tooMuch    = 50_000_000 // bytes in all requests to a server, and in joined uploads
	perRequest = 25_000     // counted for each request, because its headers cannot be larger
)

// stored is an upload on the server.
type stored struct {
	data    string
	length  int // -1: not known
	meta    string
	concat  string
	removed bool // answers 410
}

func (u *stored) complete() bool { return len(u.data) == u.length }

// fault is what goes wrong for one or more requests with a method. Only one of the lower fields is set.
type fault struct {
	method string
	skip   int // this many requests first
	times  int // 0: once, -1: always

	status int  // refuse the request
	cut    int  // store only so many bytes, and cut the connection in the middle of the request
	accept int  // store only so many bytes, and say so
	late   int  // store so many more bytes after the answer, because an earlier request was still busy
	lose   bool // cut the connection instead of answering
	last   bool // with lose: the request must complete the upload. Without it, it must not
}

// exchange is a request and its answer.
type exchange struct {
	line     string // as it came
	method   string // after an override
	url      string // of the upload. For a POST, it is the new one, if there is one
	asked    answer // only the headers of the request
	size     int    // of the body, as the client announced it, or as far as it came
	began    int    // when it came, see scripted.clock
	ended    int    // and when it was answered
	had      int    // the offset of the upload before, or -1 if there was none
	sized    bool   // the length of the upload was known before
	changed  bool   // it created an upload, or stored something
	partial  bool   // the upload is a partial one
	complete bool   // the upload was complete then
	other    bool   // it had other bytes than the file then
	note     string // what went wrong
	answer          // the status is 0 if the client did not get it
	unseen   answer // then this was sent, although the client seemed to be gone, see perhaps
}

func newScripted() (*scripted, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &scripted{url: "http://" + l.Addr().String() + "/files", stored: map[string]*stored{}, slots: make(chan struct{}, 16), moved: time.Now()}
	count := func(_ net.Conn, state http.ConnState) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if state == http.StateNew {
			s.open++
		} else if state == http.StateClosed || state == http.StateHijacked { // see hangUp
			s.open--
		}
	}
	s.http = http.Server{Handler: s, ConnState: count, MaxHeaderBytes: 16_000, ErrorLog: log.New(io.Discard, "", 0)}
	go s.http.Serve(l)
	return s, nil
}

// settle waits until all connections have ended, and with them all requests. It is false if that takes too long. The
// client must have ended. What it sent last can still wait to be accepted, but not longer than a new connection. A
// connection that another program keeps open can only make a check "not tested".
func (s *scripted) settle() bool {
	last, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: patience}).Get(s.url)
	if err != nil {
		return false
	}
	last.Body.Close()
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		open := s.open
		s.mu.Unlock()
		if open == 0 {
			return true
		}
	}
	return false
}

func (s *scripted) close() { s.http.Close() }

// add makes an upload, and returns its URL.
func (s *scripted) add(u *stored) string {
	s.created++
	name := fmt.Sprintf("%s/u%d", s.url, s.created)
	s.stored[name] = u
	return name
}

// find returns the upload with an absolute or relative URL, or nil.
func (s *scripted) find(name string) *stored { return s.stored[s.absolute(name)] }

func (s *scripted) absolute(name string) string {
	base, _ := url.Parse(s.url)
	if u, err := base.Parse(name); err == nil {
		return u.String()
	}
	return name
}

// plan starts a new list of requests, with a new fault, and returns a copy of the old list.
func (s *scripted) plan(f fault) (old []*exchange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.requests {
		e := *e
		old = append(old, &e)
	}
	s.requests, s.fault, s.seen, s.happened, s.idle, s.moved = nil, f, 0, 0, 0, time.Now()
	return old
}

func (s *scripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.Method
	if o := r.Header.Get("X-HTTP-Method-Override"); o != "" {
		method = o
	}
	if method == "GET" { // tus has none. Other programs on this machine look what listens on a new port
		w.Header().Set("Connection", "close")
		w.WriteHeader(404)
		return
	}
	s.slots <- struct{}{}
	defer func() { <-s.slots }()
	e := &exchange{line: r.Method + " " + r.URL.RequestURI(), method: method, url: strings.TrimSuffix(s.url, "/files") + r.URL.Path, asked: answer{0, r.Header}, size: int(r.ContentLength)}
	f, ok := s.begin(e)
	if !ok {
		hangUp(w)
		return
	}
	limit := maxSize
	if f.cut > 0 {
		limit = f.cut
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1)) // one byte more, to see whether there is more
	time.Sleep(10 * time.Millisecond)                               // a client that does not wait for the answer shows it now
	if s.finish(r.Context(), e, f, w, string(body), limit, err == nil) {
		hangUp(w)
	}
}

// progress tells how many requests came, how many of the last ones stored nothing, how much was sent, and for how long
// nothing has happened.
func (s *scripted) progress() (requests, idle, spent int, still time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests), s.idle, s.spent, time.Since(s.moved)
}

// begin records a request, and returns the fault that is planned for it. It is false when the client has sent too much.
func (s *scripted) begin(e *exchange) (f fault, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spent += perRequest; s.spent > tooMuch {
		return fault{}, false
	}
	s.clock++
	e.began = s.clock
	s.requests = append(s.requests, e)
	s.idle++
	s.moved = time.Now()
	if e.method != s.fault.method {
		return fault{}, true
	}
	if s.seen++; s.seen > s.fault.skip && (s.fault.times < 0 || s.happened < max(s.fault.times, 1)) {
		s.happened++ // or else a request at the same time gets it, too
		return s.fault, true
	}
	return fault{}, true
}

// finish handles a request when its body is there, and tells whether to cut the connection instead of answering. here
// tells that the client still waits for the answer. One that has closed its sending side could wait, too, but that is rare,
// and nobody can see it. See perhaps.
//
// Only this decides what the server has confirmed. The answer goes out under the lock, so every report comes before or after
// it. Go says whether the system took the answer, but not whether the client read it. If it was not taken, it counts as lost,
// and nothing is blamed that would be right with it. If it was taken, it counts as read. So a success that comes in the same
// moment is fine. An error in that moment is not, but a client that gives up closes the connection first, and ctx shows that.
func (s *scripted) finish(ctx context.Context, e *exchange, f fault, w http.ResponseWriter, body string, limit int, here bool) (cut bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spent += len(body)
	e.size = max(e.size, len(body))
	more, partly := len(body) > limit, f.accept > 0 && len(body) > f.accept
	if more {
		body = body[:limit]
	} else if partly {
		body = body[:f.accept]
	}
	e.had = -1
	if u := s.stored[e.url]; u != nil && !u.removed {
		e.had, e.sized = len(u.data), u.length >= 0
	}
	h, status := w.Header(), f.status
	if h.Set("Tus-Resumable", version); e.method == "HEAD" {
		h.Set("Cache-Control", "no-store")
	}
	if more && f.cut == 0 {
		status = 413
	} else if status == 0 {
		status = s.handle(e, h, body)
	}
	u, done := s.stored[e.url], status < 300
	if u != nil {
		e.partial, e.complete = u.concat == "partial", done && u.complete()
		e.other = e.changed && !e.partial && (!strings.HasPrefix(s.file, u.data) || u.complete() && u.data != s.file)
	}
	if e.changed && body != "" {
		s.idle, s.moved = 0, time.Now()
	}

	switch here = here && ctx.Err() == nil; {
	case !here:
	case f.status > 0 && status == f.status:
		e.note = "the tester planned this answer"
	case f.cut > 0 && more && done:
		cut, e.note = true, fmt.Sprintf("the tester cut the connection after %d bytes", f.cut)
	case f.lose && done && f.last == e.complete:
		cut, e.note = true, "the tester cut the connection instead of answering"
	case partly && done:
		e.note = "the tester accepted only a part"
	case f.late > 0 && done && u != nil && len(u.data)+f.late <= u.length:
		e.note = "after this answer, more was stored"
	}
	defer func() { // only here, a planned fault counts: if it was sent. Or else a later request gets it
		if f.method != "" && e.note == "" {
			s.happened--
		} else if f.late > 0 {
			u.data = random(len(u.data) + f.late)
		}
	}()
	s.clock++
	e.ended = s.clock
	if cut {
		return true // and no WriteHeader, because hangUp would send that first
	}
	if status != 204 && e.method != "HEAD" { // or else Flush announces a body in chunks
		h.Set("Content-Length", "0")
	}
	w.WriteHeader(status)
	if here && !more { // or else Flush waits for the rest of the body. Such an answer confirms nothing
		c := http.NewResponseController(w)
		c.SetWriteDeadline(time.Now().Add(time.Second)) // for a client that never reads
		here = c.Flush() == nil
		c.SetWriteDeadline(time.Time{})
	}
	if here {
		e.answer = answer{status, h.Clone()}
	} else {
		e.unseen, e.note = answer{status, h.Clone()}, "" // the client did not see what was planned
	}
	return false
}

// hangUp cuts the connection. net/http alone would first read the rest of the request.
func hangUp(w http.ResponseWriter) {
	if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
		c.Close()
	}
}

// handle does what the protocol says.
func (s *scripted) handle(e *exchange, h http.Header, body string) int {
	u := s.stored[e.url]
	switch {
	case e.method == "OPTIONS":
		h.Set("Tus-Version", version)
		h.Set("Tus-Max-Size", fmt.Sprint(maxSize))
		h.Set("Tus-Extension", "creation,creation-with-upload,creation-defer-length,termination,concatenation")
		return 204
	case e.asked.combined("Tus-Resumable") != version:
		h.Set("Tus-Version", version)
		return 412
	case e.method == "POST" && e.url == s.url:
		return s.create(e, h, body)
	case u == nil:
		return 404
	case u.removed:
		return 410
	case e.method == "HEAD":
		h.Set("Upload-Offset", fmt.Sprint(len(u.data)))
		if u.length < 0 {
			h.Set("Upload-Defer-Length", "1")
		} else {
			h.Set("Upload-Length", fmt.Sprint(u.length))
		}
		if u.meta != "" {
			h.Set("Upload-Metadata", u.meta)
		}
		if u.concat != "" {
			h.Set("Upload-Concat", u.concat)
		}
		return 200
	case e.method == "DELETE":
		delete(s.stored, e.url)
		return 204
	case e.method != "PATCH":
		return 405
	}

	length, given := u.length, e.asked.header["Upload-Length"] != nil
	if given {
		length = e.asked.number("Upload-Length")
	}
	switch offset := e.asked.number("Upload-Offset"); {
	case strings.HasPrefix(u.concat, "final;"):
		return 403
	case !e.hasType():
		return 415
	case offset < 0 || given && length < 0 || u.length >= 0 && length != u.length:
		return 400
	case offset != len(u.data):
		return 409
	case length > maxSize || len(u.data)+len(body) > maxSize || length >= 0 && len(u.data)+len(body) > length:
		return 413
	}
	u.length = length
	u.data += body
	e.changed = true
	h.Set("Upload-Offset", fmt.Sprint(len(u.data)))
	return 204
}

func (s *scripted) create(e *exchange, h http.Header, body string) int {
	u := &stored{data: body, length: e.asked.number("Upload-Length"), meta: e.asked.combined("Upload-Metadata"), concat: e.asked.combined("Upload-Concat")}
	if parts, final := strings.CutPrefix(u.concat, "final;"); final {
		var all strings.Builder
		if len(strings.Fields(parts)) == 0 {
			return 400
		}
		for _, name := range strings.Fields(parts) {
			part := s.find(name)
			if part == nil || part.concat != "partial" || !part.complete() || body != "" {
				return 400
			} else if all.Len()+len(part.data) > maxSize {
				return 413
			}
			all.WriteString(part.data)
		}
		u.data, u.length = all.String(), all.Len()
		s.spent += all.Len() // it is a copy
	} else if given := e.asked.header["Upload-Length"] != nil; given && u.length < 0 || given == (e.asked.combined("Upload-Defer-Length") == "1") {
		return 400
	}
	switch {
	case body != "" && !e.hasType():
		return 415
	case u.length > maxSize || u.length >= 0 && len(u.data) > u.length:
		return 413
	}
	e.url, e.changed = s.add(u), true
	if h.Set("Location", e.url); s.relative {
		h.Set("Location", e.url[strings.Index(e.url, "/files"):])
	}
	if body != "" {
		h.Set("Upload-Offset", fmt.Sprint(len(body)))
	}
	return 201
}

// hasType tells whether the body has the media type of the protocol. Case does not matter in media types.
func (e *exchange) hasType() bool {
	return strings.EqualFold(e.asked.combined("Content-Type"), offsetType)
}
