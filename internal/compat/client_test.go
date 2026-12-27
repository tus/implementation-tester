package compat

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeClient is a small client with everything that the rows need. It is correct, except for what its name says.
type fakeClient struct {
	name string
	ctx  context.Context
	env  map[string]string
	out  io.Writer
}

var errGone, errGaveUp = errors.New("the upload is gone"), errors.New("gave up")

func (c fakeClient) is(name string) bool { return c.name == name }

func (c fakeClient) start(ctx context.Context, env []string, out io.Writer) (*program, error) {
	c.ctx, c.out, c.env = ctx, out, map[string]string{}
	for _, v := range env {
		name, value, _ := strings.Cut(v, "=")
		c.env[name] = value
	}
	p := &program{ended: make(chan struct{})}
	go func() {
		defer close(p.ended)
		p.err = c.run()
	}()
	return p, nil
}

func (c fakeClient) say(format string, a ...any) { fmt.Fprintf(c.out, format+"\n", a...) }

func (c fakeClient) sleep(d time.Duration) {
	select {
	case <-time.After(d):
	case <-c.ctx.Done():
	}
}

// run returns an error if the program itself fails.
func (c fakeClient) run() error {
	b, err := os.ReadFile(c.env["FILE"])
	if err != nil {
		return err
	}
	data, info := string(b), func() os.FileInfo { i, _ := os.Stat(c.env["FILE"]); return i }()
	switch c.name {
	case "cannot do anything":
		c.say("unsupported")
		return nil
	case "says nothing and ends":
		return nil
	case "crashes":
		return errors.New("exit status 1")
	case "prints something else":
		c.say("hello")
		return nil
	case "prints half a line":
		fmt.Fprint(c.out, "succ")
		return nil
	case "prints without end":
		for c.ctx.Err() == nil {
			fmt.Fprint(c.out, strings.Repeat("x", 1000))
		}
		return nil
	case "reports without end":
		for c.ctx.Err() == nil {
			c.say("error")
		}
		return nil
	case "leaves a connection open":
		if conn, err := net.Dial("tcp", strings.Split(c.env["ENDPOINT"], "/")[2]); err == nil {
			time.AfterFunc(10*patience, func() { conn.Close() })
		}
	case "never sends anything":
		<-c.ctx.Done()
		return nil
	case "reports success, then unsupported":
		c.say("success %s/u1", c.env["ENDPOINT"])
		c.say("unsupported")
		return nil
	case "reports success, then crashes":
		c.say("success %s/u1", c.env["ENDPOINT"])
		return errors.New("exit status 1")
	case "reports only success":
		c.say("success %s/u1", c.env["ENDPOINT"])
		return nil
	case "reports only an error":
		c.say("error")
		return nil
	case "asks without end":
		for c.ctx.Err() == nil {
			c.send("OPTIONS", c.env["ENDPOINT"], "")
		}
		return nil
	case "sends far too much":
		method := "POST"
		if c.env["TERMINATE"] != "" { // a POST would be wrong itself
			method = "OPTIONS"
		}
		for c.ctx.Err() == nil {
			c.send(method, c.env["ENDPOINT"], strings.Repeat("x", 900_000), "Upload-Length", "900000", "Content-Type", offsetType)
		}
		return nil
	}

	if c.env["TERMINATE"] != "" {
		if c.is("ignores all options") || c.is("ignores termination") {
			c.say("success %s", c.env["UPLOAD_URL"])
			return nil
		}
		if c.is("reports too early") {
			c.say("success %s", c.env["UPLOAD_URL"])
		}
		switch c.name {
		case "uploads the rest before it terminates":
			c.send("PATCH", c.env["UPLOAD_URL"], data[150_000:], "Upload-Offset", "150000", "Content-Type", offsetType)
		case "creates another upload before it terminates":
			c.send("POST", c.env["ENDPOINT"], "", "Upload-Length", "5")
		case "asks before every request":
			c.send("HEAD", c.env["UPLOAD_URL"], "")
		}
		err := c.retry(func() error {
			_, err := c.want("DELETE", c.env["UPLOAD_URL"], "")
			return err
		})
		if !c.is("reports too early") {
			c.report(err, c.env["UPLOAD_URL"])
		}
		return nil
	}

	key := fmt.Sprint(info.Size(), info.ModTime().UnixNano())
	switch c.name {
	case "recognizes a file only by its name", "ignores Upload-Length of an answer":
		key = "file"
	case "recognizes a file only by its size":
		key = fmt.Sprint(info.Size())
	}
	known := c.env["UPLOAD_URL"]
	if store, _ := os.ReadFile(c.env["STORE"]); known == "" && !c.is("remembers nothing") {
		if k, u, _ := strings.Cut(string(store), "\n"); k == key {
			known = u
		}
	}
	switch {
	case c.is("ignores the given URL"):
		known = ""
	case known == "":
	case c.is("sends data before it asks"):
		c.send("PATCH", known, "x", "Upload-Offset", "0", "Content-Type", offsetType)
	case c.is("learns only from a PATCH that the upload is gone"):
		if a, _ := c.send("PATCH", known, "x", "Upload-Offset", "1", "Content-Type", offsetType); a.gone() {
			known = ""
		}
	}
	save := func(u string) {
		if c.env["STORE"] != "" {
			os.WriteFile(c.env["STORE"], []byte(key+"\n"+u), 0o600)
		}
	}
	if n, _ := strconv.Atoi(c.env["PARALLEL"]); n > 0 && !c.is("ignores all options") {
		known, err = c.parts(data, n)
	} else {
		known, err = c.upload(data, known, save)
	}
	c.report(err, known)
	return nil
}

