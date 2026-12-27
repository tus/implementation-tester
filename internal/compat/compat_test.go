package compat

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func init() { patience, expiry = 2*time.Second, time.Second }

func (c *call) is(method string, status int) bool { return c.method == method && c.status == status }

// correct servers do unusual things that the protocol allows.
var correct = []defect{
	{name: "nothing unusual"},
	{name: "says after PATCH that the length is not known yet", after: func(c *call) {
		if c.is("PATCH", 204) && c.u.length < 0 {
			c.set("Upload-Defer-Length", 1)
		}
	}},
	{name: "absolute URLs with a query", before: func(c *call) {
		if list, final := strings.CutPrefix(c.sent.combined("Upload-Concat"), "final;"); final && strings.Count(list+" ", "?a=/b&c=http://"+c.host+" ") != len(strings.Fields(list)) {
			c.status = 400
		}
	}, after: func(c *call) {
		if c.is("POST", 201) {
			c.set("Location", "http://"+c.host+c.header.Get("Location")+"?a=/b&c=http://"+c.host)
		}
	}},
	{name: "lists in several lines, with spaces", after: func(c *call) {
		if c.method == "OPTIONS" {
			c.set("Tus-Version", "2.0.0,1.0.0")
		}
		for _, name := range []string{"Tus-Version", "Tus-Extension"} {
			if v := c.header.Get(name); v != "" {
				c.header[name] = strings.Split(strings.ReplaceAll(v, ",", " , "), ",")
			}
		}
		if c.method == "HEAD" {
			c.set("Cache-Control", "private, No-Store")
		}
	}},
	{name: "numbers with leading zeros", after: func(c *call) {
		for _, name := range []string{"Upload-Offset", "Upload-Length"} {
			if v := c.header.Get(name); v != "" {
				c.set(name, "00"+v)
			}
		}
	}},
	{name: "accepts only a part of a PATCH, or nothing once", before: func(c *call) {
		if c.sent.combined("Upload-Checksum") == checksum(c.body) {
			c.sent.header.Del("Upload-Checksum")
		}
		if c.method == "PATCH" && c.u != nil && c.sent.combined("Upload-Checksum") == "" && !c.cut {
			if len(c.body) > 5 {
				c.body = c.body[:len(c.body)/2]
			}
			if c.u.seen["PATCH"] == 1 {
				c.body = nil
			}
			if c.u.length >= 0 {
				c.sent.header.Del("Upload-Length")
			}
		}
	}},
	{name: "locked after every PATCH", before: func(c *call) {
		if c.u != nil && c.u.seen["PATCH"] > c.u.seen["locked"] && c.method != "PATCH" {
			c.u.seen["locked"] = c.u.seen["PATCH"]
			c.set("Cache-Control", "no-store")
			c.status = 423
		}
	}},
	{name: "stores interrupted data late", before: func(c *call) {
		if c.cut {
			u, data := c.u, c.body
			c.body = nil
			time.AfterFunc(500*time.Millisecond, func() { c.mu.Lock(); u.data = append(u.data, data...); c.mu.Unlock() })
		}
	}},
	{name: "stores the rest of interrupted data after HEAD", before: func(c *call) {
		if c.cut {
			c.u.late, c.body = c.body[100:], c.body[:100]
		}
	}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.late != nil {
			c.u.data, c.u.late = append(c.u.data, c.u.late...), nil
		}
	}},
	{name: "gives an upload up after too much data", after: func(c *call) {
		if c.is("PATCH", 413) {
			delete(c.uploads, c.id)
		}
	}},
	{name: "takes what fits", before: func(c *call) {
		if c.method == "PATCH" && c.u != nil && c.u.length >= 0 && len(c.u.data) <= c.u.length {
			c.body = c.body[:min(len(c.body), c.u.length-len(c.u.data))]
		}
	}},
	{name: "joins the parts later", after: func(c *call) {
		if c.is("HEAD", 200) && strings.HasPrefix(c.u.concat, "final;") && c.u.seen["HEAD"] < 5 {
			c.header.Del("Upload-Offset")
		}
	}},
	{name: "writes its files late", after: func(c *call) {
		if c.u != nil && !bytes.Equal(c.u.saved, c.u.data) {
			c.u.saved = append([]byte{}, c.u.data...)
			name, u := filepath.Join(c.dir, c.id), c.u
			time.AfterFunc(300*time.Millisecond, func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				if c.uploads[c.id] == u { // neither deleted nor stopped
					os.WriteFile(name, u.saved, 0o600)
				}
			})
		}
	}},
	{name: "has a smaller limit and says so", before: refusesAbove(900_000), after: limit(900_000)},
	{name: "deletes partial uploads after joining them", after: func(c *call) {
		if c.is("HEAD", 200) && strings.HasPrefix(c.u.concat, "final;") && len(c.u.data) > 0 {
			for _, part := range c.parts() {
				delete(c.uploads, idOf(part))
				os.Remove(filepath.Join(c.dir, idOf(part)))
			}
		}
	}},
	{name: "decides with the first PATCH that an upload expires", after: func(c *call) {
		if c.method == "POST" {
			c.header.Del("Upload-Expires")
		}
	}},
	{name: "keeps expired uploads", before: func(c *call) {
		if c.u != nil && !c.u.expires.IsZero() {
			c.u.expires = c.u.expires.Add(time.Hour)
		}
	}, after: func(c *call) {
		if c.u != nil && !c.u.expires.IsZero() && c.method != "POST" {
			c.u.expires = c.u.expires.Add(-time.Hour)
			if c.status == 204 {
				c.set("Upload-Expires", c.u.expires.UTC().Format(http.TimeFormat))
			}
		}
	}},
	{name: "has a limit of 64 KiB and says so", before: refusesAbove(65_536), after: limit(65_536)},
	{name: "moves the files of the parts to the final upload", after: func(c *call) {
		if c.is("HEAD", 200) && strings.HasPrefix(c.u.concat, "final;") && len(c.u.data) > 0 {
			for _, part := range c.parts() {
				os.Remove(filepath.Join(c.dir, idOf(part)))
			}
		}
	}},
	{name: "has more versions, and names one of them when it refuses", after: func(c *call) {
		if c.status == 412 {
			c.set("Tus-Resumable", "0.2.2")
			c.set("Tus-Version", "1.0.0, 0.2.2")
		}
	}},
	{name: "stores data before it refuses it once", after: func(c *call) {
		if c.is("PATCH", 204) && c.u.length == large && len(c.u.data) == large && c.sent.number("Upload-Offset") == 30_000 {
			c.status = 500
		}
	}},
	{name: "gives an upload up after too much data, and answers 403 then", before: func(c *call) {
		if c.u != nil && c.u.seen["given up"] > 0 {
			c.set("Cache-Control", "no-store")
			c.status = 403
		}
	}, after: func(c *call) {
		if c.is("PATCH", 413) {
			c.u.seen["given up"] = 1
		}
	}},
}

