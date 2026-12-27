package compat

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// What a row says about a server. The first one that occurs in this order decides.
const (
	Fails        = "fails"
	NotSupported = "not supported"
	NotTested    = "not tested"
	MissesShould = "misses a SHOULD"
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

func (v *verdict) failIf(bad bool, f string, a ...any) { v.noteIf(bad, Fails, f, a...) }
func (v *verdict) missIf(bad bool, f string, a ...any) { v.noteIf(bad, MissesShould, f, a...) }

func (v *verdict) noteIf(bad bool, status, format string, args ...any) {
	if bad {
		v.note(status, format, args...)
	}
}

// Result is one field of the table.
type Result struct{ Row, Status, Reason, Spec string }

func (v *verdict) result(row, spec string) Result {
	r := Result{Row: row, Spec: spec}
	for _, status := range []string{Fails, NotSupported, NotTested, MissesShould} {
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

// Server has the results of one server.
type Server struct {
	Name, Commit string
	Results      []Result
}

// markdown renders the table and the reasons. All servers have the same rows.
func markdown(now time.Time, servers []Server) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# What servers support of tus 1.0\n\nRun %s. The requests are in `requests.txt`.\n\n", now.UTC().Format("2006-01-02 15:04 UTC"))
	head, line := "| |", "| --- |"
	for _, s := range servers {
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Commit)
		head, line = head+" "+s.Name+" |", line+" --- |"
	}
	b.WriteString("\n- **supported**: everything in this row worked.\n" +
		"- **misses a SHOULD**: it works, but a recommendation of the protocol is not followed.\n" +
		"- **not supported**: the server ignores or refuses the feature, and does not advertise it.\n" +
		"- **fails**: a broken MUST, wrong bytes, or an advertised extension that does not work.\n" +
		"- **not tested**: the situation that the row is about did not occur, or nothing can be said for another reason.\n\n" +
		head + "\n" + line + "\n")
	reasons := ""
	for n := range servers[0].Results {
		fmt.Fprintf(&b, "| %s |", servers[0].Results[n].Row)
		for _, s := range servers {
			res := s.Results[n]
			fmt.Fprintf(&b, " %s |", strings.Replace(res.Status, Fails, "**fails**", 1))
			if res.Reason != "" {
				reasons += fmt.Sprintf("- %s, %s: %s. %s\n", res.Row, s.Name, res.Status, res.Reason)
			}
			if res.Status == Fails || res.Status == MissesShould {
				reasons += "  > " + res.Spec + "\n"
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("\n## Reasons\n\nThe quotes are from the protocol. Words in parentheses are from this tester.\n\n" + reasons)
	return b.String()
}