func (c fakeClient) report(err error, u string) {
	if c.is("reports no error") && err != nil || c.is("hangs at the end") {
		if c.is("hangs at the end") {
			<-c.ctx.Done()
		}
		return
	}
	if err != nil && c.is("asks with OPTIONS after an error") {
		c.send("OPTIONS", u, "")
	}
	if err != nil && !c.is("reports success instead of an error") {
		c.say("error")
		return
	}
	if u == "" {
		u = "null" // as a program would print it
	}
	switch c.name {
	case "reports too early", "reports an error, but goes on":
		return
	case "reports the wrong URL":
		u += "x"
	case "reports an error at the end":
		c.say("error")
		return
	case "reports success twice":
		c.say("success %s", u)
	case "reports an error after success":
		defer c.say("error")
	case "removes the upload after success":
		defer c.send("DELETE", u, "")
	}
	c.say("success %s", u)
	if c.is("does not end after success") {
		<-c.ctx.Done()
	}
}

// retry does something until it works, or the delays are used up.
func (c fakeClient) retry(do func() error) error {
	err := do()
	delays := strings.FieldsFunc(c.env["RETRY_DELAYS"], func(r rune) bool { return r == ',' })
	if c.is("never retries") || c.is("removes the finished parts and gives up") || c.is("asks with OPTIONS after an error") || c.is("reports success instead of an error") && c.env["REQUEST_SIZE"] != "" {
		delays = nil
	} else if c.is("always retries") {
		delays = []string{"", "", ""}
	}
	for n := 0; err != nil && c.ctx.Err() == nil; n++ {
		if err == errGaveUp || n >= len(delays) && !(c.is("retries forever") && len(delays) > 0) {
			return err
		}
		if c.is("retries slowly") { // it takes longer than the patience, but never pauses that long
			c.sleep(patience / 2)
		} else if !c.is("retries forever") {
			c.sleep(20 * time.Millisecond)
		}
		err = do()
	}
	return err
}

func (c fakeClient) parts(data string, n int) (string, error) {
	switch c.name {
	case "forgets to join":
		n = 1
	case "joins fewer parts":
		n--
	}
	list, size := "", len(data)/n+1
	for i := 0; i < n; i++ {
		u, err := c.upload(data[i*size:min(len(data), (i+1)*size)], "", nil)
		if err != nil {
			if c.is("removes the finished parts and gives up") {
				for _, part := range strings.Fields(list) {
					c.send("DELETE", part, "")
				}
			}
			return "", err
		}
		if c.is("joins in the wrong order") {
			list = u + " " + list
		} else {
			list += " " + u
		}
	}
	if c.is("forgets to join") {
		return strings.Fields(list)[0], nil
	}
	h := []string{"Upload-Concat", "final;" + strings.TrimSpace(list)}
	if c.is("sends Upload-Length for a final upload") {
		h = append(h, "Upload-Length", fmt.Sprint(len(data)))
	}
	a, err := c.want("POST", c.env["ENDPOINT"], "", h...)
	if c.is("removes the parts after joining") && err == nil {
		for _, u := range strings.Fields(list) {
			c.send("DELETE", u, "")
		}
	}
	return c.resolve(a.header.Get("Location")), err
}

func (c fakeClient) resolve(location string) string {
	base, _ := url.Parse(c.env["ENDPOINT"])
	if u, err := base.Parse(location); err == nil && !c.is("needs an absolute Location") {
		return u.String()
	}
	return location
}

// upload sends data to the upload u, or to a new one if it is "". save is nil for a part.
func (c fakeClient) upload(data, u string, save func(string)) (string, error) {
	length := len(data)
	if c.is("declares a wrong length") {
		length++
	}
	size, _ := strconv.Atoi(c.env["REQUEST_SIZE"])
	if size == 0 || c.is("ignores all options") || c.is("ignores the size of requests") {
		size = max(len(data), 1)
	} else if c.is("sends small requests") {
		size = 30_000
	}
	deferred := c.env["DEFER_LENGTH"] != "" && !c.is("ignores all options")
	fresh := false // no need to ask for the offset
	offset := 0
	err := c.retry(func() error {
		if u != "" && !fresh {
			a, err := c.want("HEAD", u, "")
			switch {
			case errors.Is(err, errGone) && !c.is("gives up when the upload is gone"):
				u = ""
			case err != nil:
				if c.is("starts over after an error") {
					u = ""
				}
				return err
			case !deferred && a.number("Upload-Length") != length && !c.is("ignores Upload-Length of an answer"):
				u = ""
			default:
				offset = a.number("Upload-Offset")
			}
		}
		if fresh = false; u == "" {
			if c.is("stores wrong bytes first, and removes them") {
				if wrong, _, err := c.create("", length, size, false, false); err == nil {
					c.send("PATCH", wrong, "wrong", "Upload-Offset", "0", "Content-Type", offsetType)
					c.send("DELETE", wrong, "")
				}
			}
			var err error
			if u, offset, err = c.create(data, length, size, deferred, save == nil); err != nil {
				u = ""
				return err
			}
			if save != nil {
				save(u)
			}
		}
		for offset < len(data) {
			if c.is("reports too early") && save != nil && offset+size >= len(data) {
				c.say("success %s", u)
			}
			if c.is("stops before the last request") && offset > 0 && offset+size >= len(data) {
				return nil
			}
			if c.is("tries a later offset first") && offset == 0 && offset+size < len(data) {
				c.send("PATCH", u, data[size:min(2*size, len(data))], "Upload-Offset", fmt.Sprint(size), "Content-Type", offsetType)
			}
			if c.is("reports an error, but goes on") && save != nil && offset+size >= len(data) {
				c.say("error")
			}
			if err := c.patch(u, data, length, &offset, size, deferred); err != nil {
				if c.is("starts over after an error") {
					u = ""
				}
				if c.is("does not ask after an error") {
					fresh = true
				}
				return err
			}
			if c.is("asks before every request") {
				a, err := c.want("HEAD", u, "")
				if err != nil {
					return err
				}
				offset = a.number("Upload-Offset")
			}
		}
		if c.is("sends an empty PATCH at the end") {
			c.send("PATCH", u, "", "Upload-Offset", fmt.Sprint(offset), "Content-Type", offsetType)
		}
		return nil
	})
	return u, err
}

