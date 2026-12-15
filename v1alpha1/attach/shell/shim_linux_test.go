// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package shell

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/cri-streaming/pkg/streaming/remotecommand"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach/shell/ttyshim"
)

// shimRun is one program on rung 2 the way a viewer drives it: keys in, the
// page's bytes out, sizes sent.
type shimRun struct {
	t      *testing.T
	target *TargetImpl
	typed  *io.PipeWriter
	out    *sink
	resize chan remotecommand.TerminalSize
	done   chan error
	ended  chan struct{}
	logged *strings.Builder
}

// onShim opens name with no pseudo-terminal so rung 2 is taken, and attaches
// at 120×40. A program this machine lacks skips the test.
func onShim(t *testing.T, name string, args ...string) *shimRun {
	t.Helper()
	if ttyshim.Object() == nil {
		t.Skip("no shim for this platform")
	}
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("no %s here", name)
	}
	logged := &strings.Builder{}
	targets := &TargetsImpl{open: noPTY, shimless: shimReason}
	target, err := targets.Open(t.Context(), v1.Origin{Ref: name, Args: args}, slog.New(slog.NewTextHandler(logged, nil)))
	if err != nil {
		t.Fatalf("Open(%s) = %v", name, err)
	}
	ti := target.(*TargetImpl)
	if !ti.shim {
		t.Fatalf("%s did not take rung 2; the log says %q", name, logged.String())
	}
	return attachShimRun(t, ti, logged)
}

func attachShimRun(t *testing.T, ti *TargetImpl, logged *strings.Builder) *shimRun {
	in, typed := io.Pipe()
	r := &shimRun{t: t, target: ti, typed: typed, out: &sink{}, resize: make(chan remotecommand.TerminalSize, 4),
		done: make(chan error, 1), ended: make(chan struct{}), logged: logged}
	r.resize <- remotecommand.TerminalSize{Width: 120, Height: 40}
	go func() {
		r.done <- ti.AttachContainer(t.Context(), "", "", "", in, r.out, r.out, true, r.resize)
		close(r.ended)
	}()
	t.Cleanup(func() {
		_ = typed.Close()
		_ = ti.Close()
		select {
		case <-r.ended:
		case <-time.After(10 * time.Second):
			t.Error("the attach never ended")
		}
	})
	return r
}

func (r *shimRun) send(keys string) { _, _ = io.WriteString(r.typed, keys) }

