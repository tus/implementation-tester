// Package compat finds out which parts of the tus 1.0 protocol servers really support, by sending them requests.
package compat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Run builds and checks every server in root/implementations, and writes root/results. repos has the checkouts.
func Run(ctx context.Context, root, repos string) (err error) {
	defer func() {
		if err != nil && ctx.Err() != nil { // whatever went wrong then says nothing about a server
			err = ctx.Err()
		}
	}()
	if root, err = filepath.Abs(root); err != nil { // a script may change its directory
		return err
	}
	results := filepath.Join(root, "results")
	table, requests := filepath.Join(results, "tus-1.0.md"), filepath.Join(results, "requests.txt")
	link, _ := os.Readlink(results)
	if err := os.MkdirAll(results, 0o755); err != nil || link != "" {
		return errors.Join(err, fmt.Errorf("%s must be a directory, and no link", results))
	}
	if err := os.Remove(table); err != nil && !errors.Is(err, os.ErrNotExist) { // nobody must take old results for new ones
		return err
	}
	var log bytes.Buffer
	servers, err := checkAll(ctx, root, repos, &log)
	if err := errors.Join(err, replace(requests, log.String())); err != nil { // the requests can explain an error
		return err
	}
	fmt.Fprintln(os.Stderr, "writing", table)
	return replace(table, markdown(time.Now(), servers))
}

// replace writes a new file, and gives it the name when it is complete. So it follows no link and leaves no half file.
func replace(name, content string) error {
	file, err := os.CreateTemp(filepath.Dir(name), filepath.Base(name)+"-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) // does nothing after the renaming
	_, err = file.WriteString(content)
	if err := errors.Join(err, file.Chmod(0o644), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), name)
}

// checkAll returns the results of all servers.
func checkAll(ctx context.Context, root, repos string, log io.Writer) (servers []Server, err error) {
	work, err := os.MkdirTemp("", "tus-tester-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)

	names, err := os.ReadDir(filepath.Join(root, "implementations"))
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, func(n os.DirEntry) bool { return !n.IsDir() })
	if len(names) == 0 {
		return nil, errors.New("there are no implementations")
	}
	for _, n := range names {
		i := &implementation{name: n.Name(), scripts: filepath.Join(root, "implementations", n.Name()), work: filepath.Join(work, n.Name())}
		fmt.Fprintln(os.Stderr, "building", i.name)
		if err := i.build(ctx, filepath.Join(repos, i.name)); err != nil {
			return nil, fmt.Errorf("%s: %w", i.name, err)
		}
		fmt.Fprintln(os.Stderr, "checking", i.name)
		fmt.Fprintf(log, "##### %s\n", i.name)
		list, err := checkServer(ctx, i.start, rows, log)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", i.name, err)
		}
		servers = append(servers, Server{i.name, i.commit, list})
	}
	return servers, nil
}

// implementation is a server that can be built and started with the scripts in implementations/<name>.
type implementation struct {
	name    string
	scripts string // directory
	work    string // directory for the sources and data
	commit  string // and its date
}

func (i *implementation) source() string { return filepath.Join(i.work, "source") }

// build exports origin/HEAD of the checkout and builds it. The checkout itself is only read.
func (i *implementation) build(ctx context.Context, repo string) error {
	git := exec.CommandContext(ctx, "git", "-C", repo, "log", "-1", "--no-show-signature", "--format=%H %cs", "refs/remotes/origin/HEAD")
	git.Stderr = os.Stderr // so that no warning gets into the output
	line, err := git.Output()
	if err != nil {
		return fmt.Errorf("git log in %s: %w", repo, err)
	}
	i.commit = strings.TrimSpace(string(line))
	hash, _, _ := strings.Cut(i.commit, " ")
	if err := os.MkdirAll(i.source(), 0o700); err != nil {
		return err
	}
	tar := filepath.Join(i.work, "source.tar")
	for _, args := range [][]string{
		{"git", "-C", repo, "archive", "-o", tar, hash},
		{"tar", "-xf", tar, "-C", i.source()},
		{filepath.Join(i.scripts, "build.sh"), i.source()},
	} {
		if _, err := run(ctx, args[0], args[1:]...); err != nil {
			return err
		}
	}
	return nil
}