func (c fakeClient) create(data string, length, size int, deferred, partial bool) (u string, offset int, err error) {
	h := []string{"Upload-Length", fmt.Sprint(length)}
	switch {
	case deferred:
		h = []string{"Upload-Defer-Length", "1"}
	case c.is("sends no length"):
		h = nil
	}
	if partial {
		h = append(h, "Upload-Concat", "partial")
	}
	list := []string{}
	values, _ := url.ParseQuery(c.env["METADATA"])
	for k, v := range values {
		value := base64.StdEncoding.EncodeToString([]byte(v[0]))
		if c.is("sends metadata without Base64") {
			value = "k se"
		}
		list = append(list, k+" "+value) // the space before an empty value is allowed
	}
	if c.is("adds its own metadata") {
		list = append(list, "own dmFsdWU=")
	}
	if len(list) > 0 && !c.is("ignores all options") {
		h = append(h, "Upload-Metadata", strings.Join(list, ", "))
	}
	body := ""
	if c.is("creates with too much data") && len(data) > step {
		body = data[:min(2*step, len(data))]
		h = append(h, "Content-Type", offsetType)
	}
	if c.is("always creates with data") && !partial {
		body = data[:min(size, len(data))]
		h = append(h, "Content-Type", offsetType)
	} else if c.env["CREATION_WITH_UPLOAD"] != "" && !c.is("ignores all options") {
		if !c.is("does not ask for extensions") {
			if _, err := c.want("OPTIONS", c.env["ENDPOINT"], ""); err != nil {
				return "", 0, err
			}
		}
		if c.is("sends an empty Expect") {
			h = append(h, "Expect", "")
		} else if !c.is("does not send Expect") {
			h = append(h, "Expect", "100-continue")
		}
		body = data[:min(size, len(data))]
		h = append(h, "Content-Type", offsetType)
	}
	a, err := c.want("POST", c.env["ENDPOINT"], body, h...)
	if err != nil {
		return "", 0, err
	}
	return c.resolve(a.header.Get("Location")), max(0, a.number("Upload-Offset")), nil
}

func (c fakeClient) patch(u, data string, length int, offset *int, size int, deferred bool) error {
	end := min(*offset+size, len(data))
	body, at := data[*offset:end], *offset
	switch {
	case c.is("sends wrong bytes") && end == len(data):
		body = strings.Repeat("x", len(body))
	case c.is("sends the wrong offset") && at > 0:
		at--
	case c.is("trickles"):
		body = body[:min(len(body), 10_000)]
		end = at + len(body)
	}
	h := []string{"Upload-Offset", fmt.Sprint(at), "Content-Type", offsetType}
	if c.is("has another spelling of the media type") {
		h[3] = "Application/Offset+Octet-Stream"
	}
	if c.is("sends no Content-Type") {
		h = h[:2]
	} else if c.is("sends no Upload-Offset") {
		h = h[2:]
	}
	if deferred && end == len(data) && !c.is("never declares the length") {
		if c.is("declares the length of the last part") {
			length = len(body)
		}
		h = append(h, "Upload-Length", fmt.Sprint(length))
	}
	if c.is("removes the parts after joining") {
		h = append(h, "Upload-Length", fmt.Sprint(length))
	}
	if c.is("defers a known length") {
		h = append(h, "Upload-Defer-Length", "1")
	} else if c.is("defers and declares the length") {
		h = append(h, "Upload-Defer-Length", "1", "Upload-Length", fmt.Sprint(length))
	}
	method := "PATCH"
	if c.is("sends PATCH as POST, and HEAD as GET") {
		method, h = "POST", append(h, "X-HTTP-Method-Override", "PATCH")
	}
	if c.is("is slow") {
		c.sleep(patience / 3)
	}
	a, err := c.want(method, u, body, h...)
	if err != nil {
		return err
	}
	*offset = end
	if got := a.number("Upload-Offset"); got != end && c.is("gives up after a partial acceptance") {
		return errGaveUp
	} else if !c.is("ignores Upload-Offset of an answer") {
		*offset = got
	}
	return nil
}

// want is send for requests that have to be successful.
func (c fakeClient) want(method, url, body string, h ...string) (answer, error) {
	a, err := c.send(method, url, body, h...)
	switch {
	case err != nil:
		return a, err
	case a.gone():
		return a, errGone
	case !a.ok():
		return a, fmt.Errorf("status %d", a.status)
	}
	return a, nil
}

func (c fakeClient) send(method, url, body string, h ...string) (answer, error) {
	if c.is("sends PATCH as POST, and HEAD as GET") && method == "HEAD" {
		method, h = "GET", append(h, "X-HTTP-Method-Override", "HEAD")
	}
	req, err := http.NewRequestWithContext(c.ctx, method, url, strings.NewReader(body))
	if err != nil {
		return answer{}, err
	}
	if method != "OPTIONS" && !c.is("sends no Tus-Resumable") && !(c.is("sends no Tus-Resumable with HEAD") && method == "HEAD") {
		req.Header.Set("Tus-Resumable", version)
	} else if c.is("sends Tus-Resumable with OPTIONS") && method == "OPTIONS" {
		req.Header.Set("Tus-Resumable", version)
	}
	for i := 0; i < len(h); i += 2 {
		req.Header.Set(h[i], h[i+1])
		if h[i+1] == "" {
			req.Header.Add(h[i], "") // together, they are a comma
		}
	}
	// A new connection each time, because net/http repeats some requests itself if an old one is cut.
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true, ExpectContinueTimeout: time.Second}}).Do(req)
	if err != nil {
		return answer{}, err
	}
	res.Body.Close()
	return answer{res.StatusCode, res.Header}, nil
}

