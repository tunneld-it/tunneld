// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package shell serves a local program as an attachable target.
//
// It sits beside attach/docker as the second answer to "this origin is not an
// HTTP service": docker resolves a container reference through the daemon, and
// this package resolves a command through the machine tunneld is running on,
// then runs it on a pseudo-terminal and streams that. The parser asks
// IsExecutable one question while origins are settled — is this word something
// we can run — and rewrites what it says yes to under v1.ExecScheme, so a
// program is an origin like any other from there onwards.
//
// It knows nothing about the tunnel or the page: attach.Target is the whole of
// what it provides, which is the same contract docker satisfies. The package
// that hosts those contracts imports neither provider, so the assertions that
// they are satisfied live here and in docker rather than there.
package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/util/envutil"
)

// The contracts this package satisfies, checked here so a drift fails the
// build rather than the first attach. They are asserted in the provider rather
// than beside the interfaces: attach cannot import this package, since this one
// imports attach for the contract it implements.
var (
	_ attach.Target     = (*TargetImpl)(nil)
	_ attach.Targets    = (*TargetsImpl)(nil)
	_ attach.Repeatable = (*TargetImpl)(nil)
)

// Shells are the shells tunneld knows by name, in the order a run with no
// origin looks for one on $PATH: the most a person can do at a prompt first,
// so a Debian or Ubuntu image, which has both, gives bash and not dash. Each
// reads a terminal-less stdin as a script unless told otherwise: run with no
// arguments over pipes, each is given -i, so it prompts, and it takes the
// interrupt meant for what it is running as the prompt coming back rather than
// dying of it, which is what it would have done on a terminal.
var Shells = []string{"zsh", "fish", "bash", "ksh", "mksh", "dash", "ash", "sh"}

// Option configures a TargetsImpl at construction. There are none yet; the
// signature exists so a knob added later changes no caller.
type Option = v1.Option[*TargetsImpl]

// TargetsImpl is the default source of targets: programs on this machine's
// $PATH, run on a pseudo-terminal — or over pipes, on a machine that has none.
type TargetsImpl struct {
	// open opens a pseudo-terminal pair; see openPTY.
	open opener
	// shimless is why a program cannot have the terminal shim, "" when it can;
	// see shimReason.
	shimless func(path string) string
}

// New returns the default source of targets, configured by opts.
func New(opts ...Option) *TargetsImpl {
	return v1.Apply(&TargetsImpl{open: openPTY, shimless: shimReason}, opts...)
}

// Scheme is v1.ExecScheme and Provider is empty: this provider answers exec://
// origins with no authority — the empty one being this machine — and no
// others, which is the whole of how the attacher picks it.
func (*TargetsImpl) Scheme() v1.Scheme     { return v1.ExecScheme }
func (*TargetsImpl) Provider() v1.Provider { return "" }

// Open resolves origin's Ref — a command name, or a path to an executable —
// against this machine, and asks whether the machine can give it a terminal.
// The program runs with origin's Args, in its Dir, with its Env.
//
// Nothing is run here. What the resolution buys is the same thing docker's
// inspect buys: everything that can fail about the origin fails before the
// tunnel is created, rather than as a page that answers an error to whoever was
// handed the URL. The two failures have different levers, so they are worded
// apart — a name that resolves to nothing is the origin's fault (fix it, or
// install the program).
//
// The pty probe is a real one: it opens a pair and closes it again, because
// there is nothing to ask short of trying. A machine that has none — Windows,
// a sandbox with a minimal /dev — is not refused: the program is served over
// pipes instead, and the warning says what that costs.
func (t *TargetsImpl) Open(_ context.Context, origin v1.Origin, log v1.Logger) (attach.Target, error) {
	ref, args := origin.Ref, origin.Args
	path, err := exec.LookPath(ref)
	if err != nil {
		return nil, fmt.Errorf("%w: %q names no program this machine can run: %w", v1.ErrInvalidOrigin, ref, err)
	}

	target := &TargetImpl{ref: ref, path: path, args: args, workdir: origin.Dir, env: origin.Env, log: log, open: t.open}
	if master, slave, err := t.open(); err != nil {
		why := "no shim was asked about"
		if t.shimless != nil {
			why = t.shimless(path)
		}
		if why == "" {
			// Set up now, before the target says it has a terminal: a run
			// that found out later would already have been told.
			target.mu.Lock()
			if _, _, serr := target.shimDir(); serr != nil {
				why = "could not set up the shim: " + serr.Error()
			}
			target.mu.Unlock()
		}
		if why == "" {
			log.Warn("serving a program without a pseudo-terminal, through tunneld's stand-in for one", "program", ref, "reason", err, "cost", shimNotice)
			target.shim = true
		} else {
			log.Warn("serving a program without a terminal", "program", ref, "reason", err, "shim", why, "cost", pipesNotice)
			target.pipes = true
		}
	} else {
		_ = slave.Close()
		_ = master.Close()
	}

	log.Debug("resolved a program as an origin", "program", ref, "path", path, "args", args, "terminal", !target.pipes, "shim", target.shim)
	return target, nil
}

