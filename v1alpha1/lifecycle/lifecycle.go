// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package lifecycle is a run's stage: the points a run passes from its log
// file opening to its end, and who holds the process at each. The run and the
// builder say where it is; the lifecycle hands the process's streams over:
// a handed-off run's terminal, a -d run's launcher.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"

	"github.com/spf13/cobra"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/kubernetes"
	"github.com/tunneld-it/tunneld/v1alpha1/logs"
	"github.com/tunneld-it/tunneld/v1alpha1/pid"
	"github.com/tunneld-it/tunneld/v1alpha1/util/stdioutil"
)

// StopHint is what a run with nothing left to draw is told stops it. The
// addresses are printed, the tunnel is up, and from here the run is a block
// on a signal, which is worth saying out loud: a terminal at no prompt with
// no cursor looks the same whether it is waiting or wedged.
const StopHint = "Press Ctrl+C to stop the tunnel..."

// DetachHint is StopHint for a piped run, kubectl debug -i's: Ctrl+C there
// ends kubectl and never reaches this process, and a line on stdin is what
// does.
const DetachHint = "Ctrl+C detaches and leaves the tunnel running.\nPress Enter to stop the tunnel..."

// Lifecycle is a run's stage. New begins it, before anything writes to
// stdout: the run's log file, named for its origins, is opened; a handed-off
// run lets go of the command's terminal, its streams its log's and its log
// lines held on the terminal until TunnelUp; and an MCP run's stdout is its
// client's alone until Ended, what else writes there landing on stderr.
//
// Context is ctx for the rest of the run, ended once the command a hand-off
// left it behind for is gone, or a piped run reads a line on stdin. Stdio is
// an MCP run's stdin and stdout, its client's; nil and nil for any other run,
// or one whose stdout could not be held, which serves MCP over HTTP alone.
// Piped is whether the run is piped, kubectl debug -i's.
//
// The run and the builder say the rest, in order:
//   - TunnelUp: its address answers, before anything is shown. A handed-off
//     run's log lines leave the command's terminal for its log.
//   - Shown: its addresses are out, its token saved, its programs started. A
//     -d run is handed back to its launcher, its streams to its log; true
//     when it was.
//   - Hint: what stops the run, for the run to say once shown; "" when what
//     started it holds that, a hand-off's command or a -d run's launcher.
//   - Ended: the run is over, err why. A handed-off run that ended in an
//     error leaves one line on the command's terminal naming it and the log;
//     the log file is closed, and an MCP run's stdout given back.
type Lifecycle interface {
	Context() context.Context
	Stdio() (stdin io.Reader, stdout io.Writer)
	TunnelUp()
	Shown(log v1.Logger) bool
	Hint() string
	Ended(err error)
	Piped() bool
}

// Option configures a LifecycleImpl at construction.
type Option = v1.Option[*LifecycleImpl]

// WithContext is the run's context, which Context watches. Unset, it is
// context.Background().
func WithContext(ctx context.Context) Option { return func(i *LifecycleImpl) { i.ctx = ctx } }

// WithLogs is the run's logging, whose lines the lifecycle moves between the
// streams it holds and its log. Nil keeps none.
func WithLogs(l logs.Log) Option { return func(i *LifecycleImpl) { i.logs = l } }

// WithPid is how the run relates to what started it: a hand-off's run is
// left behind on the command's terminal, and a -d run is handed back to its
// launcher at Shown. Nil is neither.
func WithPid(p pid.Pid) Option { return func(i *LifecycleImpl) { i.pid = p } }

// WithCommand is the run's command, whose streams the lifecycle holds and
// hands over.
func WithCommand(cmd *cobra.Command) Option { return func(i *LifecycleImpl) { i.cmd = cmd } }

// WithMcp is whether the run serves MCP on its stdin and stdout, for the
// client that started it.
func WithMcp(on bool) Option { return func(i *LifecycleImpl) { i.mcp = on } }

// WithOrigins are the run's, its log file named for them.
func WithOrigins(origins v1.Origins) Option { return func(i *LifecycleImpl) { i.origins = origins } }

// WithKubernetes is the pod the run is in: piped there, a line on stdin stops
// it. Nil is no pod.
func WithKubernetes(k kubernetes.Kubernetes) Option {
	return func(i *LifecycleImpl) { i.kubernetes = k }
}

