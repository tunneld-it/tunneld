// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package display

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/creack/pty"
	pkgbrowser "github.com/pkg/browser"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/console"
)

// discard is the logger every test hands to Open: nothing under test asserts
// on log output, so it stays quiet.
var discard = slog.New(slog.DiscardHandler)

// TestIsInteractive covers the one question a run answers for itself: is any
// of what it was given a terminal. A pty for yes, since nothing else says so,
// and pipes for no — which is a pipeline, a service manager, a CI step and a
// container all at once.
func TestIsInteractive(t *testing.T) {
	if !IsInteractive(onATerminal(t)) {
		t.Error("IsInteractive() = false for a terminal, want true")
	}
	if IsInteractive(inAPipe{}) {
		t.Error("IsInteractive() = true for pipes, want false — nobody is watching")
	}
}

// inAPipe is a run with nothing on a terminal.
type inAPipe struct{}

func (inAPipe) InOrStdin() io.Reader   { return strings.NewReader("") }
func (inAPipe) OutOrStdout() io.Writer { return io.Discard }
func (inAPipe) ErrOrStderr() io.Writer { return io.Discard }

// TestOpenDecides covers the browser decision, which has no flag and no
// variable behind it any more. Each row is somewhere somebody actually runs,
// and the answer is the one they would give without being asked.
//
// Driven through Open with a launcher that records rather than launches, since
// what is under test is whether the attempt is made at all. Every variable it
// reads is set explicitly, the ones a runner sets for itself included: this
// suite runs under $CI, which is one of the signals.
func TestOpenDecides(t *testing.T) {
	const ssh = "10.0.0.1 51234 10.0.0.2 22"
	// watched and drawing are the two shapes a row starts from. The terminal
	// they name is a real pty, because that is what WithInteractive asks the
	// streams about and a buffer can never answer yes.
	watched := func(t *testing.T) []Option { return []Option{WithInteractive(IsInteractive(onATerminal(t)))} }
	drawing := func(t *testing.T) []Option { return append(watched(t), WithScreen(stillScreen{})) }
	pipe := func(*testing.T) []Option { return nil }
	for _, tc := range []struct {
		name string
		when func(*testing.T) []Option
		env  map[string]string
		want bool
	}{
		{"a desktop session", watched, map[string]string{"DISPLAY": ":0"}, true},
		{"a wayland session", watched, map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, true},
		{"nothing is watching a pipe", pipe, map[string]string{"DISPLAY": ":0"}, false},
		{"a runner", watched, map[string]string{"DISPLAY": ":0", "CI": "true"}, false},
		{"CI set to a falsehood is not a runner", watched, map[string]string{"DISPLAY": ":0", "CI": "false"}, true},
		{"ssh with nothing forwarded", watched, map[string]string{"SSH_CONNECTION": ssh}, false},
		{"ssh by its tty alone", watched, map[string]string{"SSH_TTY": "/dev/pts/0"}, false},
		{"ssh -X", watched, map[string]string{"SSH_CONNECTION": ssh, "DISPLAY": "localhost:10.0"}, true},
		// $CI is asked before ssh, because a runner reached over ssh is still
		// a runner and the display it forwarded is still nobody's.
		{"a runner reached over ssh", watched, map[string]string{"SSH_CONNECTION": ssh, "DISPLAY": "localhost:10.0", "CI": "true"}, false},
		// The console is already showing it, which outranks every signal
		// below and the caller's own instruction above.
		{"a console already showing it", drawing, map[string]string{"DISPLAY": ":0"}, false},
		{"a caller who insists cannot beat that", forced(drawing, true), map[string]string{"DISPLAY": ":0"}, false},
		// The caller beats everything the machine has to say.
		{"a caller who declines", forced(watched, false), map[string]string{"DISPLAY": ":0"}, false},
		{"a caller who insists over a pipe", forced(pipe, true), map[string]string{"CI": "true"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"CI", "SSH_CONNECTION", "SSH_TTY", "DISPLAY", "WAYLAND_DISPLAY"} {
				t.Setenv(name, tc.env[name])
			}
			var launched []string
			b := New(WithLaunch(func(addr string) error {
				launched = append(launched, addr)
				return nil
			}))
			b.Open(t.Context(), discard, append([]Option{WithAddr("https://foo.tunneld.domain/")}, tc.when(t)...)...)
			if got := len(launched) > 0; got != tc.want {
				t.Errorf("launched %q, want a browser: %v", launched, tc.want)
			}
		})
	}
}

// forced is a row's options with a caller's own answer appended, which reads
// better in a table than an append inside a composite literal.
func forced(base func(*testing.T) []Option, open bool) func(*testing.T) []Option {
	return func(t *testing.T) []Option { return append(base(t), WithForced(&open)) }
}

