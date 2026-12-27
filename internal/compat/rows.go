package compat

import (
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	version     = "1.0.0"
	offsetType  = "application/offset+octet-stream"
	maxSize     = 1_000_000 // configured for every server
	large       = 50_000    // the largest upload with data. A server can have another limit, but hardly one below this
	text        = "hello world"
	versionSpec = "If the version specified by the Client is not supported by the Server, it MUST respond with the 412 Precondition Failed status and MUST include the Tus-Version header into the response. In addition, the Server MUST NOT process the request."
)

var rows = []row{
	{name: "core: HEAD",
		spec: "The Server MUST always include the Upload-Offset header in the response for a HEAD request, even if the offset is 0, or the upload is already considered completed. If the size of the upload is known, the Server MUST include the Upload-Length header in the response. If the resource is not found, the Server SHOULD return either the 404 Not Found, 410 Gone or 403 Forbidden status without the Upload-Offset header. The Server SHOULD acknowledge successful HEAD requests with a 200 OK or 204 No Content status.",
		run: func(t *T) {
			r := t.do("HEAD", t.server.url+"/doesnotexist", "")
			t.missIf(!r.missing(), "HEAD of an unknown upload answered %d", r.status)
			r = t.head(t.create(10))
			t.has(r, 0, 0, 10)
			t.missIf(r.status != 200 && r.status != 204, "HEAD answered %d instead of 200 or 204", r.status)
		}},
	{name: "core: PATCH",
		spec: "The Server MUST acknowledge successful PATCH requests with the 204 No Content status. It MUST include the Upload-Offset header containing the new offset. If the server receives a PATCH request against a non-existent resource it SHOULD return a 404 Not Found status. (That it accepts PATCH requests is a SHOULD, but without that there is no core protocol. Nothing is said about more data than Upload-Length. A server can take what fits, refuse all, or give the upload up.)",
		run: func(t *T) {
			u, data := t.create(5), random(large)
			t.upload(u, 0, text[:5])
			t.complete(u, text[:5])
			t.works = true // so the later rows can accuse
			u = t.create(large)
			t.upload(u, 0, data[:1])
			t.upload(u, 1, data[1:20_000])
			t.finish(u, 20_000, data)

			r := t.patch(t.server.url+"/doesnotexist", 0, "hello")
			t.missIf(r.status != 404, "PATCH of an unknown upload answered %d", r.status)

			u = t.begun()
			least, most := t.after(t.patch(u, 5, text[5:]+"!!!"), 5, len(text))
			if t.settled(u).missing() && least == 5 {
				return
			}
			// What was stored must be right. That the upload cannot be resumed is accepted, see above.
			t.resume(u, t.offset(u, least, most, len(text)), most, text)
		}},
	{name: "core: wrong offset",
		spec: "If the offsets do not match, the Server MUST respond with the 409 Conflict status without modifying the upload resource.",
		run: func(t *T) {
			for _, wrong := range []int{0, 6} {
				u := t.begun()
				r := t.patch(u, wrong, "HELLO")
				t.failIf(r.status != 409, "offset %d instead of 5 answered %d", wrong, r.status)
				t.finish(u, 5, text)
			}
		}},
	{name: "core: wrong Content-Type",
		spec: "All PATCH requests MUST use Content-Type: application/offset+octet-stream, otherwise the server SHOULD return a 415 Unsupported Media Type status.",
		run: func(t *T) {
			r, stored := t.try("Content-Type", "text/plain")
			t.missIf(r.status != 415, "PATCH with text/plain answered %d instead of 415", r.status)
			t.missIf(r.status == 415 && stored > 5, "PATCH with text/plain was refused, but its data was stored")
		}},
	{name: "core: interrupted PATCH",
		spec: "The Server SHOULD always attempt to store as much of the received data as possible. (Upload-Offset must match what is stored, or resuming corrupts the upload.)",
		run: func(t *T) {
			data := random(large)
			u := t.create(large)
			t.upload(u, 0, data[:10_000])
			t.interrupt(u, data, 10_000, 30_000)
			kept := 0 // any number is fine, because nobody can see how much the server had received
			some := t.until(func() bool { kept = t.offset(u, 10_000, 30_000, large); return kept > 10_000 })
			t.missIf(!some, "nothing of the 20000 received bytes was kept")
			t.failIf(!t.resume(u, kept, 30_000, data), "the upload could not be resumed at offset %d", kept)
		}},
	{name: "core: version check, POST and PATCH", spec: versionSpec,
		run: func(t *T) {
			r, stored := t.try("Tus-Resumable", "0.0.1")
			t.rejectsVersion("PATCH", r)
			t.rejectsVersion("POST", t.do("POST", t.server.url, "", "Upload-Length", "5", "Tus-Resumable", "0.0.1"))
			t.failIf(stored > 5, "PATCH answered %d, but its data was stored", r.status)
		}},
	{name: "core: version check, HEAD", spec: versionSpec,
		run: func(t *T) {
			t.rejectsVersion("HEAD", t.do("HEAD", t.create(5), "", "Tus-Resumable", "0.0.1"))
		}},
	{name: "core: PATCH sent as POST with X-HTTP-Method-Override",
		spec: "The X-HTTP-Method-Override request header MUST be a string which MUST be interpreted as the request's method by the Server, if the header is presented. (Only POST with PATCH is tested, which is what clients send.)",
		run: func(t *T) {
			u := t.create(len(text))
			t.uploadBy(0, text, func(offset int, rest string) answer {
				return t.do("POST", u, rest, "Content-Type", offsetType, "Upload-Offset", fmt.Sprint(offset), "X-HTTP-Method-Override", "PATCH")
			})
			t.complete(u, text)
		}},
	{name: "core: OPTIONS",
		spec: "A successful response indicated by the 204 No Content or 200 OK status MUST contain the Tus-Version header. The Client SHOULD NOT include the Tus-Resumable header in the request and the Server MUST ignore the header.",
		run: func(t *T) {
			r := t.do("OPTIONS", t.server.url, "")
			if !r.informs() { // only a client may count on it
				t.unsupported("OPTIONS answered %d", r.status)
			}
			other := t.do("OPTIONS", t.server.url, "", "Tus-Resumable", "0.0.1")
			t.failIf(other.status != r.status, "OPTIONS answered %d, but %d with Tus-Resumable: 0.0.1", r.status, other.status)
			t.failIf(!slices.Contains(r.items("Tus-Version"), version) || !slices.Contains(other.items("Tus-Version"), version), "OPTIONS answered without %s in Tus-Version", version)
		}},

	{name: "creation", extension: true,
		spec: "The Server MUST acknowledge a successful upload creation with the 201 Created status. The Server MUST set the Location header to the URL of the created resource. The Upload-Length header MAY be set to 0, indicating that the Client wants to upload an empty file. Such an upload is immediately complete after its creation without transferring data using PATCH requests.",
		run: func(t *T) {
			r := t.do("POST", t.server.url, "", length(5)...)
			if r.status == 413 {
				t.notTested("POST for 5 bytes answered 413, so the limit of the server is too small for this")
			} else if !r.ok() {
				t.unsupported("POST answered %d", r.status)
			}
			t.created(r)
			u := t.location(r)
			t.offset(u, 0, 0, 5)
			if r = t.do("POST", t.server.url, "", length(0)...); !r.ok() {
				t.fatal("POST for an empty upload answered %d", r.status)
			}
			t.created(r)
			empty := t.location(r)
			t.complete(empty, "")
			t.failIf(empty == u, "two uploads have the same URL")
		}},
	{name: "creation: metadata",
		spec: "If an upload contains additional metadata, responses to HEAD requests MUST include the Upload-Metadata header and its value as specified by the Client during the creation. (But the Server MAY decide to ignore it, or to reject the request.)",
		run: func(t *T) {
			sent := "filename d29ybGQucGRm,is_confidential,name w7bDpA=="
			u := t.extended("POST with metadata", 5, "", "Upload-Length", "5", "Upload-Metadata", sent)
			begin := t.head(u).combined("Upload-Metadata")
			if begin == "" {
				t.unsupported("the metadata was ignored")
			}
			t.finish(u, 0, text[:5])
			t.failIf(!sameMetadata(begin, sent) || !sameMetadata(t.head(u).combined("Upload-Metadata"), sent), "HEAD answered with other metadata than was sent")
		}},
	{name: "creation: size limit",
		spec: "If the length of the upload exceeds the maximum, which MAY be specified using the Tus-Max-Size header, the Server MUST respond with the 413 Request Entity Too Large status. The Tus-Max-Size response header MUST be a non-negative integer indicating the maximum allowed size of an entire upload in bytes. The Server SHOULD set this header if there is a known hard limit.",
		run: func(t *T) {
			t.create(5)
			h := t.do("OPTIONS", t.server.url, "")
			if !h.informs() {
				t.notTested("OPTIONS answered %d", h.status)
			}
			unnamed, limit := h.header["Tus-Max-Size"] == nil, h.number("Tus-Max-Size") // can be another one than configured
			switch {
			case unnamed:
				limit = maxSize
			case limit < 0:
				t.fatal("Tus-Max-Size is %.50q", h.combined("Tus-Max-Size"))
			case limit > 10*maxSize: // a server may reserve the space
				t.notTested("the limit in Tus-Max-Size is too large to try")
			}
			above := t.do("POST", t.server.url, "", length(limit+1)...)
			exact := t.do("POST", t.server.url, "", length(limit)...)
			if unnamed && (above.ok() || !exact.ok()) {
				t.unsupported("the server does not have the configured limit, and names no other")
			}
			t.missIf(unnamed, "OPTIONS answered without Tus-Max-Size")
			t.failIf(above.status != 413, "POST with a length above the limit answered %d instead of 413", above.status)
			t.brokenIf(!exact.ok(), "POST with exactly the maximum length answered %d", exact.status)
			t.created(exact)
			t.offset(t.location(exact), 0, 0, limit)
		}},
	{name: "creation-with-upload", extension: true,
		spec: "The Client MAY include either the entirety or a chunk of the upload data in the body of the POST request. The Server SHOULD accept as many bytes as possible and MUST include the Upload-Offset header in the response and MUST set its value to the offset of the upload after applying the accepted bytes.",
		run: func(t *T) {
			data := random(large)
			for _, n := range []int{large, 20_000} {
				u := t.extended(fmt.Sprintf("POST with %d of %d bytes", n, large), large, data[:n], "Upload-Length", fmt.Sprint(large), "Content-Type", offsetType)
				r := t.last
				stored := t.offset(u, 0, n, large)
				switch said := r.number("Upload-Offset"); {
				case n == large && stored == 0 && r.combined("Upload-Offset") == "":
					t.unsupported("the data in the POST was ignored")
				case stored == 0 && said == 0: // allowed, but nobody can see whether it ever takes some
					t.notTested("the server took none of the data in the POST")
				case said != stored:
					t.brokenIf(true, "POST answered with Upload-Offset %.50q, but HEAD with %d", r.combined("Upload-Offset"), stored)
				}
				t.finish(u, stored, data)
			}
		}},
	{name: "creation-defer-length", extension: true,
		spec: "As long as the length of the upload is not known, the Server MUST set Upload-Defer-Length: 1 in all responses to HEAD requests. If the length of an upload is not deferred, this header MUST be omitted. Once set the length MUST NOT be changed. If the Upload-Defer-Length header contains any other value than 1 the server should return a 400 Bad Request status.",
		run: func(t *T) {
			t.create(len(text)) // or else a limit of the server is in the way
			u := t.extended("POST with Upload-Defer-Length", len(text), "", "Upload-Defer-Length", "1")
			for _, n := range []int{0, 5} {
				t.upload(u, 0, text[:n])
				h := t.head(u)
				deferred, length := h.combined("Upload-Defer-Length"), h.combined("Upload-Length")
				if deferred == "" && n == 0 {
					t.unsupported("Upload-Defer-Length was ignored")
				}
				t.failIf(deferred != "1" || length != "", "HEAD answered with Upload-Defer-Length %.50q and Upload-Length %.50q before the length was known", deferred, length)
				t.brokenIf(h.number("Upload-Offset") != n, "HEAD answered with Upload-Offset %.50q instead of %d", h.combined("Upload-Offset"), n)
			}
			t.upload(u, 5, " wor", length(11)...)
			t.failIf(t.head(u).combined("Upload-Defer-Length") != "", "HEAD answered with Upload-Defer-Length after the length was declared")
			t.offset(u, 9, 9, 11)
			t.after(t.patch(u, 9, "", length(20)...), 9, 9) // it may refuse this
			t.finish(u, 9, text)
			r := t.do("POST", t.server.url, "", "Upload-Defer-Length", "2")
			t.missIf(r.status != 400, "POST with Upload-Defer-Length: 2 answered %d instead of 400", r.status)
		}},

	{name: "expiration", extension: true, expires: true,
		spec: "This header MUST be included in every PATCH response if the upload is going to expire. The value of the Upload-Expires header MUST be in RFC 9110 datetime format. If a Client does attempt to resume an upload which has since been removed by the Server, the Server SHOULD respond with the 404 Not Found or 410 Gone status. (That it removes the upload is a MAY.)",
		run: func(t *T) {
			u, latest := t.create(len(text)), time.Time{}
			known := func(what string, r answer) { // the value may change
				got := r.combined("Upload-Expires")
				if got == "" && latest.IsZero() {
					return
				}
				if latest, _ = time.Parse(http.TimeFormat, got); latest.IsZero() {
					t.fatal("%s answered with Upload-Expires %.50q", what, got)
				}
			}
			known("POST", t.last)
			t.uploadBy(0, text[:5], func(offset int, rest string) answer {
				r := t.patch(u, offset, rest)
				if r.gone() {
					t.notTested("the upload expired before its data arrived")
				} else if r.ok() {
					known("PATCH", r) // a server may only decide here that the upload is going to expire
				}
				return r
			})
			if latest.IsZero() {
				t.sleep(expiry + time.Second)
				if r := t.settled(u); r.gone() {
					t.fatal("the upload expired, but no answer had Upload-Expires")
				} else if !r.ok() {
					t.notTested("no answer had Upload-Expires, and then HEAD answered %d", r.status)
				}
				t.has(t.last, 5, 5, len(text))
				t.unsupported("no Upload-Expires header, and the unfinished upload does not expire")
			}
			if left := time.Until(latest); left < -time.Second || left > 20*time.Second {
				t.notTested("the upload expires in %d seconds instead of the configured %d", int(left.Seconds()), int(expiry.Seconds()))
			}
			t.sleep(time.Until(latest) - 1200*time.Millisecond) // the header has no fractions of a second
			if r := t.do("HEAD", u, ""); r.ok() {
				t.has(r, 5, 5, len(text))
			} else if time.Until(latest) > time.Second {
				t.fatal("HEAD answered %d before the time in Upload-Expires", r.status)
			}
			t.sleep(time.Until(latest) + 1500*time.Millisecond)
			if r := t.do("HEAD", u, ""); r.ok() {
				t.has(r, 5, 5, len(text)) // the server need not remove it
				return
			} else if !r.gone() {
				t.note(MissesShould, "HEAD after the expiration answered %d", r.status)
			}
			r := t.patch(u, 5, text[5:])
			t.missIf(!r.gone(), "PATCH after the expiration answered %d", r.status)
		}},

	{name: "checksum", extension: true,
		spec: "Once the entire request has been received, the Server MUST verify the uploaded chunk against the provided checksum using the specified algorithm. In the first two cases (the algorithm is not supported, or the checksums mismatch) the uploaded chunk MUST be discarded, and the upload and its offset MUST NOT be updated. The Server MUST support at least the SHA1 checksum algorithm identified by sha1. The Tus-Checksum-Algorithm header MUST be included in the response to an OPTIONS request.",
		run: func(t *T) {
			sum := func(s string) string {
				d := sha1.Sum([]byte(s))
				return "sha1 " + base64.StdEncoding.EncodeToString(d[:])
			}
			u := t.create(len(text))
			checked := func(offset int, rest string) answer {
				r := t.patch(u, offset, rest, "Upload-Checksum", sum(rest))
				t.brokenIf(t.broken && !r.ok(), "PATCH answered %d", r.status)
				if !r.ok() {
					t.unsupported("PATCH with a right checksum answered %d", r.status)
				}
				return r
			}
			t.uploadBy(0, text[:5], checked)
			t.uploadBy(5, text[5:], checked)
			t.complete(u, text)
			// The status is a MAY, but nothing may be stored.
			if r, stored := t.try("Upload-Checksum", sum("wrong")); stored > 5 && r.ok() {
				t.unsupported("data with a wrong checksum was stored")
			} else if stored > 5 {
				t.fail("data with a wrong checksum was refused with %d, but stored", r.status)
			}
			_, stored := t.try("Upload-Checksum", "nonsense aGVsbG8=")
			t.failIf(stored > 5, "data with an unknown checksum algorithm was stored")
			h := t.do("OPTIONS", t.server.url, "")
			t.failIf(h.informs() && !slices.Contains(h.items("Tus-Checksum-Algorithm"), "sha1"), "OPTIONS answered without sha1 in Tus-Checksum-Algorithm")
		}},
	{name: "termination", extension: true,
		spec: "When receiving a DELETE request for an existing upload the Server SHOULD free associated resources and MUST respond with the 204 No Content status confirming that the upload was terminated. For all future requests to this URL, the Server SHOULD respond with the 404 Not Found or 410 Gone status.",
		run: func(t *T) {
			for _, data := range []string{text[:5], text} {
				u := t.create(len(text))
				t.upload(u, 0, data)
				if data == text {
					t.complete(u, text) // so there is a file to remove
				}
				r := t.do("DELETE", u, "")
				if !r.ok() {
					t.unsupported("DELETE of an upload with %d of %d bytes answered %d", len(data), len(text), r.status)
				}
				t.failIf(r.status != 204, "DELETE answered %d instead of 204", r.status)
				r = t.do("HEAD", u, "")
				t.missIf(!r.gone(), "HEAD after DELETE answered %d", r.status)
				t.missIf(!t.until(func() bool { _, err := t.stored(u); return err != nil }), "the file is still there after DELETE")
			}
		}},

	{name: "concatenation", extension: true,
		spec: "The partial uploads MUST be concatenated as per the order specified in the list. After successful concatenation, the Upload-Offset and Upload-Length MUST be set and their values MUST be equal. The response to a HEAD request for a final upload SHOULD NOT contain the Upload-Offset header unless the concatenation has been successfully finished. The Server MUST respond with the 403 Forbidden status to PATCH requests against a final upload URL and MUST NOT modify the final or its partial uploads.",
		run: func(t *T) {
			data := random(large)
			b, a := t.partial(data[30_000:]), t.partial(data[:30_000])
			u := t.concat(a+" "+b, large)
			t.joined(u, data)
			before := map[string]string{}
			for _, part := range []string{a, b} {
				before[part], _ = t.stored(part)
			}
			r := t.patch(u, large, "!")
			t.failIf(r.status != 403, "PATCH of a final upload answered %d instead of 403", r.status)
			t.complete(u, data)
			for part, want := range map[string]string{a: data[:30_000], b: data[30_000:]} {
				// The server may delete the parts, or move their bytes. So only a file that was right must still be so.
				if h := t.do("HEAD", part, ""); h.ok() {
					t.has(h, len(want), len(want), len(want))
					if got, err := t.stored(part); err == nil && before[part] == want && got != want {
						t.fail("PATCH of a final upload changed the file of a partial upload")
					}
				}
			}
		}},
	{name: "concatenation: the same partial upload twice",
		spec: "The same partial upload MAY be present multiple times in the Upload-Concat header in one upload creation request. (That it can be used in several requests is not tested, because the server MAY delete it after the first one.)",
		run: func(t *T) {
			a := t.partial("hello")
			t.joined(t.concat(a+" "+a, 10), "hellohello")
		}},
	{name: "concatenation: metadata",
		spec: "When creating a new final upload the partial uploads' metadata SHALL NOT be transferred to the new final upload.",
		run: func(t *T) {
			for _, own := range [][]string{{"Upload-Metadata", "b aGVsbG8="}, nil} {
				part := t.partial("hello", "Upload-Metadata", "a aGVsbG8=")
				if got := t.head(part).combined("Upload-Metadata"); got == "" {
					t.note(NotTested, "the partial upload has no metadata, because the server ignores it")
				} else if !sameMetadata(got, "a aGVsbG8=") {
					t.fail("HEAD of a partial upload answered with other metadata than was sent")
				}
				for _, h := range t.joined(t.concat(part, 5, own...), "hello") {
					got := h.combined("Upload-Metadata") // it may ignore all metadata
					t.failIf(got != "" && (own == nil || !sameMetadata(got, own[1])), "HEAD answered with other metadata than that of the final upload")
				}
			}
		}},
	{name: "concatenation: Upload-Concat in HEAD",
		spec: "Response to HEAD request against partial or final upload MUST include the Upload-Concat header and its value as received in the upload creation request.",
		run: func(t *T) {
			a, b := t.partial("hello"), t.partial(" world")
			heads := []answer{t.head(a)}
			t.offset(t.extended("creating a partial upload", 5, "", "Upload-Concat", "partial", "Upload-Length", "5"), 0, 0, 5)
			heads = append(heads, t.last)
			t.echoes(a + " " + b) // first, because it shows whether the server supports this at all
			for _, h := range heads {
				t.failIf(h.combined("Upload-Concat") != "partial", "HEAD of a partial upload answered with Upload-Concat %.50q", h.combined("Upload-Concat"))
			}
		}},
	{name: "concatenation: relative URLs in Upload-Concat",
		spec: "The partial uploads URLs MAY be absolute or relative. Response to HEAD request against partial or final upload MUST include the Upload-Concat header and its value as received in the upload creation request.",
		run: func(t *T) {
			host := strings.TrimSuffix(t.server.url, "/files")
			t.echoes(strings.TrimPrefix(t.partial("hello"), host) + " " + strings.TrimPrefix(t.partial(" world"), host))
		}},
	{name: "concatenation-unfinished", extension: true,
		spec: "The Client MAY send the concatenation request while the partial uploads are still in progress. This feature MUST be explicitly announced by the Server by adding concatenation-unfinished to the Tus-Extension header. The Upload-Length header MUST be included if the length of the final resource can be calculated at the time of the request.",
		run: func(t *T) {
			a := t.partial(text[:5])
			b := t.extended("creating a partial upload", 6, "", "Upload-Concat", "partial", "Upload-Length", "6")
			u := t.concat(a+" "+b, len(text))
			h := t.head(u)
			t.upload(b, 0, text[5:])
			t.echoed(a+" "+b, t.joined(u, text, h))
		}},
}

func (t *T) rejectsVersion(what string, r answer) {
	t.failIf(r.status != 412 || !slices.Contains(r.items("Tus-Version"), version), "%s answered %d with Tus-Version %.50q instead of 412 with %s", what, r.status, r.combined("Tus-Version"), version)
}

// echoes creates a final upload and checks that HEAD returns the list as it was sent.
func (t *T) echoes(parts string) { t.echoed(parts, t.joined(t.concat(parts, len(text)), text)) }

func (t *T) echoed(parts string, seen []answer) {
	for _, h := range seen {
		got := h.combined("Upload-Concat")
		t.failIf(got == "", "HEAD of a final upload answered without Upload-Concat")
		t.failIf(got != "" && got != "final;"+parts, "HEAD of a final upload answered with another Upload-Concat than was sent")
	}
}
