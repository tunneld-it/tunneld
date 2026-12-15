// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build unix

package hooks

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
)

// runsScripts is whether lifecycle hooks run their scripts here.
const runsScripts = true

// run runs one script for hook: <script> <hook> from /, in env, the body on
// stdin, its output a line at a time on the records' stream behind its
// label, leading a session of its own. The request closing ends it: SIGTERM
// to its session, then SIGKILL once the grace is out. The hook's limit ends
// it too, SIGTERM grace before it and SIGKILL at it; a script that exits 0
// in between has finished, any other is out of time, and what is left of its
// session is killed with it, as on a closed request. Once it has exited, its
// stdin is closed on any child it left, which runs on, its output read for
// as long as that child writes.
func (h *HooksImpl) run(ctx context.Context, deadline time.Time, grace, limit time.Duration, script, hook string, env []string, body []byte) outcome {
	o := outcome{label: "hooks.d/" + filepath.Base(script) + " " + hook}
	inR, inW, err := os.Pipe()
	if err != nil {
		return o.failed(126, err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return o.failed(126, err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		return o.failed(126, err)
	}
	cmd := exec.Command(script, hook)
	cmd.Dir = "/"
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	closeAll(inR, outW, errW)
	if err != nil {
		closeAll(inW, outR, errR)
		h.line(o.label, err.Error())
		return o.failed(int(startCode(err)), err)
	}

	// The body goes in on its own, then the end of it, so a script that
	// never reads it never holds the hook; its exit closes the pipe on a
	// child still holding it unread.
	go func() {
		_, _ = inW.Write(body)
		_ = inW.Close()
	}()
	defer inW.Close()
	tail := &tailBuffer{max: tailSize}
	var streams sync.WaitGroup
	for _, s := range []struct {
		r *os.File
		w io.Writer
	}{{outR, nil}, {errR, tail}} {
		streams.Go(func() {
			defer s.r.Close()
			lines := &lineWriter{h: h, label: o.label}
			var w io.Writer = lines
			if s.w != nil {
				w = io.MultiWriter(lines, s.w)
			}
			_, _ = io.Copy(w, s.r)
			lines.flush()
		})
	}

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	term := time.NewTimer(time.Until(deadline.Add(-grace)))
	defer term.Stop()
	termed := false
	select {
	case <-exited:
	case <-ctx.Done():
		o.gone = true
		h.line(o.label, "request closed")
		h.stop(cmd, exited, time.Now().Add(h.grace))
	case <-term.C:
		termed = true
		h.line(o.label, fmt.Sprintf("its limit %s is near: SIGTERM, then SIGKILL at the limit", limit))
		h.stop(cmd, exited, deadline)
	}

	settled := make(chan struct{})
	go func() {
		streams.Wait()
		close(settled)
	}()
	select {
	case <-settled:
	case <-time.After(settle):
	}
	code, _ := status(cmd.ProcessState)
	o.code = int(code)
	o.late = termed && o.code != 0
	// A script the limit or a closed request ended may have left children
	// that ignored SIGTERM: its session outlives it, and is ended whole.
	if o.late || o.gone {
		if pids, err := procutil.Session(cmd.Process.Pid); err == nil {
			for _, pid := range pids {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
	o.tail = tail.bytes()
	return o
}

// stop ends cmd's session: SIGTERM, then SIGKILL at kill if it hasn't
// exited by then.
func (h *HooksImpl) stop(cmd *exec.Cmd, exited <-chan struct{}, kill time.Time) {
	_ = procutil.SignalSession(cmd.Process, syscall.SIGTERM)
	select {
	case <-exited:
		return
	case <-time.After(time.Until(kill)):
	}
	_ = procutil.SignalSession(cmd.Process, syscall.SIGKILL)
	<-exited
}

// executable is whether anyone may run the file.
func executable(info fs.FileInfo) bool { return info.Mode().Perm()&0o111 != 0 }

func closeAll(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}
