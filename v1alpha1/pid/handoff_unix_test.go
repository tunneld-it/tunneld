// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build unix

package pid

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// helper is set when the test binary is run again as a process that hands
// off or is handed off from, by name.
const helper = "TUNNELD_PID_TEST_HELPER"

// TestHelper is that process: "handoff" hands off to a command reporting its
// pid, after starting the run at $RUN; "handed" waits for its parent to go,
// then writes "ended" to $OUT.
func TestHelper(t *testing.T) {
	switch os.Getenv(helper) {
	case "handoff":
		err := Handoff(os.Getenv("RUN"), []string{"bash", ":3000"}, os.Environ(), []string{"sh", "-c", `echo "command $$${TUNNELD_HOOKS_ADDR:+ $TUNNELD_HOOKS_ADDR}"; exit 7`})
		t.Fatalf("Handoff returned: %v", err)
	case "handed":
		orphanedEvery = 10 * time.Millisecond
		p := New(WithDir(""))
		if !p.HandedOff() {
			t.Fatal("not handed off")
		}
		ctx := p.Orphaned(context.Background())
		select {
		case <-ctx.Done():
			_ = os.WriteFile(os.Getenv("OUT"), []byte("ended"), 0o600)
		case <-time.After(10 * time.Second):
		}
	}
}

// TestHandoff pins a hand-off: the command takes the process, its pid and
// its exit status, and finds its stdout as it was; the run it leaves behind
// is started first with the run's own arguments, in a session of its own,
// its output on stderr, told which process it was handed off from. The run
// keeps the hooks' address and the command never sees it. A command not
// found is answered before anything is started.
func TestHandoff(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	script := "#!/bin/sh\n" + `printf '%s|%s|%s|%s\n' "$*" "$TUNNELD_HANDOFF_PID" "$$" "$TUNNELD_HOOKS_ADDR" > ` + filepath.Join(dir, "ran") + "\necho on-stdout\nsleep 2\n"
	if err := os.WriteFile(run, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelper$")
	cmd.Env = append(os.Environ(), helper+"=handoff", "RUN="+run, "TUNNELD_HOOKS_ADDR=:32768")
	// Files, not pipes: Run would wait for the run, which holds stderr, too.
	stdout, _ := os.Create(filepath.Join(dir, "stdout"))
	stderr, _ := os.Create(filepath.Join(dir, "stderr"))
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	read := func(f *os.File) string { b, _ := os.ReadFile(f.Name()); return string(b) }
	if cmd.ProcessState.ExitCode() != 7 {
		t.Fatalf("exit = %v, stdout %q, stderr %q; want the command's 7", err, read(stdout), read(stderr))
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	if got := strings.TrimSpace(read(stdout)); got != "command "+pid {
		t.Errorf("stdout = %q, want the command, at the helper's pid %s, alone", got, pid)
	}

	var ran string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(dir, "ran")); strings.HasSuffix(string(b), "\n") {
			ran = strings.TrimSpace(string(b))
			break
		}
	}
	fields := strings.Split(ran, "|")
	if len(fields) != 4 || fields[0] != "bash :3000" || fields[1] != pid || fields[3] != ":32768" {
		t.Fatalf("the run saw %q, want its arguments, the helper's pid %s and the hooks' address", ran, pid)
	}
	runPid, _ := strconv.Atoi(fields[2])
	if sid, err := unix.Getsid(runPid); err != nil || sid != runPid {
		t.Errorf("the run's session = %d, %v; want one of its own, %d", sid, err, runPid)
	}
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(read(stderr), "on-stdout") && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(read(stderr), "on-stdout") {
		t.Errorf("stderr = %q, want the run's stdout there", read(stderr))
	}

	if err := Handoff(run, nil, os.Environ(), []string{"no-such-command-xyz"}); err == nil || !strings.Contains(err.Error(), "no-such-command-xyz") {
		t.Errorf("Handoff to a command not found = %v, want it named", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "ran")); strings.Count(string(b), "\n") != 1 {
		t.Errorf("a run was started for a command not found: %q", b)
	}
}
