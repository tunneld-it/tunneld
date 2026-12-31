// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package shell

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/cri-streaming/pkg/streaming/remotecommand"

	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/tunnel"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/util/envutil"
)

// runnable names a file the host will actually agree to run. Unix reads the
// mode bit and Windows reads the extension, so the same fixture needs a
// suffix on one and not the other; .bat is on the default PATHEXT that
// exec.LookPath falls back to when the variable is unset.
func runnable(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".bat"
	}
	return base
}

// needsPTY skips a test on a machine with no pseudo-terminals: Windows, the
// one in the CI matrix, where creack/pty compiles and refuses at run time, or
// a sandbox with no devpts. Asked the way Open asks, by opening a pair. What
// such a machine does instead — pipes — is pipes_test.go's.
func needsPTY(t *testing.T) {
	t.Helper()
	master, slave, err := openPTY()
	if err != nil {
		t.Skipf("no pseudo-terminals on this machine: %v", err)
	}
	_ = slave.Close()
	_ = master.Close()
}

// sink is an out or errw for AttachContainer: a buffer that can be closed and
// read from another goroutine, since the copy writes to it while the test
// waits.
type sink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *sink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *sink) Close() error { return nil }

func (s *sink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// write drops a fixture into dir and returns its path. The body is a shell
// script that says one word, which is what the attach test reads back.
func write(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho TUNNELD_FIXTURE_OK\n"), mode); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

// TestOpenResolves pins that everything knowable about a program origin is
// settled before the tunnel is created: a name that resolves to nothing is
// refused as an invalid origin, naming the value, rather than becoming a page
// that answers an error to whoever was handed the URL.
func TestOpenResolves(t *testing.T) {
	log := slog.New(slog.DiscardHandler)

	t.Run("a name that is not there", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, err := New().Open(t.Context(), v1.Origin{Ref: "tunneld-absent-fixture"}, log)
		if !errors.Is(err, v1.ErrInvalidOrigin) {
			t.Fatalf("Open() = %v, want ErrInvalidOrigin", err)
		}
		if !strings.Contains(err.Error(), "tunneld-absent-fixture") {
			t.Errorf("error %q does not name the value", err)
		}
	})

	t.Run("a program on PATH", func(t *testing.T) {
		needsPTY(t)
		dir := t.TempDir()
		write(t, dir, runnable("tunneld-fixture"), 0o755)
		t.Setenv("PATH", dir)

		target, err := New().Open(t.Context(), v1.Origin{Ref: runnable("tunneld-fixture")}, log)
		if err != nil {
			t.Fatalf("Open() = %v", err)
		}
		defer func() { _ = target.Close() }()

		// The reference the operator typed, not the resolved path: it is what
		// they recognize in a page title.
		if got, want := target.Name(), runnable("tunneld-fixture"); got != want {
			t.Errorf("Name() = %q, want %q", got, want)
		}
		if !target.TTY() || !target.Stdin() {
			t.Errorf("TTY() = %v, Stdin() = %v, want both true — the origin is a terminal", target.TTY(), target.Stdin())
		}
	})
}

// TestAttachRunsTheProgram pins the whole point of the provider: the program
// runs when somebody attaches, and what it prints reaches the caller's stream.
// Nothing runs before that — Open resolves and probes, and a target nobody
// attaches to costs nothing.
func TestAttachRunsTheProgram(t *testing.T) {
	needsPTY(t)

	dir := t.TempDir()
	path := write(t, dir, runnable("tunneld-fixture"), 0o755)

	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()

	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	close(resize)

	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() = %v", err)
	}
	if got := out.String(); !strings.Contains(got, "TUNNELD_FIXTURE_OK") {
		t.Errorf("attach wrote %q, want the program's own output", got)
	}
}

// slowDoneContext is a context whose Done takes delay to answer. os/exec asks
// for Done once more after it has started a program, so an attach given one
// goes on only when a short program is already exiting.
type slowDoneContext struct {
	context.Context
	delay time.Duration
}

func (c slowDoneContext) Done() <-chan struct{} {
	time.Sleep(c.delay)
	return c.Context.Done()
}

