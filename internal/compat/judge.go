package compat

import (
	"fmt"
	"slices"
	"strings"
)

// need is for what must have happened, or else the run says nothing about its row. What is wrong stays wrong without it.
func (r *clientRun) need(happened bool, what string, a ...any) {
	r.noteIf(!happened, NotTested, "it did not happen that "+what, a...)
}

// seen notes when an event came, and what was wrong then. No answer can go out in between, see scripted.finish.
func (r *clientRun) seen(e *event) {
	r.server.mu.Lock()
	defer r.server.mu.Unlock()
	e.early = r.missing(e.url)
	r.server.clock++
	e.at = r.server.clock
}

// missing tells what is wrong on the server if the client is done, or "". It is asked when the client reports a success,
// because the application can use the upload, or remove the file, at that moment. And again in the end. Lock the server before.
func (r *clientRun) missing(name string) string {
	if r.terminate {
		if r.server.find(r.url) != nil {
			return "the upload still exists"
		}
		return ""
	}
	switch u := r.server.find(name); {
	case u == nil:
		return fmt.Sprintf("there is no upload with its URL %.100q", name)
	case u.concat == "partial":
		return "it is only a partial upload"
	case !u.complete():
		return "the upload is incomplete"
	case u.data != r.file:
		return "the server has other bytes than the file"
	}
	return ""
}

// judge looks at a run when everything has settled: at all requests, all events and the stored bytes. check is what only
// this scenario needs. headers and outcomes are about all runs of the client, and have rows of their own.
func (r *clientRun) judge(check func(*clientRun), headers, outcomes *verdict, name string) {
	if !r.settled {
		r.notes = nil
		r.note(NotTested, "the last requests of the client did not end")
		outcomes.note(NotTested, "%s: the run was not completed", name)
		return
	}
	reported := map[string]int{}
	for _, e := range r.events {
		if reported[e.name]++; e.name != "success" {
			continue
		}
		r.failIf(e.early != "", "the client reported success, but %s", e.early)
		r.failIf(e.early == "" && e.late != "", "the client reported success, but at the end %s", e.late)
		r.blameIf(e.early == "" && !r.confirmed(e.url, e.at), r.perhaps().confirmed(e.url, e.at), "the client reported success before an answer had confirmed that everything is done")
	}
	r.success = reported["success"] > 0
	r.noteIf(reported["unsupported"] > 0, NotSupported, "the client has no way to do this, says its adapter")

	switch all := reported["success"] + reported["error"]; {
	case all == 0 && r.over && reported["unsupported"] == 0:
		r.fail("the client reported neither success nor an error")
		outcomes.fail("%s: neither success nor an error", name)
	case all > 1:
		outcomes.fail("%s: %d times success and %d times an error", name, reported["success"], reported["error"])
	case all == 1:
		outcomes.note(Supported, "seen")
	case reported["unsupported"] == 0:
		outcomes.note(NotTested, "%s: the run was not completed", name)
	}
	for _, e := range r.events {
		if e.name != "error" || r.success {
			continue
		}
		// Only an answer that tells about an upload also says whether it is a partial one. It can be removed later.
		done := func(u *exchange) bool { return (r.terminate || u.tells() && !u.partial) && r.confirmed(u.url, e.at) }
		r.failIf(slices.ContainsFunc(r.requests, done), "the client reported an error, although the server had confirmed that everything is done")
		r.noteIf(!r.mayFail, Stops, "the client reported an error")
	}

	for _, e := range r.requests {
		e.judge(headers)
	}
	r.judgeData()
	r.needs()
	if check != nil {
		check(r)
	}
}

