// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package pid is how a run is found and handed back from outside it.
//
// Two things. A run registers itself as <key>.pid beside its cached token, a
// file it holds open and locked for as long as it runs, which is what -l and
// -k (Runs, Stop) find every run by. And a run -d detached tells it, once its
// addresses are out, that it can hand the console back: it moves its stdout and stderr off the caller's — to the run's log
// file, which v1alpha1/logs keeps — and signals its parent.
package pid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
)

// errLocked is what lock returns when another process holds the lock.
var errLocked = errors.New("locked by another process")

// Pid is how a run is found and handed back from outside it: by -l, -k and
// -d.
//
// Register marks the run as running, for -l to find and -k to end,
// until release is called, and refuses with v1.ErrRunning when the same run
// is already going. Detach, once the addresses are out, hands the run
// back from a launcher waiting on it — pointing its stdout and stderr at out,
// or nowhere when out is nil, and telling the launcher — and reports whether
// one was waiting. Launched is whether one is waiting, before Detach.
// HandedOff is whether a hand-off left this run behind on the command's
// terminal, Orphaned is ctx ended once that command is gone, and Release lets
// go of the terminal (see the package's Release). Runs is every run
// registered, for -l and for handing a run back.
type Pid interface {
	Register(origins v1.Origins, log v1.Logger) (release func(), err error)
	Detach(out *os.File, log v1.Logger) bool
	Launched() bool
	HandedOff() bool
	Orphaned(ctx context.Context) context.Context
	Release(out *os.File) (*os.File, error)
	Runs() ([]Run, error)
}

// Option configures a PidImpl at construction.
type Option = v1.Option[*PidImpl]

// PidImpl is the default: files in the user's cache directory, and a parent
// to signal when v1.NotifyPidEnv names it.
type PidImpl struct {
	// dir is where the files go. Empty means this machine has no cache
	// directory, and nothing is registered or logged.
	dir string

	// parent is the launcher waiting on this run, or 0 for none.
	parent int

	// handedFrom is the command a hand-off left this run behind for, still
	// its parent, or 0 for none.
	handedFrom int

	// statusPipe is the pipe that launcher reads a refusal's status from, or
	// nil.
	statusPipe *os.File
}

// New returns a PidImpl configured by opts, pointed at the user's cache
// directory. It reads v1.NotifyPidEnv, v1.StatusFdEnv and the hand-off's
// variable once and takes them out of the environment, so no program an
// origin starts inherits them. The status pipe is taken only from a launcher
// NotifyPidEnv names: a descriptor number from anywhere else could be one
// this process opened itself.
func New(opts ...Option) *PidImpl {
	p := &PidImpl{parent: Parent(os.Getenv(v1.NotifyPidEnv), os.Getppid())}
	if p.parent != 0 {
		p.statusPipe = StatusPipe(os.Getenv(v1.StatusFdEnv))
	}
	os.Unsetenv(v1.NotifyPidEnv)
	os.Unsetenv(v1.StatusFdEnv)
	p.handedFrom = handedFrom()
	p.dir = cacheutil.Dir()
	return v1.Apply(p, opts...)
}

// WithDir replaces the directory the files go in — a temporary directory in a
// test. Empty turns registering and logging off.
func WithDir(dir string) Option {
	return func(p *PidImpl) { p.dir = dir }
}

// WithParent replaces the launcher to signal, which New reads from the
// environment. 0 is none.
func WithParent(pid int) Option {
	return func(p *PidImpl) { p.parent = pid }
}

// WithHandedFrom replaces the command a hand-off left this run behind for,
// which New reads from the environment. 0 is none.
func WithHandedFrom(pid int) Option {
	return func(p *PidImpl) { p.handedFrom = pid }
}

// WithStatusPipe replaces the pipe Register writes a refusal's status to, which New
// reads from the environment. nil is none.
func WithStatusPipe(f *os.File) Option {
	return func(p *PidImpl) { p.statusPipe = f }
}

