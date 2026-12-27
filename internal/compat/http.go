package compat

import (
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// answer is an answer of a server.
type answer struct {
	status int
	header http.Header
}

func (a answer) ok() bool   { return a.status >= 200 && a.status < 300 }
func (a answer) gone() bool { return a.status == 404 || a.status == 410 }

// missing tells whether HEAD says that there is no upload. The protocol has these three statuses for it.
func (a answer) missing() bool { return a.gone() || a.status == 403 }

// informs tells whether OPTIONS was successful. Then its headers count, and else the row "core: OPTIONS" says so.
func (a answer) informs() bool { return a.status == 200 || a.status == 204 }

// combined returns the value of a header. Lists can be spread over several lines.
func (a answer) combined(name string) string { return strings.Join(a.header.Values(name), ",") }
func (a answer) items(name string) []string  { return split(a.combined(name)) }

var item = regexp.MustCompile(`[^\s,]([^,]*[^\s,])?`)

// split returns the items of a comma-separated list. HTTP allows space around them, and empty ones.
func split(header string) []string { return item.FindAllString(header, -1) }

// formats says what the value of a header must be in every answer: a test, and the words of the protocol.
var formats = []struct {
	name  string
	valid func(string) bool
	rule  string
}{
	{"Upload-Offset", regexp.MustCompile(`^\d+$`).MatchString, "The value MUST be a non-negative integer."},
	{"Upload-Length", regexp.MustCompile(`^\d+$`).MatchString, "The value MUST be a non-negative integer."},
	{"Upload-Defer-Length", regexp.MustCompile(`^1$`).MatchString, "Its value MUST be 1."},
	{"Upload-Metadata", func(v string) bool { return pairs(v) && unique(v) }, "MUST consist of one or more comma-separated key-value pairs. (...) the value MUST be Base64 encoded. All keys MUST be unique."},
	{"Upload-Concat", regexp.MustCompile(`^(partial|final;\S+( \S+)*)$`).MatchString, "If the upload is a partial one, the header value MUST be partial. In the case of a final upload, its value MUST be final followed by a semicolon and a space-separated list of partial upload URLs"},
	{"Upload-Expires", func(v string) bool {
		d, err := time.Parse(http.TimeFormat, v)
		return err == nil && d.Format(http.TimeFormat) == v
	}, "The value of the Upload-Expires header MUST be in RFC 9110 datetime format."},
	{"Tus-Resumable", regexp.MustCompile(`^\d[^\s,]*$`).MatchString, "The value MUST be the version of the protocol used by the Client or the Server."},
	{"Tus-Version", list(`\d[^\s,]*`), "The Tus-Version response header MUST be a comma-separated list of protocol versions supported by the Server."},
	{"Tus-Extension", list(`[^\s,]+`), "If no extensions are supported, the Tus-Extension header MUST be omitted."},
	{"Tus-Max-Size", regexp.MustCompile(`^\d+$`).MatchString, "The Tus-Max-Size response header MUST be a non-negative integer"},
	{"Tus-Checksum-Algorithm", list(`[!-+\--@[-~]+`), "MUST be a comma-separated list of the checksum algorithms supported by the server. (...) The names of the checksum algorithms MUST only consist of ASCII characters with the modification that uppercase characters are excluded."},
}

var pairs = list(`[^\s,]+( ([A-Za-z0-9+/]{4})*([A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?)?`)

// unique tells whether every key occurs only once. In sorted pairs, the same keys follow each other.
func unique(metadata string) bool {
	list := split(metadata)
	slices.Sort(list)
	return len(slices.CompactFunc(list, func(a, b string) bool { return strings.Split(a, " ")[0] == strings.Split(b, " ")[0] })) == len(list)
}

// list is as tolerant as split.
func list(item string) func(string) bool {
	return regexp.MustCompile(`^[\s,]*` + item + `(\s*,[\s,]*` + item + `)*[\s,]*$`).MatchString
}

// number reads a header that is a non-negative integer, or returns -1.
func (a answer) number(name string) int {
	v := a.combined(name)
	if v == "" || strings.Trim(v, "0123456789") != "" {
		return -1
	}
	n, _ := strconv.Atoi(v) // the largest int if v is larger
	return n
}

var plain = regexp.MustCompile(`^(http://[^/]+)?(/files/([\w~+=,@:-]|%[0-9A-Fa-f]{2})([\w.~+=,@:-]|%[0-9A-Fa-f]{2})*(\?[!-"$-~]*)?)$`)

// locate returns the absolute URL of a new upload, or "" if the tester cannot use it. creation is the URL that was
// asked. No other server gets a request, and the ID is the name of a file.
func locate(creation, location string) string {
	host := strings.TrimSuffix(creation, "/files")
	part := plain.FindStringSubmatch(location)
	if part == nil || part[1] != "" && part[1] != host {
		return ""
	}
	return host + part[2]
}

// idOf returns the ID of an upload from its URL.
func idOf(u string) string { return path.Base(strings.Split(u, "?")[0]) }

// sameMetadata compares two Upload-Metadata headers. Order and the space before an empty value have no meaning.
func sameMetadata(a, b string) bool {
	x, y := split(a), split(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