// TestAttachReturnsWhenTheProgramExitsAtOnce pins an attach to a program that
// has written its output and is exiting before anything has read its
// terminal: the output still arrives, and the attach returns.
func TestAttachReturnsWhenTheProgramExitsAtOnce(t *testing.T) {
	needsPTY(t)
	path := write(t, t.TempDir(), "tunneld-fixture", 0o755)
	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()

	// The first run of a new file is slow on macOS, which checks it.
	if err := exec.Command(path).Run(); err != nil {
		t.Fatal(err)
	}
	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	attached := make(chan error, 1)
	go func() {
		ctx := slowDoneContext{Context: t.Context(), delay: 200 * time.Millisecond}
		attached <- target.AttachContainer(ctx, "", "", "", strings.NewReader(""), out, &sink{}, true, resize)
	}()
	select {
	case err := <-attached:
		if err != nil {
			t.Fatalf("AttachContainer() = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the attach did not return after its program exited")
	}
	if got := out.String(); !strings.Contains(got, "TUNNELD_FIXTURE_OK") {
		t.Errorf("attach wrote %q, want the program's own output", got)
	}
}

// TestAttachLeavesOutTheQuicWarning pins a program served as an origin not
// seeing envutil.QuicWarningEnv when it was set after tunneld started, as
// libtunnel sets it.
func TestAttachLeavesOutTheQuicWarning(t *testing.T) {
	needsPTY(t)
	if _, set := os.LookupEnv(envutil.QuicWarningEnv); set {
		t.Skipf("%s was set when this test started", envutil.QuicWarningEnv)
	}
	t.Setenv(envutil.QuicWarningEnv, "true")
	path := filepath.Join(t.TempDir(), "quic")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'quic=%s' \"${"+envutil.QuicWarningEnv+"-unset}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()
	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() = %v", err)
	}
	if got := out.String(); !strings.Contains(got, "quic=unset") {
		t.Errorf("the program wrote %q, want %s unset", got, envutil.QuicWarningEnv)
	}
}

// TestAttachLeavesOutTunneldsNames pins a served terminal's program started
// with TerminalEnviron: none of tunneld's own TUNNELD_ or LIBTUNNEL_ names,
// TUNNELD_ENV aside.
func TestAttachLeavesOutTunneldsNames(t *testing.T) {
	needsPTY(t)
	t.Setenv(v1.ProviderEnv, "prov")
	t.Setenv(v1.CacheFileEnv, "/token.env")
	path := filepath.Join(t.TempDir(), "names")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'prov=%s token=%s' \"${"+v1.ProviderEnv+"-unset}\" \"${"+v1.CacheFileEnv+"-unset}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()
	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() = %v", err)
	}
	if got := out.String(); !strings.Contains(got, "prov=unset token=/token.env") {
		t.Errorf("the program wrote %q, want %s unset and %s kept", got, v1.ProviderEnv, v1.CacheFileEnv)
	}
}

// TestAttachStartsAtTheFirstSize pins a program's first look at its terminal:
// the first size it is sent, though that arrives after the attach began, and
// never 0×0.
func TestAttachStartsAtTheFirstSize(t *testing.T) {
	needsPTY(t)
	path := filepath.Join(t.TempDir(), "size")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'size=%s' \"$(stty size)\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()
	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	go func() {
		time.Sleep(firstSizeWait / 2)
		select {
		case resize <- remotecommand.TerminalSize{Width: 97, Height: 31}:
		case <-t.Context().Done():
		}
	}()
	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() = %v", err)
	}
	if got := out.String(); !strings.Contains(got, "size=31 97") {
		t.Errorf("the program saw %q, want its first size, 31 rows by 97", got)
	}
}