// Each defect breaks one rule. All rows that are not named must be supported.
var defects = []defect{
	{name: "HEAD offset off by one", want: everything(NotTested, map[string]string{"core: HEAD": Fails, "core: PATCH": Fails, "core: version check, HEAD": Supported, "core: OPTIONS": Supported, "creation: size limit": NotTested, headers: Supported, uncached: Supported}), after: func(c *call) {
		if c.is("HEAD", 200) {
			c.set("Upload-Offset", len(c.u.data)+1)
		}
	}},
	{name: "HEAD of an unknown upload answers 200 with an offset", want: map[string]string{"core: HEAD": MissesShould, "termination": MissesShould, "expiration": Supported}, after: func(c *call) {
		if c.is("HEAD", 404) {
			c.status = 200
			c.set("Upload-Offset", 0)
		}
	}},
	{name: "HEAD answers 206", want: map[string]string{"core: HEAD": MissesShould}, after: func(c *call) {
		if c.is("HEAD", 200) {
			c.status = 206
		}
	}},
	{name: "an expired upload can be cached", want: map[string]string{uncached: Fails}, after: func(c *call) {
		if c.is("HEAD", 410) {
			c.header.Del("Cache-Control")
		}
	}},
	{name: "a missing upload can be cached", want: map[string]string{uncached: Fails}, after: func(c *call) {
		if c.is("HEAD", 404) {
			c.set("Cache-Control", "no-storefront")
		}
	}},
	{name: "a finished upload can be cached", want: map[string]string{"core: headers of every answer": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && len(c.u.data) == c.u.length {
			c.header.Del("Cache-Control")
		}
	}},
	{name: "refuses without Tus-Resumable", want: map[string]string{"core: headers of every answer": Fails}, after: func(c *call) {
		if c.status >= 400 {
			c.header.Del("Tus-Resumable")
		}
	}},
	{name: "calls the offset the length", want: map[string]string{headers: Fails, "core: PATCH": Fails, "core: wrong offset": Fails, "core: interrupted PATCH": Fails, "creation-with-upload": Fails, "creation-defer-length": Fails,
		"core: wrong Content-Type": Fails, "core: version check, POST and PATCH": Fails, "expiration": Fails, "checksum": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && len(c.u.data) > 0 {
			c.set("Upload-Length", len(c.u.data))
		}
	}},
	{name: "PATCH answers 200", want: patching(), after: func(c *call) {
		if c.is("PATCH", 204) {
			c.status = 200
		}
	}},
	{name: "PATCH answers without an offset", want: patching(), after: func(c *call) {
		if c.is("PATCH", 204) {
			c.header.Del("Upload-Offset")
		}
	}},
	{name: "refuses every PATCH", want: patching(), before: func(c *call) {
		if c.method == "PATCH" {
			c.status = 405
		}
	}},
	{name: "HEAD always answers with offset 0", want: everything(NotTested, map[string]string{"core: HEAD": Supported, "core: PATCH": Fails, "core: version check, HEAD": Supported, "core: OPTIONS": Supported, "creation": Supported, "creation: size limit": Supported, headers: Supported, uncached: Supported}), after: func(c *call) {
		if c.is("HEAD", 200) {
			c.set("Upload-Offset", 0)
		}
	}},
	{name: "locks small finished uploads, and a wrong checksum resets an upload", want: map[string]string{"core: PATCH": NotTested, "creation: metadata": NotTested, "checksum": Fails, "concatenation: the same partial upload twice": NotTested, "concatenation: metadata": NotTested,
		"concatenation: Upload-Concat in HEAD": NotTested, "concatenation: relative URLs in Upload-Concat": NotTested, "concatenation-unfinished": NotTested}, before: func(c *call) {
		if c.u != nil && c.u.length == 5 && len(c.u.data) == 5 {
			c.set("Cache-Control", "no-store")
			c.status = 423
		}
	}, after: spoils(460, 0)},
	{name: "stores nothing of large uploads", want: map[string]string{"core: PATCH": Fails, "core: interrupted PATCH": Fails, "creation-with-upload": Fails}, after: func(c *call) {
		if c.is("PATCH", 204) && c.u.length == large {
			c.u.data = nil
			c.set("Upload-Offset", c.sent.number("Upload-Offset"))
		}
	}},
	{name: "corrupts the third PATCH", want: map[string]string{"core: PATCH": Fails}, after: func(c *call) {
		if c.is("PATCH", 204) && c.u.seen["PATCH"] == 3 && c.sent.number("Upload-Offset") == 20_000 {
			c.u.data[len(c.u.data)-1] ^= 1
		}
	}},
	{name: "PATCH of an unknown upload answers 400", want: map[string]string{"core: PATCH": MissesShould}, after: func(c *call) {
		if c.is("PATCH", 404) {
			c.status = 400
		}
	}},
	{name: "stores the end of too much data", want: map[string]string{"core: PATCH": Fails}, after: func(c *call) {
		if c.is("PATCH", 413) {
			c.u.data = append(c.u.data, c.body[len(c.body)+len(c.u.data)-c.u.length:]...)
		}
	}},
	{name: "stores wrong bytes of too much data", want: map[string]string{"core: PATCH": Fails}, after: func(c *call) {
		if c.is("PATCH", 413) {
			c.u.data, c.status = append(c.u.data, " WO"...), 204
			c.set("Upload-Offset", 8)
		}
	}},
	{name: "stores more than the length", want: map[string]string{"core: PATCH": Fails}, after: func(c *call) {
		if c.is("PATCH", 413) {
			c.u.data, c.status = append(c.u.data, c.body...), 204
			c.set("Upload-Offset", len(c.u.data))
		}
	}},
	{name: "refuses a wrong offset with 400", want: map[string]string{"core: wrong offset": Fails}, after: func(c *call) {
		if c.is("PATCH", 409) {
			c.status = 400
		}
	}},
	{name: "changes data at a wrong offset", want: map[string]string{"core: wrong offset": Fails}, after: func(c *call) {
		if c.is("PATCH", 409) {
			copy(c.u.data[min(c.sent.number("Upload-Offset"), len(c.u.data)):], c.body)
		}
	}},
	{name: "accepts any Content-Type", want: map[string]string{"core: wrong Content-Type": MissesShould}, before: func(c *call) {
		if c.method == "PATCH" {
			c.sent.header.Set("Content-Type", offsetType)
		}
	}},
	{name: "stores data with a refused Content-Type", want: map[string]string{"core: wrong Content-Type": MissesShould}, after: func(c *call) {
		if c.is("PATCH", 415) {
			c.u.data = append(c.u.data, c.body...)
		}
	}},
	{name: "loses interrupted data", want: map[string]string{"core: interrupted PATCH": MissesShould}, before: func(c *call) {
		if c.cut {
			c.body = nil
		}
	}},
	{name: "forgets bytes that HEAD named", want: map[string]string{"core: interrupted PATCH": Fails}, before: func(c *call) {
		if c.method == "PATCH" && c.u != nil && c.u.length == large && len(c.u.data) == 30_000 {
			c.u.data, c.status = c.u.data[:20_000], 500
		}
	}},
	{name: "corrupts interrupted data", want: map[string]string{"core: interrupted PATCH": Fails}, before: func(c *call) {
		if c.cut {
			c.body[0] ^= 1
		}
	}},
	{name: "ignores the version of POST", want: map[string]string{"core: version check, POST and PATCH": Fails}, before: ignoresVersion("POST")},
	{name: "ignores the version of PATCH", want: map[string]string{"core: version check, POST and PATCH": Fails}, before: ignoresVersion("PATCH")},
	{name: "ignores the version of HEAD", want: map[string]string{"core: version check, HEAD": Fails}, before: ignoresVersion("HEAD")},
	{name: "does not name its version", want: map[string]string{"core: version check, POST and PATCH": Fails, "core: version check, HEAD": Fails}, after: func(c *call) {
		if c.status == 412 {
			c.header.Del("Tus-Version")
		}
	}},
	{name: "names only versions that it does not have", want: map[string]string{headers: Fails, "core: version check, POST and PATCH": Fails, "core: version check, HEAD": Fails}, after: func(c *call) {
		if c.status == 412 {
			c.set("Tus-Version", "0.2.2,11.0.0")
		}
	}},
	{name: "takes nothing with a method override", want: map[string]string{"core: PATCH sent as POST with X-HTTP-Method-Override": Fails}, before: func(c *call) {
		if c.sent.combined("X-HTTP-Method-Override") != "" {
			c.body = nil
		}
	}},
	{name: "ignores the method override", want: map[string]string{"core: PATCH sent as POST with X-HTTP-Method-Override": Fails}, before: func(c *call) {
		if c.sent.combined("X-HTTP-Method-Override") != "" {
			c.status = 405
		}
	}},
	{name: "has another version", want: map[string]string{headers: Fails, "core: OPTIONS": Fails}, after: func(c *call) {
		if c.method == "OPTIONS" {
			c.set("Tus-Version", "1.0.0-rc")
		}
	}},
	{name: "OPTIONS answers 202", want: map[string]string{"core: OPTIONS": NotSupported, "creation: size limit": NotTested, matching: NotTested}, after: func(c *call) {
		if c.method == "OPTIONS" {
			c.status = 202
		}
	}},
	{name: "refuses OPTIONS with another version", want: map[string]string{"core: OPTIONS": Fails}, before: func(c *call) {
		if c.method == "OPTIONS" && c.sent.combined("Tus-Resumable") != "" {
			c.status = 412
		}
	}},
	{name: "has no OPTIONS", want: map[string]string{"core: OPTIONS": NotSupported, "creation: size limit": NotTested, matching: NotTested}, before: func(c *call) {
		if c.method == "OPTIONS" {
			c.status = 405
		}
	}},

	{name: "POST answers 200", want: map[string]string{"creation": Fails, "creation-with-upload": Fails, "creation-defer-length": Fails, "concatenation": Fails, "concatenation-unfinished": Fails, "creation: metadata": Fails, "creation: size limit": Fails,
		"concatenation: the same partial upload twice": Fails, "concatenation: metadata": Fails, "concatenation: Upload-Concat in HEAD": Fails, "concatenation: relative URLs in Upload-Concat": Fails}, after: func(c *call) {
		if c.is("POST", 201) {
			c.status = 200
		}
	}},
	{name: "POST answers 200 if uploads expire", want: map[string]string{"creation": Fails}, after: func(c *call) {
		if c.is("POST", 201) && c.expire > 0 {
			c.status = 200
		}
	}},
	{name: "has no file for an empty upload", want: map[string]string{"creation": Fails}, after: func(c *call) {
		if c.is("POST", 201) && c.u.length == 0 {
			c.u.saved = []byte{}
		}
	}},
	{name: "gives two uploads the same URL", want: map[string]string{"creation": Fails}, before: func(c *call) {
		if c.method == "POST" && c.sent.combined("Upload-Length") == "0" {
			c.count--
		}
	}},
	{name: "refuses empty uploads", want: map[string]string{"creation": Fails}, before: func(c *call) {
		if c.method == "POST" && c.sent.combined("Upload-Length") == "0" {
			c.status = 400
		}
	}},
	{name: "loses metadata", want: map[string]string{"creation: metadata": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && strings.Contains(c.u.meta, ",") {
			c.set("Upload-Metadata", "filename d29ybGQucGRm,name w7bDpA==")
		}
	}},
	{name: "ignores metadata", want: map[string]string{"creation: metadata": NotSupported, "concatenation: metadata": NotTested}, after: func(c *call) { c.header.Del("Upload-Metadata") }},
	{name: "refuses metadata", want: map[string]string{"creation: metadata": NotSupported}, before: func(c *call) {
		if strings.Contains(c.sent.combined("Upload-Metadata"), ",") {
			c.status = 400
		}
	}},
	{name: "names a larger limit than it has", want: map[string]string{"creation: size limit": Fails}, after: limit(2 * maxSize)},
	{name: "names a smaller limit than it has", want: map[string]string{"creation: size limit": Fails}, after: limit(900_000)},
	{name: "has a negative limit", want: map[string]string{headers: Fails, "creation: size limit": Fails}, after: limit(-1)},
	{name: "has a limit that nothing can exceed", want: map[string]string{"creation: size limit": NotTested}, after: limit(math.MaxInt)},
	{name: "has a limit and keeps it for itself", want: map[string]string{"creation: size limit": MissesShould}, after: limit(nil)},
	{name: "has a smaller limit and keeps it for itself", want: map[string]string{"creation: size limit": NotSupported}, before: refusesAbove(900_000), after: limit(nil)},
	{name: "has no limit", want: map[string]string{"creation: size limit": NotSupported}, before: func(c *call) {
		if c.method == "POST" && c.sent.number("Upload-Length") > maxSize {
			c.sent.header.Set("Upload-Length", "7")
		}
	}, after: limit(nil)},
	{name: "refuses large uploads with 400", want: map[string]string{"creation: size limit": Fails}, after: func(c *call) {
		if c.is("POST", 413) {
			c.status = 400
		}
	}},
	{name: "refuses the maximum", want: map[string]string{"creation: size limit": Fails}, before: func(c *call) {
		if c.method == "POST" && c.sent.number("Upload-Length") == maxSize {
			c.status = 413
		}
	}},
	{name: "does not say what a POST stored", want: map[string]string{"creation-with-upload": Fails}, after: func(c *call) {
		if c.method == "POST" {
			c.header.Del("Upload-Offset")
		}
	}},
	{name: "takes nothing of a POST", want: map[string]string{"creation-with-upload": NotTested}, before: func(c *call) {
		if c.method == "POST" {
			c.body = nil
		}
	}, after: func(c *call) {
		if c.method == "POST" {
			c.set("Upload-Offset", 0)
		}
	}},
	{name: "refuses a part of the data in a POST", want: map[string]string{"creation-with-upload": Fails, matching: Fails}, before: func(c *call) {
		if c.method == "POST" && len(c.body) > 0 && len(c.body) < c.sent.number("Upload-Length") {
			c.status = 400
		}
	}},
	{name: "forgets that the length is not known", want: map[string]string{"creation-defer-length": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && len(c.u.data) > 0 {
			c.header.Del("Upload-Defer-Length")
		}
	}},
	{name: "ignores Upload-Defer-Length, and does not advertise it", want: map[string]string{"creation-defer-length": NotSupported}, after: func(c *call) {
		if c.method == "HEAD" {
			c.header.Del("Upload-Defer-Length")
		}
		c.hide("creation-defer-length")
	}},
	{name: "a length can change", want: map[string]string{"creation-defer-length": Fails}, before: func(c *call) {
		if n := c.sent.number("Upload-Length"); c.method == "PATCH" && n > 0 {
			c.u.length = n
		}
	}},
	{name: "accepts any Upload-Defer-Length", want: map[string]string{"creation-defer-length": MissesShould}, before: func(c *call) {
		if c.sent.combined("Upload-Defer-Length") != "" {
			c.sent.header.Set("Upload-Defer-Length", "1")
		}
	}},
	{name: "Upload-Expires is only in the POST", want: map[string]string{"expiration": Fails}, after: func(c *call) {
		if c.method == "PATCH" {
			c.header.Del("Upload-Expires")
		}
	}},
	{name: "Upload-Expires is missing after a part", want: map[string]string{"expiration": Fails}, before: func(c *call) {
		if c.expire > 0 && c.method == "PATCH" && len(c.body) > 1 && len(c.u.data) == 0 {
			c.body = c.body[:1]
		}
	}, after: func(c *call) {
		if c.method == "PATCH" && len(c.body) == 1 {
			c.header.Del("Upload-Expires")
		}
	}},
	{name: "Upload-Expires is too late", want: map[string]string{"expiration": Fails}, after: func(c *call) {
		if c.header.Get("Upload-Expires") != "" {
			c.set("Upload-Expires", time.Now().Add(4*time.Second).UTC().Format(http.TimeFormat))
		}
	}},
	{name: "Upload-Expires is in the past", want: map[string]string{"expiration": NotTested}, after: func(c *call) {
		if c.header.Get("Upload-Expires") != "" {
			c.set("Upload-Expires", time.Unix(0, 0).UTC().Format(http.TimeFormat))
		}
	}},
	{name: "Upload-Expires is no date", want: map[string]string{headers: Fails, "expiration": Fails}, after: func(c *call) {
		if c.header.Get("Upload-Expires") != "" {
			c.set("Upload-Expires", "soon")
		}
	}},
	{name: "expires without a word", want: map[string]string{"expiration": Fails}, after: func(c *call) { c.header.Del("Upload-Expires") }},
	{name: "an expired upload answers 403", want: map[string]string{"expiration": MissesShould}, after: func(c *call) {
		if c.status == 410 {
			c.status = 403
		}
	}},
	{name: "ignores checksums", want: map[string]string{"checksum": Fails, matching: Fails}, before: func(c *call) { c.sent.header.Del("Upload-Checksum") }},
	{name: "stores data with a wrong checksum", want: map[string]string{"checksum": Fails}, after: func(c *call) {
		if c.is("PATCH", 460) {
			c.u.data = append(c.u.data, c.body...)
		}
		c.hide("checksum") // this is worse than not to support it
	}},
	{name: "acknowledges data with a wrong checksum, but discards it", want: map[string]string{"checksum": Fails}, after: func(c *call) {
		if c.is("PATCH", 460) {
			c.status = 204
			c.set("Upload-Offset", c.u.length)
		}
	}},
	{name: "takes nothing with a checksum", want: map[string]string{"checksum": Fails}, before: func(c *call) {
		if c.sent.combined("Upload-Checksum") == checksum(c.body) {
			c.sent.header.Del("Upload-Checksum")
			c.body = nil
		}
	}},
	{name: "stores data with an unknown checksum algorithm", want: map[string]string{"checksum": Fails}, before: func(c *call) {
		if strings.HasPrefix(c.sent.combined("Upload-Checksum"), "nonsense") {
			c.sent.header.Del("Upload-Checksum")
		}
	}},
	{name: "names checksum algorithms in capitals", want: map[string]string{headers: Fails, "checksum": Fails}, after: func(c *call) {
		if c.method == "OPTIONS" {
			c.set("Tus-Checksum-Algorithm", "SHA1")
		}
	}},
	{name: "DELETE answers 200", want: map[string]string{"termination": Fails}, after: func(c *call) {
		if c.is("DELETE", 204) {
			c.status = 200
		}
	}},
	{name: "DELETE does nothing", want: map[string]string{"termination": MissesShould}, after: func(c *call) {
		if c.is("DELETE", 204) {
			c.uploads[c.id] = c.u
		}
	}},
	{name: "DELETE leaves the file", want: map[string]string{"termination": MissesShould}, before: func(c *call) {
		if c.u != nil && c.u.seen["DELETE"] > 0 && c.method != "DELETE" {
			c.set("Cache-Control", "no-store")
			c.status = 404
		}
	}, after: func(c *call) {
		if c.is("DELETE", 204) {
			c.uploads[c.id] = c.u
		}
	}},
	{name: "cannot delete a finished upload", want: map[string]string{"termination": Fails, matching: Fails}, before: func(c *call) {
		if c.method == "DELETE" && len(c.u.data) == c.u.length {
			c.status = 403
		}
	}},
	{name: "joins in reverse", want: map[string]string{"concatenation": Fails, "concatenation: Upload-Concat in HEAD": Fails, "concatenation: relative URLs in Upload-Concat": Fails, "concatenation-unfinished": Fails}, before: func(c *call) {
		if parts := strings.Split(strings.TrimPrefix(c.sent.combined("Upload-Concat"), "final;"), " "); len(parts) == 2 {
			c.sent.header.Set("Upload-Concat", "final;"+parts[1]+" "+parts[0])
		}
	}, after: func(c *call) {}},
	{name: "names an offset before the parts are joined", want: map[string]string{"concatenation": MissesShould, "concatenation: the same partial upload twice": MissesShould, "concatenation: Upload-Concat in HEAD": MissesShould,
		"concatenation: relative URLs in Upload-Concat": MissesShould, "concatenation-unfinished": MissesShould, "concatenation: metadata": MissesShould}, after: func(c *call) {
		if c.is("HEAD", 200) && strings.HasPrefix(c.u.concat, "final;") && c.u.seen["HEAD"] <= 2 {
			c.set("Upload-Offset", 0)
		}
	}},
	{name: "accepts a PATCH of a final upload", want: map[string]string{"concatenation": Fails}, after: func(c *call) {
		if c.is("PATCH", 403) {
			c.status = 204
			c.set("Upload-Offset", len(c.u.data))
		}
	}},
	{name: "changes a final upload", want: map[string]string{"concatenation": Fails}, after: func(c *call) {
		if c.is("PATCH", 403) {
			c.u.data[0] ^= 1
		}
	}},
	{name: "changes a part of a final upload", want: map[string]string{"concatenation": Fails}, after: func(c *call) {
		if c.is("PATCH", 403) {
			for _, part := range c.parts() {
				c.uploads[idOf(part)].data = nil
			}
		}
	}},
	{name: "ignores Upload-Concat, and does not advertise it", want: map[string]string{"concatenation": NotSupported, "concatenation: the same partial upload twice": NotSupported, "concatenation: metadata": NotSupported,
		"concatenation: Upload-Concat in HEAD": NotSupported, "concatenation: relative URLs in Upload-Concat": NotSupported, "concatenation-unfinished": NotSupported}, before: func(c *call) {
		if c.sent.combined("Upload-Concat") != "" {
			c.sent.header.Del("Upload-Concat")
			if c.sent.combined("Upload-Length") == "" {
				c.sent.header.Set("Upload-Length", "0")
			}
		}
	}, after: func(c *call) { c.hide("concatenation-unfinished"); c.hide("concatenation") }},
	{name: "refuses the same part twice", want: map[string]string{"concatenation: the same partial upload twice": NotSupported}, before: func(c *call) {
		if parts := strings.Fields(strings.TrimPrefix(c.sent.combined("Upload-Concat"), "final;")); len(parts) == 2 && parts[0] == parts[1] {
			c.status = 400
		}
	}},
	{name: "gives metadata of a part to the final upload", want: map[string]string{"concatenation: metadata": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && strings.HasPrefix(c.u.concat, "final;") {
			c.set("Upload-Metadata", "a aGVsbG8=,b aGVsbG8=")
		}
	}},
	{name: "makes Upload-Concat absolute", want: map[string]string{"concatenation: relative URLs in Upload-Concat": Fails}, after: func(c *call) {
		if v := c.header.Get("Upload-Concat"); !strings.Contains(v, "http:") && v != "" {
			c.set("Upload-Concat", strings.ReplaceAll(v, "/files", "http://"+c.host+"/files"))
		}
	}},
	{name: "omits Upload-Concat of a part", want: map[string]string{"concatenation: Upload-Concat in HEAD": Fails}, after: func(c *call) {
		if c.header.Get("Upload-Concat") == "partial" {
			c.header.Del("Upload-Concat")
		}
	}},
	{name: "omits Upload-Concat of an unfinished part", want: map[string]string{"concatenation: Upload-Concat in HEAD": Fails}, after: func(c *call) {
		if c.header.Get("Upload-Concat") == "partial" && len(c.u.data) == 0 {
			c.header.Del("Upload-Concat")
		}
	}},
	{name: "never joins unfinished parts", want: map[string]string{"concatenation-unfinished": Fails}, after: func(c *call) {
		if strings.HasPrefix(c.sent.combined("Upload-Concat"), "final;") && len(c.u.data) == 0 {
			c.u.concat = "final;/files/none"
		}
	}},
	{name: "does not name the length of unfinished parts", want: map[string]string{"concatenation-unfinished": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.header.Get("Upload-Offset") == "" {
			c.header.Del("Upload-Length")
		}
	}},

	{name: "cannot create", want: everything(NotTested, map[string]string{"core: OPTIONS": Supported, "creation": Fails, matching: Fails}), before: func(c *call) {
		if c.method == "POST" {
			c.status = 404
		}
	}, after: func(c *call) {
		if c.method == "POST" {
			c.header.Del("Tus-Resumable")
		}
	}},
	{name: "can do nothing, and names an empty list of extensions", want: everything(NotTested, map[string]string{"core: OPTIONS": Supported, "creation": NotSupported, headers: Fails, matching: NotTested}), before: func(c *call) {
		if c.method == "POST" {
			c.status = 404
		}
	}, after: func(c *call) {
		if c.method == "OPTIONS" {
			c.set("Tus-Extension", "")
		}
	}},
	{name: "creates uploads elsewhere", want: everything(NotTested, map[string]string{"core: OPTIONS": Supported}), after: func(c *call) {
		if c.is("POST", 201) {
			c.set("Location", "http://example.invalid/files/a")
		}
	}},
	{name: "forgets the Location", want: elsewhere(), after: func(c *call) {
		if c.method == "POST" {
			c.header.Del("Location")
		}
	}},
	{name: "ignores the data in a POST", want: map[string]string{"creation-with-upload": Fails, matching: Fails}, before: func(c *call) {
		if c.method == "POST" {
			c.body = nil
		}
	}},
	{name: "always says that the length is not known", want: map[string]string{headers: Fails, "creation-defer-length": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) {
			c.set("Upload-Defer-Length", 1)
		}
	}},
	{name: "refuses checksums", want: map[string]string{"checksum": Fails, matching: Fails}, before: func(c *call) {
		if c.sent.combined("Upload-Checksum") != "" {
			c.status = 400
		}
	}},
	{name: "omits Upload-Concat of a final upload", want: map[string]string{"concatenation: Upload-Concat in HEAD": Fails, "concatenation: relative URLs in Upload-Concat": Fails, "concatenation-unfinished": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.concat != "partial" {
			c.header.Del("Upload-Concat")
		}
	}},
	{name: "never expires", want: map[string]string{"expiration": Fails, matching: Fails}, before: func(c *call) { c.expire = 0 }},
	{name: "expires much later", want: map[string]string{"expiration": NotTested}, before: func(c *call) {
		if c.expire > 0 {
			c.expire = time.Hour
		}
	}},
	{name: "advertises nothing", want: map[string]string{matching: Fails}, after: func(c *call) { c.header.Del("Tus-Extension") }},
	{name: "advertises something unknown", want: map[string]string{matching: NotTested}, after: func(c *call) {
		if c.method == "OPTIONS" {
			c.header.Add("Tus-Extension", "teleportation")
		}
	}},
	{name: "advertises something unknown when uploads expire", want: map[string]string{matching: NotTested}, after: func(c *call) {
		if c.method == "OPTIONS" && c.expire > 0 {
			c.header.Add("Tus-Extension", "teleportation")
		}
	}},
	{name: "has no termination, and says so", want: map[string]string{"termination": NotSupported}, before: noDelete, after: func(c *call) {
		if c.method == "DELETE" { // who does not know a request need not know its headers
			c.header.Del("Tus-Resumable")
		}
		c.hide("termination")
	}},
	{name: "has no termination, and says so only when uploads do not expire", want: map[string]string{"termination": NotSupported, matching: NotTested}, before: noDelete, after: func(c *call) {
		if c.expire == 0 {
			c.hide("termination")
		}
	}},
	{name: "advertises termination, and has no OPTIONS when uploads expire", want: map[string]string{"termination": Fails, matching: Fails}, before: func(c *call) {
		if noDelete(c); c.method == "OPTIONS" && c.expire > 0 {
			c.status = 405
		}
	}},
	{name: "has a tiny limit and says so", want: map[string]string{"core: PATCH": NotTested, "core: interrupted PATCH": NotTested, "creation-with-upload": NotTested, "concatenation": NotTested}, before: refusesAbove(10_000), after: limit(10_000)},
	{name: "names a limit that is too large to try", want: map[string]string{"creation: size limit": NotTested}, after: limit(20 * maxSize)},
	{name: "answers an unknown upload without Tus-Resumable, and cannot create", want: everything(NotTested, map[string]string{"core: OPTIONS": Supported, "creation": Fails, headers: Fails, uncached: Supported, matching: Fails}), before: func(c *call) {
		if c.method == "POST" {
			c.status = 400
		}
	}, after: func(c *call) {
		if c.is("HEAD", 404) {
			c.header.Del("Tus-Resumable")
		}
	}},
	{name: "OPTIONS answers 202 without extensions", want: map[string]string{"core: OPTIONS": NotSupported, "creation: size limit": NotTested, matching: NotTested}, after: func(c *call) {
		if c.method == "OPTIONS" {
			c.header.Del("Tus-Extension")
			c.status = 202
		}
	}},
	{name: "redirects an unknown upload to nowhere", want: map[string]string{"core: HEAD": MissesShould}, after: func(c *call) {
		if c.is("HEAD", 404) && c.id == "doesnotexist" {
			c.set("Location", "http://[::1")
			c.status = 302
		}
	}},
	{name: "too much data resets an upload", want: map[string]string{"core: PATCH": Fails}, after: spoils(413, 0)},
	{name: "too much data corrupts an upload", want: map[string]string{"core: PATCH": Fails}, after: spoils(413, 5)},
	{name: "a wrong Content-Type corrupts an upload", want: map[string]string{"core: wrong Content-Type": Fails}, after: spoils(415, 5)},
	{name: "another version corrupts an upload", want: map[string]string{"core: version check, POST and PATCH": Fails}, after: spoils(412, 5)},
	{name: "a wrong checksum resets an upload", want: map[string]string{"checksum": Fails}, after: spoils(460, 0)},
	{name: "a wrong checksum corrupts an upload", want: map[string]string{"checksum": Fails}, after: spoils(460, 5)},
	{name: "an unknown checksum algorithm corrupts an upload", want: map[string]string{"checksum": Fails}, after: func(c *call) {
		if c.is("PATCH", 400) && c.sent.combined("Upload-Checksum") != "" {
			c.u.data[0] ^= 1
		}
	}},
	{name: "corrupts the first data with a right checksum", want: map[string]string{"checksum": Fails}, after: func(c *call) {
		if c.is("PATCH", 204) && c.u.seen["PATCH"] == 1 && c.sent.combined("Upload-Checksum") != "" {
			c.u.data[0] ^= 1
		}
	}},
	{name: "an interruption resets an upload", want: map[string]string{"core: interrupted PATCH": Fails}, after: func(c *call) {
		if c.cut {
			c.u.data = nil
		}
	}},
	{name: "loses the metadata of finished uploads", want: map[string]string{"creation: metadata": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && len(c.u.data) == c.u.length && strings.Contains(c.u.meta, ",") {
			c.header.Del("Upload-Metadata")
		}
	}},
	{name: "loses acknowledged bytes before the upload expires", want: map[string]string{"expiration": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.expire > 0 {
			c.set("Upload-Offset", 0)
		}
	}},
	{name: "an upload answers 403 after some time, without a word", want: map[string]string{"expiration": NotTested}, after: func(c *call) {
		if c.header.Del("Upload-Expires"); c.status == 410 {
			c.status = 403
		}
	}},
	{name: "changes the bytes of a part of a final upload", want: map[string]string{"concatenation": Fails}, after: func(c *call) {
		if c.is("PATCH", 403) {
			c.uploads[idOf(c.parts()[0])].data[0] ^= 1
		}
	}},
	{name: "names neither length nor parts of an unfinished final upload", want: map[string]string{"concatenation-unfinished": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.header.Get("Upload-Offset") == "" {
			c.header.Del("Upload-Length")
			c.header.Del("Upload-Concat")
		}
	}},
	{name: "names an offset of an unfinished final upload", want: map[string]string{"concatenation-unfinished": MissesShould}, after: func(c *call) {
		if c.is("HEAD", 200) && c.header.Get("Upload-Offset") == "" {
			c.set("Upload-Offset", 5)
		}
	}},
	{name: "keeps an upload locked", want: map[string]string{"checksum": NotTested}, before: func(c *call) {
		if c.sent.combined("Upload-Checksum") != "" {
			c.status = 423
		}
	}},
	{name: "has a limit of 4 bytes and says so", want: everything(NotTested, map[string]string{"core: OPTIONS": Supported, uncached: Supported}), before: refusesAbove(4), after: limit(4)},
	{name: "has a limit of 10 bytes and says so", want: everything(NotTested, map[string]string{"core: OPTIONS": Supported, "core: HEAD": Supported, "core: version check, HEAD": Supported, "creation": Supported, "creation: metadata": Supported,
		"creation: size limit": Supported, "concatenation: the same partial upload twice": Supported, "concatenation: metadata": Supported, headers: Supported, uncached: Supported}), before: func(c *call) {
		if refusesAbove(10)(c); c.size() > 10 {
			c.status = 413
		}
	}, after: limit(10)},
	{name: "first names a wrong length of a final upload", want: map[string]string{"concatenation": Fails, "concatenation: the same partial upload twice": Fails, "concatenation: metadata": Fails, "concatenation: Upload-Concat in HEAD": Fails,
		"concatenation: relative URLs in Upload-Concat": Fails, "concatenation-unfinished": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && strings.HasPrefix(c.u.concat, "final;") && len(c.u.data) > 0 {
			if c.u.seen["complete"]++; c.u.seen["complete"] == 1 {
				c.set("Upload-Length", 1)
			}
		}
	}},
	{name: "keeps expired uploads, but without their bytes", want: map[string]string{"expiration": Fails}, after: func(c *call) {
		if c.is("HEAD", 410) {
			c.status = 200
			c.set("Upload-Offset", 0)
			c.set("Upload-Length", c.u.length)
		}
	}},
	{name: "gives metadata of a part to a final upload without metadata", want: map[string]string{"concatenation: metadata": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && strings.HasPrefix(c.u.concat, "final;") && c.u.meta == "" && c.uploads[idOf(c.parts()[0])].meta != "" {
			c.set("Upload-Metadata", c.uploads[idOf(c.parts()[0])].meta)
		}
	}},
	{name: "refuses with a version that is none", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.status == 412 {
			c.set("Tus-Resumable", "bogus")
			c.set("Tus-Version", version)
		}
	}},
	{name: "refuses with a version that it does not have", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.status == 412 {
			c.set("Tus-Resumable", c.sent.combined("Tus-Resumable"))
		}
	}},
	{name: "names other versions with every answer", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("PATCH", 204) {
			c.set("Tus-Version", "1.0.0,bogus")
		}
	}},
	{name: "names only another version with every answer", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("PATCH", 204) {
			c.set("Tus-Version", "0.2.2")
		}
	}},
	{name: "always says that the length can change", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && !c.u.deferred {
			c.set("Upload-Defer-Length", 1)
		}
	}},
	{name: "says after PATCH that the length can change", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("PATCH", 204) && c.u.length >= 0 {
			c.set("Upload-Defer-Length", 1)
		}
	}},
	{name: "says after POST that the length can change", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("POST", 201) && c.u.length >= 0 {
			c.set("Upload-Defer-Length", 1)
		}
	}},
	{name: "says that the length is not deferred", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("POST", 201) && c.u.length >= 0 {
			c.set("Upload-Defer-Length", 0)
		}
	}},
	{name: "calls every upload partial", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.concat == "" {
			c.set("Upload-Concat", "partial")
		}
	}},
	{name: "Upload-Concat is empty", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.concat == "" {
			c.set("Upload-Concat", "")
		}
	}},
	{name: "Upload-Metadata is empty", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.meta == "" {
			c.set("Upload-Metadata", "")
		}
	}},
	{name: "loses metadata of partial uploads", want: map[string]string{"concatenation: metadata": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.concat == "partial" && c.u.meta != "" {
			c.set("Upload-Metadata", "a")
		}
	}},
	{name: "unfinished parts have no offset", want: map[string]string{"concatenation: Upload-Concat in HEAD": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.concat == "partial" && len(c.u.data) == 0 {
			c.header.Del("Upload-Offset")
		}
	}},
	{name: "names an offset of an upload that is gone", want: map[string]string{headers: MissesShould}, after: func(c *call) {
		if c.is("HEAD", 410) {
			c.set("Upload-Offset", 5)
		}
	}},
	{name: "the offset in a refusal is no number", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("PATCH", 409) {
			c.set("Upload-Offset", "-5")
		}
	}},
	{name: "Upload-Expires in HEAD has an old format", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && !c.u.expires.IsZero() {
			c.set("Upload-Expires", c.u.expires.UTC().Format(time.RFC850))
		}
	}},
	{name: "Upload-Expires has an old format", want: map[string]string{headers: Fails, "expiration": Fails}, after: func(c *call) {
		if c.header.Get("Upload-Expires") != "" {
			c.set("Upload-Expires", c.u.expires.UTC().Format(time.ANSIC))
		}
	}},
	{name: "the limit is empty", want: map[string]string{headers: Fails, "creation: size limit": Fails}, after: limit("")},
	{name: "names one checksum algorithm in capitals", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.method == "OPTIONS" {
			c.set("Tus-Checksum-Algorithm", "sha1,SHA256")
		}
	}},
	{name: "calls an unfinished final upload partial", want: map[string]string{"concatenation-unfinished": Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.header.Get("Upload-Offset") == "" {
			c.set("Upload-Concat", "partial")
		}
	}},
	{name: "Location is no URL", want: elsewhere(), after: func(c *call) {
		if c.is("POST", 201) {
			c.set("Location", "http://[::1")
		}
	}},
	{name: "has two Locations", want: elsewhere(), after: func(c *call) {
		if c.is("POST", 201) {
			c.header.Add("Location", "/files/b")
		}
	}},
	{name: "acknowledges less than it stored after an interruption", want: map[string]string{"core: interrupted PATCH": Fails}, after: func(c *call) {
		if c.is("PATCH", 204) && c.sent.number("Upload-Offset") == 30_000 {
			c.set("Upload-Offset", 30_001)
		}
	}},
	{name: "acknowledges less than it stored of too much data", want: map[string]string{"core: PATCH": Fails}, after: func(c *call) {
		if c.is("PATCH", 413) {
			c.u.data, c.status = append(c.u.data, c.body[:6]...), 204
			c.set("Upload-Offset", 8)
		}
	}},
	{name: "refuses partial uploads as too large", want: map[string]string{"concatenation": Fails, "concatenation: the same partial upload twice": NotSupported, "concatenation: metadata": NotSupported, "concatenation: Upload-Concat in HEAD": NotSupported,
		"concatenation: relative URLs in Upload-Concat": NotSupported, "concatenation-unfinished": Fails, matching: Fails}, before: func(c *call) {
		if c.sent.combined("Upload-Concat") == "partial" {
			c.status = 413
		}
	}},
	{name: "locks OPTIONS when uploads expire", want: map[string]string{matching: NotTested}, before: func(c *call) {
		if c.method == "OPTIONS" && c.expire > 0 {
			c.status = 423
		}
	}},
	{name: "creates nothing with the maximum length", want: map[string]string{"creation: size limit": Fails}, after: func(c *call) {
		if c.is("POST", 201) && c.u.length == maxSize {
			delete(c.uploads, c.id)
		}
	}},
	{name: "shortens an upload with the maximum length", want: map[string]string{"creation: size limit": Fails}, after: func(c *call) {
		if c.is("POST", 201) && c.u.length == maxSize {
			c.u.length--
		}
	}},
	{name: "OPTIONS names no version when uploads expire", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.method == "OPTIONS" && c.expire > 0 {
			c.header.Del("Tus-Version")
		}
	}},
	{name: "acknowledges bytes that were not sent", want: map[string]string{"creation-defer-length": Fails}, after: func(c *call) {
		if c.is("PATCH", 400) && len(c.body) == 0 {
			c.status = 204
			c.set("Upload-Offset", 10)
		}
	}},
	{name: "calls uploads with metadata partial", want: map[string]string{headers: Fails}, after: func(c *call) {
		if c.is("HEAD", 200) && c.u.concat == "" && c.u.meta != "" {
			c.set("Upload-Concat", "partial")
		}
	}},
	{name: "has a tiny limit, and refuses small partial uploads as too large", want: map[string]string{"core: PATCH": NotTested, "core: interrupted PATCH": NotTested, "creation-with-upload": NotTested, "concatenation": NotTested, "concatenation: the same partial upload twice": NotSupported, "concatenation: metadata": NotSupported,
		"concatenation: Upload-Concat in HEAD": NotSupported, "concatenation: relative URLs in Upload-Concat": NotSupported, "concatenation-unfinished": Fails, matching: Fails}, before: func(c *call) {
		if refusesAbove(10_000)(c); c.sent.combined("Upload-Concat") == "partial" {
			c.status = 413
		}
	}, after: limit(10_000)},
	{name: "stores finished uploads as directories", want: map[string]string{"core: PATCH": NotTested, "core: interrupted PATCH": NotTested, "creation-with-upload": NotTested, "concatenation": NotTested}, after: func(c *call) {
		if c.u != nil && len(c.u.data) == large {
			os.Remove(filepath.Join(c.dir, c.id))
			os.Mkdir(filepath.Join(c.dir, c.id), 0o700)
			c.u.saved = c.u.data
		}
	}},
}

