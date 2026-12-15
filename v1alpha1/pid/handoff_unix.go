// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build unix

package pid

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"

	v1 "github.com/tunneld-it/tunneld/v1"
)

// Handoff is a run with a command after --: exe run with args, the run's own
// arguments, in a session of its own, stdin on /dev/null and its output on
// this process's stderr until the run releases it to its log (Release), then
// this process replaced by command, its path
// found on $PATH, with env less v1.HooksAddrEnv, the run's alone: a tunneld
// the command starts would bind the hooks' address again. The command keeps this process's pid, PID 1 in a
// container, so an init that must be PID 1, systemd, can be the command; the
// run is left behind and ends when the command does (see HandedOff).
//
// It returns only when that fails: the command not found before anything is
// started, or the exec itself, after which the run it started is stopped.
func Handoff(exe string, args, env, command []string) error {
	path, err := exec.LookPath(command[0])
	if err != nil {
		return fmt.Errorf("%s: %w", command[0], err)
	}
	run := exec.Command(exe, args...)
	run.Env = append(env, handoffEnv+"="+strconv.Itoa(os.Getpid()))
	run.Stdout, run.Stderr = os.Stderr, os.Stderr
	run.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := run.Start(); err != nil {
		return err
	}
	err = syscall.Exec(path, command, slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == v1.HooksAddrEnv
	}))
	_ = run.Process.Signal(os.Interrupt)
	return fmt.Errorf("%s: %w", command[0], err)
}
