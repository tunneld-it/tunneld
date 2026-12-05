package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/hooks"
	"github.com/tunnel-pizza/tunneld/v1alpha1/kubernetes"
	"github.com/tunnel-pizza/tunneld/v1alpha1/logs"
	"github.com/tunnel-pizza/tunneld/v1alpha1/origins"
	"github.com/tunnel-pizza/tunneld/v1alpha1/pid"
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

// TestLifecycleImplEnv pins the env Run is handed: nothing before it, the
// first Run's after, a copy of it, and a later Run's never.
func TestLifecycleImplEnv(t *testing.T) {
	l := New()
	if got := l.Env(); got != nil {
		t.Errorf("Env before Run = %v, want nil", got)
	}
	env := map[string]string{"LIBTUNNEL__CLOUDFLARE_RECORD_ID": "abc"}
	_ = l.Run(t.Context(), env)
	env["LIBTUNNEL__CLOUDFLARE_RECORD_ID"] = "changed"
	_ = l.Run(t.Context(), map[string]string{"SECOND": "x"})
	if got := l.Env(); len(got) != 1 || got["LIBTUNNEL__CLOUDFLARE_RECORD_ID"] != "abc" {
		t.Errorf("Env = %v, want the first Run's, as it was handed", got)
	}
}

// TestNew pins what New begins: the log file opened for the run's origins; a
// handed-off run's terminal let go of, its log lines held there; one that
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
			l := New(WithContext(ctx), WithLogs(lg), WithPid(tc.pid), WithOrigins(set))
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

// TestServe pins the hooks: served at addr, none when it is "", and handed
// Run with the run's context, nothing started until they call it; a refused
// listener refused, handed nothing; and no hooks started at once.
func TestServe(t *testing.T) {
	if l := New(WithHooksAddr(":32768")); l.Serve(t.Context()) != nil || !closed(l.Started()) {
		t.Error("with no hooks, not started at Serve")
	}
	for name, tc := range map[string]struct {
		addr   string
		served []string
	}{"served": {":32768", []string{":32768"}}, "never served": {"", nil}} {
		t.Run(name, func(t *testing.T) {
			h := &fakeHooks{}
			l := New(WithHooks(h), WithHooksAddr(tc.addr))
			ctx := context.WithValue(t.Context(), ctxKey{}, "run")
			if err := l.Serve(ctx); err != nil {
				t.Fatalf("Serve = %v", err)
			}
			if strings.Join(h.served, ",") != strings.Join(tc.served, ",") || h.start == nil || h.ctx != ctx {
				t.Fatalf("served %v, handed %v with %v; want %v and Run with the run's context", h.served, h.start, h.ctx, tc.served)
			}
			if closed(l.Started()) {
				t.Error("started before the hooks called Run")
			}
			_ = h.start(t.Context(), map[string]string{"A": "b"})
			if !closed(l.Started()) || l.Env()["A"] != "b" {
				t.Errorf("after the hooks' Run: started %v, env %v", closed(l.Started()), l.Env())
			}
		})
	}
	h := &fakeHooks{err: errors.New("in use")}
	if err := New(WithHooks(h), WithHooksAddr(":32768")).Serve(t.Context()); err == nil || h.start != nil {
		t.Errorf("a refused listener = %v, handed %v; want refused, nothing handed", err, h.start)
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

// fakeHooks keeps what it was asked to serve and what Handle was handed,
// refusing to serve with err.
type fakeHooks struct {
	hooks.Hooks
	err    error
	served []string
	ctx    context.Context
	start  hooks.Start
}

func (f *fakeHooks) Serve(_ context.Context, addr string) (net.Addr, error) {
	f.served = append(f.served, addr)
	return nil, f.err
}

func (f *fakeHooks) Handle(ctx context.Context, start hooks.Start) { f.ctx, f.start = ctx, start }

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