// judge looks at the headers that every request must have. They have a row of their own, so that one rare request does
// not spoil all rows.
func (e *exchange) judge(v *verdict) {
	has := func(name string) bool { return e.asked.header[name] != nil }
	switch e.method {
	default: // nobody can say what others need
		return
	case "OPTIONS":
		v.missIf(has("Tus-Resumable"), "OPTIONS with Tus-Resumable: %q", "The Client SHOULD NOT include the Tus-Resumable header in the request")
		return
	case "HEAD", "DELETE":
	case "PATCH":
		v.failIf(!has("Upload-Offset"), "PATCH without Upload-Offset")
		v.failIf(has("Upload-Defer-Length") && (has("Upload-Length") || e.sized), "PATCH with Upload-Defer-Length, but the length is known: %q", "If the length of an upload is not deferred, this header MUST be omitted.")
	case "POST":
		if final := strings.HasPrefix(e.asked.combined("Upload-Concat"), "final"); final {
			v.failIf(has("Upload-Length"), "POST for a final upload with Upload-Length: %q", "The Client MUST NOT include the Upload-Length header in the final upload creation.")
		} else {
			v.failIf(has("Upload-Length") == has("Upload-Defer-Length"), "POST without exactly one of Upload-Length and Upload-Defer-Length: %q", "The request MUST include one of the following headers")
		}
	}
	v.note(Supported, "seen")
	v.failIf(e.asked.combined("Tus-Resumable") != version, "%s without Tus-Resumable: %s", e.method, version)
	v.failIf((e.method == "PATCH" || e.method == "POST" && e.size > 0) && !e.hasType(), "%s without Content-Type: %s, which every PATCH and every POST with data must have", e.method, offsetType)
	for _, f := range formats {
		v.failIf(strings.HasPrefix(f.name, "Upload-") && has(f.name) && !f.valid(e.asked.combined(f.name)), "%s with a wrong %s: %q", e.method, f.name, f.rule)
	}
}

// known returns the last answer that the client had at a moment, of those that fit, or nil.
func (r *clientRun) known(at int, fits func(e *exchange) bool) (last *exchange) {
	for _, e := range r.requests {
		if e.status > 0 && e.ended < at && (last == nil || e.ended > last.ended) && fits(e) {
			last = e
		}
	}
	return last
}

// tells is for answers that say how much an upload has. An answer to OPTIONS or DELETE does not.
func (e *exchange) tells() bool {
	return e.ok() && (e.method == "POST" || e.method == "HEAD" || e.method == "PATCH")
}

// perhaps is the run if the client had all answers that the tester takes for lost. It may have had them, if it closed only
// its sending side.
func (r *clientRun) perhaps() *clientRun {
	all := &clientRun{job: r.job, server: r.server}
	for _, e := range r.requests {
		e := *e
		if e.status == 0 {
			e.answer = e.unseen
		}
		all.requests = append(all.requests, &e)
	}
	return all
}

// blameIf is for what a client did without knowing better. It is unsure if a lost answer would have made that right.
func (r *clientRun) blameIf(bad, unsure bool, format string, a ...any) {
	r.noteIf(bad, map[bool]string{true: NotTested, false: Fails}[unsure], format, a...)
}

// judgeData compares each request with the file, and with what the client could know when it sent it. How long a partial
// upload has to be, nobody knows.
func (r *clientRun) judgeData() {
	for _, e := range r.requests {
		r.failIf(r.terminate && (e.method == "POST" || e.method == "PATCH" && e.size > 0), "the client should only remove an upload, but sent a %s to upload something", e.method)
		if r.terminate || e.method != "POST" && (e.method != "PATCH" || e.had < 0) {
			continue
		}
		if offset := e.asked.number("Upload-Offset"); e.method == "PATCH" && offset >= 0 && offset != e.had {
			last := r.known(e.began, func(a *exchange) bool { return a.url == e.url && a.tells() })
			// The answer to a POST without data has no offset, and that means 0.
			named := func(a *exchange) bool {
				return a.url == e.url && a.tells() && offset == max(0, a.number("Upload-Offset")) && (last == nil || a.ended >= last.ended)
			}
			r.blameIf(r.known(e.began, named) == nil, r.perhaps().known(e.began, named) != nil, "the client sent a PATCH with another Upload-Offset than the server had named last: %q", "The Upload-Offset header's value MUST be equal to the current offset of the resource.")
		}
		length, partial := e.asked.number("Upload-Length"), e.partial || e.asked.combined("Upload-Concat") == "partial"
		r.failIf(!partial && length >= 0 && length != len(r.file), "the client declared a wrong Upload-Length")
		r.failIf(e.other, "the client stored other bytes than those of the file")
	}
}