// StatusPipe is the launcher's status pipe, or nil: the descriptor value names,
// when it is a pipe or a socket this process has open, above stderr. It is
// made close-on-exec, so no program an origin starts holds the launcher's
// pipe open.
func StatusPipe(value string) *os.File {
	fd, err := strconv.Atoi(value)
	if err != nil || fd <= 2 {
		return nil
	}
	return pipe(fd)
}

// Parent is the pid to signal once the addresses are out, or 0 for none: the
// value of v1.NotifyPidEnv, when it names this process's own parent.
// Anything else — unset, not a number, or some other process — is no, since
// SIGUSR2 ends a process that did not ask for it, and whatever started a run
// is not always a launcher.
func Parent(value string, ppid int) int {
	pid, err := strconv.Atoi(value)
	if err != nil || pid <= 1 || pid != ppid {
		return 0
	}
	return pid
}

func (p *PidImpl) file(origins v1.Origins, ext string) string {
	if p.dir == "" || origins == nil {
		return ""
	}
	return filepath.Join(p.dir, origins.Key()+ext)
}

// Register marks this run as running, as <key>.pid: the file names the pid,
// and this process holds it open, and locked, until release is called, which
// removes it and closes it. -k ends the run holding each one's lock with
// SIGINT.
//
// Held open is the fingerprint. A pid on its own names whatever the system has
// since handed that number to; a file a process holds open is closed by the
// kernel however the process ends, kill -9 included, so a process holding one
// of these is a live run and nothing else can be. -k asks which processes hold
// the file rather than trusting what it says. Go opens files close-on-exec, so
// a program an origin starts does not inherit it.
//
// Locked is what keeps it one run to a file. The same run started again — the
// same directory, origins and arguments, so the same key — finds the lock
// taken and is refused with an ExitError of v1.RunningCode wrapping
// v1.ErrRunning, naming the pid it read, before it
// creates anything: two of them would answer on one hostname, and one could end
// and take the registration of the other with it. The lock is released by the
// kernel as the file is closed, however that happens, so a run that died
// leaves nothing to refuse the next. The file is opened without truncating and
// only written once the lock is held, so a refused run never erases the pid
// of the one it was refused for.
//
// A run that cannot register for any other reason still runs: the file is how
// another command finds it, not something the tunnel needs. The failure is
// logged and release is then a no-op.
//
// With a launcher's status pipe, a refusal writes its status there, and the
// pipe is closed on the way out whatever happened: the launcher reads to the
// end, and a detached run holds nothing of its.
func (p *PidImpl) Register(origins v1.Origins, log v1.Logger) (release func(), err error) {
	defer p.closeStatusPipe()
	release = func() {}
	path := p.file(origins, ".pid")
	if path == "" {
		return release, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		log.Warn("not registering this run", "error", err)
		return release, nil
	}
	// Twice at most: the run that held the file can remove it between this
	// opening it and locking it, and then what is locked is a file nobody can
	// find. Once more opens the one that is there now.
	for range 2 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			log.Warn("not registering this run", "error", err)
			return release, nil
		}
		if err := lock(f); err != nil {
			f.Close()
			if errors.Is(err, errLocked) {
				body, _ := os.ReadFile(path)
				holder := strings.TrimSpace(string(body))
				if p.statusPipe != nil {
					if pid, err := strconv.Atoi(holder); err == nil {
						p.refused(origins, pid)
					}
				}
				return nil, v1.ExitError{Code: v1.RunningCode, Err: fmt.Errorf("%w as pid %s", v1.ErrRunning, holder)}
			}
			log.Warn("not registering this run", "error", err)
			return release, nil
		}
		if !same(f, path) {
			f.Close()
			continue
		}
		pid := strconv.Itoa(os.Getpid()) + "\n"
		if err := f.Truncate(0); err == nil {
			_, err = f.WriteAt([]byte(pid), 0)
		}
		if err != nil {
			log.Warn("not registering this run", "error", err)
			os.Remove(path)
			f.Close()
			return release, nil
		}
		log.Debug("registered this run", "path", path)
		return func() {
			// Removed while still locked where the system allows it, so no
			// other run can have registered in between. Windows will not
			// delete a file this process holds open, so there it goes after
			// the close — and only if it still names this run, since by then
			// another may have taken it.
			if os.Remove(path) != nil {
				f.Close()
				if body, err := os.ReadFile(path); err == nil && string(body) == pid {
					os.Remove(path)
				}
				return
			}
			f.Close()
		}, nil
	}
	log.Warn("not registering this run: its file kept changing underneath it", "path", path)
	return release, nil
}

