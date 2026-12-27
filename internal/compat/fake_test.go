package compat

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fake is a small and correct server, which a defect can change.
type fake struct {
	defect
	dir     string
	expire  time.Duration
	mu      sync.Mutex // one request after the other, after its body has arrived
	uploads map[string]*upload
	count   int
}

type upload struct {
	data     []byte
	length   int // -1: not known
	meta     string
	concat   string
	expires  time.Time
	deferred bool           // the length was not known at first
	seen     map[string]int // requests by method
	late     []byte         // still to be stored
	saved    []byte         // in the file
}

type defect struct {
	name   string
	want   map[string]string // rows that are not supported
	before func(c *call)
	after  func(c *call) // the answer can still be changed
}

// call is a request and its answer.
type call struct {
	*fake
	host   string
	method string // after an override
	id     string
	sent   answer // the headers of the request
	body   []byte
	cut    bool    // the body did not arrive completely
	u      *upload // can be nil. For a POST, it is the new one, after the request
	answer
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &call{fake: f, host: r.Host, method: r.Method, id: idOf(r.URL.Path), sent: answer{0, r.Header}, body: body, cut: err != nil, answer: answer{0, w.Header()}}
	if o := r.Header.Get("X-HTTP-Method-Override"); o != "" {
		c.method = o
	}
	if c.u = f.uploads[c.id]; c.u != nil {
		c.u.seen[c.method]++
	}
	if f.before != nil {
		f.before(c)
	}
	if c.header.Set("Tus-Resumable", version); c.status == 0 {
		c.status = c.handle()
	}
	if f.after != nil {
		f.after(c)
	}
	if f.uploads[c.id] == nil {
		os.Remove(filepath.Join(f.dir, filepath.Base("/"+c.id)))
	}
	for id, u := range f.uploads {
		if u.saved == nil || !bytes.Equal(u.saved, u.data) {
			u.saved = append([]byte{}, u.data...)
			os.WriteFile(filepath.Join(f.dir, id), u.saved, 0o600)
		}
	}
	w.WriteHeader(c.status)
}

func (c *call) set(name string, v any) { c.header.Set(name, fmt.Sprint(v)) }

func (c *call) handle() int {
	if c.method == "OPTIONS" {
		c.set("Tus-Version", "1.0.0")
		c.set("Tus-Max-Size", maxSize)
		c.set("Tus-Checksum-Algorithm", "sha1")
		c.set("Tus-Extension", "creation,creation-with-upload,creation-defer-length,expiration,checksum,termination,concatenation,concatenation-unfinished")
		return 204
	}
	if c.method == "HEAD" {
		c.set("Cache-Control", "no-store")
	}
	if c.sent.combined("Tus-Resumable") != version {
		c.set("Tus-Version", version)
		return 412
	}
	if c.method == "POST" {
		return c.create()
	}
	switch u := c.u; {
	case u == nil:
		return 404
	case !u.expires.IsZero() && time.Now().After(u.expires):
		return 410
	case c.method == "HEAD":
		c.set("Upload-Offset", len(u.data))
		if strings.HasPrefix(u.concat, "final;") && len(u.data) == 0 {
			c.header.Del("Upload-Offset")
		}
		if c.set("Upload-Length", u.length); u.length < 0 {
			c.header.Del("Upload-Length")
			c.set("Upload-Defer-Length", 1)
		}
		for name, v := range map[string]string{"Upload-Metadata": u.meta, "Upload-Concat": u.concat} {
			if v != "" {
				c.set(name, v)
			}
		}
		return 200
	case c.method == "DELETE":
		delete(c.uploads, c.id)
		return 204
	case c.method != "PATCH":
		return 405
	case strings.HasPrefix(u.concat, "final"):
		return 403
	case c.sent.combined("Content-Type") != offsetType:
		return 415
	case c.sent.number("Upload-Offset") != len(u.data):
		return 409
	}
	if n := c.sent.number("Upload-Length"); n >= 0 && c.u.length >= 0 && n != c.u.length {
		return 400
	} else if n >= 0 {
		c.u.length = n
	}
	if c.u.length >= 0 && len(c.u.data)+len(c.body) > c.u.length {
		return 413
	}
	if sum := strings.Fields(c.sent.combined("Upload-Checksum")); len(sum) > 0 {
		if d := sha1.Sum(c.body); sum[0] != "sha1" {
			return 400
		} else if sum[1] != base64.StdEncoding.EncodeToString(d[:]) {
			return 460
		}
	}
	c.u.data = append(c.u.data, c.body...)
	c.join()
	c.set("Upload-Offset", len(c.u.data))
	c.sayExpires()
	return 204
}

func (c *call) create() int {
	u := &upload{length: c.sent.number("Upload-Length"), meta: c.sent.combined("Upload-Metadata"), concat: c.sent.combined("Upload-Concat"), deferred: c.sent.combined("Upload-Defer-Length") != "", data: c.body, seen: map[string]int{}}
	switch deferred := c.sent.combined("Upload-Defer-Length"); {
	case u.length > maxSize:
		return 413
	case !strings.HasPrefix(u.concat, "final;") && (u.length < 0) != (deferred == "1"):
		return 400
	}
	if c.expire > 0 {
		u.expires = time.Now().Add(c.expire)
	}
	c.count++
	c.id, c.u = fmt.Sprintf("u%d", c.count), u
	c.uploads[c.id] = u
	c.join()
	c.set("Location", "/files/"+c.id)
	if len(c.body) > 0 {
		c.set("Upload-Offset", len(c.body))
	}
	c.sayExpires()
	return 201
}

func (c *call) sayExpires() {
	if !c.u.expires.IsZero() {
		c.set("Upload-Expires", c.u.expires.UTC().Format(http.TimeFormat))
	}
}

// join fills the final uploads whose parts are complete.
func (f *fake) join() {
next:
	for _, u := range f.uploads {
		list, final := strings.CutPrefix(u.concat, "final;")
		if !final || len(u.data) > 0 {
			continue
		}
		var data []byte
		missing := 0
		for _, part := range strings.Fields(list) {
			p := f.uploads[idOf(part)]
			if p == nil {
				continue next
			}
			missing += p.length - len(p.data)
			data = append(data, p.data...)
		}
		if u.length = len(data) + missing; missing == 0 {
			u.data = data
		}
	}
}

// start is what checkServer needs.
func (d defect) start(t *testing.T) func(context.Context, time.Duration) (*server, error) {
	return func(_ context.Context, expire time.Duration) (*server, error) {
		f := &fake{defect: d, dir: t.TempDir(), expire: expire, uploads: map[string]*upload{}}
		srv := httptest.NewServer(f)
		stop := func() {
			srv.Close()
			f.mu.Lock()
			f.uploads = nil // for what a defect does later
			f.mu.Unlock()
		}
		return &server{url: srv.URL + "/files", dir: f.dir, stop: stop, log: func() string { return "the log" }}, nil
	}
}
