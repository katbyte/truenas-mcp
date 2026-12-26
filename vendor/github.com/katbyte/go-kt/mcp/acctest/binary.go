package acctest

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/katbyte/go-kt/mcp/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Binary is a tool's own program, built from the checkout once for a run, so a test speaks to the code in the tree the way a client does. A suite
// drives the tools in process, which misses the thin layer around them: stdio framing, the flags and environment reaching the server, and what a
// bad start says.
type Binary struct {
	// Root is the module's folder as seen from the test's, as "../..", and Name is the program's
	Root, Name string
	// Package is what to build there, "." unless said
	Package string
	// CoverPkg is what a covered build counts, as "./tools/...,./cli/...". The built package is always counted too: without it the program writes no
	// counters at all
	CoverPkg string
	// RunWait is how long Run gives the program to end before stopping it, a minute unless set
	RunWait time.Duration
	// Secrets are values the program is given and must never write, a password or a token: a start that writes one fails its test
	Secrets []string

	once sync.Once
	dir  string
	path string
	err  error
}

// Path builds the program on first use and answers where it is. Under coverage (-test.gocoverdir) it is built to count too, and every start adds
// to the same folder the tests do.
func (b *Binary) Path(t *testing.T) string {
	t.Helper()

	b.once.Do(func() {
		// not t.TempDir: the program is built once and outlives the test that built it
		if b.dir, b.err = os.MkdirTemp("", b.Name+"-binary"); b.err != nil { //nolint:usetesting // removed by Remove at the end of the run
			return
		}
		b.path = filepath.Join(b.dir, b.Name)
		pkg := b.Package
		if pkg == "" {
			pkg = "."
		}
		args := []string{"build", "-o", b.path}
		if coverDir() != "" {
			args = append(args, "-cover", "-coverpkg="+strings.TrimPrefix(pkg+","+b.CoverPkg, ","))
		}
		build := exec.CommandContext(context.Background(), "go", append(args, pkg)...) //nolint:gosec // G204: go build, with the arguments the test wrote
		build.Dir = b.Root
		if out, err := build.CombinedOutput(); err != nil {
			b.err = fmt.Errorf("building %s: %w\n%s", b.Name, err, out)
		}
	})
	if b.err != nil {
		t.Fatal(b.err)
	}

	return b.path
}

// Remove deletes what Path built, for the end of a run: it is built once for the suite, so no one test can.
func (b *Binary) Remove() {
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
	}
}

// BareEnv is an environment with nothing of the tool's in it but what a test adds: a stray setting in the shell running the tests cannot change
// what the program does, and HOME is an empty folder, so a real settings file cannot either. A test with a home folder of its own adds its
// HOME after: the last one given is the one the program sees.
func BareEnv(t *testing.T, extra ...string) []string {
	t.Helper()

	return append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, extra...)
}

// coverDir is where this run's coverage counters go, "" when it counts none.
func coverDir() string {
	if f := flag.Lookup("test.gocoverdir"); f != nil {
		return f.Value.String()
	}

	return ""
}

// command is the program about to be started in a folder, an empty one unless said, with an environment.
func (b *Binary) command(ctx context.Context, t *testing.T, dir string, env []string, args ...string) *exec.Cmd {
	t.Helper()

	cmd := exec.CommandContext(ctx, b.Path(t), args...) //nolint:gosec,contextcheck // G204: the program this test built itself, with the arguments it wrote; and it is built once, under no one test's context
	if cmd.Dir = dir; dir == "" {
		cmd.Dir = t.TempDir()
	}
	if cmd.Env = slices.Clone(env); coverDir() != "" {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+coverDir())
	}

	return cmd
}

// kept fails the test if something the program wrote holds one of its secrets, which is not repeated.
func (b *Binary) kept(t *testing.T, stream, wrote string) {
	t.Helper()

	if shown, leaked := b.leak(wrote); leaked {
		t.Errorf("%s wrote a secret to %s: %s", b.Name, stream, shown)
	}
}

// leak reports whether something the program wrote holds one of its secrets, and answers it with each blanked out.
func (b *Binary) leak(wrote string) (shown string, leaked bool) {
	shown = wrote
	for _, secret := range b.Secrets {
		if secret != "" && strings.Contains(shown, secret) {
			shown, leaked = strings.ReplaceAll(shown, secret, "<the secret>"), true
		}
	}

	return shown, leaked
}

// Run runs the program to its end, in dir or an empty folder for "", and answers what it wrote and whether it failed. One still running after
// RunWait is stopped and said to have been, so a start that should have been refused and was not cannot hold up the run.
func (b *Binary) Run(t *testing.T, dir string, env []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()

	wait := b.RunWait
	if wait == 0 {
		wait = time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()

	cmd := b.command(ctx, t, dir, env, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err = cmd.Run(); errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("%s was still running after %s and was stopped: %w", b.Name, wait, err)
	}
	b.kept(t, "stdout", out.String())
	b.kept(t, "stderr", errOut.String())

	return out.String(), errOut.String(), err
}

// stopWait is how long a program is given to end by itself when its test is over, before it is killed.
const stopWait = 5 * time.Second

// Output is what a running program has written so far.
type Output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *Output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.buf.Write(p)
}