// size returns how long a new final upload would be.
func (c *call) size() (n int) {
	if list, final := strings.CutPrefix(c.sent.combined("Upload-Concat"), "final;"); final {
		for _, part := range strings.Fields(list) {
			n += c.uploads[idOf(part)].length
		}
	}
	return n
}

func noDelete(c *call) {
	if c.method == "DELETE" {
		c.status = 405
	}
}

// parts returns the URLs in the Upload-Concat of a final upload.
func (c *call) parts() []string { return strings.Fields(strings.TrimPrefix(c.u.concat, "final;")) }

// spoils changes the upload after a refused PATCH: it keeps only some bytes, and the first one is wrong.
func spoils(status, keeps int) func(*call) {
	return func(c *call) {
		if c.is("PATCH", status) && c.u != nil && len(c.u.data) > 0 {
			if c.u.data = c.u.data[:keeps]; keeps > 0 {
				c.u.data[0] ^= 1
			}
		}
	}
}

func refusesAbove(n int) func(*call) {
	return func(c *call) {
		if c.method == "POST" && c.sent.number("Upload-Length") > n {
			c.status = 413
		}
	}
}

// hide removes an extension from the list.
func (c *call) hide(name string) {
	if c.method == "OPTIONS" {
		c.set("Tus-Extension", strings.Replace(c.header.Get("Tus-Extension"), ","+name, "", 1))
	}
}