// await waits for want in what the page has shown since index after, and
// returns where it ends. The page shows what is typed as well as what a
// program prints, so a word awaited as output is typed split, IS-A-""TTY,
// for the shell to join: its echo never matches.
func (r *shimRun) await(want string, after int) int {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s := r.out.String(); len(s) >= after {
			if at := strings.Index(s[after:], want); at >= 0 {
				return after + at + len(want)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("waited for %q; the page shows %q", want, r.out.String())
	return 0
}

// TestShimShell pins a shell on rung 2: it knows it has a terminal, the size
// is the page's and follows a resize, and a pipe inside it is still a pipe.
func TestShimShell(t *testing.T) {
	r := onShim(t, "sh")
	r.send(`test -t 0 && echo IS-A-""TTY` + "\r")
	at := r.await("IS-A-TTY", 0)
	r.send("stty size\r")
	at = r.await("40 120", at)
	r.resize <- remotecommand.TerminalSize{Width: 100, Height: 30}
	time.Sleep(200 * time.Millisecond)
	r.send("stty size\r")
	at = r.await("30 100", at)
	r.send(`echo | sh -c 'test -t 0 && echo T || echo PI""PE'` + "\r")
	r.await("PIPE", at)
	if r.target.Notice() != shimNotice || !r.target.TTY() {
		t.Errorf("Notice() %q, TTY() %v; want the shim's notice and a terminal", r.target.Notice(), r.target.TTY())
	}
}

// TestShimVi pins a full-screen editor: Esc leaves insert mode, :wq writes.
func TestShimVi(t *testing.T) {
	file := filepath.Join(t.TempDir(), "note")
	r := onShim(t, "vi", file)
	// Keys typed before vi has its terminal in raw mode go through line
	// editing, where Esc is dropped; its first screen of ~ means it is ready.
	r.await("~", 0)
	r.send("ihello from vi\x1b")
	time.Sleep(200 * time.Millisecond)
	r.send(":wq\r")
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("vi did not exit; the page shows %q; the log %q", r.out.String(), r.logged.String())
	}
	got, err := os.ReadFile(file)
	if err != nil || strings.TrimSpace(string(got)) != "hello from vi" {
		t.Errorf("the file holds %q (%v), want hello from vi", got, err)
	}
}

// TestShimLess pins a pager that reads its keys from /dev/tty: an arrow
// scrolls. less turns on application cursor keys, so Down arrives as ESC O B,
// as the page's terminal sends it then.
func TestShimLess(t *testing.T) {
	file := filepath.Join(t.TempDir(), "lines")
	var b strings.Builder
	for i := 1; i <= 200; i++ {
		b.WriteString("line-" + strconv.Itoa(i) + "\n")
	}
	_ = os.WriteFile(file, []byte(b.String()), 0o644)
	r := onShim(t, "less", file)
	at := r.await("line-1", 0)
	for range 5 {
		r.send("\x1bOB")
	}
	r.await("line-44", at)
	r.send("q")
}

// TestShimJobControl pins Ctrl-C to the job in front, and Ctrl-Z with fg.
func TestShimJobControl(t *testing.T) {
	r := onShim(t, "bash", "--norc", "--noprofile")
	r.send("sleep 100\r")
	time.Sleep(500 * time.Millisecond)
	r.send("\x03")
	r.send(`echo after-""int` + "\r")
	at := r.await("after-int", 0)
	r.send("sleep 100\r")
	time.Sleep(500 * time.Millisecond)
	r.send("\x1a")
	at = r.await("Stopped", at)
	r.send("fg\r")
	at = r.await("sleep 100", at)
	time.Sleep(300 * time.Millisecond)
	r.send("\x03")
	r.send(`echo after-""fg` + "\r")
	r.await("after-fg", at)
}

// TestShimReadline pins line editing: an up-arrow recalls the last line,
// typed ahead the moment the answer shows, while the REPL may still be in
// canonical mode between prompts, as a person or an agent types. The arrow
// is sent as a terminal sends it in application cursor mode, which Python's
// REPL (3.13 and later) turns on: SS3 A, which GNU readline, behind the
// older REPL, takes as well.
func TestShimReadline(t *testing.T) {
	r := onShim(t, "python3", "-q")
	at := r.await(">>> ", 0)
	r.send("6*7\r")
	at = r.await("42", at)
	r.send("\x1bOA\r")
	r.await("42", at)
	r.send("exit()\r")
}

// TestShimFallsBackWhenTheShimDoesNotLoad pins rung 2 for a program the shim
// cannot reach: the run warns and carries on as pipes.
func TestShimFallsBackWhenTheShimDoesNotLoad(t *testing.T) {
	if ttyshim.Object() == nil {
		t.Skip("no shim for this platform")
	}
	bb, err := exec.LookPath("busybox.static")
	if err != nil {
		t.Skip("no busybox.static here")
	}
	logged := &strings.Builder{}
	ti := &TargetImpl{ref: "busybox.static", path: bb, args: []string{"sh"}, shim: true,
		log: slog.New(slog.NewTextHandler(logged, nil))}
	r := attachShimRun(t, ti, logged)
	r.send("echo still-served\r")
	// Past tunneld's echo of the line, to the program's own output: printing
	// without the shim is what turns the target to pipes.
	at := r.await("echo still-served", 0)
	r.await("still-served", at)
	if !strings.Contains(logged.String(), "the terminal shim did not load") {
		t.Errorf("the log %q does not say the shim did not load", logged.String())
	}
	if ti.Notice() != pipesNotice || ti.TTY() {
		t.Errorf("after the shim failed, Notice() %q and TTY() %v; want pipes' for the runs to come", ti.Notice(), ti.TTY())
	}
}

// TestShimDirAfterClose pins that a run racing Close makes nothing Close
// would have removed.
func TestShimDirAfterClose(t *testing.T) {
	if ttyshim.Object() == nil {
		t.Skip("no shim for this platform")
	}
	ti := &TargetImpl{ref: "sh", path: "/bin/sh", shim: true, log: slog.New(slog.DiscardHandler)}
	_ = ti.Close()
	ti.mu.Lock()
	dir, _, err := ti.shimDir()
	ti.mu.Unlock()
	if err == nil || dir != "" || ti.dir != "" {
		t.Errorf("shimDir() after Close = %q, %v; want an error and no directory", dir, err)
		_ = os.RemoveAll(dir)
	}
}

// TestShimDirAvoidsPreloadSeparators pins that a temp directory whose path
// LD_PRELOAD would split (a colon or a space) is not where the shim goes.
func TestShimDirAvoidsPreloadSeparators(t *testing.T) {
	if ttyshim.Object() == nil {
		t.Skip("no shim for this platform")
	}
	odd := filepath.Join(t.TempDir(), "a b:c")
	if err := os.MkdirAll(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", odd)
	ti := &TargetImpl{ref: "sh", path: "/bin/sh", shim: true, log: slog.New(slog.DiscardHandler)}
	defer func() { _ = ti.Close() }()
	ti.mu.Lock()
	_, so, err := ti.shimDir()
	ti.mu.Unlock()
	if err != nil {
		t.Fatalf("shimDir() = %v", err)
	}
	if strings.ContainsAny(so, ": \t\n") {
		t.Errorf("the shim is at %q, which LD_PRELOAD would split", so)
	}
}

// TestShimNode pins libuv: node's REPL sees a terminal of the page's width,
// and the new one after a resize.
func TestShimNode(t *testing.T) {
	r := onShim(t, "node")
	at := r.await("> ", 0)
	r.send("process.stdout.columns\r")
	at = r.await("120", at)
	r.resize <- remotecommand.TerminalSize{Width: 100, Height: 30}
	time.Sleep(300 * time.Millisecond)
	r.send("process.stdout.columns\r")
	r.await("100", at)
	r.send(".exit\r")
}

// TestShimOutputModeInOrder pins output processing against the order the
// program wrote in: lines written before it turned OPOST off still get
// their CR, and what it writes after gets none added.
func TestShimOutputModeInOrder(t *testing.T) {
	r := onShim(t, "sh", "-c", `seq 1 30000; stty -opost; printf 'END\r\n'; sleep 0.2`)
	end := r.await("END\r\n", 0)
	shown := r.out.String()[:end]
	for i := range len(shown) {
		if shown[i] == '\n' && (i == 0 || shown[i-1] != '\r') {
			t.Fatalf("a bare newline at %d, before stty -opost took effect: %q", i, shown[max(0, i-20):i+1])
		}
	}
	if !strings.HasSuffix(shown, "END\r\n") {
		t.Errorf("the page ends %q, want END\\r\\n with no CR added after -opost", shown[len(shown)-8:])
	}
}

// TestShimDirIsAbsolute pins that a relative TMPDIR does not become a
// relative LD_PRELOAD, which a shell that changes directory would lose.
func TestShimDirIsAbsolute(t *testing.T) {
	if ttyshim.Object() == nil {
		t.Skip("no shim for this platform")
	}
	t.Chdir(t.TempDir())
	if err := os.Mkdir("rel", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", "rel")
	ti := &TargetImpl{ref: "sh", path: "/bin/sh", shim: true, log: slog.New(slog.DiscardHandler)}
	defer func() { _ = ti.Close() }()
	ti.mu.Lock()
	_, so, err := ti.shimDir()
	ti.mu.Unlock()
	if err != nil || !filepath.IsAbs(so) {
		t.Errorf("shimDir() = %q, %v; want an absolute path", so, err)
	}
}

// TestShimSetupFailsAtOpen pins that a shim that cannot be set up is found
// out before the target says it has a terminal: Open serves it over pipes.
func TestShimSetupFailsAtOpen(t *testing.T) {
	if ttyshim.Object() == nil {
		t.Skip("no shim for this platform")
	}
	saved := shimTempBases
	shimTempBases = func() []string { return []string{"/nonexistent/tunneld"} }
	defer func() { shimTempBases = saved }()
	targets := &TargetsImpl{open: noPTY, shimless: shimReason}
	target, err := targets.Open(t.Context(), v1.Origin{Ref: "sh"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = target.Close() }()
	if target.TTY() || target.(*TargetImpl).Notice() != pipesNotice {
		t.Errorf("TTY() %v, Notice() %q; want pipes from the start", target.TTY(), target.(*TargetImpl).Notice())
	}
}

// TestShimLateLoad pins a program whose shim loads after a second (a
// static wrapper that execs a dynamic program, or a slow cold start): it is
// still served as a terminal, and the target is not given up on.
func TestShimLateLoad(t *testing.T) {
	if ttyshim.Object() == nil {
		t.Skip("no shim for this platform")
	}
	bb, err := exec.LookPath("busybox.static")
	if err != nil {
		t.Skip("no busybox.static here")
	}
	logged := &strings.Builder{}
	ti := &TargetImpl{ref: "late", path: bb, args: []string{"sh", "-c", "read -t 1.5 x; exec /bin/sh"}, shim: true,
		log: slog.New(slog.NewTextHandler(logged, nil))}
	r := attachShimRun(t, ti, logged)
	time.Sleep(2 * time.Second)
	r.send(`test -t 0 && echo LATE-""TTY` + "\r")
	r.await("LATE-TTY", 0)
	if ti.Notice() != shimNotice {
		t.Errorf("Notice() = %q after a late load; want the shim's. The log: %q", ti.Notice(), logged.String())
	}
}

// TestShimTypeAheadWithoutAnotherKey pins a line typed without Enter while
// a program was busy reaching it when it switches to raw mode, with no
// further key to carry it.
func TestShimTypeAheadWithoutAnotherKey(t *testing.T) {
	r := onShim(t, "bash", "-c", "sleep 1; read -n 3 x; echo; echo GOT-$x")
	r.send("abc")
	r.await("GOT-abc", 0)
}

// TestShimFlushDiscardsTypedInput pins tcflush(TCIFLUSH): what was typed
// before it, sent or still being edited, is not read after it.
func TestShimFlushDiscardsTypedInput(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3 here")
	}
	r := onShim(t, "bash", "-c", `sleep 1; python3 -c "import termios; termios.tcflush(0, termios.TCIFLUSH)"; read -t 3 x; echo "GOT-[$x]"`)
	r.send("junk\rpartial")
	time.Sleep(1800 * time.Millisecond)
	r.send("ok\r")
	r.await("GOT-[ok]", 0)
}

// TestShimGetpassHidesThePassword pins libc's getpass: the password typed
// at its prompt is not echoed to the page every viewer sees.
func TestShimGetpassHidesThePassword(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3 here")
	}
	r := onShim(t, "python3", "-c", "import ctypes; libc = ctypes.CDLL(None); libc.getpass.restype = ctypes.c_char_p; print('GOT', libc.getpass(b'Pass: '))")
	at := r.await("Pass: ", 0)
	r.send("hunter2\r")
	end := r.await("GOT b'hunter2'", at)
	if shown := r.out.String()[at : end-len("GOT b'hunter2'")]; strings.Contains(shown, "hunter2") {
		t.Errorf("the password was echoed to the page: %q", shown)
	}
}
