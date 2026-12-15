// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package builtin

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/cri-streaming/pkg/streaming/remotecommand"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// needsPTY skips a test on a platform with no pseudo-terminals, as the shell
// package's tests do: creack/pty compiles on Windows and refuses at run time.
func needsPTY(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no pseudo-terminals on this platform")
	}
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

// TestOrigin pins the built-in shell's origin: this executable, as an
// ordinary exec:// program origin, with Arg as its only argument.
func TestOrigin(t *testing.T) {
	if runtime.GOOS == "windows" {
		if origin, err := Origin(); !errors.Is(err, ErrNoTerminal) {
			t.Errorf("Origin() = %v, %v; want ErrNoTerminal on Windows", origin, err)
		}
		return
	}
	origin, err := Origin()
	if err != nil {
		t.Fatalf("Origin() = %v", err)
	}
	if origin.Scheme != v1.ExecScheme || origin.Provider != "" || !slices.Equal(origin.Args, []string{Arg}) {
		t.Errorf("Origin() = %s, want exec:///<this executable>?%s=%s", origin.URL(), v1.ArgKey, Arg)
	}
	if _, ok := origins.Resolve(origin.Ref); !ok {
		t.Errorf("Origin()'s program %q does not resolve", origin.Ref)
	}
}

// TestBuiltinReexec pins the init hook: any binary linking this package,
// started with Arg alone, is the built-in shell and nothing else. The
// test binary links it, so it is the binary started; given no terminal, the
// shell reads its commands from stdin and exits with the status exit names.
func TestBuiltinReexec(t *testing.T) {
	cmd := exec.Command(os.Args[0], Arg)
	cmd.Stdin = strings.NewReader("echo reexec-ok\nexit 7\n")
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if !strings.Contains(string(out), "reexec-ok") {
		t.Errorf("output = %q, want the shell's", out)
	}
	if code := cmd.ProcessState.ExitCode(); code != 7 {
		t.Errorf("exit = %d (%v), want 7: the shell's own status", code, err)
	}
}

// TestBuiltinOnATerminal pins the built-in shell served the way tunneld serves
// it, on a pseudo-terminal, typed at a line at a time: an error is reported and
// the shell goes on, and Ctrl-C ends what is running and not the shell — the
// reason it is a process of its own rather than an interpreter inside tunneld.
func TestBuiltinOnATerminal(t *testing.T) {
	needsPTY(t)
	target, err := shell.New().Open(t.Context(), os.Args[0], []string{Arg}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer func() { _ = target.Close() }()
	if !target.TTY() {
		t.Skip("no pseudo-terminals on this machine; the shell would be served over pipes")
	}

	// Elvish's prompt ends in "> " after the working directory, or "# " for
	// root — which a sandbox often is.
	prompt := "> "
	if os.Geteuid() == 0 {
		prompt = "# "
	}
	in, typed := io.Pipe()
	out := &sink{}
	resize := make(chan remotecommand.TerminalSize)
	close(resize)
	done := make(chan error, 1)
	go func() {
		done <- target.AttachContainer(t.Context(), "", "", "", in, out, &sink{}, true, resize)
	}()

	await := func(want string, after int) int {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if at := strings.Index(out.String()[after:], want); at >= 0 {
				return after + at + len(want)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("waited for %q; the terminal shows %q", want, out.String())
		return 0
	}

	at := await(prompt, 0)

	_, _ = io.WriteString(typed, "no-such-command-anywhere\r")
	at = await("no-such-command-anywhere", at)
	_, _ = io.WriteString(typed, "echo after-the-error\r")
	at = await("after-the-error\r\n", at)

	began := time.Now()
	_, _ = io.WriteString(typed, "sleep 30\r")
	time.Sleep(500 * time.Millisecond)
	_, _ = io.WriteString(typed, "\x03")
	at = await(prompt, at)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("Ctrl-C took %s to end sleep 30", took)
	}
	_, _ = io.WriteString(typed, "echo still-here\r")
	await("still-here\r\n", at)
	_, _ = io.WriteString(typed, "exit\r")

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("AttachContainer() = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the shell did not exit")
	}
}

// TestRC pins the built-in shell's rc: the person's own rc.elv, where Elvish
// looks for it, then the marks, in a file the remover takes away; the marks
// alone when there is no rc of their own.
func TestRC(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	path, remove, err := rc()
	if err != nil {
		t.Fatalf("rc() with no rc.elv = %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != marks {
		t.Errorf("rc with no rc.elv = %q, want the marks alone", got)
	}
	remove()

	if err := os.MkdirAll(filepath.Join(config, "elvish"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "elvish", "rc.elv"), []byte("var mine = yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, remove, err = rc()
	if err != nil {
		t.Fatalf("rc() = %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "var mine = yes\n"+marks {
		t.Errorf("rc = %q, want theirs, then the marks", got)
	}
	remove()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the rc is still there after remove: %v", err)
	}
}
