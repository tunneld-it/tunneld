// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package display puts a public address in front of a person, and decides
// which way to do that: a browser tab, or the console the run was started from.
//
// Named for the job rather than for one of its two answers. It launched a
// browser and nothing else once, which is where the old name came from; a
// console is the other way of showing somebody their tunnel, and picking
// between them is the whole point of this package.
//
// Its own subpackage because pkg/browser is a world the root has no reason to
// see.
package display

import (
	"context"
	_ "embed"
	"io"
	"os"
	"runtime"

	pkgbrowser "github.com/pkg/browser"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/console"
	"rsc.io/qr"
)

// Display puts the tunnel in front of a person: it opens the tunnel's address
// once the edge serves it, or draws it as a QR code.
//
// Open is told what the run is doing, in the options it
// takes, and decides for itself whether that means a browser — there is no
// "should I" for a caller to answer, and no second place where opening one is
// decided.
type Display interface {
	Open(ctx context.Context, log v1.Logger, opts ...Option)
	QR(addr string) ([]string, error)
}

// Option configures a DisplayImpl at construction.
type Option = v1.Option[*DisplayImpl]

// DisplayImpl is the default display: whatever browser the host has, launched
// as-is. Its launcher is seeded
// by New; a bare DisplayImpl{} has none and is not a supported construction.
type DisplayImpl struct {
	launch func(string) error

	// What follows is one run's, set by the options below and read by Open.
	// Everything else Open needs is knowledge about this machine, which is
	// this package's own — these are the facts it cannot see for itself.
	//
	// addr is the page to put in front of them, the default origin's.
	addr string
	// screen is the console this run was started from, already able to show
	// the terminal being served, and nil when there is no such console.
	// Non-nil is the whole of "already in front of them": Open hands it over
	// instead of launching, because putting the tunnel in front of a person
	// is this package's job and a console is the other way of doing it.
	//
	// It is not a preference. The terminal is on a screen they are looking
	// at, and a tab on top of it is a second copy competing for the same
	// keystrokes, so it outranks even a caller who insisted.
	screen console.Screen
	// forced is a caller who has already decided, and nil when nobody wrote
	// one. It outranks everything except screen.
	forced *bool
	// interactive is whether anybody is there to look, which IsInteractive
	// answers and WithInteractive carries in.
	interactive bool
	// stderr is where a failed launch is reported, and where pkg/browser's
	// own child output is pointed before it can write a word.
	stderr io.Writer
}

// New returns a DisplayImpl that launches the host's browser, then configured
// by opts.
func New(opts ...Option) *DisplayImpl {
	b := v1.Apply(&DisplayImpl{}, WithLaunch(pkgbrowser.OpenURL))
	return v1.Apply(b, opts...)
}

// WithLaunch replaces the browser launcher, so a test can observe the call
// without a window appearing on whoever is running it.
func WithLaunch(launch func(string) error) Option {
	return func(b *DisplayImpl) { b.launch = launch }
}

// WithAddr sets the page Open puts in front of a person.
func WithAddr(addr string) Option {
	return func(b *DisplayImpl) { b.addr = addr }
}

// WithScreen sets the console this run was started from, when there is one.
// Open hands it over in place of launching a tab. Nil is a run with no
// console, which is the ordinary case.
//
// The type is v1alpha1/console's rather than one declared here, because two
// identical interfaces is one too many and this is the package that has to
// choose between them: a tab and a console are the two ways of doing the one
// thing, so the package doing the choosing is the one that names the other.
func WithScreen(screen console.Screen) Option {
	return func(b *DisplayImpl) { b.screen = screen }
}

// WithForced settles the decision rather than leaving it to be worked out. Nil
// is nobody having decided, which is the ordinary case.
func WithForced(open *bool) Option {
	return func(b *DisplayImpl) { b.forced = open }
}

// IsInteractive reports whether anybody is there to look at what this run
// puts on a screen: whether any of the command's own streams is a terminal.
//
// One test for four environments — a pipeline, a service manager, a CI step
// and a container all arrive with none of their three on a terminal, and a
// person at a shell keeps at least one of the three however they redirect the
// others.
//
// The command's own streams and not this process's, because an embedding
// program redirects them, and that is exactly the case where nobody is
// watching. Exported because it is a question worth asking outside this
// package too, and because a caller reading the answer off a name is better
// than one spelling the same three checks out again.
func IsInteractive(streams console.Streams) bool {
	return console.IsTerminal(streams.InOrStdin()) ||
		console.IsTerminal(streams.OutOrStdout()) ||
		console.IsTerminal(streams.ErrOrStderr())
}

// WithInteractive says whether anybody is there to look — see IsInteractive,
// which is where a caller gets the answer.
func WithInteractive(interactive bool) Option {
	return func(b *DisplayImpl) { b.interactive = interactive }
}

// WithStderr sets where a failed launch is reported and where pkg/browser's
// child output is pointed. Unset, both go to the process's own stderr.
func WithStderr(stderr io.Writer) Option {
	return func(b *DisplayImpl) { b.stderr = stderr }
}

