package lifecycle

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	ltv1 "github.com/cnuss/libtunnel/v1"
	"github.com/spf13/cobra"
	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/hooks"
	"github.com/tunnel-pizza/tunneld/v1alpha1/kubernetes"
	"github.com/tunnel-pizza/tunneld/v1alpha1/logs"
	"github.com/tunnel-pizza/tunneld/v1alpha1/origins"
	"github.com/tunnel-pizza/tunneld/v1alpha1/pid"
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/envutil"
)

// TestLifecycleImpl pins the start: Run lets the first mint go ahead, once
// however often it is called, and TunnelUp says so once however many tunnels
// come up; neither before.
func TestLifecycleImpl(t *testing.T) {
	l := New()
	for name, ch := range map[string]<-chan struct{}{"Started": l.Started(), "up": l.up} {
		if closed(ch) {
			t.Errorf("%s is closed before anything happened", name)
		}
	}
	for range 2 {
		if err := l.Run(t.Context(), nil); err != nil {
			t.Fatalf("Run = %v", err)
		}
		l.TunnelUp()
	}
	for name, ch := range map[string]<-chan struct{}{"Started": l.Started(), "up": l.up} {
		if !closed(ch) {
			t.Errorf("%s is not closed", name)
		}
	}
}

// TestRunSetsEnv pins the env Run is handed: set in this process's
// environment before Run returns, those named LIBTUNNEL_ or TUNNELD_ hidden
// from the programs it starts and the rest passed on, a name the environment
// won't take skipped; and a later Run's never.
func TestRunSetsEnv(t *testing.T) {
	for _, name := range []string{"LIBTUNNEL__TEST_RECORD_ID", "TUNNELD_TEST_PAYLOAD", "APP_TEST_PAYLOAD", "APP_TEST_SECOND"} {
		t.Setenv(name, "")
	}
	t.Setenv("HTTP_ORIGIN", "")
	l := New()
	if l.Origin() != "" {
		t.Errorf("Origin before Run = %q, want none", l.Origin())
	}
	_ = l.Run(t.Context(), map[string]string{
		"LIBTUNNEL__TEST_RECORD_ID": "abc",
		"TUNNELD_TEST_PAYLOAD":      "t",
		"APP_TEST_PAYLOAD":          "a",
		"BAD=NAME":                  "x",
		"HTTP_ORIGIN":               "http://name.localhost:8787",
	})
	_ = l.Run(t.Context(), map[string]string{"APP_TEST_SECOND": "x", "HTTP_ORIGIN": "https://second.example"})
	if l.Origin() != "http://name.localhost:8787" {
		t.Errorf("Origin = %q, want the first payload's", l.Origin())
	}
	for name, want := range map[string]string{"LIBTUNNEL__TEST_RECORD_ID": "abc", "TUNNELD_TEST_PAYLOAD": "t", "APP_TEST_PAYLOAD": "a", "APP_TEST_SECOND": ""} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	env := strings.Join(envutil.Environ(), "\n")
	if strings.Contains(env, "LIBTUNNEL__TEST_RECORD_ID=") || strings.Contains(env, "TUNNELD_TEST_PAYLOAD=") || !strings.Contains(env, "APP_TEST_PAYLOAD=a") {
		t.Errorf("programs' environment = %q, want LIBTUNNEL_ and TUNNELD_ hidden, the rest passed on", env)
	}

	// All of it set by the time Run returns, the last of many included.
	bulk := map[string]string{}
	for i := range 5000 {
		name := fmt.Sprintf("APP_TEST_BULK_%04d", i)
		t.Setenv(name, "")
		bulk[name] = "set"
	}
	_ = New().Run(t.Context(), bulk)
	if got := os.Getenv("APP_TEST_BULK_4999"); got != "set" {
		t.Errorf("APP_TEST_BULK_4999 = %q as Run returned, want it set", got)
	}
}

// TestRunShortCircuitsARecordID pins a run payload's TUNNELD_RECORD_ID
// mapped as one at startup is, before the run mints: libtunnel's record id,
// the cache off, no DNS wait, up at first connection.
func TestRunShortCircuitsARecordID(t *testing.T) {
	for _, name := range []string{v1.RecordIDEnv, ltv1.CloudflareRecordIDEnv, v1.NoCacheEnv, ltv1.CloudflareMintWaitEnv, v1.ReadyOnConnectEnv} {
		t.Setenv(name, "")
	}
	l := New()
	_ = l.Run(t.Context(), map[string]string{v1.RecordIDEnv: "rec-payload"})
	<-l.Started()
	for name, want := range map[string]string{ltv1.CloudflareRecordIDEnv: "rec-payload", v1.NoCacheEnv: "1", ltv1.CloudflareMintWaitEnv: "0", v1.ReadyOnConnectEnv: "true"} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q once started, want %q", name, got, want)
		}
	}
}