// confirmed tells whether the client had an answer at a moment that says that an upload is done. For a final upload, that
// only counts if it knew the same of all parts, because a server may join them later.
func (r *clientRun) confirmed(name string, at int) bool {
	if name = r.server.absolute(name); r.terminate {
		name = r.url
	}
	return r.known(at, func(e *exchange) bool {
		if e.url != name || r.terminate {
			return e.url == name && e.method == "DELETE" && e.ok()
		}
		done := e.tells() && e.complete
		// The header only counts in a successful creation. All parts of that are older and partial uploads, and it is no
		// partial one itself. So this never comes back to the same upload.
		if parts, final := strings.CutPrefix(e.asked.combined("Upload-Concat"), "final;"); final && done && e.method == "POST" {
			for _, part := range strings.Fields(parts) {
				done = done && r.confirmed(part, at)
			}
		}
		return done
	}) != nil
}

// needs requires that the client did what the job asks for, and that the planned fault happened. A client that gives up
// after the first of several faults was tested, too.
func (r *clientRun) needs() {
	happened, wanted := 0, 1
	if r.success {
		wanted = max(r.fault.times, 1)
	}
	for _, e := range r.requests {
		if e.note != "" {
			happened++
		}
		r.need(r.requestSize == 0 || e.size <= r.requestSize, "every request kept the limit of %d bytes", r.requestSize)
	}
	r.need(r.fault.method == "" || happened >= wanted, "the planned fault occurred %d times", wanted)
	c := r.creation()
	r.need(r.deferLength == "" || c.asked.combined("Upload-Defer-Length") != "", "the upload was created with Upload-Defer-Length")
	if r.parallel > 0 {
		parts, least := map[string]bool{}, 1 // who gives up needs not come to the others
		for _, e := range r.requests {
			if e.method == "POST" && e.changed && e.asked.combined("Upload-Concat") == "partial" {
				parts[e.url] = true
			}
		}
		if r.success { // then only those count that are in the final upload
			used := map[string]bool{}
			least = r.parallel
			list, _ := strings.CutPrefix(c.asked.combined("Upload-Concat"), "final;")
			for _, part := range strings.Fields(list) {
				if part = r.server.absolute(part); parts[part] {
					used[part] = true
				}
			}
			parts = used
		}
		r.need(len(parts) >= least, "the upload was made of %d partial uploads", r.parallel)
	}
}

// creation returns the request that created the upload that the client called done, or else the last one that should
// create an upload. If there is none, it returns an empty one.
func (r *clientRun) creation() *exchange {
	last := &exchange{}
	for _, e := range r.requests {
		if e.method != "POST" {
			continue
		}
		last = e
		for _, done := range r.events {
			if done.name == "success" && r.server.absolute(done.url) == e.url {
				return e
			}
		}
	}
	return last
}

// resumes is for clients that should continue an upload. created is how many they have to create themselves before.
func (r *clientRun) resumes(created int) {
	for _, e := range r.requests {
		if e.method == "POST" && e.ok() {
			created--
		}
	}
	r.noteIf(created < 0, NotSupported, "the client started over with a new upload instead of resuming")
}

// asks requires that the client first asked for the upload whose URL it knew.
func (r *clientRun) asks(name string) {
	first := slices.IndexFunc(r.requests, func(e *exchange) bool { return e.url == name && (e.method == "HEAD" || e.method == "PATCH") })
	r.need(first >= 0 && r.requests[first].method == "HEAD", "the client asked for the offset of the upload before it sent data")
}
