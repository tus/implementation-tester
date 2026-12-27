package compat

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// What a row says about a client or server. The first one that occurs in this order decides.
const (
	Fails        = "fails"
	NotSupported = "not supported"
	NotTested    = "not tested"
	MissesShould = "misses a SHOULD"
	Stops        = "stops with an error" // only clients
	Supported    = "supported"
)

// verdict collects what was noticed, by status.
type verdict struct{ notes map[string][]string }

func (v *verdict) note(status, format string, args ...any) {
	if v.notes == nil {
		v.notes = map[string][]string{}
	}
	if s := fmt.Sprintf(format, args...); !slices.Contains(v.notes[status], s) {
		v.notes[status] = append(v.notes[status], s)
	}
}

func (v *verdict) fail(f string, a ...any)             { v.note(Fails, f, a...) }
func (v *verdict) failIf(bad bool, f string, a ...any) { v.noteIf(bad, Fails, f, a...) }
func (v *verdict) missIf(bad bool, f string, a ...any) { v.noteIf(bad, MissesShould, f, a...) }

func (v *verdict) noteIf(bad bool, status, format string, args ...any) {
	if bad {
		v.note(status, format, args...)
	}
}

// add takes over what another verdict has.
func (v *verdict) add(prefix string, other *verdict) {
	for status, list := range other.notes {
		for _, note := range list {
			v.note(status, "%s%s", prefix, note)
		}
	}
}

// Result is one field of the table.
type Result struct{ Row, Status, Reason, Spec string }

func (v *verdict) result(row, spec string) Result {
	r := Result{Row: row, Spec: spec}
	for _, status := range []string{Fails, NotSupported, NotTested, MissesShould, Stops} {
		switch list := strings.Join(v.notes[status], ", "); {
		case list == "":
		case r.Status == "":
			r.Status, r.Reason = status, list
		case r.Status != NotSupported: // else the rest says nothing
			r.Reason += "; also " + status + ": " + list
		}
	}
	if r.Status == "" {
		r.Status = Supported
	}
	return r
}

// Column has the results of one client or server.
type Column struct {
	Name, Commit string
	Results      []Result
}

// markdown renders a table for clients and one for servers, and the reasons.
func markdown(now time.Time, clients, servers []Column) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# What clients and servers support of tus 1.0\n\nRun %s. The requests are in `requests.txt`.\n\n", now.UTC().Format("2006-01-02 15:04 UTC"))
	for _, c := range append(slices.Clone(clients), servers...) {
		fmt.Fprintf(&b, "- %s: %s\n", c.Name, c.Commit)
	}
	b.WriteString("\n- **supported**: everything in this row worked.\n" +
		"- **misses a SHOULD**: it works, but a recommendation of the protocol is not followed.\n" +
		"- **stops with an error**: the client gave up and said so. That is safe, but the upload is not finished.\n" +
		"- **not supported**: the server ignores or refuses the feature, and does not advertise it. Or the client cannot do it, or starts over instead of resuming.\n" +
		"- **fails**: a broken MUST, wrong bytes, or an advertised extension that does not work. Or a client that reports a success without the complete file on the server or before an answer confirms it, an error after a finished upload, or nothing, or that never ends, or that uploads something when it should only remove an upload.\n" +
		"- **not tested**: the situation that the row is about did not occur, or nothing can be said for another reason.\n")
	reasons := table(&b, "Clients", clients) + table(&b, "Servers", servers)
	b.WriteString("\n## Reasons\n\nThe quotes are from the protocol. Words in parentheses are from this tester.\n\n" + reasons)
	return b.String()
}

// table writes the table, and returns the reasons. All columns have the same rows.
func table(b *strings.Builder, title string, columns []Column) (reasons string) {
	if len(columns) == 0 {
		return ""
	}
	head, line := "| |", "| --- |"
	for _, c := range columns {
		head, line = head+" "+c.Name+" |", line+" --- |"
	}
	fmt.Fprintf(b, "\n## %s\n\n%s\n%s\n", title, head, line)
	for n := range columns[0].Results {
		fmt.Fprintf(b, "| %s |", columns[0].Results[n].Row)
		for _, c := range columns {
			res := c.Results[n]
			fmt.Fprintf(b, " %s |", strings.Replace(res.Status, Fails, "**fails**", 1))
			if res.Reason != "" {
				reasons += fmt.Sprintf("- %s, %s: %s. %s\n", res.Row, c.Name, res.Status, res.Reason)
			}
			if res.Status == Fails || res.Status == MissesShould {
				reasons += "  > " + res.Spec + "\n"
			}
		}
		b.WriteString("\n")
	}
	return reasons
}
