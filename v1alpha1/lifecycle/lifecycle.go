// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package lifecycle is a run's stage: the points a run passes from its log
// file opening to its end, and who holds the process at each. The run and the
// builder say where it is; the lifecycle serves a microVM's hooks and holds
// the first create request until a provider's run hook starts it, because a microVM image
// is built from a snapshot of the process, and hands the process's streams
// over: a handed-off run's terminal, a -d run's launcher.
package lifecycle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/hooks"
	"github.com/tunneld-it/tunneld/v1alpha1/kubernetes"
	"github.com/tunneld-it/tunneld/v1alpha1/logs"
	"github.com/tunneld-it/tunneld/v1alpha1/pid"
	"github.com/tunneld-it/tunneld/v1alpha1/util/envutil"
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
// lines held on the terminal until Serving; and an MCP run's stdout is its
// client's alone until Ended, what else writes there landing on stderr.
//
// Context is ctx for the rest of the run, ended once the command a hand-off
// left it behind for is gone, or a piped run reads a line on stdin. Stdio is
// an MCP run's stdin and stdout, its client's; nil and nil for any other run,
// or one whose stdout could not be held, which serves MCP over HTTP alone.
// Piped is whether the run is piped, kubectl debug -i's.
//
// The run and the builder say the rest, in order:
//   - Serve: once the router and MCP are up, a microVM's hooks served at
//     their address, none without one, and Run handed to them; a run hook
//     answered once the tunnel is up, so its scripts see HTTP_ORIGIN. A run
//     with no hooks is started at once.
//   - Run: the run's tunnel may be created. It is the hooks.Start Serve hands
//     the hooks, so a provider's run hook calls it, beside the scripts in
//     hooks.d, and answers once it has returned; hooks never served call it
//     at once. env is what the provider handed this microVM for tunneld (its
//     run payload's env), set in this process's environment before Run
//     returns: the first create request is made with it rather than made and thrown
//     away, and the run hook's scripts see it. Names starting LIBTUNNEL_ or
//     TUNNELD_ are kept from the programs it starts (envutil.Hide); a name
//     the environment won't take is skipped, and said. nil for none.
//   - Serving: everything before the create request is up and the run waits on
//     Started, or, started already, its tunnel is up. A handed-off run's log
//     lines leave the command's terminal for its log.
//   - Started: closed once Run has returned.
//   - Origin: the run payload's HTTP_ORIGIN, "" for none; the run keeps it
//     over the tunnel's own once the tunnel is up.
//   - TunnelUp: its address answers, before anything is shown. Serving, if
//     not said yet.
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
	Serve(ctx context.Context) error
	Run(ctx context.Context, env map[string]string) error
	Serving()
	Started() <-chan struct{}
	Origin() string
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

// WithHooks are a microVM's hooks, which Serve serves and hands Run. Nil
// starts the run at Serve.
func WithHooks(h hooks.Hooks) Option { return func(i *LifecycleImpl) { i.hooks = h } }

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
	started, up                    chan struct{}
	startOnce, upOnce, servingOnce sync.Once
	// ended is closed by Ended, endedErr why the run ended: a run hook still
	// waiting on the tunnel answers with it.
	ended     chan struct{}
	endedOnce sync.Once
	endedErr  error

	hooks      hooks.Hooks
	logs       logs.Log
	pid        pid.Pid
	cmd        *cobra.Command
	mcp        bool
	kubernetes kubernetes.Kubernetes
	origins    v1.Origins

	// origin is the run payload's HTTP_ORIGIN, "" for none.
	origin string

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
// nothing served, started or up.
func New(opts ...Option) *LifecycleImpl {
	l := v1.Apply(&LifecycleImpl{ctx: context.Background(), started: make(chan struct{}), up: make(chan struct{}), ended: make(chan struct{})}, opts...)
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
		if l.hooks != nil {
			l.hooks.Hold(l.logs.Also(terminal), terminal)
		}
	}
}

// Serve implements Lifecycle.
func (l *LifecycleImpl) Serve(ctx context.Context) error {
	if l.hooks == nil {
		return l.Run(ctx, nil)
	}
	addr, err := l.hooks.Serve(ctx)
	if err != nil {
		return err
	}
	if addr == nil {
		l.hooks.Handle(ctx, l.Run)
		return nil
	}
	l.hooks.Handle(ctx, l.runHook)
	return nil
}

// runHook is Run for a provider's run hook, which returns once the tunnel is
// up, so the hook's scripts are started with its origin: within ctx, the
// hook's limit, or an error.
func (l *LifecycleImpl) runHook(ctx context.Context, env map[string]string) error {
	if err := l.Run(ctx, env); err != nil {
		return err
	}
	select {
	case <-l.up:
		return nil
	case <-l.ended:
		return fmt.Errorf("the run ended before the tunnel came up: %w", cmp.Or(l.endedErr, errors.New("no error")))
	case <-ctx.Done():
		return fmt.Errorf("the tunnel did not come up within the run hook's limit: %w", ctx.Err())
	}
}

// Run implements Lifecycle: env set and the first create request let go ahead, once
// however often it is called. It returns once it may, not once the tunnel is
// up.
func (l *LifecycleImpl) Run(_ context.Context, env map[string]string) error {
	l.startOnce.Do(func() {
		var log v1.Logger = discard
		if l.logs != nil {
			log = l.logs.Logger()
		}
		for _, name := range slices.Sorted(maps.Keys(env)) {
			if err := os.Setenv(name, env[name]); err != nil {
				log.Warn("a run payload's variable was not set", "name", name, "error", err)
				continue
			}
			if strings.HasPrefix(name, "LIBTUNNEL_") || strings.HasPrefix(name, "TUNNELD_") {
				envutil.Hide(name)
			}
			if name == v1.HTTPOriginEnv {
				l.origin = env[name]
			}
		}
		close(l.started)
	})
	return nil
}

// Serving implements Lifecycle; the first time counts.
func (l *LifecycleImpl) Serving() {
	l.servingOnce.Do(func() {
		if l.handedOff() && l.logs != nil {
			l.logs.Detach()
		}
	})
}

// Origin implements Lifecycle.
func (l *LifecycleImpl) Origin() string { return l.origin }

// Started implements Lifecycle.
func (l *LifecycleImpl) Started() <-chan struct{} { return l.started }

// TunnelUp implements Lifecycle; the first time counts.
func (l *LifecycleImpl) TunnelUp() {
	l.upOnce.Do(func() { close(l.up) })
	l.Serving()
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
	// A run hook still waiting on the tunnel answers with why the run ended,
	// and the hooks' server is shut down once it has: the answer gets out
	// before the process does.
	l.endedOnce.Do(func() {
		l.endedErr = err
		close(l.ended)
	})
	if l.hooks != nil {
		_ = l.hooks.Close()
	}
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