// limit changes what the server says about its limit.
func limit(n any) func(*call) {
	return func(c *call) {
		if c.header.Del("Tus-Max-Size"); c.method == "OPTIONS" && n != nil {
			c.set("Tus-Max-Size", n)
		}
	}
}

func checksum(b []byte) string {
	d := sha1.Sum(b)
	return "sha1 " + base64.StdEncoding.EncodeToString(d[:])
}

const uncached, headers, matching = "core: HEAD without a result is not cached", "core: headers of every answer", "OPTIONS matches behaviour"

func ignoresVersion(method string) func(*call) {
	return func(c *call) {
		if c.method == method {
			c.sent.header.Set("Tus-Resumable", version)
		}
	}
}

// everything returns the same status for all rows, except for some.
func everything(status string, except map[string]string) map[string]string {
	want := map[string]string{headers: status, matching: status}
	for _, r := range rows {
		want[r.name] = status
	}
	maps.Copy(want, except)
	return want
}

// patching has the rows that do not need a working PATCH. The others do not come to what they are about.
func patching() map[string]string {
	return everything(NotTested, map[string]string{"core: HEAD": Supported, "core: PATCH": Fails, "core: version check, HEAD": Supported, "core: OPTIONS": Supported,
		"creation": Supported, "creation: size limit": Supported, headers: Supported, uncached: Supported})
}