// TestRunHookScriptsSeeThePayload pins a provider's run hook: its payload's
// env is set, and the tunnel up with HTTP_ORIGIN, before the hook's scripts
// start, so a script sees both, LIBTUNNEL_ and TUNNELD_ names kept from it.
func TestRunHookScriptsSeeThePayload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no hooks.d scripts on Windows")
	}
	t.Setenv("APP_TEST_RUN_PAYLOAD", "")
	t.Setenv("TUNNELD_TEST_RUN_PAYLOAD", "")
	t.Setenv("HTTP_ORIGIN", "")
	t.Setenv("LIBTUNNEL__CLOUDFLARE_RECORD_ID", "")
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	script := "#!/bin/sh\nprintf '%s|%s|%s|%s' \"$APP_TEST_RUN_PAYLOAD\" \"$TUNNELD_TEST_RUN_PAYLOAD\" \"$HTTP_ORIGIN\" \"$LIBTUNNEL__CLOUDFLARE_RECORD_ID\" > " + out + "\n"
	if err := os.WriteFile(filepath.Join(dir, "50-seen"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stage := New(WithReadyOnConnect(true), WithHooks(hooks.New(hooks.WithDir(t.TempDir()), hooks.WithHooksDir(dir), hooks.WithListener(l))))
	if err := stage.Serve(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The run: once started, its tunnel comes up, its origin set first.
	go func() {
		<-stage.Started()
		time.Sleep(100 * time.Millisecond)
		os.Setenv("HTTP_ORIGIN", "https://foo.tunneld.domain")
		stage.TunnelUp()
	}()
	payload := base64.StdEncoding.EncodeToString([]byte(`{"env":{"APP_TEST_RUN_PAYLOAD":"abc","TUNNELD_TEST_RUN_PAYLOAD":"hidden","LIBTUNNEL__CLOUDFLARE_RECORD_ID":"rec-1"}}`))
	body := `{"microvmId":"vm-1","runHookPayload":"` + payload + `"}`
	res, err := http.Post("http://"+l.Addr().String()+hooks.LifecyclePaths["aws.microvm"]+"run", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	seen, _ := os.ReadFile(out)
	if res.StatusCode != http.StatusOK || string(seen) != "abc||https://foo.tunneld.domain|rec-1" {
		t.Errorf("run = %d, the script saw %q; want 200, the payload's name, the TUNNELD_ one kept from it, HTTP_ORIGIN, and the record", res.StatusCode, seen)
	}
}

// TestRunHookWaitsForTheTunnel pins Run as served hooks are handed it with
// WithReadyOnConnect: it returns once the tunnel is up, at once when it
// already is, and with an error when the hook's limit comes first; without
// it, or for hooks never served, Run itself, which never waits.
func TestRunHookWaitsForTheTunnel(t *testing.T) {
	h := &fakeHooks{addr: &net.TCPAddr{}}
	l := New(WithHooks(h), WithReadyOnConnect(true))
	if err := l.Serve(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := h.start(ctx, nil); err == nil || !strings.Contains(err.Error(), "did not come up") {
		t.Errorf("run hook with no tunnel = %v, want it out of time", err)
	}
	if !closed(l.Started()) {
		t.Error("not started by the run hook")
	}
	returned := make(chan error, 1)
	go func() { returned <- h.start(t.Context(), nil) }()
	select {
	case err := <-returned:
		t.Fatalf("run hook returned %v before the tunnel was up", err)
	case <-time.After(100 * time.Millisecond):
	}
	l.TunnelUp()
	select {
	case err := <-returned:
		if err != nil {
			t.Errorf("run hook once up = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run hook never returned once the tunnel was up")
	}
	if err := h.start(t.Context(), nil); err != nil {
		t.Errorf("a later run hook = %v, want nil at once", err)
	}

	never := &fakeHooks{}
	if err := New(WithHooks(never), WithReadyOnConnect(true)).Serve(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := never.start(t.Context(), nil); err != nil {
		t.Errorf("hooks never served: Run = %v, want nil at once", err)
	}

	served := &fakeHooks{addr: &net.TCPAddr{}}
	if err := New(WithHooks(served)).Serve(t.Context()); err != nil {
		t.Fatal(err)
	}
	quick, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := served.start(quick, nil); err != nil {
		t.Errorf("served without WithReadyOnConnect: Run = %v, want nil at once", err)
	}
}

// TestRunHookScriptsSeeAPayloadOrigin pins a run hook that doesn't wait for
// the tunnel: HTTP_ORIGIN in its payload's env is set before its scripts
// start, so a script sees it.
func TestRunHookScriptsSeeAPayloadOrigin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no hooks.d scripts on Windows")
	}
	t.Setenv("HTTP_ORIGIN", "")
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	script := "#!/bin/sh\nprintf '%s' \"$HTTP_ORIGIN\" > " + out + "\n"
	if err := os.WriteFile(filepath.Join(dir, "50-seen"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stage := New(WithHooks(hooks.New(hooks.WithDir(t.TempDir()), hooks.WithHooksDir(dir), hooks.WithListener(l))))
	if err := stage.Serve(t.Context()); err != nil {
		t.Fatal(err)
	}
	payload := base64.StdEncoding.EncodeToString([]byte(`{"env":{"HTTP_ORIGIN":"https://foo.tunneld.domain"}}`))
	res, err := http.Post("http://"+l.Addr().String()+hooks.LifecyclePaths["aws.microvm"]+"run", "application/json", strings.NewReader(`{"microvmId":"vm-1","runHookPayload":"`+payload+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if seen, _ := os.ReadFile(out); res.StatusCode != http.StatusOK || string(seen) != "https://foo.tunneld.domain" {
		t.Errorf("run = %d, the script saw HTTP_ORIGIN %q; want 200 and the payload's", res.StatusCode, seen)
	}
}

// TestNew pins what New begins: the log file opened for the run's origins; a
// handed-off run's terminal let go of, its log lines held there and its
// hooks' lines kept there; one that
// cannot let go of it detached instead; and any other run's streams left as
// they are. Context is the run's, watched by its pid.
func TestNew(t *testing.T) {
	set := origins.New()
	file := tempFile(t, "log")
	terminal := tempFile(t, "terminal")
	ctx := context.WithValue(t.Context(), ctxKey{}, "run")
	for name, tc := range map[string]struct {
		pid      *fakePid
		held     io.Writer
		detached int
	}{
		"handed off":          {&fakePid{handedOff: true, terminal: terminal}, terminal, 0},
		"handed off, refused": {&fakePid{handedOff: true}, nil, 1},
		"not handed off":      {&fakePid{}, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			lg := &fakeLogs{file: file}
			h := &fakeHooks{}
			l := New(WithContext(ctx), WithLogs(lg), WithPid(tc.pid), WithOrigins(set), WithHooks(h))
			if h.heldOut != tc.held {
				t.Errorf("hooks held on %v, want %v", h.heldOut, tc.held)
			}
			if lg.opened != set {
				t.Errorf("opened the log for %v, want the run's origins", lg.opened)
			}
			if lg.held != tc.held || lg.detached != tc.detached {
				t.Errorf("held %v, detached %d; want %v, %d", lg.held, lg.detached, tc.held, tc.detached)
			}
			if tc.pid.handedOff && tc.pid.released != file {
				t.Errorf("let go of the terminal to %v, want the log file", tc.pid.released)
			}
			if l.Context().Value(ctxKey{}) != "run" || tc.pid.orphaned != ctx {
				t.Error("Context is not the run's, watched by its pid")
			}
			if stdin, stdout := l.Stdio(); stdin != nil || stdout != nil {
				t.Errorf("Stdio = %v, %v; want nil for a run that is not MCP's", stdin, stdout)
			}
		})
	}
	if l := New(); l.Context() == nil {
		t.Error("with nothing, Context is nil")
	}
}

// TestPiped pins kubectl debug -i: a piped run is one whose command's stdin
// its pod says is piped, and not an MCP run's; a line on it ends Context, and
// its hint says so.
func TestPiped(t *testing.T) {
	for name, tc := range map[string]struct {
		k8s  kubernetes.Kubernetes
		mcp  bool
		want bool
	}{
		"piped":      {fakeKubernetes{piped: true}, false, true},
		"MCP's":      {fakeKubernetes{piped: true}, true, false},
		"not piped":  {fakeKubernetes{}, false, false},
		"not in one": {nil, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, w := io.Pipe()
			t.Cleanup(func() { _ = w.Close() })
			cmd := &cobra.Command{}
			cmd.SetIn(r)
			l := New(WithCommand(cmd), WithMcp(tc.mcp), WithKubernetes(tc.k8s))
			if tc.mcp {
				// Its stdout held for the client, given back at Ended.
				stdin, stdout := l.Stdio()
				l.Ended(nil)
				if stdin == nil || stdout == nil {
					t.Errorf("Stdio = %v, %v; want the client's", stdin, stdout)
				}
			}
			if l.Piped() != tc.want {
				t.Fatalf("Piped = %v, want %v", l.Piped(), tc.want)
			}
			if want := map[bool]string{true: DetachHint, false: StopHint}[tc.want]; l.Hint() != want {
				t.Errorf("Hint = %q, want %q", l.Hint(), want)
			}
			if !tc.want {
				return
			}
			go func() { _, _ = w.Write([]byte("\n")) }()
			select {
			case <-l.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("a line on stdin did not end the run")
			}
		})
	}
}

// TestServe pins the hooks: served, and handed Run with the run's context,
// nothing started until they call it; hooks refused hand nothing over; and no
// hooks started at once.
func TestServe(t *testing.T) {
	if l := New(); l.Serve(t.Context()) != nil || !closed(l.Started()) {
		t.Error("with no hooks, not started at Serve")
	}
	h := &fakeHooks{}
	l := New(WithHooks(h))
	ctx := context.WithValue(t.Context(), ctxKey{}, "run")
	if err := l.Serve(ctx); err != nil {
		t.Fatalf("Serve = %v", err)
	}
	if h.served != 1 || h.start == nil || h.ctx != ctx {
		t.Fatalf("served %d times, handed %v with %v; want once and Run with the run's context", h.served, h.start, h.ctx)
	}
	if closed(l.Started()) {
		t.Error("started before the hooks called Run")
	}
	t.Setenv("A", "")
	_ = h.start(t.Context(), map[string]string{"A": "b"})
	if !closed(l.Started()) || os.Getenv("A") != "b" {
		t.Errorf("after the hooks' Run: started %v, A %q", closed(l.Started()), os.Getenv("A"))
	}

	refused := &fakeHooks{err: errors.New("in use")}
	if err := New(WithHooks(refused)).Serve(t.Context()); err == nil || refused.start != nil {
		t.Errorf("hooks refused = %v, handed %v; want refused, nothing handed", err, refused.start)
	}
}

// TestServing pins Serving: a handed-off run's log lines leave the command's
// terminal, once however often it is said, and TunnelUp says it too; a run
// not handed off, or with no pid, keeps them.
func TestServing(t *testing.T) {
	for name, tc := range map[string]struct {
		pid  *fakePid
		want int
	}{
		"handed off":     {&fakePid{handedOff: true, terminal: tempFile(t, "terminal")}, 1},
		"not handed off": {&fakePid{}, 0},
		"no pid":         {nil, 0},
	} {
		for _, say := range []string{"Serving", "TunnelUp"} {
			t.Run(name+", "+say, func(t *testing.T) {
				lg := &fakeLogs{}
				opts := []Option{WithLogs(lg)}
				if tc.pid != nil {
					opts = append(opts, WithPid(tc.pid))
				}
				l := New(opts...)
				if say == "Serving" {
					l.Serving()
					l.Serving()
				}
				l.TunnelUp()
				if lg.detached != tc.want {
					t.Errorf("detached %d times, want %d", lg.detached, tc.want)
				}
			})
		}
	}
}

// TestShown pins Shown: a run a launcher waits on is handed back, its
// streams pointed at its log file, its log lines taken off them, true, and no
// hint; any other, or one with no pid, false, left as it is, and the hint.
func TestShown(t *testing.T) {
	file := tempFile(t, "log")
	for name, tc := range map[string]struct {
		pid      *fakePid
		want     bool
		detached int
		hint     string
	}{
		"launched":     {&fakePid{launched: true}, true, 1, ""},
		"not launched": {&fakePid{}, false, 0, StopHint},
		"no pid":       {nil, false, 0, StopHint},
	} {
		t.Run(name, func(t *testing.T) {
			lg := &fakeLogs{file: file}
			opts := []Option{WithLogs(lg)}
			if tc.pid != nil {
				opts = append(opts, WithPid(tc.pid))
			}
			l := New(opts...)
			got := l.Shown(slog.New(slog.DiscardHandler))
			if got != tc.want || lg.detached != tc.detached || l.Hint() != tc.hint {
				t.Errorf("Shown = %v, detached %d, hint %q; want %v, %d, %q", got, lg.detached, l.Hint(), tc.want, tc.detached, tc.hint)
			}
			if tc.want && tc.pid.out != file {
				t.Errorf("handed back pointing at %v, want the log file", tc.pid.out)
			}
		})
	}
}

// TestHandedOffHint pins a handed-off run's hint: none, Ctrl+C is the
// command's.
func TestHandedOffHint(t *testing.T) {
	l := New(WithLogs(&fakeLogs{}), WithPid(&fakePid{handedOff: true, terminal: tempFile(t, "terminal")}))
	if got := l.Hint(); got != "" {
		t.Errorf("Hint = %q, want none", got)
	}
}

// TestEnded pins Ended: a handed-off run that ended in an error leaves one
// line on the command's terminal naming it and its log, none for a quiet
// error or none at all, and the terminal is closed; the log is closed either
// way.
func TestEnded(t *testing.T) {
	file := tempFile(t, "log")
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"failed": {errors.New("no edge"), "tunneld: no edge (log: " + file.Name() + ")\n"},
		"quiet":  {v1.ExitError{Code: 75, Quiet: true, Err: errors.New("running")}, ""},
		"ended":  {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			terminal := tempFile(t, "terminal")
			lg := &fakeLogs{file: file}
			l := New(WithLogs(lg), WithPid(&fakePid{handedOff: true, terminal: terminal}))
			l.Ended(tc.err)
			said, _ := os.ReadFile(terminal.Name())
			if string(said) != tc.want || lg.closed != 1 {
				t.Errorf("the terminal got %q, log closed %d times; want %q, once", said, lg.closed, tc.want)
			}
			if _, err := terminal.Write([]byte("x")); err == nil {
				t.Error("the terminal is still open")
			}
		})
	}
	lg := &fakeLogs{}
	New(WithLogs(lg)).Ended(errors.New("no edge"))
	if lg.closed != 1 {
		t.Errorf("a run not handed off: log closed %d times, want once", lg.closed)
	}
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func tempFile(t *testing.T, name string) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

type ctxKey struct{}

// fakeHooks counts Serve, answering addr, served, or nil, never served, and
// keeps what Handle was handed, refusing to serve with err.
type fakeHooks struct {
	hooks.Hooks
	err     error
	addr    net.Addr
	served  int
	heldOut io.Writer
	ctx     context.Context
	start   hooks.Start
}

func (f *fakeHooks) Serve(context.Context) (net.Addr, error) {
	f.served++
	return f.addr, f.err
}

func (f *fakeHooks) Handle(ctx context.Context, start hooks.Start) { f.ctx, f.start = ctx, start }

func (f *fakeHooks) Hold(_ v1.Logger, out io.Writer) { f.heldOut = out }

// fakePid says whether the run was handed off, lets go of terminal (none
// refuses), and hands back a launched one at Detach, keeping what it was
// handed.
type fakePid struct {
	pid.Pid
	handedOff, launched bool
	terminal            *os.File
	out, released       *os.File
	orphaned            context.Context
}

func (f *fakePid) HandedOff() bool { return f.handedOff }

func (f *fakePid) Orphaned(ctx context.Context) context.Context { f.orphaned = ctx; return ctx }

func (f *fakePid) Release(out *os.File) (*os.File, error) {
	f.released = out
	if f.terminal == nil {
		return nil, errors.New("nothing to let go of")
	}
	return f.terminal, nil
}

func (f *fakePid) Detach(out *os.File, _ v1.Logger) bool {
	if !f.launched {
		return false
	}
	f.out = out
	return true
}

// fakeLogs keeps what it was opened for and held on, counts Detach and
// Close, and answers file.
type fakeLogs struct {
	logs.Log
	file             *os.File
	opened           v1.Origins
	held             io.Writer
	detached, closed int
	lines            bytes.Buffer
}

func (f *fakeLogs) Logger() *slog.Logger    { return slog.New(slog.NewTextHandler(&f.lines, nil)) }
func (f *fakeLogs) Open(origins v1.Origins) { f.opened = origins }
func (f *fakeLogs) File() *os.File          { return f.file }
func (f *fakeLogs) Hold(w io.Writer)        { f.held = w }
func (f *fakeLogs) Detach()                 { f.detached++ }
func (f *fakeLogs) Close()                  { f.closed++ }

// fakeKubernetes is a pod whose stdin is piped or not.
type fakeKubernetes struct {
	kubernetes.Kubernetes
	piped bool
}

func (f fakeKubernetes) Piped(io.Reader) bool { return f.piped }

func (f *fakeLogs) Also(io.Writer) *slog.Logger { return f.Logger() }
