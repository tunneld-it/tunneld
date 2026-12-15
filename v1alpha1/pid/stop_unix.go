// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build unix

package pid

import (
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	v1 "github.com/tunneld-it/tunneld/v1"
)

// How long Stop waits for the runs it signalled, and how often it looks.
var (
	stopWait  = 30 * time.Second
	stopEvery = 50 * time.Millisecond
)

// Stop is -k, the npm launcher's, ported: every run in runs, or only the one
// whose pid is only, sent SIGINT, which is what Ctrl+C sends a foreground
// run, so each tears down as it would there: the programs its origins
// started, the attach servers, the tunnel. It signals runs and nothing else,
// so a pid that is no run is refused rather than signalled. It waits for
// them, saying on w, after name, each one that stopped.
//
// None at all is said and is no failure; no run by only's pid, and one still
// going after stopWait, are, as an ExitError of 1 already said on w.
func Stop(w io.Writer, name string, runs []Run, only int) error {
	type stopping struct {
		Run
		done bool
	}
	var asked []*stopping
	for _, r := range runs {
		if only != 0 && r.Pid != only {
			continue
		}
		if err := syscall.Kill(r.Pid, syscall.SIGINT); err != nil {
			fmt.Fprintf(w, "%s: cannot stop pid %d: %v\n", name, r.Pid, err)
			continue
		}
		asked = append(asked, &stopping{Run: r})
	}
	if len(asked) == 0 {
		if only != 0 {
			fmt.Fprintf(w, "%s: no run with pid %d\n", name, only)
			return v1.ExitError{Code: 1, Quiet: true}
		}
		fmt.Fprintf(w, "%s: no runs\n", name)
		return nil
	}

	deadline := time.Now().Add(stopWait)
	for {
		left := 0
		for _, r := range asked {
			if !r.done && !alive(r.Pid) {
				r.done = true
				fmt.Fprintf(w, "%s: stopped pid %d (%s)\n", name, r.Pid, r.Key)
			}
			if !r.done {
				left++
			}
		}
		if left == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			for _, r := range asked {
				if !r.done {
					fmt.Fprintf(w, "%s: pid %d is still tearing down after %s\n", name, r.Pid, stopWait)
				}
			}
			return v1.ExitError{Code: 1, Quiet: true}
		}
		time.Sleep(stopEvery)
	}
}

// alive is whether pid is a process that has not ended: one a signal can
// reach, and on Linux not a zombie, which a parent that never reaps, as a
// shell that is PID 1 may not, leaves answering signals after it has gone.
func alive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil && err != syscall.EPERM {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	// The state follows the command in parentheses, which may hold anything.
	_, after, ok := strings.Cut(string(stat[strings.LastIndexByte(string(stat), ')')+1:]), " ")
	return !ok || !strings.HasPrefix(after, "Z")
}