func quick(t *testing.T, start client, rows []clientRow) map[string]Result {
	t.Helper()
	var log bytes.Buffer
	list, err := checkClient(context.Background(), start, rows, t.TempDir(), &log)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]Result{}
	for _, r := range list {
		results[r.Row] = r
	}
	if len(list) != len(rows)+2 || log.Len() == 0 {
		t.Errorf("%d results, and a log of %d bytes", len(list), log.Len())
	}
	return results
}

// is is what some rows must say. The first pattern that matches a row decides.
type is struct{ status, rows string }

const (
	limited  = "core: (several|last)|its own|changed|other bytes|PATCH$|lost|defer"
	deferred = "creation-defer"
	brief    = "core: empty file" // for clients that the tester stops only after a while
)

// clientCases has clients that are wrong or unusual. All other rows say "supported". only is for slow ones.
var clientCases = []struct {
	name string
	only string
	want []is
}{
	// These do what the protocol allows.
	{name: "is correct"},
	{name: "asks before every request"},
	{name: "sends an empty PATCH at the end"},
	{name: "adds its own metadata"},
	{name: "sends PATCH as POST, and HEAD as GET"},
	{name: "has another spelling of the media type"},
	{name: "removes the parts after joining"}, // and repeats their length
	{name: "removes the finished parts and gives up", only: "^concat", want: []is{{Stops, "^concat"}}},
	{name: "always creates with data", want: []is{{NotTested, "lost|core: last"}, {MissesShould, "asks the server"}}},
	{name: "is slow", only: "core: several|lost"},
	{name: "sends small requests", want: []is{{NotTested, "core: (several|last)|defer|(in|of) a PATCH$|cut in the POST"}}},
	{name: "trickles", want: []is{{NotTested, "core: (several|last)|defer|(in|of) a PATCH$|^concat"}}},
	{name: "retries slowly", only: "500 for PATCH"},
	{name: "retries forever", want: []is{{NotTested, "500 for PATCH|termination"}}},
	{name: "always retries", want: []is{{NotTested, "its own|changed|other bytes"}}},
	{name: "never retries", want: []is{{Stops, "^fault: [^s]|cut in|termination|^concat"}}},
	{name: "does not ask after an error", want: []is{{Stops, "cut in a PATCH|409|lost|^concat"}}},
	{name: "gives up after a partial acceptance", want: []is{{Stops, "accepts part"}}},
	{name: "needs an absolute Location", want: []is{{Stops, "core: upload"}}},

	// These cannot do something, or do not do it.
	{name: "cannot do anything", want: []is{{NotTested, "headers|outcome"}, {NotSupported, ""}}},
	{name: "remembers nothing", want: []is{{NotSupported, "its own"}}},
	{name: "ignores the given URL", want: []is{{NotSupported, "URL is given|its own|for HEAD|409"}, {NotTested, "answers 4"}}},
	{name: "starts over after an error", want: []is{{NotSupported, "cut in a PATCH|500|423|409|lost"}}},
	{name: "gives up when the upload is gone", want: []is{{MissesShould, "answers 4"}}},
	{name: "does not send Expect", want: []is{{MissesShould, "asks the server"}}},
	{name: "sends an empty Expect", want: []is{{MissesShould, "asks the server"}}},
	{name: "learns only from a PATCH that the upload is gone", only: "answers 4", want: []is{{NotTested, "answers 4"}}},
	{name: "creates with too much data", only: "core: (several|last)", want: []is{{NotTested, "several|last"}}},
	{name: "sends Tus-Resumable with OPTIONS", want: []is{{MissesShould, "headers"}}},
	{name: "does not ask for extensions", want: []is{{MissesShould, "asks the server"}}},
	{name: "ignores the size of requests", want: []is{{NotTested, limited + "|accepts|creation-with-upload($|: conn)"}}},
	{name: "ignores all options", want: []is{{Fails, "termination"}, {NotTested, limited + "|accepts|creation|^concat"}}},
	{name: "ignores termination", want: []is{{Fails, "termination"}}},

	// These report something wrong.
	{name: "reports only success", want: []is{{NotTested, "headers"}, {Supported, "outcome"}, {Fails, ""}}},
	{name: "reports success, then unsupported", want: []is{{NotTested, "headers"}, {Supported, "outcome"}, {Fails, ""}}},
	{name: "reports success, then crashes", want: []is{{NotTested, "headers"}, {Supported, "outcome"}, {Fails, ""}}},
	{name: "reports only an error", want: []is{{Stops, "^core: [^h]"}, {Supported, "outcome"}, {NotTested, ""}}},
	{name: "says nothing and ends", want: []is{{NotTested, "headers"}, {Fails, ""}}},
	{name: "reports too early", want: []is{{Supported, "headers"}, {Fails, ""}}},
	{name: "reports the wrong URL", want: []is{{Supported, "headers|outcome|termination"}, {Fails, ""}}},
	{name: "reports an error at the end", want: []is{{Supported, "headers|outcome"}, {Fails, ""}}},
	{name: "reports success twice", want: []is{{Fails, "outcome"}}},
	{name: "reports an error after success", want: []is{{Fails, "outcome"}}},
	{name: "reports no error", want: []is{{Fails, "outcome|500 for PATCH|termination|its own|changed|other bytes"}}},
	{name: "reports no error", only: "its own", want: []is{{Supported, "headers"}, {Fails, ""}}}, // only in the earlier run
	{name: "reports success instead of an error", want: []is{{Fails, "500 for PATCH|termination|its own|changed|other bytes|cut in|lost"}}},
	{name: "asks with OPTIONS after an error", only: "lost", want: []is{{Stops, "lost"}}},
	{name: "reports an error, but goes on", only: "core: [us]", want: []is{{Stops, "core: [us]"}}},
	{name: "removes the upload after success", want: []is{{Supported, "headers|outcome|termination"}, {Fails, ""}}},

	// These send something wrong.
	{name: "sends wrong bytes", want: []is{{Supported, "headers|outcome|termination|empty|asks the server"}, {Fails, ""}}},
	{name: "sends the wrong offset", want: []is{{Supported, "headers|outcome|termination|empty|metadata|core: upload|asks the server|answers 4"}, {Fails, ""}}},
	{name: "tries a later offset first", want: []is{{Fails, "several|last|its own|changed|other bytes|PATCH$|lost"}}},
	{name: "uploads the rest before it terminates", only: "termination", want: []is{{Fails, "termination"}}},
	{name: "creates another upload before it terminates", only: "termination", want: []is{{Fails, "termination"}}},
	{name: "sends data before it asks", only: "given|HEAD$", want: []is{{Fails, "given|HEAD$"}}},
	{name: "stores wrong bytes first, and removes them", only: "core: several", want: []is{{Fails, "several"}}},
	{name: "defers a known length", only: "core: several", want: []is{{Fails, "headers"}}},
	{name: "defers and declares the length", only: "defer.*file", want: []is{{Fails, "headers"}}},
	{name: "stops before the last request", want: []is{{Supported, "headers|outcome|termination|empty|metadata|core: upload|asks the server|answers 4"}, {Stops, "^concat"}, {Fails, ""}}},
	{name: "ignores Upload-Offset of an answer", want: []is{{Fails, "accepts part"}}},
	{name: "ignores Upload-Length of an answer", want: []is{{Fails, "changed since|other bytes"}}},
	{name: "recognizes a file only by its name", want: []is{{Fails, "other bytes"}}},
	{name: "recognizes a file only by its size", want: []is{{Fails, "other bytes"}}},
	{name: "joins in the wrong order", want: []is{{Fails, "^concat"}}},
	{name: "joins fewer parts", want: []is{{NotTested, "^concat"}}},
	{name: "forgets to join", want: []is{{Fails, "^concat"}}},
	{name: "never declares the length", want: []is{{Fails, deferred}}},
	{name: "declares the length of the last part", want: []is{{Fails, deferred}}},
	{name: "sends metadata without Base64", want: []is{{Fails, "metadata|headers"}}},
	{name: "sends no Tus-Resumable", only: "core: [ue]", want: []is{{Fails, "headers"}, {Supported, "outcome"}, {Stops, ""}}},
	{name: "sends no Tus-Resumable with HEAD", only: "core|URL is given", want: []is{{Fails, "headers"}, {Stops, "URL is given"}}},
	{name: "sends no Upload-Offset", only: "core", want: []is{{Fails, "headers"}, {Supported, "outcome|empty"}, {Stops, ""}}},
	{name: "sends no Content-Type", only: "core", want: []is{{Fails, "headers"}, {Supported, "outcome|empty"}, {Stops, ""}}},
	{name: "sends no length", only: "core", want: []is{{Fails, "headers"}, {Supported, "outcome"}, {Stops, ""}}},
	{name: "declares a wrong length", want: []is{{Supported, "headers|outcome|termination"}, {Stops, "^concat"}, {Fails, ""}}},
	{name: "sends Upload-Length for a final upload", want: []is{{Fails, "headers"}}},

	// The program is wrong.
	{name: "crashes", want: []is{{NotTested, ""}}},
	{name: "prints something else", want: []is{{NotTested, ""}}},
	{name: "prints half a line", want: []is{{NotTested, ""}}},
	{name: "prints without end", want: []is{{NotTested, ""}}},
	{name: "reports without end", want: []is{{Fails, "outcome"}, {NotTested, ""}}},
	{name: "leaves a connection open", only: brief, want: []is{{NotTested, ""}}},
	{name: "never sends anything", only: brief, want: []is{{NotTested, ""}}},
	{name: "asks without end", only: brief, want: []is{{NotTested, "headers"}, {Fails, ""}}},
	{name: "hangs at the end", only: brief, want: []is{{Supported, "headers"}, {Fails, ""}}},
	{name: "does not end after success", only: brief, want: []is{{NotTested, brief}}},
	{name: "sends far too much", only: "core: empty|termination", want: []is{{Supported, "headers"}, {Fails, "core: empty"}, {NotTested, ""}}},
}