// onATerminal is a run whose output goes somewhere a person can see, which is
// what IsInteractive asks the streams about — a real pty, since nothing else
// answers yes.
func onATerminal(t *testing.T) console.Streams {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty to be a terminal on: %v", err)
	}
	t.Cleanup(func() { tty.Close(); ptmx.Close() })
	return streams{tty}
}

type streams struct{ tty *os.File }

func (s streams) InOrStdin() io.Reader   { return s.tty }
func (s streams) OutOrStdout() io.Writer { return s.tty }
func (s streams) ErrOrStderr() io.Writer { return s.tty }

// stillScreen is a console that shows nothing. The rows using it are about
// what a console being there means, not about what it shows.
type stillScreen struct{}

func (stillScreen) Show(context.Context, v1.Logger) {}

// ptr is a *bool for a literal, which When.Forced needs and Go has no spelling
// for inline.
func ptr(b bool) *bool { return &b }

// TestOpen pins the launch and the two promises around it: it never writes to
// stdout, and it never raises its voice above a debug line when it fails.
//
// The wait that used to stand in front of it is the tunnel's own Ready now —
// libtunnel fires it once the edge has accepted the route, which an HTTP
// probe from here could only guess at.
func TestOpen(t *testing.T) {
	// opens the address and leaves stdout alone: the spawned process
	// inherits writers from pkg/browser's package globals, which default to
	// os.Stdout, and that stream carries a running tunnel's addresses.
	t.Run("opens the address and leaves stdout alone", func(t *testing.T) {
		var opened string
		o := New(WithLaunch(func(addr string) error {
			opened = addr
			return nil
		}))

		var stderr bytes.Buffer
		o.Open(t.Context(), slog.New(slog.DiscardHandler), WithAddr("https://striped-worm.tunneld.domain/"), WithForced(ptr(true)), WithStderr(&stderr))

		if want := "https://striped-worm.tunneld.domain/"; opened != want {
			t.Errorf("opened %q, want %q", opened, want)
		}
		if pkgbrowser.Stdout != io.Writer(&stderr) {
			t.Error("browser.Stdout was left pointing elsewhere, want the stderr writer")
		}
		if pkgbrowser.Stderr != io.Writer(&stderr) {
			t.Error("browser.Stderr was left pointing elsewhere, want the stderr writer")
		}
	})

	// asks the address nothing: the wait is the tunnel's Ready, and an Open
	// that still reached for the network would wait twice for one answer.
	t.Run("reaches for the network not at all", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusBadGateway) // the edge, not the origin
		}))
		defer srv.Close()

		o := New(WithLaunch(func(string) error { return nil }))
		o.Open(t.Context(), slog.New(slog.DiscardHandler), WithAddr(srv.URL), WithForced(ptr(true)), WithStderr(io.Discard))

		if got := requests.Load(); got != 0 {
			t.Errorf("made %d requests to the address, want none", got)
		}
	})

	// a dead context still launches: Open does not wait, so there is nothing
	// for a cancellation to cut short, and refusing to launch would only
	// withhold a page from somebody whose tunnel is up.
	t.Run("a cancelled context still launches", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		var launched bool
		o := New(WithLaunch(func(string) error {
			launched = true
			return nil
		}))
		o.Open(ctx, slog.New(slog.DiscardHandler), WithAddr("https://striped-worm.tunneld.domain/"), WithForced(ptr(true)), WithStderr(io.Discard))

		if !launched {
			t.Error("a cancelled context stopped the launch, want it to open anyway")
		}
	})

	// a failure to open is a debug line, not an error: the tunnel is up and
	// serving either way, and a headless host is a normal place to run this,
	// not a broken one. It must still be there for somebody debugging a
	// browser that did not appear.
	t.Run("a failure is quiet outside the debug log", func(t *testing.T) {
		o := New(WithLaunch(func(string) error { return errors.New("no browser here") }))
		// Forced, so the decision above cannot be what keeps it quiet: the
		// launch has to be attempted for its failure to be the thing tested.
		anyway := []Option{WithAddr("https://striped-worm.tunneld.domain/"), WithForced(ptr(true))}

		var quiet bytes.Buffer
		o.Open(t.Context(), slog.New(slog.NewTextHandler(&quiet, &slog.HandlerOptions{Level: slog.LevelWarn})), anyway...)
		if quiet.Len() != 0 {
			t.Errorf("log = %q, want nothing at warn level", quiet.String())
		}

		var logged bytes.Buffer
		o.Open(t.Context(), slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})), anyway...)
		if !strings.Contains(logged.String(), "could not open a browser") {
			t.Errorf("log = %q, want the failure in the debug log", logged.String())
		}
	})
}