// TestResizeStopsWithTheAttach pins the contract a provider owes a caller
// whose resize channel outlives one attach.
//
// The session hands the same channel to every run it starts, so a reader that
// only stopped when the channel closed would go on taking sizes meant for
// whatever ran next. A size taken by a terminal that is already gone is a size
// the running program never hears — and for a full-screen program that is a
// pty left at nothing and a page left blank, with the program plainly running.
func TestResizeStopsWithTheAttach(t *testing.T) {
	needsPTY(t)

	dir := t.TempDir()
	path := write(t, dir, runnable("tunneld-fixture"), 0o755)

	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()

	// Unbuffered, so a send succeeds only if something is actually reading.
	resize := make(chan remotecommand.TerminalSize)
	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), &sink{}, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() = %v", err)
	}

	select {
	case resize <- remotecommand.TerminalSize{Width: 80, Height: 24}:
		t.Error("a size was taken after the attach ended; the next run will never hear it")
	case <-time.After(500 * time.Millisecond):
	}
}

// TestCloseToleratesASecondCall pins the contract Target.Close states: Server
// closes its target unconditionally from both the AfterFunc registered in
// Serve and a caller's own defer, so a target that cannot survive it breaks at
// shutdown.
func TestCloseToleratesASecondCall(t *testing.T) {
	needsPTY(t)

	dir := t.TempDir()
	path := write(t, dir, runnable("tunneld-fixture"), 0o755)

	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	for i := range 2 {
		if err := target.Close(); err != nil {
			t.Errorf("Close() #%d = %v, want nil", i+1, err)
		}
	}
}

// TestAttachAfterCloseStartsNothing pins that a target closed while an attach
// was starting does not leave a process behind for nobody to kill. The close
// wins by happening first here, which is the same order the race can produce.
func TestAttachAfterCloseStartsNothing(t *testing.T) {
	needsPTY(t)

	dir := t.TempDir()
	path := write(t, dir, runnable("tunneld-fixture"), 0o755)

	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	if err := target.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}

	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	out := &sink{}
	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() after Close = %v, want nil", err)
	}
	if got := out.String(); got != "" {
		t.Errorf("attach after Close wrote %q, want nothing", got)
	}
}

// TestAttachPassesTheArguments pins that what Open was handed reaches the
// program's argv, in order and whole — a space inside one argument stays inside
// it, which is the promise a shell makes and the query encoding has to keep.
func TestAttachPassesTheArguments(t *testing.T) {
	needsPTY(t)

	dir := t.TempDir()
	path := filepath.Join(dir, "tunneld-args-fixture")
	script := "#!/bin/sh\nprintf 'ARGS:%s|%s|%s\\n' \"$1\" \"$2\" \"$3\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fixture: %v", err)
	}

	target, err := New().Open(t.Context(), v1.Origin{Ref: path, Args: []string{"--resume", "two words", "-d"}}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()

	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() = %v", err)
	}
	if got := out.String(); !strings.Contains(got, "ARGS:--resume|two words|-d") {
		t.Errorf("attach wrote %q, want the arguments in order", got)
	}

	// The origin the frame shows names the program and not how it was
	// started: the query is the carrier, and a person is shown the path.
	if got, want := target.Origin(), string(v1.ExecScheme)+"://"+path; got != want {
		t.Errorf("Origin() = %q, want %q", got, want)
	}
}

// TestAttachRunsInTheOriginsDirWithItsEnv pins that an origin's Dir is where
// the program runs and its Env is in the program's environment, a variable
// it names replacing the one tunneld's own environment has.
func TestAttachRunsInTheOriginsDirWithItsEnv(t *testing.T) {
	needsPTY(t)

	dir := t.TempDir()
	path := filepath.Join(dir, "tunneld-env-fixture")
	script := "#!/bin/sh\nprintf 'AT:%s|%s|%s\\n' \"$(pwd -P)\" \"$TUNNELD_FIXTURE\" \"$TERM\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fixture: %v", err)
	}
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	origin := v1.Origin{Ref: path, Dir: work, Env: []string{"TUNNELD_FIXTURE=given", "TERM=vt100"}}
	target, err := New().Open(t.Context(), origin, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()

	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, &sink{}, true, resize); err != nil {
		t.Fatalf("AttachContainer() = %v", err)
	}
	if got, want := out.String(), "AT:"+work+"|given|vt100"; !strings.Contains(got, want) {
		t.Errorf("attach wrote %q, want %q: the origin's directory and environment", got, want)
	}
}