// elsewhere has the rows that judge a Location. Without a right one, nothing else can be tested.
func elsewhere() map[string]string {
	want := everything(NotTested, map[string]string{"core: OPTIONS": Supported})
	for _, name := range strings.Split("creation,creation: metadata,creation-with-upload,concatenation,concatenation: the same partial upload twice,concatenation: metadata,concatenation: Upload-Concat in HEAD,concatenation: relative URLs in Upload-Concat,concatenation-unfinished", ",") {
		want[name] = Fails
	}
	return want
}

// A limit that cannot be read gives one accusation, not a second one about a limit that the server never named.
func TestMalformedLimit(t *testing.T) {
	d := defect{after: limit("1 MB"), before: func(c *call) {
		if c.method == "POST" && c.sent.number("Upload-Length") > maxSize {
			c.status = 400
		}
	}}
	results, err := checkServer(context.Background(), d.start(t), rows, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Row == "creation: size limit" && r.Reason != `Tus-Max-Size is "1 MB"` {
			t.Error(r.Reason)
		}
	}
}

func TestServers(t *testing.T) {
	for _, d := range append(correct, defects...) {
		d := d
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			results, err := checkServer(context.Background(), d.start(t), rows, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			inconclusive := false
			for n, r := range results {
				want := d.want[r.Row]
				if n < len(rows) && rows[n].extension && (want == Fails || want == NotTested) {
					inconclusive = true
				}
				if want == "" && r.Row == matching && inconclusive {
					want = NotTested
				} else if want == "" {
					want = Supported
				}
				if r.Status != want {
					t.Errorf("%s: %q instead of %q: %s", r.Row, r.Status, want, r.Reason)
				}
			}
		})
	}
}