// server is a running server.
type server struct {
	url  string // to create uploads
	dir  string // where it stores them
	stop func()
	log  func() string // the end of what it printed
}

// start runs a server with an empty directory. It chooses the port itself, so that no other program can take it before.
func (i *implementation) start(ctx context.Context, expire time.Duration) (*server, error) {
	dir, err := os.MkdirTemp(i.work, "data-")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	p, err := begin(ctx, []string{fmt.Sprintf("MAX_SIZE=%d", maxSize), fmt.Sprintf("EXPIRE_MS=%d", expire.Milliseconds())}, filepath.Join(i.scripts, "run.sh"), i.source(), dir)
	if err != nil {
		cancel()
		return nil, err
	}
	s := &server{dir: dir, stop: func() { cancel(); <-p.ended }, log: p.out.end}
	select {
	case s.url = <-p.out.url:
		return s, nil
	case <-p.ended:
		err = errors.New("the server ended")
	case <-time.After(startTimeout):
		err = fmt.Errorf("the server did not print its URL within %s", startTimeout)
	}
	s.stop()
	return nil, fmt.Errorf("%w:\n%s", err, s.log())
}

// checkServer returns a result for each row, and three about all of them. An error means that nothing can be said.
func checkServer(ctx context.Context, start func(context.Context, time.Duration) (*server, error), rows []row, log io.Writer) ([]Result, error) {
	results, extensions := make([]Result, len(rows)+1), map[bool][]string{}
	headers, refused, matches, broken := &verdict{}, &verdict{}, &verdict{}, false
	configuration := func(expires bool) error {
		s, err := start(ctx, map[bool]time.Duration{true: expiry}[expires])
		if err != nil {
			return err
		}
		defer s.stop()
		last := row{name: "Tus-Extension", expires: expires, run: func(t *T) {
			if r := t.do("OPTIONS", t.server.url, ""); r.informs() {
				extensions[expires] = r.items("Tus-Extension")
			}
		}}
		for n, r := range append(slices.Clone(rows), last) {
			if r.expires != expires {
				continue
			}
			t := &T{ctx: ctx, server: s, log: log, began: time.Now(), headers: headers, refused: refused, broken: broken}
			fmt.Fprintf(log, "\n### %s\n", r.name)
			if err := t.run(r.run); err != nil {
				return fmt.Errorf("%s: %w\n%s", r.name, err, s.log())
			}
			broken = broken || r.name == "core: PATCH" && !t.works && t.notes[Fails] != nil // then that row accuses
			results[n] = t.result(r.name, r.spec)
		}
		return nil
	}
	for _, expires := range []bool{false, true} {
		if err := configuration(expires); err != nil {
			return nil, err
		}
	}
	compare(rows, results[:len(rows)], extensions, matches)
	for what, v := range map[string]*verdict{"successful": headers, "refused": refused} {
		v.noteIf(v.notes[Supported] == nil, NotTested, "no HEAD request was %s", what)
	}
	return append(results[:len(rows)],
		refused.result("core: HEAD without a result is not cached", "The Server MUST prevent the client and/or proxies from caching the response by adding the Cache-Control: no-store header to the response. (The sentence is about HEAD in general and makes no exception for errors.)"),
		headers.result("core: headers of every answer", "The Tus-Resumable header MUST be included in every request and response except for OPTIONS requests. The Server MUST prevent the client and/or proxies from caching the response (to HEAD requests) by adding the Cache-Control: no-store header. A successful response (to OPTIONS) indicated by the 204 No Content or 200 OK status MUST contain the Tus-Version header."),
		matches.result("OPTIONS matches behaviour", "The Tus-Extension response header MUST be a comma-separated list of the extensions supported by the Server. If no extensions are supported, the Tus-Extension header MUST be omitted.")), nil
}

