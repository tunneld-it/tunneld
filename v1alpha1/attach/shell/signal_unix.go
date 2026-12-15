// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build !windows

package shell

import (
	"os"
	"syscall"

	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
	"golang.org/x/sys/unix"
)

// terminate asks the program to stop, and everything it started with it:
// SIGTERM to its session. startOn and ownGroup both start the program in a
// session of its own, so the session is the program and whatever it started —
// a dev server's workers, a shell's jobs — whichever process groups those
// are in.
func terminate(p *os.Process) error { return procutil.SignalSession(p, syscall.SIGTERM) }

// kill ends the program's session outright, for one that did not leave when
// asked.
func kill(p *os.Process) error { return procutil.SignalSession(p, syscall.SIGKILL) }

// interrupt is Ctrl-C for a program with no terminal to turn the key into a
// signal. A terminal sends SIGINT to its foreground group, and without one
// there is no foreground to name, so it goes to the session: to what the
// program is running, and to the program — which, a shell being interactive,
// takes it as the prompt coming back.
//
// The session and not the program's group: bash turns job control on over
// pipes, terminal or none, and puts each job in a group of its own.
func interrupt(p *os.Process) error { return procutil.SignalSession(p, syscall.SIGINT) }

// hangup is a terminal closing, for a program that had none: SIGHUP to its
// session, which is what a pseudo-terminal's last close does to the session
// it controls.
func hangup(p *os.Process) error { return procutil.SignalSession(p, syscall.SIGHUP) }

// signalGroup is a terminal's key reaching its foreground: sig to process
// group pgrp, when some process in the program's session is in it — its
// leader may have exited while the rest of a pipeline runs on. Anything else
// (no group recorded yet, one that has gone, tunneld's own) reaches the
// session instead.
func signalGroup(p *os.Process, pgrp int, sig syscall.Signal) error {
	if pgrp > 0 && pgrp != syscall.Getpgrp() && inSession(p.Pid, pgrp) {
		return syscall.Kill(-pgrp, sig)
	}
	return procutil.SignalSession(p, sig)
}

// inSession is whether any process in session sid is in group pgrp. Where the
// session cannot be listed, only a group whose leader is still there counts.
func inSession(sid, pgrp int) bool {
	pids, err := procutil.Session(sid)
	if err != nil {
		s, err := unix.Getsid(pgrp)
		return err == nil && s == sid
	}
	for _, pid := range pids {
		if g, err := syscall.Getpgid(pid); err == nil && g == pgrp {
			return true
		}
	}
	return false
}
