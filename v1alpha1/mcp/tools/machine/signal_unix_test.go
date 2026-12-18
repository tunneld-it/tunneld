// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build !windows

package machine

import (
	"bufio"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
)

// TestTerminate pins Terminate: the group the subshell leads ends, what it
// started included.
func TestTerminate(t *testing.T) {
	subshell := exec.Command("sh", "-c", "sleep 30 & echo $!; wait")
	subshell.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := subshell.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := subshell.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	started, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	if err := Terminate(subshell.Process.Pid); err != nil {
		t.Fatal(err)
	}
	_ = subshell.Wait()
	for deadline := time.Now().Add(10 * time.Second); !procutil.Exited(started); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(started, syscall.SIGKILL)
			t.Fatalf("what the subshell started, %d, outlived Terminate", started)
		}
	}
}

// TestSignalName pins signalName: a signal's name as OpenCode gives it.
func TestSignalName(t *testing.T) {
	if got := signalName(int(syscall.SIGTERM)); got != "SIGTERM" {
		t.Errorf("signalName(SIGTERM) = %q, want SIGTERM", got)
	}
}