// TargetImpl is one program, resolved but not yet running. The process and its
// terminal are created by AttachContainer and torn down by Close, so a target
// nobody attaches to costs nothing.
type TargetImpl struct {
	ref  string
	path string
	// args is what the program is run with, in the order the origin carried
	// them — the words after it on the command line.
	args []string
	// workdir is where the program runs, "" for tunneld's own directory, and
	// env is what it has beyond what every program here has, ahead of what
	// tunneld sets to run it (a shell's marks, the shim's preload), which
	// it cannot override: the origin's Dir and Env.
	workdir string
	env     []string
	log     *slog.Logger
	// open opens its terminal, and pipes is there being none to open: the
	// program is then run over pipes, with tunneld as its line discipline.
	open  opener
	pipes bool
	// shim is rung 2: no pseudo-terminal, but a program the terminal shim can
	// reach. dir is where the shim, its terminfo and each run's page live,
	// made on the first run and removed by Close; runs numbers the pages.
	shim bool
	dir  string
	runs int

	// rc is where a shell's marks (integrated) are written, made on the first
	// run and removed by Close; marks is whether the current run's program
	// marks its commands, under mu.
	rc    string
	marks bool

	// mu guards the running process and its terminal, which exist only
	// between an attach starting and either end of it finishing. Close can
	// arrive from a different goroutine at any point in that window — a
	// shutdown, or a caller's defer — which is the whole reason for the lock.
	mu  sync.Mutex
	cmd *exec.Cmd
	// term is what closing ends the program's input: its terminal, or over
	// pipes its stdin.
	term   io.Closer
	closed bool
	// exited closes when the current run's program has exited, for End to
	// wait on. Replaced per run, under mu, beside cmd and term.
	exited chan struct{}
	// code is how the last run's program ended, under mu: see ExitCode.
	code int
}

// Name is the reference the operator typed, not the resolved path: it is what
// they will recognize in a page title and a log line.
func (a *TargetImpl) Name() string { return a.ref }

// Origin is this program's origin: the verb, no authority because the program
// runs here, and the resolved path — which is what the parser rewrote a bare
// word into, so the origin reads the same however it was typed.
//
// Not its arguments. They reached this target as a query on the origin, but a
// query is how they travel and not what a person is shown: the frame's corner
// names the program, and how it was started is in the cache file, whose key
// the arguments are part of.
func (a *TargetImpl) Origin() string { return string(v1.ExecScheme) + "://" + a.path }

// TTY is true wherever the machine has pseudo-terminals. A program run here
// is given one whether or not it would have had one, because the point of the
// origin is the terminal: a full-screen program needs one to draw at all, and
// a line-oriented one is no worse for having it. Over pipes it is false, and
// the page says so — see Notice.
func (a *TargetImpl) TTY() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.pipes
}

// Notice implements attach.Noticer: over pipes, what the page should explain
// is the machine, not a docker flag.
func (a *TargetImpl) Notice() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.shim:
		return shimNotice
	case a.pipes:
		return pipesNotice
	}
	return ""
}

// Stdin is always true, for the same reason TTY is: the page is a terminal,
// and a terminal that cannot be typed into is a log viewer.
func (a *TargetImpl) Stdin() bool { return true }

// Repeatable is true while the program is still there to run. Each attach
// starts it — AttachContainer builds the command itself — so a second one is a
// second run rather than a resumed one, which is what lets an origin outlive
// the program that was serving it.
//
// The path is checked again rather than remembered: a program uninstalled
// since the origin was resolved cannot be run, and answering yes would trade a
// terminal that says the program ended for one that fails to start it.
func (a *TargetImpl) Repeatable() bool {
	_, err := os.Stat(a.path)
	return err == nil
}

// Close ends the program and releases its terminal. It tolerates a second
// call, which it has to: Server.Close calls it unconditionally from both the
// context.AfterFunc registered in Serve and a caller's own defer.
//
// Closing the terminal is what unblocks a copy parked reading it, so this is
// also how an attach on a program that prints nothing is brought down.
func (a *TargetImpl) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.closed = true
	err := a.stop()
	if a.dir != "" {
		_ = os.RemoveAll(a.dir)
		a.dir = ""
	}
	if a.rc != "" {
		_ = os.RemoveAll(a.rc)
		a.rc = ""
	}
	return err
}