// Launched implements Pid.
func (p *PidImpl) Launched() bool { return p.parent != 0 }

// Status is what a refused run tells the launcher: the pid of the run holding
// the lock, and the paths of that run's settings and log, those that exist.
type Status struct {
	Pid int    `json:"pid"`
	Env string `json:"env,omitempty"`
	Log string `json:"log,omitempty"`
}

// refused writes the status of a run refused for pid to the status pipe, as a
// line of JSON.
func (p *PidImpl) refused(origins v1.Origins, pid int) {
	s := Status{Pid: pid}
	if path := p.file(origins, ".env"); exists(path) {
		s.Env = path
	}
	if path := p.file(origins, ".log"); exists(path) {
		s.Log = path
	}
	_ = json.NewEncoder(p.statusPipe).Encode(s)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// closeStatusPipe closes the status pipe, once.
func (p *PidImpl) closeStatusPipe() {
	if p.statusPipe != nil {
		p.statusPipe.Close()
		p.statusPipe = nil
	}
}

// same reports whether path still names the file f has open.
func same(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	named, err := os.Stat(path)
	return err == nil && os.SameFile(held, named)
}

// Detach hands a run back from the launcher waiting on it, and reports
// whether there was one. The addresses and the banner have gone to the
// launcher's streams, which are the caller's; from here stdout and stderr go
// to out — the run's log file, which is not this package's to open or close —
// or nowhere when out is nil. They are moved and then the launcher is
// signalled, in that order, so that once it exits nothing here holds a stream
// of the caller's: `$(tunneld -d …)` returns, and nothing lands on a prompt
// later.
//
// A run that cannot move its streams still signals: the launcher exits either
// way, and the caller's streams stay held until the run ends, which is logged.
//
// Once only. The launcher exits on the signal, so a second Detach — a run
// whose tunnel was replaced comes up again — has nobody to hand back to, and a
// pid signalled again may belong to another process by then: SIGUSR2 ends one
// that has not asked for it.
func (p *PidImpl) Detach(out *os.File, log v1.Logger) bool {
	if p.parent == 0 {
		return false
	}
	if was, err := Release(out); err != nil {
		log.Warn("cannot let go of the caller's streams", "error", err)
	} else {
		_ = was.Close()
	}
	if err := notify(p.parent); err != nil {
		log.Warn("cannot tell the launcher this run is up", "pid", p.parent, "error", err)
	}
	p.parent = 0
	return true
}

// Release implements Pid with the package's Release.
func (p *PidImpl) Release(out *os.File) (*os.File, error) { return Release(out) }

// Release points this process's stdout and stderr at out, the run's log, or
// at /dev/null without one: a run whose streams are no longer its own, a
// detached one's or one a hand-off left behind on the command's terminal. It
// answers the stderr it let go of, still open, for a last word on it.
func Release(out *os.File) (*os.File, error) {
	if out == nil {
		f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		out = f
	}
	was, err := dupStderr()
	if err != nil {
		return nil, err
	}
	if err := redirect(out); err != nil {
		_ = was.Close()
		return nil, err
	}
	return was, nil
}
