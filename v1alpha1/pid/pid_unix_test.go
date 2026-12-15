// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build unix

package pid_test

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/tunneld-it/tunneld/v1alpha1/pid"
)

// TestStatusPipe pins which descriptors are a launcher's status pipe: a pipe or
// socket this process has open, above stderr, which is then close-on-exec so
// no program an origin starts inherits it. Anything else is none.
func TestStatusPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	fd := int(w.Fd())
	got := pid.StatusPipe(strconv.Itoa(fd))
	if got == nil {
		t.Fatalf("StatusPipe(%d) = nil, want the pipe", fd)
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("fd %d flags = %#x, %v, want close-on-exec", fd, flags, err)
	}
	got.Close()

	file, err := os.Create(filepath.Join(t.TempDir(), "file"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, value := range []string{"", "x", "-1", "2", strconv.Itoa(int(file.Fd())), "100000"} {
		if got := pid.StatusPipe(value); got != nil {
			t.Errorf("StatusPipe(%q) = %v, want nil", value, got.Name())
		}
	}
}

// TestDetach pins what a detached run does once its addresses are out: the
// run's stdout and stderr stop being the caller's — so a caller reading them
// to the end gets there while the run goes on — the launcher gets SIGUSR2, and
// what the run says afterwards lands in the file it was given. A second
// Detach — a run whose tunnel was replaced comes up again — hands nothing back
// and signals nothing: the launcher is gone, and its pid may be somebody
// else's by then.
//
// Detach moves this process's own descriptors, so it runs in a child: this
// test binary again, told by the environment to be the run, with this
// process as the launcher.
func TestDetach(t *testing.T) {
	if dir := os.Getenv("TUNNELD_TEST_DETACH"); dir != "" {
		// The log file, opened the way the log opens it: appended to, so the
		// detached streams and the logger's own writes share it.
		out, err := os.OpenFile(filepath.Join(dir, "run.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			os.Exit(3)
		}
		p := pid.New(pid.WithDir(dir), pid.WithParent(os.Getppid()))
		fmt.Println("https://t.example/")
		if !p.Detach(out, slog.New(slog.NewTextHandler(os.Stderr, nil))) {
			os.Exit(2)
		}
		fmt.Printf("second Detach = %v\n", p.Detach(out, slog.New(slog.NewTextHandler(os.Stderr, nil))))
		fmt.Println("after, on stdout")
		fmt.Fprintln(os.Stderr, "after, on stderr")
		time.Sleep(3 * time.Second)
		os.Exit(0)
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR2)
	defer signal.Stop(signals)

	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDetach$")
	cmd.Env = append(os.Environ(), "TUNNELD_TEST_DETACH="+dir)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	drain := func(r io.Reader) chan string {
		ch := make(chan string, 1)
		go func() {
			b, _ := io.ReadAll(r)
			ch <- string(b)
		}()
		return ch
	}
	outCh, errCh := drain(stdout), drain(stderr)

	select {
	case <-signals:
	case <-time.After(10 * time.Second):
		t.Fatal("no SIGUSR2 from the run")
	}
	var out, errOut string
	select {
	case out = <-outCh:
		errOut = <-errCh
	case <-time.After(2 * time.Second):
		t.Fatal("the caller's streams are still held after the signal")
	}

	if out != "https://t.example/\n" {
		t.Errorf("caller's stdout = %q, want the address and nothing after it", out)
	}
	logs, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	if len(logs) != 1 {
		t.Fatalf("logs = %q, want one", logs)
	}
	if errOut != "" {
		t.Errorf("caller's stderr = %q, want nothing: the launcher says where the log is", errOut)
	}
	if cmd.Process.Signal(syscall.Signal(0)) != nil {
		t.Error("the run ended before its streams were let go, which proves nothing")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		body, _ := os.ReadFile(logs[0])
		if strings.Contains(string(body), "after, on stdout\n") && strings.Contains(string(body), "after, on stderr\n") {
			if !strings.Contains(string(body), "second Detach = false\n") {
				t.Errorf("%s = %q, want a second Detach to hand nothing back", logs[0], body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s = %q, want what the run said afterwards", logs[0], body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case <-signals:
		t.Error("a second SIGUSR2 from the run, want the launcher signalled once")
	case <-time.After(200 * time.Millisecond):
	}
}