// Every client gets the right status in all rows.
func TestClients(t *testing.T) {
	for _, c := range clientCases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rows := []clientRow{}
			for _, r := range clientRows {
				if regexp.MustCompile(c.only).MatchString(r.name) {
					rows = append(rows, r)
				}
			}
			for name, r := range quick(t, fakeClient{name: c.name}.start, rows) {
				want := Supported
				for _, w := range c.want {
					if regexp.MustCompile(w.rows).MatchString(name) {
						want = w.status
						break
					}
				}
				if r.Status != want {
					t.Errorf("%s: %q instead of %q: %s", name, r.Status, want, r.Reason)
				}
			}
		})
	}
}

// raw sends a request, and returns everything that comes back until the connection ends.
func raw(t *testing.T, s *scripted, request string) string {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(s.url, "http://"), "/files"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(c, request)
	b, _ := io.ReadAll(c)
	return string(b)
}

// A cut connection or a lost response must not bring the client a part of an answer.
func TestFaults(t *testing.T) {
	const head = " HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTus-Resumable: 1.0.0\r\n"
	patch := func(offset, size int) string {
		return fmt.Sprintf("PATCH /files/u1%sContent-Type: %s\r\nUpload-Offset: %d\r\nContent-Length: %d\r\n\r\n%s", head, offsetType, offset, size, strings.Repeat("x", size))
	}
	for _, c := range []struct {
		name    string
		fault   fault
		request string
		answer  string // its beginning
		stored  int
		again   string // the beginning of the next answer
	}{
		{"none", fault{}, patch(0, 100), "HTTP/1.1 204", 100, "HTTP/1.1 409"},
		{"cut", fault{method: "PATCH", cut: 40}, patch(0, 100), "", 40, "HTTP/1.1 409"},
		{"nothing to cut", fault{method: "PATCH", cut: 100}, patch(0, 100), "HTTP/1.1 204", 100, "HTTP/1.1 409"},
		{"lost", fault{method: "PATCH", lose: true}, patch(0, 100), "", 100, "HTTP/1.1 409"},
		{"not the last", fault{method: "PATCH", lose: true, last: true}, patch(0, 100), "HTTP/1.1 204", 100, "HTTP/1.1 409"},
		{"the last", fault{method: "PATCH", lose: true, last: true}, patch(0, 200), "", 200, "HTTP/1.1 409"},
		{"the last, but not that", fault{method: "PATCH", lose: true}, patch(0, 200), "HTTP/1.1 204", 200, "HTTP/1.1 409"},
		{"refused", fault{method: "PATCH", status: 500}, patch(0, 100), "HTTP/1.1 500", 0, "HTTP/1.1 204"},
		{"accepts a part", fault{method: "PATCH", accept: 30}, patch(0, 100), "HTTP/1.1 204", 30, "HTTP/1.1 409"},
		{"another method", fault{method: "HEAD", status: 500}, patch(0, 100), "HTTP/1.1 204", 100, "HTTP/1.1 409"},
		{"later", fault{method: "PATCH", skip: 1, status: 500}, patch(0, 100), "HTTP/1.1 204", 100, "HTTP/1.1 500"},
		{"too long", fault{}, patch(0, 201), "HTTP/1.1 413", 0, "HTTP/1.1 413"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := newScripted()
			if err != nil {
				t.Fatal(err)
			}
			defer s.close()
			u := s.find(s.add(&stored{length: 200}))
			s.plan(c.fault)
			got := raw(t, s, c.request)
			s.settle()
			s.mu.Lock()
			size := len(u.data)
			s.mu.Unlock()
			if !strings.HasPrefix(got, c.answer) || c.answer == "" && got != "" || size != c.stored {
				t.Errorf("%q, and %d bytes are stored", got, size)
			}
			if got := raw(t, s, c.request); !strings.HasPrefix(got, c.again) {
				t.Errorf("then %q", got)
			}
			s.settle()
			if e := s.plan(fault{})[0]; (e.status == 0) != (c.answer == "") || (e.note != "") != (c.stored == 0 && c.answer != "HTTP/1.1 413" || c.answer == "" || c.stored == 30) {
				t.Errorf("recorded as %d, %q", e.status, e.note)
			}
		})
	}
}

