package compat

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

// client starts a client program with a job, which is in the variables. It prints events to out.
type client func(ctx context.Context, env []string, out io.Writer) (*program, error)

// job is what a client has to do. The README explains the variables.
type job struct {
	url         string // resume or terminate this upload
	terminate   bool
	requestSize int
	withUpload  bool
	deferLength string
	parallel    int
	metadata    string
}

const retryDelays = "100,200,300,400"

// maxIdle is how many requests in a row may store nothing. A client that sends each of 3 parts 5 times, and all of that 5
// times again, needs about 100.
const maxIdle = 200

func (j job) env(endpoint, file, store, delays string) []string {
	given := func(is bool, value int) string {
		if is {
			return fmt.Sprint(value)
		}
		return ""
	}
	return []string{"ENDPOINT=" + endpoint, "FILE=" + file, "STORE=" + store, "RETRY_DELAYS=" + delays, "UPLOAD_URL=" + j.url, "TERMINATE=" + given(j.terminate, 1),
		"REQUEST_SIZE=" + given(j.requestSize > 0, j.requestSize), "CREATION_WITH_UPLOAD=" + given(j.withUpload, 1), "DEFER_LENGTH=" + j.deferLength,
		"PARALLEL=" + given(j.parallel > 0, j.parallel), "METADATA=" + j.metadata}
}

// event is what a client reported: success, error or unsupported.
type event struct {
	name, url string
	at        int    // when it came, see scripted.clock
	early     string // what was missing on the server at the moment of a success
	late      string // what was missing in the end
}

// eventLine is all that a client program may print. Whether the URL is right is a question about the client.
var eventLine = regexp.MustCompile(`^(success \S+|error|unsupported)$`)

// reports reads the events that a client program prints, one in a line.
type reports struct {
	seen   func(*event)
	mu     sync.Mutex
	rest   []byte // a line without its end
	events []event
	wrong  bool // something else was printed, or far too much
}

func (r *reports) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.rest = append(r.rest, b...); !r.wrong; {
		line, rest, whole := bytes.Cut(r.rest, []byte("\n"))
		if !whole {
			break
		}
		r.rest = rest
		if r.wrong = !eventLine.Match(line); !r.wrong {
			e := event{}
			e.name, e.url, _ = strings.Cut(string(line), " ")
			r.seen(&e)
			r.events = append(r.events, e)
			r.wrong = len(r.events) == 100
		}
	}
	if r.wrong = r.wrong || len(r.rest) > 10_000; r.wrong {
		r.rest = nil
	}
	return len(b), nil
}

// state tells whether the output is no list of events, whether it ends in the middle of a line, and the events so far.
func (r *reports) state() (wrong, unfinished bool, events []event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wrong, len(r.rest) > 0, r.events[:len(r.events):len(r.events)]
}

// clientRun is one run of a client with a scripted server.
type clientRun struct {
	verdict
	job
	file     string // its bytes
	fault    fault
	mayFail  bool // an error is fine, too
	server   *scripted
	settled  bool // nothing can change any more. Only then the rest is judged. It is a copy
	requests []*exchange
	events   []event
	over     bool // the client had its chance to report an outcome. If there is none, that is not because of the tester
	success  bool // it reported one
}

// execute lets the client work, and returns when everything has settled. An error means that nothing can be said, because
// the client could not be started, or the tester was interrupted.
func (r *clientRun) execute(ctx context.Context, start client, file, store, delays string, log io.Writer) error {
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	r.server.file = r.file
	r.server.plan(r.fault)
	out := &reports{seen: r.seen}
	p, err := start(running, r.env(r.server.url, file, store, delays), out)
	if err != nil {
		return err
	}
	r.follow(p, out)
	cancel()
	<-p.ended
	r.settled = r.server.settle()
	r.requests = r.server.plan(fault{})
	_, _, events := out.state()
	r.server.mu.Lock()
	for _, e := range events {
		e.late = r.missing(e.url)
		r.events = append(r.events, e)
	}
	r.server.mu.Unlock()
	r.write(log, p.out.end())
	return ctx.Err()
}

// follow waits until the client has ended. It stops a client that makes no progress, or sends too much. Only silence, or
// that nothing is stored, is held against a client, however slow it is or small its steps are.
func (r *clientRun) follow(p *program, out *reports) {
	stuck := func(format string, a ...any) {
		if r.fault.times < 0 { // as long as the server refuses everything, a client may try again
			r.note(NotTested, format, a...)
			return
		}
		r.over = true
		r.fail(format, a...)
	}
	for began := time.Now(); ; {
		ended := false
		select {
		case <-p.ended:
			ended = true
		case <-time.After(20 * time.Millisecond):
		}
		wrong, unfinished, events := out.state()
		requests, idle, spent, still := r.server.progress()
		switch {
		case wrong || ended && unfinished:
			r.note(NotTested, "the client program printed something that is no event, or far too much")
		case spent > tooMuch: // then the server did not answer everything
			r.note(NotTested, "the client was stopped, because it sent far too much, or far too many requests")
		case ended && p.err != nil:
			r.note(NotTested, "the client program ended with an error (%v), see requests.txt", p.err)
		case ended:
			r.over = true
		case idle >= maxIdle:
			stuck("the client was stopped after %d requests in a row that stored nothing", maxIdle)
		case still > patience && requests == 0:
			r.note(NotTested, "the client program sent no request within %s", patience)
		case still > patience && len(events) > 0:
			r.note(NotTested, "the client program reported an outcome, but did not end")
		case still > patience:
			stuck("the client was stopped, because it neither ended nor sent anything for %s", patience)
		case time.Since(began) > checkTimeout:
			r.note(NotTested, "the client was still busy after %s", checkTimeout)
		default:
			continue
		}
		return
	}
}

// write logs a run, when it is over.
func (r *clientRun) write(log io.Writer, printed string) {
	for _, e := range r.requests {
		fmt.Fprintf(log, "\n%s (%d bytes)\n", e.line, e.size)
		writeHeader(log, e.asked.header)
		if e.status > 0 {
			fmt.Fprintf(log, "-> %d\n", e.status)
			writeHeader(log, e.header)
		} else {
			fmt.Fprintln(log, "-> no answer")
		}
		if e.note != "" {
			fmt.Fprintf(log, "(%s)\n", e.note)
		}
	}
	if _, _, spent, _ := r.server.progress(); spent > tooMuch {
		fmt.Fprintln(log, "\n(the client sent far too much, or far too many requests, so the tester cut all later requests, which are not listed)")
	}
	for _, e := range r.events {
		fmt.Fprintf(log, "\nThe client reported: %s %q\n", e.name, e.url)
	}
	if printed != "" {
		fmt.Fprintf(log, "\nThe client program printed (at most the last 3000 bytes):\n%s\n", printed)
	}
}