// TestEndStopsTheProgramAndWhatItStarted pins End against the case that made
// it necessary: a program with a child of its own, a dev server and its
// worker. Ending the program alone would leave the child holding the port;
// End signals the group, and the attach returns with nothing left running.
//
// The child ignores SIGHUP. When a session leader exits the terminal hangs up
// on its foreground group, which would end an ordinary child on its own and
// prove nothing about End; a child that shrugs the hangup off — a worker that
// was nohup'd, a daemon — is the one only the group signal reaches.
func TestEndStopsTheProgramAndWhatItStarted(t *testing.T) {
	needsPTY(t)

	dir := t.TempDir()
	path := write(t, dir, runnable("tunneld-parent"), 0o755)
	if err := os.WriteFile(path, []byte("#!/bin/sh\ntrap '' HUP\nsleep 31337 &\nwait\n"), 0o755); err != nil {
		t.Fatalf("writing the fixture: %v", err)
	}

	target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()

	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	attached := make(chan error, 1)
	go func() {
		attached <- target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), &sink{}, &sink{}, true, resize)
	}()
	// Give the shell a moment to start its child.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if out, _ := exec.Command("pgrep", "-f", "sleep 31337").Output(); len(out) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	ender, ok := target.(attach.Ender)
	if !ok {
		t.Fatal("the shell target does not implement Ender")
	}
	if err := ender.End(t.Context()); err != nil {
		t.Fatalf("End() = %v", err)
	}
	select {
	case <-attached:
	case <-time.After(3 * time.Second):
		t.Fatal("the attach did not return after End")
	}
	if out, _ := exec.Command("pgrep", "-f", "sleep 31337").Output(); len(out) > 0 {
		t.Errorf("the program's child is still running after End: pids %s", strings.TrimSpace(string(out)))
	}
}

// TestAttachKeepsThePasswordFromTheProgram pins that a program never
// inherits the tunnel's password hash, the create request token or the tunnel's token,
// on a terminal or over pipes, while the rest of tunneld's environment still
// reaches it.
func TestAttachKeepsThePasswordFromTheProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is a /bin/sh script")
	}
	t.Setenv(v1.WWWAuthenticateEnv, `Basic pw="$pbkdf2-sha256$i=600000$c2FsdA$aGFzaA"`)
	t.Setenv(tunnel.TokenEnv, `{"backend":"cloudflare","token":{"secret":"c2VjcmV0"}}`)
	t.Setenv("APP_ENV_FIXTURE", "kept")
	path := filepath.Join(t.TempDir(), "tunneld-env-fixture")
	script := "#!/bin/sh\nprintf 'AUTH:%s|TOKEN:%s|SPEC:%s|KEPT:%s\\n' \"${TUNNELD_WWW_AUTHENTICATE-unset}\" \"${LIBTUNNEL_TOKEN-unset}\" \"${TUNNELD_TOKEN-unset}\" \"$APP_ENV_FIXTURE\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fixture: %v", err)
	}
	for name, pipes := range map[string]bool{"on a terminal": false, "over pipes": true} {
		t.Run(name, func(t *testing.T) {
			if !pipes {
				needsPTY(t)
			}
			target, err := New().Open(t.Context(), v1.Origin{Ref: path}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatalf("Open() = %v", err)
			}
			defer func() { _ = target.Close() }()
			target.(*TargetImpl).pipes = pipes

			out := &sink{}
			resize := make(chan remotecommand.TerminalSize)
			close(resize)
			if err := target.AttachContainer(t.Context(), "", "", "", strings.NewReader(""), out, out, true, resize); err != nil {
				t.Fatalf("AttachContainer() = %v", err)
			}
			if got := out.String(); !strings.Contains(got, "AUTH:unset|TOKEN:unset|SPEC:unset|KEPT:kept") {
				t.Errorf("the program saw %q, want no password, no create request token, no token, and the rest kept", got)
			}
		})
	}
}