// The log has every request, or says what is missing.
func TestLog(t *testing.T) {
	var log strings.Builder
	r := &clientRun{server: &scripted{spent: tooMuch + 1}}
	for len(r.requests) < 1000 {
		r.requests = append(r.requests, &exchange{line: "HEAD /files/u1"})
	}
	r.write(&log, "")
	if n := strings.Count(log.String(), "HEAD /files/u1"); n != 1000 || !strings.Contains(log.String(), "are not listed") {
		t.Errorf("%d requests", n)
	}
}

// What a client sends is only kept up to a limit.
func TestTooMuch(t *testing.T) {
	s, err := newScripted()
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	const options = "OPTIONS /files HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
	name := s.add(&stored{data: random(1000), length: 1000, concat: "partial"})
	raw(t, s, "POST /files HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTus-Resumable: 1.0.0\r\nUpload-Concat: final;"+name+" "+name+"\r\n\r\n")
	s.settle()
	if s.plan(fault{}); s.spent != perRequest+2000 { // joined uploads are copies
		t.Errorf("%d bytes are counted", s.spent)
	}
	s.spent = tooMuch - perRequest
	if got := raw(t, s, options); !strings.HasPrefix(got, "HTTP/1.1 204") {
		t.Errorf("%q", got)
	}
	if got := raw(t, s, options); got != "" || len(s.plan(fault{})) != 1 {
		t.Errorf("%q", got)
	}
}