// What the tester cannot see is not held against anyone.
func TestNothingToSay(t *testing.T) {
	run := func(url string, f func(*T)) (Result, error) {
		c := &T{ctx: context.Background(), server: &server{url: url}, log: io.Discard, began: time.Now(), headers: &verdict{}, refused: &verdict{}}
		err := c.run(f)
		return c.result("", ""), err
	}
	early := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
	defer early.Close()
	if r, err := run(early.URL, func(c *T) { c.interrupt(early.URL, random(400_000), 0, 200_000) }); err != nil || r.Status != NotTested {
		t.Error("an answer before the interruption:", r, err)
	}
	if _, err := run(early.URL, func(c *T) { c.do("POST", early.URL, random(5_000_000)) }); err != nil {
		t.Error("an answer before the end of the body:", err)
	}
	if r, err := run(early.URL, func(c *T) { c.began = time.Now().Add(-2 * checkTimeout); c.do("HEAD", early.URL, "") }); err != nil || r.Status != NotTested {
		t.Error("too slow:", r, err)
	}
	upgrade := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			defer c.Close()
			fmt.Fprint(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
			io.Copy(io.Discard, io.LimitReader(c, 1)) // until the tester closes the connection
		}
	}))
	defer upgrade.Close()
	done := make(chan error, 1)
	go func() { _, err := run(upgrade.URL, func(c *T) { c.do("HEAD", upgrade.URL, "") }); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Error("an upgrade:", err)
		}
	case <-time.After(5 * patience):
		t.Error("an upgrade is waited for")
	}
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }))
	defer silent.Close()
	if _, err := run(silent.URL, func(c *T) { c.do("HEAD", silent.URL, "") }); err == nil {
		t.Error("no answer is no error")
	}
	if _, err := run(silent.URL, func(c *T) { c.interrupt(silent.URL, random(400_000), 0, 200_000) }); err == nil {
		t.Error("the server ended the connection, not the tester")
	}
}