// marked is what the program is run with: a shell given no arguments marks
// its commands (integrated), anything else is as it is.
func (a *TargetImpl) marked(env []string) ([]string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rc == "" && len(a.args) == 0 && !a.closed {
		if d, err := os.MkdirTemp("", "tunneld-marks-"); err == nil {
			a.rc = d
		}
	}
	args, env, marks := integrated(a.rc, a.path, a.args, env)
	a.marks = marks
	return args, env
}

// Marks implements attach.Marker: whether the program running now was
// started marking its commands. Over pipes it never is.
func (a *TargetImpl) Marks() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.marks && !a.pipes
}

// endGrace is how long End gives a program to leave on SIGTERM before it is
// killed: long enough for a dev server to shut its workers and release its
// port, short enough that the key does not feel ignored.
const endGrace = 5 * time.Second

// End implements attach.Ender: the running program is asked to stop and, if
// it has not gone within endGrace, killed. It returns once the program has
// exited, or when ctx ends. A target with nothing running is already ended.
//
// The program's whole process group, not the child alone — see terminate. A
// dev server's workers are in that group holding the port, and the next run
// needs the port back.
func (a *TargetImpl) End(ctx context.Context) error {
	a.mu.Lock()
	cmd, exited := a.cmd, a.exited
	a.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if err := terminate(cmd.Process); err != nil {
		a.log.Debug("could not signal the program", "program", a.ref, "error", err)
	}
	select {
	case <-exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(endGrace):
	}
	a.log.Debug("program did not leave when asked; killing it", "program", a.ref)
	if err := kill(cmd.Process); err != nil {
		a.log.Debug("could not kill the program", "program", a.ref, "error", err)
	}
	select {
	case <-exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stop kills whatever is running and closes its terminal, leaving the target
// with nothing held. The caller holds mu.
//
// The process is killed rather than signalled politely: it was started for one
// viewer's terminal and there is nobody left to read what it might say on the
// way out. An already-finished process is not an error, which is the common
// case — the program exited, the copy ended, and this is the cleanup.
func (a *TargetImpl) stop() error {
	if a.term != nil {
		_ = a.term.Close()
		a.term = nil
	}
	if a.cmd != nil && a.cmd.Process != nil {
		// Without a pseudo-terminal there is no terminal whose closing hangs
		// up what the program started, so the hangup is sent: a shell's jobs
		// go with it rather than outliving the viewer who started them.
		if a.pipes || a.shim {
			_ = hangup(a.cmd.Process)
		}
		_ = a.cmd.Process.Kill()
	}
	a.cmd = nil
	return nil
}

// firstSizeWait is how long a run waits for the first size before starting
// its program at the system's default, so the program's first TIOCGWINSZ is
// already right.
const firstSizeWait = 250 * time.Millisecond

// AttachContainer runs the program on a pseudo-terminal and copies until it
// exits, the viewer leaves, or ctx is canceled. The Kubernetes-shaped name,
// uid and container arguments are ignored: this TargetImpl is one program by
// construction.
//
// There is no backlog to replay, which is the one place this departs from the
// container provider: a container has been running and printing since long
// before anybody opened the page, while a program starts here, when the attach
// does. What the terminal shows is everything it has ever printed.
//
// errw is unused. A pseudo-terminal is one stream by construction — the child's
// stdout and stderr are the same file — so there is nothing to demultiplex and
// nothing to put on a channel of its own.
func (a *TargetImpl) AttachContainer(ctx context.Context, _, _, _ string, in io.Reader, out, errw io.WriteCloser, tty bool, resize <-chan remotecommand.TerminalSize) error {
	a.mu.Lock()
	shim, pipes := a.shim, a.pipes
	a.mu.Unlock()
	if shim {
		return a.attachShim(ctx, in, out, errw, resize)
	}
	if pipes {
		return a.attachPipes(ctx, in, out, errw, resize)
	}
	// TERM is what makes a full-screen program willing to draw. The value is
	// the one the page's terminal emulator implements, and the same one the
	// frame announces to a container.
	args, env := a.marked(append(append(envutil.TerminalEnviron(), "TERM=xterm-256color"), a.env...))
	cmd := exec.CommandContext(ctx, a.path, args...)
	cmd.Env, cmd.Dir = env, a.workdir

	term, slave, err := a.open()
	if err != nil {
		return fmt.Errorf("run %s: %w", a.ref, err)
	}
	// Sized before the program starts, so its first look at its terminal is
	// the size it is drawn at, never 0×0: the first size the caller sends,
	// which a session sends as it starts the run.
	select {
	case size, ok := <-resize:
		if ok && size.Width > 0 && size.Height > 0 {
			if err := pty.Setsize(term, &pty.Winsize{Rows: size.Height, Cols: size.Width}); err != nil {
				a.log.Debug("could not size the terminal", "program", a.ref, "error", err)
			}
		}
	case <-time.After(firstSizeWait):
	case <-ctx.Done():
	}
	// Software flow control off before the program can write a byte, so
	// nobody's Ctrl-S freezes the screen for everybody else. Not fatal if it
	// fails: what is lost is a key behaving oddly, where refusing to run the
	// program at all would lose the origin.
	//
	// Never once the program has started: on macOS, a terminal whose settings
	// are written while its program is exiting with output still unread never
	// lets the program finish exiting, nor a read of the master return.
	if err := unmeter(term); err != nil {
		a.log.Debug("could not turn off flow control", "program", a.ref, "error", err)
	}
	err = startOn(cmd, slave)
	_ = slave.Close()
	if err != nil {
		_ = term.Close()
		return fmt.Errorf("run %s: %w", a.ref, err)
	}

	// Published under the lock so Close can reach them, and refused outright
	// if Close already happened: a target closed while the program was
	// starting must not leave one behind that nothing will ever kill.
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = term.Close()
		_ = cmd.Process.Kill()
		return nil
	}
	exited := make(chan struct{})
	a.cmd, a.term, a.exited = cmd, term, exited
	a.mu.Unlock()
	defer close(exited)

	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		_ = a.stop()
	}()

	// Sizes arrive until the channel closes or this attach ends, whichever
	// comes first. A zero is the page saying it does not know yet; forwarding
	// it would tell the program it has no room at all.
	//
	// Ending with the attach is the load-bearing half. The channel belongs to
	// the caller and outlives one attach, so a reader that only stopped when
	// it closed would go on taking sizes meant for whatever ran next — and a
	// size taken by a terminal that is already gone is a size the running
	// program never hears, which for a full-screen program means a pty left at
	// nothing and a screen left blank.
	//
	// Ended and waited for, not just told. Cancelling only asks: the reader
	// notices at its next select, and a select with a size ready on one arm
	// and the cancel on the other picks between them at random. The next run
	// starts the moment this returns and is told its size at once, so a
	// reader still parked here would win that coin toss often enough to blank
	// a screen on CI. Nothing is left on the channel when this returns.
	attached, done := context.WithCancel(ctx)
	stopped := make(chan struct{})
	defer func() {
		done()
		<-stopped
	}()
	go func() {
		defer close(stopped)
		for {
			var size remotecommand.TerminalSize
			select {
			case s, ok := <-resize:
				if !ok {
					return
				}
				size = s
			case <-attached.Done():
				return
			}
			if size.Width == 0 || size.Height == 0 {
				continue
			}
			// Under the lock stop closes the terminal with, and only while it
			// is still this one: a resize reads the descriptor, which a close
			// is tearing down.
			a.mu.Lock()
			if a.term == term {
				if err := pty.Setsize(term, &pty.Winsize{Rows: size.Height, Cols: size.Width}); err != nil && ctx.Err() == nil {
					a.log.Debug("could not resize program", "program", a.ref, "error", err)
				}
			}
			a.mu.Unlock()
		}
	}()

	if in != nil {
		go func() {
			// Bounded from both ends: a write parked on the terminal dies when
			// the deferred stop closes it, and a read parked on in ends when
			// the caller closes it — which ServeAttach does the moment this
			// function returns, since tearing the websocket down closes every
			// channel on it.
			_, _ = io.Copy(term, in)
		}()
	}

	// The same read every provider does, in the same place, told the same way
	// which shape to expect: tty is ServeAttach's copy of TTY, which is true
	// here by construction, so this takes the raw branch and errw stays
	// untouched. What the format is, and what counts as the stream simply
	// ending, are decided there rather than here — Linux reporting the last
	// writer's exit as EIO where the BSDs report EOF is exactly the kind of
	// difference that belongs in one place.
	err = attach.CopyOutput(out, errw, term, tty)

	// The program's own exit status is not tunneld's failure — a program that
	// ends with an error has still done exactly what it was asked to — so it
	// is reported where somebody debugging would look and nowhere else.
	a.wait(cmd)
	return err
}

// wait waits for the program and keeps how it ended for ExitCode. Its status
// is not tunneld's failure, so it is logged at debug and returned nowhere.
func (a *TargetImpl) wait(cmd *exec.Cmd) {
	err := cmd.Wait()
	if err != nil {
		a.log.Debug("program ended", "program", a.ref, "error", err)
	}
	code := 0
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
		}
	case err != nil:
		code = 1
	}
	a.mu.Lock()
	a.code = code
	a.mu.Unlock()
}

// ExitCode is how the last run's program ended: its status, 128 plus the
// signal that ended it, or 1 when it could not be waited for.
func (a *TargetImpl) ExitCode() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.code
}
