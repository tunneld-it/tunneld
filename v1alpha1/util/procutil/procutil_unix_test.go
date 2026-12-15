// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build !windows

package procutil

import (
	"bufio"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestSignalSession pins that a signal reaches the whole session a program
// leads, a job its shell put in a group of its own included, which a signal
// to the program's group alone would miss.
func TestSignalSession(t *testing.T) {
	// bash takes set -m without a terminal; dash does not.
	shell := "bash"
	if _, err := exec.LookPath(shell); err != nil {
		shell = "sh"
	}
	cmd := exec.Command(shell, "-c", "set -m; sleep 30 & echo $!; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	job, _ := strconv.Atoi(strings.TrimSpace(line))
	t.Cleanup(func() { _ = syscall.Kill(job, syscall.SIGKILL); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if pgid, _ := syscall.Getpgid(job); pgid == cmd.Process.Pid {
		t.Skip("this sh kept the job in its own group")
	}

	if err := SignalSession(cmd.Process, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(job, 0) != nil {
			return
		}
	}
	t.Errorf("the job in a group of its own, pid %d, outlived the session's signal", job)
}