// While nothing happens, the tester asks ten times a second, and only as long as the answer can still change.
func TestWaiting(t *testing.T) {
	var status, count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.Header().Set("Upload-Offset", "5")
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	c := &T{ctx: context.Background(), server: &server{url: srv.URL}, log: io.Discard, began: time.Now(), headers: &verdict{}, refused: &verdict{}}
	status.Store(204)
	if err := c.run(func(c *T) {
		if c.resume(srv.URL, 5, 5, text) {
			t.Error("resumed")
		}
	}); err != nil || count.Load() < 5 || count.Load() > 25 {
		t.Fatal("no progress:", count.Load(), "requests", err)
	}
	for _, final := range []int32{200, 403, 404, 410} {
		status.Store(final)
		count.Store(0)
		if err := c.run(func(c *T) { c.settled(srv.URL) }); err != nil || count.Load() != 1 {
			t.Fatal(final, "is asked for", count.Load(), "times", err)
		}
	}
}

// Only one server runs at a time.
func TestOneServer(t *testing.T) {
	running, d := 0, defect{}
	start := d.start(t)
	if _, err := checkServer(context.Background(), func(ctx context.Context, expire time.Duration) (*server, error) {
		s, err := start(ctx, expire)
		if running++; running > 1 {
			t.Error("the last server still runs")
		}
		stop := s.stop
		s.stop = func() { stop(); running-- }
		return s, err
	}, rows[:1], io.Discard); err != nil || running != 0 {
		t.Error(err, running)
	}
}

// A command is over when it ends itself. Then its children are stopped, and only the end of the output is kept.
func TestPrograms(t *testing.T) {
	began := time.Now()
	out, err := run(context.Background(), "sh", "-c", "head -c 50000000 /dev/zero; echo; sleep 100 & echo $!")
	if err != nil || len(out) != 3000 || time.Since(began) > 20*time.Second {
		t.Fatal(len(out), err)
	}
	child := 0
	fmt.Sscan(out[strings.Index(out, "\n"):], &child)
	if child == 0 {
		t.Fatal("no child")
	}
	gone(t, child)
	if _, err := run(context.Background(), "sh", "-c", "echo why; exit 3"); err == nil || !strings.Contains(err.Error(), "exit status 3\nwhy") {
		t.Error(err)
	}
	if _, err := run(context.Background(), "/does/not/exist"); err == nil {
		t.Error("a missing program is no error")
	}
}

// gone waits until a process has ended.
func gone(t *testing.T, pid int) {
	for limit := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("a program is still running")
		}
	}
}

func TestLocate(t *testing.T) {
	for given, want := range map[string]string{
		"/files/a":                           "http://127.0.0.1:1/files/a",
		"/files/a+b~c.d_e-f?b=c/d&e=..":      "http://127.0.0.1:1/files/a+b~c.d_e-f?b=c/d&e=..",
		"http://127.0.0.1:1/files/a%20b%2Fc": "http://127.0.0.1:1/files/a%20b%2Fc",
		"":                                   "", "files/a": "", "/files/a b": "", "/files/a\\b": "", "/files/..": "", "/files/../a": "", "/files//a": "", "/files/a/": "", "/files/a/b": "", "/other/a": "", "/files/a#b": "", "/files/a%2": "", "/files/a\n": "",
		"/files/a,/files/b": "", "http://127.0.0.1:2/files/a": "", "http://127.0.0.1:1@example.com/files/a": "", "//example.com/files/a": "", "https://127.0.0.1:1/files/a": "",
	} {
		if got := locate("http://127.0.0.1:1/files", given); got != want {
			t.Errorf("%q: %q", given, got)
		}
	}
}

func TestHeaders(t *testing.T) {
	for text, want := range map[string]int{"": -1, "-1": -1, "+1": -1, "5,5": -1, "007": 7, "99999999999999999999": math.MaxInt} {
		if got := (answer{0, http.Header{"N": {text}}}).number("N"); got != want {
			t.Errorf("%q: %d", text, got)
		}
	}
	for other, same := range map[string]bool{"a eA==,b": true, "b , a eA==": true, "a eA==": false, "a eQ==,a eA==,b": false, "a eA==,b,c": false} {
		if sameMetadata(other, "a eA==,b ") != same {
			t.Error(other)
		}
	}
}

// What is right may stand in every answer, and what is wrong in none.
func TestFormats(t *testing.T) {
	right := map[string][]string{
		"Upload-Offset": {"0", "007"}, "Upload-Length": {"5"}, "Upload-Defer-Length": {"1"}, "Upload-Metadata": {"a", "a ", "a eA==,b , c eHk=", "a eHl6,b", "a,aa,A"},
		"Upload-Concat": {"partial", "final;/files/a", "final;/files/a http://x/files/b?c=d"}, "Upload-Expires": {"Wed, 25 Jun 2014 16:00:00 GMT"},
		"Tus-Resumable": {"1.0.0"}, "Tus-Version": {"1.0.0", "1.0.0, 0.2.2 ,,2.0.0-rc.1"}, "Tus-Extension": {"creation", " creation , x-y,"}, "Tus-Max-Size": {"0"}, "Tus-Checksum-Algorithm": {"sha1", "md5, sha1,crc32c,sha-256"},
	}
	wrong := map[string][]string{
		"Upload-Offset": {"", "-1", "5,5", "5.0"}, "Upload-Length": {"", "-1"}, "Upload-Defer-Length": {"", "0", "1,1"}, "Upload-Metadata": {"", ",", "a x", "a  eA==", "a eA==b", "a eA== x", "a,b,a", "a eA==,b,a eQ=="},
		"Upload-Concat": {"", "final", "final;", "final; /files/a", "partial,partial", "Partial"}, "Upload-Expires": {"", "0", "Wednesday, 25-Jun-14 16:00:00 GMT", "Wed Jun 25 16:00:00 2014", "Wed, 25 Jun 2014 16:00:00 UTC", "2014-06-25T16:00:00Z", "Wed, 31 Feb 2024 10:00:00 GMT", "Wed, 25 Jun 2014 29:00:00 GMT", "Thu, 25 Jun 2014 16:00:00 GMT", "Wed, 25 Jun 2014 6:00:00 GMT", "Wed, 25 Jun 2014 16:00:00.5 GMT"},
		"Tus-Resumable": {"", "bogus", "1.0.0,1.0.0"}, "Tus-Version": {"", "bogus", "1.0.0 0.2.2"}, "Tus-Extension": {"", " , ", "a b"}, "Tus-Max-Size": {"", "-1", "1 MB"}, "Tus-Checksum-Algorithm": {"", "SHA1", "sha1,SHA256", "sha1 md5", "sh\u00e4"},
	}
	if len(right) != len(formats) || len(wrong) != len(formats) {
		t.Error("a format is not tested")
	}
	for ok, values := range map[bool]map[string][]string{true: right, false: wrong} {
		for name, list := range values {
			for _, v := range list {
				c := &T{headers: &verdict{}}
				c.judge("OPTIONS", "", answer{404, http.Header{name: {v}}}, true)
				if (c.headers.notes[Fails] == nil) != ok {
					t.Errorf("%s: %q: %v", name, v, c.headers.notes)
				}
			}
		}
	}
}

func TestStoredFiles(t *testing.T) {
	dir := t.TempDir()
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "a"), []byte("hello"), 0o600), os.Mkdir(filepath.Join(dir, "dir"), 0o700), os.Symlink("loop", filepath.Join(dir, "loop")), os.Symlink("a", filepath.Join(dir, "link")),
		os.WriteFile(filepath.Join(dir, "large"), nil, 0o600), os.Truncate(filepath.Join(dir, "large"), 1<<40), exec.Command("mkfifo", filepath.Join(dir, "pipe")).Run()); err != nil {
		t.Fatal(err)
	}
	stored := func(u string) (got string, missing bool, status string) {
		c := &T{server: &server{dir: dir}}
		if err := c.run(func(c *T) {
			var err error
			got, err = c.stored(u)
			missing = os.IsNotExist(err)
		}); err != nil {
			t.Error(err)
		}
		return got, missing, c.result("", "").Status
	}
	if got, missing, status := stored("http://x/files/a?b=c/d"); got != "hello" || missing || status != Supported {
		t.Error(got, missing, status)
	}
	if got, missing, status := stored("/files/large"); len(got) != 2*maxSize || missing || status != Supported {
		t.Error(len(got), missing, status)
	}
	if _, missing, status := stored("/files/none"); !missing || status != Supported {
		t.Error(missing, status)
	}
	for _, id := range []string{"dir", "pipe", "loop", "link"} {
		if _, missing, status := stored("/files/" + id); missing || status != NotTested {
			t.Error(id, missing, status)
		}
	}
}