// What a client knew depends on the order of requests, answers and events.
func TestOrder(t *testing.T) {
	const file = "0123456789"
	request := func(method string, began, ended, status int, h ...string) *exchange {
		e := &exchange{method: method, url: "http://x/files/u1", began: began, ended: ended, asked: answer{0, http.Header{}}, answer: answer{status, http.Header{}}}
		for i := 0; i < len(h); i += 2 {
			e.asked.header.Set(h[i], h[i+1])
		}
		return e
	}
	head := func(began, ended int, offset string) *exchange {
		e := request("HEAD", began, ended, 200)
		e.header.Set("Upload-Offset", offset)
		e.complete = offset == "10"
		return e
	}
	patch := func(began, ended, status, had int) *exchange {
		e := request("PATCH", began, ended, status, "Upload-Offset", "5")
		e.had = had
		return e
	}
	part := head(1, 2, "10")
	part.url, part.partial = "http://x/files/u2", true
	lostPart := *part
	lostPart.answer, lostPart.unseen = answer{}, part.answer
	final := request("POST", 3, 4, 201, "Upload-Concat", "final;/files/u2")
	final.complete = true
	removed, gone := request("DELETE", 3, 4, 204), request("HEAD", 5, 6, 404)
	removed.url, gone.url = part.url, part.url
	loop := head(1, 2, "10")
	loop.asked.header.Set("Upload-Concat", "final;/files/u1")
	unseen := func(e *exchange) *exchange { // the tester takes its answer for lost
		e.answer, e.unseen = answer{}, e.answer
		return e
	}
	other := unseen(head(1, 2, "10"))
	other.url = "http://x/files/u3"
	lost := patch(5, 6, 0, 10)
	lost.note = "lost"
	for _, c := range []struct {
		name     string
		requests []*exchange
		event    event
		want     string
	}{
		{"was named, then more was stored", []*exchange{head(1, 2, "5"), patch(3, 4, 409, 7)}, event{name: "error", at: 9}, Stops},
		{"was named while the request came", []*exchange{head(1, 4, "5"), patch(3, 5, 409, 7)}, event{name: "error", at: 9}, Fails},
		{"was named before, but not last", []*exchange{head(1, 2, "5"), head(3, 4, "7"), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, Fails},
		{"was named last, by the request that came first", []*exchange{head(1, 4, "5"), head(2, 3, "0"), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, Stops},
		{"was never named", []*exchange{patch(5, 6, 409, 7)}, event{name: "error", at: 9}, Fails},
		{"was perhaps named", []*exchange{unseen(head(1, 2, "5")), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, NotTested},
		{"was perhaps named, but not last", []*exchange{unseen(head(1, 2, "5")), head(3, 4, "7"), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, Fails},
		{"was perhaps named last", []*exchange{head(1, 2, "7"), unseen(head(3, 4, "5")), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, NotTested},
		{"was perhaps named, before another answer that was lost, too", []*exchange{unseen(head(1, 2, "5")), unseen(head(3, 4, "7")), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, NotTested},
		{"was never named, and another offset was lost", []*exchange{unseen(head(1, 2, "7")), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, Fails},
		{"was never named, and OPTIONS was lost", []*exchange{unseen(request("OPTIONS", 1, 2, 204)), patch(5, 6, 409, 7)}, event{name: "error", at: 9}, Fails},
		{"success after the answer", []*exchange{head(1, 2, "10")}, event{name: "success", at: 3}, Supported},
		{"success before the answer", []*exchange{head(1, 3, "10")}, event{name: "success", at: 2}, Fails},
		{"success without an answer", []*exchange{head(1, 2, "5"), lost}, event{name: "success", at: 9}, Fails},
		{"success, perhaps after an answer", []*exchange{unseen(head(1, 2, "10"))}, event{name: "success", at: 9}, NotTested},
		{"success, and the lost answer came later", []*exchange{unseen(head(1, 4, "10"))}, event{name: "success", at: 3}, Fails},
		{"success, and OPTIONS was lost", []*exchange{unseen(request("OPTIONS", 1, 2, 204))}, event{name: "success", at: 9}, Fails},
		{"success, and an answer about another upload was lost", []*exchange{other}, event{name: "success", at: 9}, Fails},
		{"success, and an answer about an incomplete upload was lost", []*exchange{unseen(head(1, 2, "5"))}, event{name: "success", at: 9}, Fails},
		{"success after joining, and the answer about a part was lost", []*exchange{&lostPart, final}, event{name: "success", at: 9}, NotTested},
		{"error after the answer", []*exchange{head(1, 2, "10")}, event{name: "error", at: 3}, Fails},
		{"error after joining", []*exchange{part, final}, event{name: "error", at: 9}, Fails},
		{"error after joining, but not all parts were known to be complete", []*exchange{final}, event{name: "error", at: 9}, Stops},
		{"error after removing a finished part", []*exchange{part, removed, gone}, event{name: "error", at: 9}, Stops},
		{"error, and an upload is part of itself", []*exchange{loop}, event{name: "error", at: 9}, Fails},
		{"error before the answer", []*exchange{head(1, 3, "10")}, event{name: "error", at: 2}, Stops},
	} {
		c.event.url = "/files/u1"
		r := &clientRun{file: file, server: &scripted{url: "http://x/files"}, settled: true, over: true, requests: c.requests, events: []event{c.event}}
		r.judge(nil, &verdict{}, &verdict{}, "")
		if got := r.result("", ""); got.Status != c.want {
			t.Errorf("%s: %q instead of %q: %s", c.name, got.Status, c.want, got.Reason)
		}
	}
	for _, c := range []struct {
		first, second *exchange
		want          string
	}{{head(1, 2, "5"), patch(3, 4, 204, 5), Supported}, {patch(1, 2, 204, 5), head(3, 4, "10"), NotTested}} {
		r := &clientRun{requests: []*exchange{c.first, c.second}}
		r.asks(c.first.url)
		if got := r.result("", ""); got.Status != c.want {
			t.Errorf("%s first: %q", c.first.method, got.Status)
		}
	}
	both := &verdict{}
	request("PATCH", 1, 2, 204, "Tus-Resumable", version, "Content-Type", offsetType, "Upload-Offset", "0", "Upload-Length", "10", "Upload-Defer-Length", "1").judge(both)
	if len(both.notes[Fails]) != 1 {
		t.Errorf("both lengths: %q", both.notes)
	}
	empty := &verdict{}
	request("PATCH", 1, 2, 415, "Tus-Resumable", version, "Upload-Offset", "0").judge(empty)
	if why := strings.Join(empty.notes[Fails], ""); why == "" || strings.Contains(why, "PATCH with data") {
		t.Errorf("an empty PATCH without Content-Type: %q", why)
	}
	const row = "creation-with-upload: asks the server first"
	n := slices.IndexFunc(clientRows, func(r clientRow) bool { return r.name == row })
	if got := quick(t, fakeClient{name: "ignores all options"}.start, clientRows[n:n+1])[row]; strings.Contains(got.Reason, MissesShould) {
		t.Errorf("without data: %s", got.Reason)
	}
}

// flushed is a client that reports something while its answer goes out, or that is gone then.
type flushed struct {
	http.ResponseWriter
	report func()
	err    error
}

func (f flushed) FlushError() error { f.report(); return f.err }

// An answer counts when it was sent. A report that comes in this moment comes after it.
func TestDelivery(t *testing.T) {
	for _, broken := range []error{nil, net.ErrClosed} {
		s := &scripted{url: "http://x/files", file: text, stored: map[string]*stored{}}
		r := &clientRun{file: text, server: s}
		e, reported := &exchange{method: "PATCH", url: s.add(&stored{length: len(text)}), asked: answer{0, http.Header{}}}, make(chan event)
		for _, h := range [][2]string{{"Tus-Resumable", version}, {"Upload-Offset", "0"}, {"Content-Type", offsetType}} {
			e.asked.header.Set(h[0], h[1])
		}
		w := flushed{httptest.NewRecorder(), func() {
			go func() {
				report := event{name: "success", url: e.url}
				r.seen(&report)
				reported <- report
			}()
			time.Sleep(20 * time.Millisecond)
		}, broken}
		s.finish(context.Background(), e, fault{method: "PATCH", accept: maxSize}, w, text, maxSize, true)
		if got := <-reported; got.early != "" || got.at <= e.ended || (e.status == 204) != (broken == nil) {
			t.Errorf("%v: %d after %d, %q, status %d", broken, got.at, e.ended, got.early, e.status)
		}
	}
}

// A fault that was planned only counts if it was sent. If not, the next request gets it.
func TestUnsentFaults(t *testing.T) {
	for _, c := range []struct {
		fault  fault
		size   int
		err    error
		counts bool
	}{
		{fault{status: 500}, 10, nil, true},
		{fault{status: 500}, 10, net.ErrClosed, false},
		{fault{status: 500}, maxSize + 1, nil, false}, // answered with 413
		{fault{accept: 5}, 10, nil, true},
		{fault{accept: 5}, 10, net.ErrClosed, false},
		{fault{late: 5}, 10, nil, true},
		{fault{late: 5}, 10, net.ErrClosed, false},
	} {
		c.fault.method = "PATCH"
		s := &scripted{url: "http://x/files", stored: map[string]*stored{}, fault: c.fault}
		u := &stored{length: 100}
		e := &exchange{method: "PATCH", url: s.add(u), asked: answer{0, http.Header{"Tus-Resumable": {version}, "Upload-Offset": {"0"}, "Content-Type": {offsetType}}}}
		f, _ := s.begin(e)
		s.finish(context.Background(), e, f, flushed{httptest.NewRecorder(), func() {}, c.err}, strings.Repeat("x", c.size), maxSize, true)
		again, _ := s.begin(&exchange{method: "PATCH"})
		if (e.note != "") != c.counts || (again.method == "") != c.counts || !c.counts && len(u.data) > 10 {
			t.Errorf("%+v, %d bytes, %v: %q, then %+v, %d bytes are stored", c.fault, c.size, c.err, e.note, again, len(u.data))
		}
	}
}

// Only exact lines are events.
func TestReports(t *testing.T) {
	for line, good := range map[string]bool{
		"success http://x/files/u1": true, "success /files/u1": true, "error": true, "unsupported": true,
		"": false, "success": false, "success ": false, "success  /files/u1": false, "success /files/u1 ": false, "success /files/u1 twice": false,
		"error ": false, "error opening file": false, "error\r": false, " error": false, "unsupported configuration": false, "Success /files/u1": false,
	} {
		r := &reports{seen: func(*event) {}}
		fmt.Fprintf(r, "%s\n", line)
		if wrong, _, events := r.state(); wrong == good || (len(events) == 1) != good {
			t.Errorf("%q: %v, %q", line, wrong, events)
		}
	}
}

// Without a valid length, nothing is stored.
func TestWrongLength(t *testing.T) {
	s, err := newScripted()
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	u := s.find(s.add(&stored{length: -1}))
	for _, wrong := range []string{"", "abc", "-1"} {
		for _, start := range []string{"PATCH /files/u1 HTTP/1.1\r\nUpload-Offset: 0\r\n", "POST /files HTTP/1.1\r\nUpload-Defer-Length: 1\r\n"} {
			got := raw(t, s, start+"Host: x\r\nConnection: close\r\nTus-Resumable: 1.0.0\r\nContent-Type: "+offsetType+"\r\nContent-Length: 5\r\nUpload-Length: "+wrong+"\r\n\r\nhello")
			s.settle()
			if !strings.HasPrefix(got, "HTTP/1.1 400") || u.data != "" || s.created != 1 {
				t.Errorf("%s%q: %q, %d bytes, %d uploads", start, wrong, got, len(u.data), s.created)
			}
		}
	}
}

// If the tester is interrupted, or the program cannot be started, nothing is said about the client.
func TestClientWithoutResults(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	if list, err := checkClient(ctx, fakeClient{name: "hangs at the end"}.start, clientRows, t.TempDir(), io.Discard); !errors.Is(err, context.Canceled) || list != nil {
		t.Errorf("%v, %v", list, err)
	}
	i := &implementation{scripts: filepath.Join(t.TempDir(), "none")}
	if list, err := checkClient(context.Background(), i.upload, clientRows, t.TempDir(), io.Discard); err == nil || list != nil {
		t.Errorf("%v, %v", list, err)
	}
}

// A directory with client.sh is a client. Its job is in variables, and it prints events and messages separately.
func TestRunClient(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for script, want := range map[string]int{"echo why >&2; TESTER_UPLOAD=1 exec '" + self + "'": len(clientRows) + 2, "echo why >&2; exit 3": 0} {
		root, repos, commit := project(t, script)
		scripts := filepath.Join(root, "implementations", "x")
		if err := os.Rename(filepath.Join(scripts, "run.sh"), filepath.Join(scripts, "client.sh")); err != nil {
			t.Fatal(err)
		}
		if err := Run(context.Background(), root, repos); err != nil {
			t.Fatal(err)
		}
		table, _ := os.ReadFile(filepath.Join(root, "results", "tus-1.0.md"))
		requests, _ := os.ReadFile(filepath.Join(root, "results", "requests.txt"))
		if text := string(table); !strings.Contains(text, "- x: "+commit) || strings.Contains(text, "## Servers") || strings.Count(text, "| supported |") != want || !strings.Contains(string(requests), "bytes):\nwhy\n") {
			t.Errorf("%s: %s", script, table)
		}
	}
}
