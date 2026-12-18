// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build linux || darwin

package procutil

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestExited pins Exited: this process runs; a child that has exited but
// that no one has collected is a zombie, and has ended.
func TestExited(t *testing.T) {
	if Exited(os.Getpid()) {
		t.Errorf("Exited(this process) = true, want false")
	}
	child := exec.Command("true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Wait() }()
	for deadline := time.Now().Add(5 * time.Second); !Exited(child.Process.Pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Exited(a child that has exited, not yet collected) = false after 5s, want true")
		}
	}
}