// QR is addr as a QR code for a phone, in lines of text: the third way to put
// the tunnel in front of a person, beside a tab and the console, and the one
// the caller prints, when it chooses, since only it knows where the run's
// human output stands.
//
// qr.M, where the frame draws qr.L. The frame's code goes from a screen
// straight into a camera; this one is text, and text gets passed on first
// (pasted into a message, copied into a reply by a model), where a cell can
// come out wrong, and the code has to absorb what does. M recovers about 15%
// of the code where L recovers 7%, and costs nothing for an address of 34 to
// 37 characters: those are version 3 at either level, 37
// cells by 19 rows. Measured with jsQR on a 36-character address, 300 copies
// with cells changed at random: with ten changed, L read 29% and M 49%; with
// sixteen, L read 1% and M 34%.
func (*DisplayImpl) QR(addr string) ([]string, error) {
	return attach.QRLines(addr, qr.M)
}

// Open launches a browser on addr. It does not wait, and the context is
// accepted only because the contract carries one.
//
// Waiting for the edge to serve addr is no longer this package's job. It used
// to probe over HTTP, which asked the right question from the wrong place: the
// tunnel's own event stream already knows when the edge has accepted a
// connection, so the tunnel's Ready holds that answer and the caller waits
// there before calling this. What is left is the launch, and the two promises
// around it.
//
// A failure goes to the debug log and nowhere else: the tunnel is up and
// serving either way, and a headless host — a server, a container, CI — is a
// normal place to run this, not a broken one. A warning on stderr told those
// runs, every time, about a thing they were never going to do. Reachable is
// what keeps the attempt from being made where it was never going to work, and
// --log-level=debug is where to look when a browser was wanted and none
// appeared — including the reason nobody tried.
//
// pkg/browser wires the spawned process's output to its package-level Stdout,
// which defaults to os.Stdout — the stream a running tunnel keeps for its
// addresses. Both are pointed at stderr before the child can write a word.
// They are package globals, so this is process-wide; tunneld owns its process,
// and an embedding program gets the same guarantee it wants anyway.
// forwarded reports whether a display is reachable by name rather than by
// assumption: the variables an X or Wayland session sets, and that ssh -X sets
// on the far end.
func forwarded() bool {
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func (b *DisplayImpl) Open(ctx context.Context, log v1.Logger, opts ...Option) {
	// One run's facts, applied here rather than at construction: a browser is
	// seeded once and opened once per run, and what it is opening is a thing
	// only that run knows.
	v1.Apply(b, opts...)

	// Whether anybody is there to look at it, worked out rather than asked
	// about. There is no flag behind this and no environment variable either:
	// every environment without a browser — a pipeline, a service manager, a
	// CI step, a container — used to have to say so one variable at a time,
	// while the run already knew.
	//
	// Every branch says on the log why it went the way it did, because a
	// decision nobody typed is the one somebody will want explained. Decided
	// here rather than at the call site so there is one answer and not one
	// per caller, and so the attempt is never made where it was never going
	// to work — pkg/browser reports that by failing, which is a line in the
	// log about a thing that was never going to happen.
	switch {
	case b.screen != nil:
		log.Debug("not opening a browser", "reason", "the console is showing this terminal instead")
		b.screen.Show(ctx, log)
		return
	case b.forced != nil:
		log.Debug("browser decided by the caller", "open", *b.forced)
		if !*b.forced {
			return
		}
	// Nobody is watching.
	case !b.interactive:
		log.Debug("not opening a browser", "reason", "no terminal on any of the command's streams")
		return
	// A runner that allocates a tty is still a runner. Nearly every one of
	// them sets this, and none of them has anybody watching.
	case os.Getenv("CI") != "" && os.Getenv("CI") != "false" && os.Getenv("CI") != "0":
		log.Debug("not opening a browser", "reason", "$CI is set")
		return
	// The terminal is here and the machine is there, so its browser would
	// open where nobody is sitting. A forwarded display is the exception and
	// says so by name — not the platform's assumption that a desktop exists,
	// which is the thing that is wrong over ssh.
	case os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "":
		if !forwarded() {
			log.Debug("not opening a browser", "reason", "an ssh session with no display to open on")
			return
		}
		log.Debug("opening a browser", "reason", "an ssh session with a forwarded display")
	// macOS and Windows have somewhere to put a window by construction —
	// neither has a headless spelling that also has a terminal open — so the
	// question is only ever really asked of the platforms where a display is
	// a thing that may or may not be running.
	case runtime.GOOS != "darwin" && runtime.GOOS != "windows" && !forwarded():
		log.Debug("not opening a browser", "reason", "no display to open on")
		return
	default:
		log.Debug("opening a browser", "reason", "a terminal with a display")
	}

	if b.stderr != nil {
		pkgbrowser.Stdout, pkgbrowser.Stderr = b.stderr, b.stderr
	}
	if err := b.launch(b.addr); err != nil {
		log.Debug("could not open a browser", "url", b.addr, "error", err)
	}
}