// compare looks whether the server advertises what works. If it advertises what does not work, that row fails, too.
// Every row is compared with the answer of the server that it was tested with. The answer is missing if OPTIONS failed.
func compare(rows []row, results []Result, advertised map[bool][]string, v *verdict) {
	for n, r := range rows {
		list, answered := advertised[r.expires]
		switch res, has := &results[n], slices.Contains(list, r.name); {
		case !r.extension:
		case !answered:
			v.note(NotTested, "without a successful answer to OPTIONS, there is nothing to compare")
		case res.Status == Fails || res.Status == NotTested:
			v.note(NotTested, "%s: inconclusive, because its row says %q (advertised: %t)", r.name, res.Status, has)
		case has && res.Status == NotSupported:
			v.note(Fails, "%s: advertised, but does not work", r.name)
			res.Status, res.Reason = Fails, "advertised, but does not work: "+res.Reason
		case !has && res.Status != NotSupported:
			v.note(Fails, "%s: works, but is not advertised", r.name)
		case !has && slices.Contains(advertised[!r.expires], r.name):
			v.note(NotTested, "%s: only advertised with the other lifetime of uploads, with which it was not tested", r.name)
		}
	}
	for _, e := range append(slices.Clone(advertised[false]), advertised[true]...) {
		if !slices.ContainsFunc(rows, func(r row) bool { return r.extension && r.name == e }) {
			v.note(NotTested, "the server advertises an extension that has no row here: %.50q", e)
		}
	}
}

// program is a running command. When it or the context ends, all its children are killed. For that, it joins the process
// group of a keeper, which is only reaped after the last signal. Before that, nobody else can get the ID of the group.
type program struct {
	out   output
	ended chan struct{}
	err   error // after the end
}

func begin(ctx context.Context, env []string, name string, args ...string) (*program, error) {
	keeper := exec.Command("cat") // waits for input that never comes, and ends with the tester
	keeper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	_, err := keeper.StdinPipe()
	if err == nil {
		err = keeper.Start()
	}
	if err != nil {
		return nil, err
	}
	kill := func() error { return syscall.Kill(-keeper.Process.Pid, syscall.SIGKILL) }
	p := &program{out: output{url: make(chan string, 1)}, ended: make(chan struct{})}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: keeper.Process.Pid}
	cmd.Cancel = kill
	cmd.WaitDelay = time.Second // children can keep the output open
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = &p.out, &p.out
	if err := cmd.Start(); err != nil {
		kill()
		keeper.Wait()
		return nil, err
	}
	go func() {
		if err := cmd.Wait(); !errors.Is(err, exec.ErrWaitDelay) { // or else the command itself was successful
			p.err = err
		}
		kill()
		keeper.Wait()
		close(p.ended)
	}()
	return p, nil
}

// run waits for a command, and returns what it printed.
func run(ctx context.Context, name string, args ...string) (string, error) {
	p, err := begin(ctx, nil, name, args...)
	if err != nil {
		return "", err
	}
	if <-p.ended; p.err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), p.err, p.out.end())
	}
	return p.out.end(), nil
}

var announced = regexp.MustCompile(`http://127\.0\.0\.1:[0-9]+/files\b`)

// output keeps the end of what a program prints, and finds the URL of a server in it.
type output struct {
	mu   sync.Mutex
	last []byte
	url  chan string
}

func (o *output) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.last = append(o.last, b...)
	if u := announced.Find(o.last); u != nil && len(o.url) == 0 {
		o.url <- string(u)
	}
	o.last = append([]byte(nil), o.last[max(0, len(o.last)-3000):]...)
	return len(b), nil
}

func (o *output) end() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.last)
}
