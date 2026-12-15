// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build unix

package pid

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/tunneld-it/tunneld/v1"
)

// started is a process running script, reaped as it ends, as a run's
// launcher is not; stopped when the test ends.
func started(t *testing.T, script string) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd.Process.Pid
}

// TestStop pins -k ported from the npm launcher: every run, or the one
// named, sent SIGINT and waited for, each named as it stops; another
// process never signalled; none at all said and no failure; a pid that is
// no run, and a run still going after the wait, an ExitError of 1, said.
func TestStop(t *testing.T) {
	stopWait, stopEvery = 500*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { stopWait, stopEvery = 30*time.Second, 50*time.Millisecond })
	stop := func(runs []Run, only int) (string, error) {
		var w strings.Builder
		err := Stop(&w, "tunneld", runs, only)
		return w.String(), err
	}

	a, b, other := started(t, "exec sleep 30"), started(t, "exec sleep 30"), started(t, "exec sleep 30")
	said, err := stop([]Run{{Pid: a, Key: "ka"}, {Pid: b, Key: "kb"}}, 0)
	if err != nil || !strings.Contains(said, "stopped pid "+strconv.Itoa(a)+" (ka)") || !strings.Contains(said, "stopped pid "+strconv.Itoa(b)+" (kb)") {
		t.Errorf("Stop every run = %q, %v; want both named stopped", said, err)
	}
	if !alive(other) {
		t.Error("a process that is no run was signalled")
	}

	c, d := started(t, "exec sleep 30"), started(t, "exec sleep 30")
	said, err = stop([]Run{{Pid: c, Key: "kc"}, {Pid: d, Key: "kd"}}, d)
	if err != nil || said != "tunneld: stopped pid "+strconv.Itoa(d)+" (kd)\n" || !alive(c) {
		t.Errorf("Stop pid %d = %q, %v, the other alive %v; want it alone stopped", d, said, err, alive(c))
	}

	if said, err := stop(nil, 0); err != nil || said != "tunneld: no runs\n" {
		t.Errorf("Stop with no runs = %q, %v; want it said, no failure", said, err)
	}
	var exit v1.ExitError
	if said, err := stop([]Run{{Pid: c, Key: "kc"}}, 424242); !errors.As(err, &exit) || exit.Code != 1 || said != "tunneld: no run with pid 424242\n" || !alive(c) {
		t.Errorf("Stop of no run = %q, %v; want it said, an ExitError of 1, nothing signalled", said, err)
	}

	stubborn := started(t, `trap '' INT; while :; do sleep 0.05; done`)
	time.Sleep(100 * time.Millisecond)
	if said, err := stop([]Run{{Pid: stubborn, Key: "ks"}}, 0); !errors.As(err, &exit) || exit.Code != 1 || !strings.Contains(said, "still tearing down") {
		t.Errorf("Stop of a run that will not stop = %q, %v; want it said, an ExitError of 1", said, err)
	}
}