func TestReport(t *testing.T) {
	v := &verdict{}
	v.note(NotTested, "x")
	v.note(MissesShould, "y")
	v.note(Fails, "%d", 5)
	v.note(Fails, "%d", 5)
	servers := []Column{{"a", "c1 2026-01-01", []Result{v.result("row", "Quote.")}}, {"b", "c2", []Result{(&verdict{}).result("row", "Quote.")}}}
	for _, want := range []string{"- a: c1 2026-01-01\n", "| | a | b |\n| --- | --- | --- |\n| row | **fails** | supported |\n", "- row, a: fails. 5; also not tested: x; also misses a SHOULD: y\n  > Quote.\n"} {
		if got := markdown(time.Now(), nil, servers); !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
	// Clients have other rows, and a table of their own.
	c := &verdict{}
	c.note(Stops, "z")
	got := markdown(time.Now(), []Column{{"c", "c3", []Result{c.result("other", "Quote."), c.result("more", "Quote.")}}}, servers)
	for _, want := range []string{"- a: c1 2026-01-01\n- b: c2\n", "- c: c3\n", "## Clients\n\n| | c |\n| --- | --- |\n| other | stops with an error |\n| more | stops with an error |\n\n## Servers\n\n| | a | b |\n", "- other, c: stops with an error. z\n- more, c: stops with an error. z\n- row, a: fails."} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
}

// project makes the directories for Run, with one server. A tag has the name of the branch, but a newer commit.
func project(t *testing.T, script string) (root, repos, commit string) {
	root, repos = t.TempDir(), t.TempDir()
	repo, scripts := filepath.Join(repos, "x"), filepath.Join(root, "implementations", "x")
	if err := errors.Join(os.MkdirAll(repo, 0o700), os.MkdirAll(scripts, 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"init -q", "commit -q --allow-empty -m a", "update-ref refs/remotes/origin/HEAD HEAD", "commit -q --allow-empty -m b", "tag origin/HEAD"} {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=x", "-c", "user.email=x", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, strings.Fields(args)...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", args, err, out)
		}
	}
	nothing, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD~").Output()
	// Not written directly: a new program cannot always be started, because another process can still have it open.
	if err := errors.Join(err, os.WriteFile(filepath.Join(scripts, "script"), []byte(script), 0o600), os.Symlink(nothing, filepath.Join(scripts, "build.sh")),
		exec.Command("sh", "-c", `printf '#!/bin/sh\nexec sh "$(dirname "$0")/script" "$@"\n' > "$0" && chmod +x "$0"`, filepath.Join(scripts, "run.sh")).Run()); err != nil {
		t.Fatal(err)
	}
	return root, repos, strings.TrimSpace(string(out))
}

// An interruption ends everything at once, also what the scripts have started.
func TestInterruption(t *testing.T) {
	for _, during := range []string{"build.sh", "run.sh", "client.sh"} {
		root, repos, _ := project(t, `sleep 100 & echo $! > "$(dirname "$0")/child"; wait`)
		scripts := filepath.Join(root, "implementations", "x")
		if during == "build.sh" {
			if err := errors.Join(os.Remove(filepath.Join(scripts, "build.sh")), os.Symlink("run.sh", filepath.Join(scripts, "build.sh"))); err != nil {
				t.Fatal(err)
			}
		} else if during == "client.sh" {
			if err := os.Rename(filepath.Join(scripts, "run.sh"), filepath.Join(scripts, "client.sh")); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		found := make(chan int, 1)
		go func() {
			child := 0
			for ; child == 0 && ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
				text, _ := os.ReadFile(filepath.Join(scripts, "child"))
				if strings.HasSuffix(string(text), "\n") {
					fmt.Sscan(string(text), &child)
				}
			}
			cancel()
			found <- child
		}()
		err := Run(ctx, root, repos)
		cancel()
		child := <-found
		if err != context.Canceled || child == 0 {
			t.Fatal(during, child, err)
		}
		gone(t, child)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	if err := (&T{ctx: ctx}).run(func(c *T) { c.sleep(time.Minute) }); err != context.Canceled || time.Since(began) > 10*time.Second {
		t.Error("sleep:", err)
	}
}

// TestMain lets the test program be a server or a client, too, see TestRun and TestRunClient.
func TestMain(m *testing.M) {
	if os.Getenv("TESTER_UPLOAD") != "" {
		p, _ := fakeClient{}.start(context.Background(), os.Environ(), os.Stdout)
		<-p.ended
		os.Exit(0)
	}
	dir := os.Getenv("TESTER_SERVE")
	if dir == "" {
		os.Exit(m.Run())
	}
	if os.Getenv("MAX_SIZE") != fmt.Sprint(maxSize) {
		os.Exit(1)
	}
	expire, _ := time.ParseDuration(os.Getenv("EXPIRE_MS") + "ms")
	srv := httptest.NewServer(&fake{dir: dir, expire: expire, uploads: map[string]*upload{}})
	fmt.Println("listening on " + srv.URL + "/files")
	select {}
}

// Results are complete files that replace the old ones and follow no links. There is no table without all requests.
func TestResults(t *testing.T) {
	root := t.TempDir()
	kept := filepath.Join(root, "results", "tus-1.0.md", "kept")
	if err := errors.Join(os.MkdirAll(filepath.Dir(kept), 0o700), os.WriteFile(kept, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), root, root); err == nil {
		t.Error("the table is a directory, and that is no error")
	}
	if dangling := t.TempDir(); os.Symlink("none", filepath.Join(dangling, "results")) == nil {
		if err := Run(context.Background(), dangling, root); err == nil || !strings.Contains(err.Error(), "mkdir") {
			t.Error("the directory cannot be made:", err)
		}
	}
	linked := t.TempDir()
	if err := os.Symlink(filepath.Dir(filepath.Dir(kept)), filepath.Join(linked, "results")); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), linked, root); err == nil || !strings.Contains(err.Error(), "no link") {
		t.Error("results is a link:", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []bool{false, true} {
		script := `TESTER_SERVE="$2" exec '` + self + `'`
		if blocked { // the requests cannot get their name
			script = `mkdir -p "$(dirname "$0")/../../results/requests.txt"; ` + script
		}
		root, repos, _ := project(t, script)
		results, other := filepath.Join(root, "results"), filepath.Join(root, "other")
		if err := errors.Join(os.Mkdir(results, 0o700), os.WriteFile(other, []byte("other"), 0o600)); err != nil {
			t.Fatal(err)
		}
		if !blocked {
			if err := errors.Join(os.Symlink(other, filepath.Join(results, "requests.txt")), os.Symlink(other, filepath.Join(results, "tus-1.0.md"))); err != nil {
				t.Fatal(err)
			}
		}
		err := Run(context.Background(), root, repos)
		info, missing := os.Lstat(filepath.Join(results, "tus-1.0.md"))
		if blocked && (err == nil || !os.IsNotExist(missing)) || !blocked && (err != nil || missing != nil || !info.Mode().IsRegular()) {
			t.Error(blocked, err, missing)
		}
		if log, err := os.Stat(filepath.Join(results, "requests.txt")); err != nil || !blocked && log.Mode().Perm() != 0o600 {
			t.Error("others can read the requests", err)
		}
		if text, _ := os.ReadFile(other); string(text) != "other" {
			t.Error("a link was followed")
		}
		if names, _ := os.ReadDir(results); len(names) != map[bool]int{false: 2, true: 1}[blocked] {
			t.Error(blocked, names)
		}
	}
}

func TestRun(t *testing.T) {
	old := startTimeout
	startTimeout = 3 * time.Second
	defer func() { startTimeout = old }()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TRACE_PERFORMANCE", "1") // git prints more after the commit then
	for script, want := range map[string]string{`TESTER_SERVE="$2" exec '` + self + `'`: "", "echo why; exit 1": "the server ended:\nwhy", "echo hello; exec sleep 20": "did not print its URL within 3s:\nhello"} {
		root, repos, commit := project(t, script)
		old := filepath.Join(root, "results", "tus-1.0.md")
		if err := errors.Join(os.Mkdir(filepath.Dir(old), 0o700), os.WriteFile(old, []byte("old"), 0o600)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "implementations", "README"), nil, 0o600); err != nil { // not a server
			t.Fatal(err)
		}
		err := Run(context.Background(), root, repos)
		table, _ := os.ReadFile(old)
		requests, _ := os.ReadFile(filepath.Join(root, "results", "requests.txt"))
		if want != "" {
			if err == nil || !strings.Contains(err.Error(), want) || len(table) > 0 {
				t.Errorf("%s: %v, %s", script, err, table)
			}
		} else if err != nil || !strings.Contains(string(table), "- x: "+commit) || strings.Count(string(table), "| supported |") != len(rows)+3 || !strings.Contains(string(requests), "\nUpload-Offset: 20000\n") {
			t.Errorf("%v\n%s", err, table)
		}
	}
}