// LifecycleImpl is the default.
type LifecycleImpl struct {
	upOnce sync.Once

	logs       logs.Log
	pid        pid.Pid
	cmd        *cobra.Command
	mcp        bool
	kubernetes kubernetes.Kubernetes
	origins    v1.Origins

	// ctx is the run's, watched once New has begun. piped is the stdin of a
	// piped run, a line on which stops it; nil for any other. stdin and
	// stdout are an MCP client's, and restore gives its stdout back.
	ctx     context.Context
	piped   io.Reader
	stdin   io.Reader
	stdout  io.Writer
	restore func()

	// terminal is the command's, a handed-off run's last word goes to, and
	// logPath its log's name for it; nil for any other run, or one that could
	// not let go of it. detached is a run handed back to its launcher at
	// Shown.
	terminal *os.File
	logPath  string
	detached bool
}

var _ Lifecycle = (*LifecycleImpl)(nil)

// New returns a LifecycleImpl configured by opts, begun (see Lifecycle):
// its tunnel not up.
func New(opts ...Option) *LifecycleImpl {
	l := v1.Apply(&LifecycleImpl{ctx: context.Background()}, opts...)
	if l.cmd != nil && !l.mcp && l.kubernetes != nil && l.kubernetes.Piped(l.cmd.InOrStdin()) {
		l.piped = l.cmd.InOrStdin()
	}
	l.begin()
	return l
}

// Context implements Lifecycle.
func (l *LifecycleImpl) Context() context.Context { return l.ctx }

// Stdio implements Lifecycle.
func (l *LifecycleImpl) Stdio() (io.Reader, io.Writer) { return l.stdin, l.stdout }

// Piped implements Lifecycle.
func (l *LifecycleImpl) Piped() bool { return l.piped != nil }

// discard is the logger of a run with no logs.
var discard = slog.New(slog.DiscardHandler)

// handedOff is whether a hand-off left the run behind.
func (l *LifecycleImpl) handedOff() bool { return l.pid != nil && l.pid.HandedOff() }

// begin watches the run's context, holds an MCP run's stdout for its client,
// opens the run's log file, and lets a handed-off run go of the command's
// terminal.
func (l *LifecycleImpl) begin() {
	var log v1.Logger = discard
	if l.logs != nil {
		log = l.logs.Logger()
	}
	if l.pid != nil {
		l.ctx = l.pid.Orphaned(l.ctx)
	}
	if l.piped != nil {
		ctx, stop := context.WithCancel(l.ctx)
		go func() {
			_, _ = l.piped.Read(make([]byte, 1))
			stop()
		}()
		l.ctx = ctx
	}
	if l.mcp {
		if client, restore, err := stdioutil.LockStdout(); err != nil {
			log.Warn("--mcp: cannot hold stdout for the client; MCP is served over HTTP alone", "error", err)
		} else {
			l.restore = restore
			if l.cmd != nil {
				l.cmd.SetOut(l.cmd.ErrOrStderr())
			}
			l.stdin, l.stdout = os.Stdin, client
		}
	}
	var file *os.File
	if l.logs != nil {
		l.logs.Open(l.origins)
		file = l.logs.File()
	}
	if !l.handedOff() {
		return
	}
	l.logPath = "none"
	if file != nil {
		l.logPath = file.Name()
	}
	terminal, err := l.pid.Release(file)
	if err != nil {
		log.Warn("cannot let go of the command's terminal", "error", err)
		if l.logs != nil {
			l.logs.Detach()
		}
		return
	}
	l.terminal = terminal
	if l.logs != nil {
		l.logs.Hold(terminal)
	}
}

// TunnelUp implements Lifecycle; the first time counts.
func (l *LifecycleImpl) TunnelUp() {
	l.upOnce.Do(func() {
		if l.handedOff() && l.logs != nil {
			l.logs.Detach()
		}
	})
}

// Shown implements Lifecycle.
func (l *LifecycleImpl) Shown(log v1.Logger) bool {
	if l.pid == nil {
		return false
	}
	var out *os.File
	if l.logs != nil {
		out = l.logs.File()
	}
	if !l.pid.Detach(out, log) {
		return false
	}
	if l.logs != nil {
		l.logs.Detach()
	}
	l.detached = true
	return true
}

// Hint implements Lifecycle.
func (l *LifecycleImpl) Hint() string {
	switch {
	case l.handedOff() || l.detached:
		return ""
	case l.piped != nil:
		return DetachHint
	default:
		return StopHint
	}
}

// Ended implements Lifecycle.
func (l *LifecycleImpl) Ended(err error) {
	if l.terminal != nil {
		if l.logs != nil {
			l.logs.Detach()
		}
		if exit := (v1.ExitError{}); err != nil && !(errors.As(err, &exit) && exit.Quiet) {
			fmt.Fprintf(l.terminal, "tunneld: %v (log: %s)\n", err, l.logPath)
		}
		_ = l.terminal.Close()
		l.terminal = nil
	}
	if l.logs != nil {
		l.logs.Close()
	}
	if l.restore != nil {
		l.restore()
		l.restore = nil
	}
}