func (o *Output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.buf.String()
}

// readCloser reads one thing and closes another: what the program wrote, copied as it is read, and its stdout.
type readCloser struct {
	io.Reader
	io.Closer
}

// Stdio starts the program as a client does, with the arguments given ("serve" among them), and connects a session over its stdin and stdout. It
// answers the session and everything the program writes to each stream. When the test ends the session is closed, which closes the program's
// stdin, and a program that then does not end by itself, or ends having failed, fails the test.
func (b *Binary) Stdio(t *testing.T, dir string, env []string, args ...string) (session *mcp.ClientSession, wrote, wroteErr *Output) {
	t.Helper()

	return b.StdioWith(t, nil, dir, env, args...)
}

// StdioWith is Stdio for a client with options of its own, as one that answers when the server asks the person something.
func (b *Binary) StdioWith(t *testing.T, options *mcp.ClientOptions, dir string, env []string, args ...string) (session *mcp.ClientSession, wrote, wroteErr *Output) {
	t.Helper()

	// the test's own context is over before its clean-up runs, where the session is closed
	ctx := context.WithoutCancel(t.Context())
	cmd := b.command(ctx, t, dir, env, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	wrote, wroteErr = &Output{}, &Output{}
	cmd.Stderr = wroteErr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	session, err = mcp.NewClient(&mcp.Implementation{Name: "binary-test", Version: "0"}, options).Connect(ctx, &mcp.IOTransport{Reader: readCloser{Reader: io.TeeReader(stdout, wrote), Closer: stdout}, Writer: stdin}, nil)
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("connecting to %s over stdio: %v\nstderr: %s", b.Name, err, wroteErr)
	}
	// closing the session closes the program's stdin, which ends it: left to end by itself it writes its coverage, which one killed does not
	t.Cleanup(func() {
		_ = session.Close()

		if err := b.ended(cmd, stopWait); err != nil {
			shown, _ := b.leak(wroteErr.String())
			t.Errorf("%v\nstderr: %s", err, shown)
		}
		b.kept(t, "stdout", wrote.String())
		b.kept(t, "stderr", wroteErr.String())
	})

	return session, wrote, wroteErr
}

// ended waits for a started program whose stdin has closed and answers what was wrong with how it ended, nil for nothing: one still running
// after the wait is killed, and one that ends by itself having failed is said to have.
func (b *Binary) ended(cmd *exec.Cmd, within time.Duration) error {
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()

	select {
	case err := <-ended:
		if err != nil {
			return fmt.Errorf("%s failed once its stdin closed: %w: a server over stdio ends cleanly when its client goes", b.Name, err)
		}

		return nil
	case <-time.After(within):
		_ = cmd.Process.Kill()

		return fmt.Errorf("%s was still running %s after its stdin closed, and was killed (%w): a server over stdio ends when its client goes", b.Name, within, <-ended)
	}
}

// HTTP starts the program serving over HTTP on a free port of this machine, given to it as --listen after the arguments, and waits until it says
// it is healthy. It answers the address, as "http://127.0.0.1:4242", everything the program writes, and stop, which asks the program to end as
// whatever runs it as a service does and answers how it ended: nil for a clean exit, an error for one that had not ended within the wait. The
// program is stopped when the test ends, if the test has not stopped it.
func (b *Binary) HTTP(t *testing.T, dir string, env []string, args ...string) (base string, wrote *Output, stop func(within time.Duration) error) {
	t.Helper()

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	cmd := b.command(context.WithoutCancel(t.Context()), t, dir, env, append(slices.Clone(args), "--listen", addr)...)
	wrote = &Output{}
	cmd.Stdout, cmd.Stderr = wrote, wrote
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	var (
		once  sync.Once
		ended error
	)
	stop = func(within time.Duration) error {
		once.Do(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case ended = <-exited:
			case <-time.After(within):
				_ = cmd.Process.Kill()
				ended = fmt.Errorf("%s was still running %s after it was asked to stop: %w", b.Name, within, <-exited)
			}
		})

		return ended
	}
	t.Cleanup(func() {
		_ = stop(stopWait)
		b.kept(t, "its output", wrote.String())
	})

	base = "http://" + addr
	for range 100 {
		select {
		case err := <-exited:
			t.Fatalf("%s ended before serving: %v\n%s", b.Name, err, wrote)
		default:
		}
		if healthy(t, base) {
			return base, wrote, stop
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s never said it was healthy\n%s", b.Name, wrote)

	return "", nil, nil
}

// healthy reports whether a server at an address says it is up.
func healthy(t *testing.T, base string) bool {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+server.HealthPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)

	return res.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == "ok"
}

// Bearer is a transport that sends a token with every request, for a client of a program started with HTTP.
func Bearer(token string) http.RoundTripper {
	return roundTripper(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+token)

		return http.DefaultTransport.RoundTrip(r)
	})
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// ToolNamesOf lists the tools a session's server registered, sorted.
func ToolNamesOf(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()

	res, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)

	return names
}
