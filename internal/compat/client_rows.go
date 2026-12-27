package compat

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// clientRow is one line of the table for clients, with the scenarios for it.
type clientRow struct {
	name, spec string
	scenarios  []scenario
}

// scenario is an upload to the scripted server. Without anything else, it must succeed.
type scenario struct {
	name string // if the row has several
	size int    // of the file
	job
	relative bool // the server answers with a relative Location
	resume   bool // the client gets the URL of an upload, which has the first bytes of the file already
	stored   int  // so many
	removed  int  // and this is the status of all answers about it
	earlier  int  // if not 0: in an earlier run, the file had this size, and the upload was interrupted
	changed  bool // all bytes of the file are new since then
	fault    fault
	mayFail  bool // an error is fine, too
	check    func(r *clientRun)
}

const (
	step    = 100_000 // the largest request, if a scenario is about that
	oneCall = "(Not part of the protocol. An application that is told of an error handles a finished upload as failed, and one that is told twice handles it twice. Without a report, it waits forever.)"
	network = "Both Client and Server, SHOULD attempt to detect and handle network errors predictably. A HEAD request is used to determine the offset at which the upload should be continued."
	removal = "If a Client does attempt to resume an upload which has since been removed by the Server, the Server SHOULD respond with the 404 Not Found or 410 Gone status. In both cases the Client SHOULD start a new upload."
	memory  = "(Not part of the protocol. The client remembers the URL itself. It must not mix the bytes of two files, and not report success while the server does not have the file.)"
	defers  = "If the length was deferred using Upload-Defer-Length: 1, the Client MUST set the Upload-Length header in the next PATCH request, once the length is known."
	sum     = "The new offset MUST be the sum of the offset before the PATCH request and the number of bytes received and processed or stored during the current PATCH request. (So the client knows when it is done.)"
)

func given(r *clientRun)   { r.asks(r.url); r.resumes(0) }
func resumed(r *clientRun) { r.resumes(1) }

// restarted requires that the client learned that the upload is gone. Then it should start a new one.
func restarted(r *clientRun) {
	gone := func(e *exchange) bool { return e.method == "HEAD" && e.url == r.url && e.gone() }
	learned := slices.ContainsFunc(r.requests, gone)
	again := slices.ContainsFunc(r.requests, func(e *exchange) bool { return e.method == "POST" && r.known(e.began, gone) != nil })
	r.need(learned, "the client asked for the upload and learned that it is gone")
	r.missIf(learned && !again, "the client did not start a new upload")
}

// boundary requires that the last request with data was as long as the scenario needs. No request is larger than a step, so
// their number needs no check.
func boundary(r *clientRun) {
	last, want := 0, (len(r.file)-1)%step+1
	for _, e := range r.requests {
		if e.method == "PATCH" && e.ok() && e.size > 0 && e.url == r.creation().url {
			last = e.size
		}
	}
	r.need(!r.success || last == want, "the last PATCH had %d bytes", want)
}

var clientRows = []clientRow{
	{"core: upload", "The Client SHOULD send all the remaining bytes of an upload in a single PATCH request, but MAY also use multiple small requests. (...) This URL (in Location) MAY be absolute or relative.", []scenario{
		{name: "the client chooses the size of requests", size: 300_000},
		{name: "Location is a path", size: 1000, relative: true},
	}},
	{"core: empty file", "Such an upload is immediately complete after its creation without transferring data using PATCH requests.", []scenario{{}}},
	{"core: several PATCH requests", sum, []scenario{
		{name: "250000 bytes", size: 250_000, job: job{requestSize: step}, check: boundary},
		{name: "200001 bytes", size: 200_001, job: job{requestSize: step}, check: boundary},
	}},
	{"core: last PATCH request is full", sum, []scenario{
		{name: "100000 bytes", size: 100_000, job: job{requestSize: step}, check: boundary},
		{name: "200000 bytes", size: 200_000, job: job{requestSize: step}, check: boundary},
	}},
	{"creation: metadata", "The key and value MUST be separated by a space. (...) The value MUST be Base64 encoded. The value MAY be empty.", []scenario{
		{size: 1000, job: job{metadata: "empty=&filename=k%C3%A4se.txt"}, check: func(r *clientRun) {
			got := split(r.creation().asked.combined("Upload-Metadata")) // the client may add more
			r.need(got != nil, "the client sent Upload-Metadata")
			r.failIf(got != nil && (!slices.Contains(got, "empty") || !slices.Contains(got, "filename a8Okc2UudHh0")), "Upload-Metadata does not have the keys and values that the client got")
		}},
	}},

	{"resume: URL is given", "A HEAD request is used to determine the offset at which the upload should be continued.", []scenario{
		{name: "a half is stored", size: 300_000, resume: true, stored: 150_000, check: given},
		{name: "everything is stored", size: 300_000, resume: true, stored: 300_000, check: given},
	}},
	{"resume: finds its own upload again", memory, []scenario{{size: 250_000, job: job{requestSize: step}, earlier: 250_000, check: func(r *clientRun) { r.resumes(0) }}}},
	{"resume: file changed since the earlier run", memory, []scenario{
		{name: "it is shorter", size: 150_000, job: job{requestSize: step}, earlier: 250_000},
		{name: "it is longer", size: 350_000, job: job{requestSize: step}, earlier: 250_000},
	}},
	{"resume: file has other bytes and a new modification time, but the same size as in the earlier run", memory, []scenario{
		{size: 250_000, job: job{requestSize: step}, earlier: 250_000, changed: true},
	}},
	{"resume: HEAD answers 404", removal, []scenario{{size: 300_000, resume: true, removed: 404, check: restarted}}},
	{"resume: HEAD answers 410", removal, []scenario{{size: 300_000, resume: true, removed: 410, check: restarted}}},

	{"fault: connection cut in a PATCH", network, []scenario{
		{name: "in the first one", size: 300_000, job: job{requestSize: step}, fault: fault{method: "PATCH", cut: 40_000}, check: resumed},
		{name: "in two later ones", size: 300_000, job: job{requestSize: step}, fault: fault{method: "PATCH", skip: 1, times: 2, cut: 40_000}, check: resumed},
	}},
	{"fault: 500 for PATCH", network, []scenario{
		{name: "once", size: 300_000, job: job{requestSize: step}, fault: fault{method: "PATCH", skip: 1, status: 500}, check: resumed},
		{name: "always", size: 300_000, job: job{requestSize: step}, fault: fault{method: "PATCH", skip: 1, times: -1, status: 500}, mayFail: true},
	}},
	{"fault: 500 for HEAD", network, []scenario{{size: 300_000, resume: true, stored: 150_000, fault: fault{method: "HEAD", status: 500}, check: given}}},
	{"fault: 423 for HEAD", "(423 Locked is not part of the protocol, but common while the server still handles an interrupted request.)", []scenario{
		{size: 300_000, resume: true, stored: 150_000, fault: fault{method: "HEAD", times: 2, status: 423}, check: given},
	}},
	{"fault: 409 because an earlier request finished late", "If the offsets do not match, the Server MUST respond with the 409 Conflict status. (Asking for the offset again continues the upload.)", []scenario{
		{size: 300_000, resume: true, stored: 100_000, fault: fault{method: "HEAD", late: 50_000}, check: func(r *clientRun) {
			given(r)
			r.need(slices.ContainsFunc(r.requests, func(e *exchange) bool { return e.method == "PATCH" && e.status == 409 }), "a PATCH was answered with 409")
		}},
	}},
	{"fault: lost response", network, []scenario{
		{name: "to the last PATCH", size: 250_000, job: job{requestSize: step}, fault: fault{method: "PATCH", lose: true, last: true}, check: resumed},
		{name: "to an earlier PATCH", size: 250_000, job: job{requestSize: step}, fault: fault{method: "PATCH", skip: 1, lose: true}, check: resumed},
		{name: "to the POST", size: 250_000, job: job{requestSize: step}, fault: fault{method: "POST", lose: true}},
	}},
	{"fault: server accepts part of a PATCH", sum, []scenario{{size: 250_000, job: job{requestSize: step}, fault: fault{method: "PATCH", accept: 30_000}, check: resumed}}},

	{"creation-with-upload", "The Client MAY include either the entirety or a chunk of the upload data in the body of the POST request.", []scenario{
		{name: "the whole file", size: 200_000, job: job{withUpload: true}, check: func(r *clientRun) {
			r.need(r.creation().size == len(r.file), "the POST had the whole file")
		}},
		{name: "the first part", size: 250_000, job: job{withUpload: true, requestSize: step}, check: func(r *clientRun) {
			n := r.creation().size
			r.need(n > 0 && n < len(r.file), "the POST had only a part of the file")
		}},
	}},
	{"creation-with-upload: connection cut in the POST", network, []scenario{{size: 250_000, job: job{withUpload: true, requestSize: step}, fault: fault{method: "POST", cut: 40_000}}}},
	{"creation-with-upload: asks the server first", "If the Client wants to use this extension, the Client SHOULD verify that it is supported by the Server before sending the POST request. In addition, the Client SHOULD include the Expect: 100-continue header in the request", []scenario{
		{size: 200_000, job: job{withUpload: true}, check: func(r *clientRun) {
			c := r.creation()
			asked := r.known(c.began, func(e *exchange) bool { return e.method == "OPTIONS" && e.ok() }) != nil
			expects := slices.ContainsFunc(c.asked.items("Expect"), func(s string) bool { return strings.EqualFold(s, "100-continue") })
			r.need(c.size > 0, "the POST had data")
			r.missIf(c.size > 0 && !asked, "the client did not ask with OPTIONS whether the server supports this")
			r.missIf(c.size > 0 && !expects, "the POST came without Expect: 100-continue")
		}},
	}},
	{"creation-defer-length: file, last request is not full", defers, []scenario{{size: 250_000, job: job{deferLength: "file", requestSize: step}, check: boundary}}},
	{"creation-defer-length: file, last request is full", defers, []scenario{{size: 200_000, job: job{deferLength: "file", requestSize: step}, check: boundary}}},
	{"creation-defer-length: stream, last request is not full", defers, []scenario{{size: 250_000, job: job{deferLength: "stream", requestSize: step}, check: boundary}}},
	{"creation-defer-length: stream, last request is full", defers, []scenario{{size: 200_000, job: job{deferLength: "stream", requestSize: step}, check: boundary}}},
	{"creation-defer-length: stream, connection cut in a PATCH", network, []scenario{
		{size: 250_000, job: job{deferLength: "stream", requestSize: step}, fault: fault{method: "PATCH", skip: 1, cut: 40_000}, check: resumed},
	}},
	{"termination", "This extension defines a way for the Client to terminate completed and unfinished uploads whose URLs are known to the Client. (...) the Client can send a DELETE request to the upload's URL.", []scenario{
		{name: "an unfinished upload", size: 300_000, job: job{terminate: true}, resume: true, stored: 150_000},
		{name: "500 once", size: 300_000, job: job{terminate: true}, resume: true, stored: 150_000, fault: fault{method: "DELETE", status: 500}},
		{name: "500 always", size: 300_000, job: job{terminate: true}, resume: true, stored: 150_000, fault: fault{method: "DELETE", times: -1, status: 500}, mayFail: true},
	}},
	{"concatenation", "The partial uploads MUST be concatenated as per the order specified in the list.", []scenario{
		{name: "3 partial uploads", size: 250_001, job: job{parallel: 3}},
		{name: "connection cut in one of them", size: 250_001, job: job{parallel: 3}, fault: fault{method: "PATCH", skip: 1, cut: 40_000}},
	}},
}

// checkClient returns a result for each row, and two about all runs. An error means that nothing can be said.
func checkClient(ctx context.Context, start client, rows []clientRow, work string, log io.Writer) (results []Result, err error) {
	headers, outcomes := &verdict{}, &verdict{}
	for _, row := range rows {
		v := &verdict{}
		for _, c := range row.scenarios {
			name, prefix := row.name, ""
			if len(row.scenarios) > 1 {
				name, prefix = row.name+", "+c.name, c.name+": "
			}
			fmt.Fprintf(log, "\n### %s\n", name)
			found, err := c.try(ctx, start, work, log, headers, outcomes, name)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			v.add(prefix, found)
		}
		results = append(results, v.result(row.name, row.spec))
	}
	headers.noteIf(headers.notes[Supported] == nil, NotTested, "the client sent no request")
	outcomes.noteIf(outcomes.notes[Supported] == nil, NotTested, "the client reported nothing")
	return append(results,
		headers.result("core: headers of every request", "The Tus-Resumable header MUST be included in every request and response except for OPTIONS requests. All PATCH requests MUST use Content-Type: application/offset+octet-stream"),
		outcomes.result("reports exactly one outcome", oneCall)), nil
}

// try runs a scenario. The earlier run is judged, too, and what was wrong in it stays wrong.
func (c scenario) try(ctx context.Context, start client, work string, log io.Writer, headers, outcomes *verdict, name string) (found *verdict, err error) {
	dir, err := os.MkdirTemp(work, "run-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	s, err := newScripted()
	if err != nil {
		return nil, err
	}
	defer s.close()
	s.relative = c.relative
	path, store := filepath.Join(dir, "file.bin"), filepath.Join(dir, "urls")
	// Clients can recognize a file by its size and modification time. These must not depend on the clock.
	write := func(data string, modified int64) error {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			return err
		}
		return os.Chtimes(path, time.Time{}, time.Unix(modified, 0))
	}

	file := random(c.size)
	if c.changed {
		file = random(2 * c.size)[c.size:]
	}
	r := &clientRun{job: c.job, file: file, fault: c.fault, mayFail: c.mayFail, server: s}
	switch {
	case c.removed == 404:
		r.url = s.url + "/removed"
	case c.resume:
		r.url = s.add(&stored{data: file[:c.stored], length: c.size, removed: c.removed == 410})
	case c.earlier > 0:
		first := &clientRun{job: c.job, file: random(c.earlier), fault: fault{method: "PATCH", skip: 1, status: 500}, mayFail: true, server: s}
		if err := write(first.file, 1_700_000_000); err != nil {
			return nil, err
		}
		if err := first.execute(ctx, start, path, store, "", log); err != nil {
			return nil, err
		}
		first.judge(nil, headers, outcomes, name+" (earlier run)")
		first.need(len(first.events) == 1 && first.events[0].name == "error", "the earlier run ended with an error")
		if first.notes != nil {
			return &first.verdict, nil
		}
		fmt.Fprintf(log, "\n(the client starts again)\n")
	default:
		store = "" // such a client need not remember anything
	}
	if c.resume {
		store = ""
	}
	if c.earlier != c.size || c.changed || c.size == 0 {
		if err := write(file, 1_700_000_010); err != nil {
			return nil, err
		}
	}
	if err := r.execute(ctx, start, path, store, retryDelays, log); err != nil {
		return nil, err
	}
	r.judge(c.check, headers, outcomes, name)
	return &r.verdict, nil
}
