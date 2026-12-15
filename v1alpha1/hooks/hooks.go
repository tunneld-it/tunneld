// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package hooks is tunneld's side of a microVM's hooks, on a listener of its
// own: HooksService, running commands, reading their output, and reading and
// writing files, as gRPC (Connect), for the VM's caller; and the provider's
// lifecycle hooks, answered by the scripts in hooks.d. The router's listener, which the
// tunnel reaches, never serves them.
package hooks

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
)

// Hooks serves HooksService and the lifecycle hooks on its listener until ctx ends,
// answering where it listens once it does; and starts the run with the start
// handed to Handle: at once for hooks never served, on the provider's run
// hook for hooks that are.
//
// New binds v1.HooksAddrEnv's address, or takes WithListener's in its place;
// with neither, Serve serves nothing. Bound from the start, a connection made
// before Serve waits in the listener's queue, answered once Serve serves,
// rather than refused; a bind that failed is Serve's error. Close lets go of
// a listener not yet served, for a process that hands the run to another.
//
// Hold, before Serve, sends the hooks' own lines (each hook's and the
// listener's to log, its scripts' output to out) in place of where New's
// options sent them; Exec's records stay where they were.
//
// Handler is HooksService alone, at v1.ControlPath plus its own path, for
// another listener to serve: the router's, behind the tunnel's secret. The
// lifecycle hooks are never on it.
type Hooks interface {
	Serve(ctx context.Context) (net.Addr, error)
	Handle(ctx context.Context, start Start)
	Close() error
	Hold(log v1.Logger, out io.Writer)
	Handler() http.Handler
}

// Start starts a run's tunnel, with env set before its first create request (a run
// payload's env); nil for none.
type Start func(ctx context.Context, env map[string]string) error

// Option configures a HooksImpl at construction.
type Option = v1.Option[*HooksImpl]

// HooksImpl is the default: commands run on this machine, their records
// kept in tunneld's run directory and logged to stderr.
type HooksImpl struct {
	hooksv1connect.UnimplementedHooksServiceHandler

	// dir is where exec/<cmd_id>.jsonl go: tunneld's run directory.
	dir string
	// out is where every record is logged as well: stderr, the VM's log,
	// beside tunneld's own lines, leaving stdout to a run's addresses.
	out   io.Writer
	outMu sync.Mutex
	// lines is where the scripts' output goes, out when nil.
	lines io.Writer
	log   v1.Logger
	// grace is how long a command a hang-up ended has between SIGTERM and
	// SIGKILL, and a script its hook's limit or a closed request ended.
	grace time.Duration

	// hooksDir holds the scripts answering a lifecycle hook.
	hooksDir string
	// paths are the options' lifecycle paths, and served every one settled
	// by configure, LifecyclePaths' first.
	paths, served []string
	// timeouts are the options' limits, and limits every hook's settled
	// by configure, each by its variable's name: SUSPEND.
	timeouts, limits map[string]time.Duration
	// life holds the lifecycle hook being answered: one at a time.
	life chan struct{}
	// serving is set by Serve. driven is the live run's start, from Handle,
	// nil once that run has ended; handled is closed by the first Handle, for
	// a run hook that comes before it.
	serving    bool
	drivenMu   sync.Mutex
	driven     *Start
	handled    chan struct{}
	handleOnce sync.Once
	// listener is where the hooks are served, for Serve to take: nil for
	// nowhere, or for a bind that failed, listenErr why.
	listener  net.Listener
	listenErr error
	// srv is the server Serve started, for Close to shut down.
	srv *http.Server
}

var _ Hooks = (*HooksImpl)(nil)

// New returns a HooksImpl configured by opts: records in tunneld's run
// directory and on stderr, a log that discards, and its address, when it has
// one, bound.
func New(opts ...Option) *HooksImpl {
	var l net.Listener
	var err error
	if addr := os.Getenv(v1.HooksAddrEnv); addr != "" {
		l, err = net.Listen(network(addr), addr)
	}
	return v1.Apply(&HooksImpl{
		dir:       cacheutil.Dir(),
		out:       os.Stderr,
		log:       slog.New(slog.DiscardHandler),
		grace:     5 * time.Second,
		life:      make(chan struct{}, 1),
		handled:   make(chan struct{}),
		listener:  l,
		listenErr: err,
	}, opts...)
}

// WithListener is where the hooks are served, in place of v1.HooksAddrEnv's
// address, which it closes.
func WithListener(l net.Listener) Option {
	return func(h *HooksImpl) {
		if h.listener != nil {
			_ = h.listener.Close()
		}
		h.listener, h.listenErr = l, nil
	}
}

// Hold implements Hooks.
func (h *HooksImpl) Hold(log v1.Logger, out io.Writer) {
	h.outMu.Lock()
	defer h.outMu.Unlock()
	h.log, h.lines = log, out
}

// Close implements Hooks: the listener, before Serve; after, the server,
// once the requests it is answering have been answered, for at most
// closeGrace.
func (h *HooksImpl) Close() error {
	if h.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), closeGrace)
		defer cancel()
		return h.srv.Shutdown(ctx)
	}
	if h.listener == nil {
		return nil
	}
	l := h.listener
	h.listener = nil
	return l.Close()
}

// WithDir replaces the directory exec/<cmd_id>.jsonl go in.
func WithDir(dir string) Option { return func(h *HooksImpl) { h.dir = dir } }

// WithRecordsTo replaces where every record is logged as well.
func WithRecordsTo(w io.Writer) Option { return func(h *HooksImpl) { h.out = w } }

// WithLog sets where the server's own lines go.
func WithLog(log v1.Logger) Option { return func(h *HooksImpl) { h.log = log } }

// Serve implements Hooks, nothing and a nil address with no listener:
// HooksService at v1.ControlPath plus its own path,
// /_tunneld/tunneld.hooks.v1.HooksService/<Method>, and the lifecycle hooks
// at each of LifecyclePaths and any other lifecycle path, over HTTP/1.1 and over HTTP/2 without TLS, which Exec's
// two-way stream needs; any other path is a 404. A lifecycle path or a
// hook's timeout variable that won't parse is refused before anything
// listens. Nothing but the listener guards it: what reaches it, a token on
// the provider's endpoint, a host-only tap, is the gate. It returns once listening.
//
// An IPv4 host, 0.0.0.0 included, listens on IPv4 alone; any other, or none,
// as Go listens for "tcp", both where it can. Every connection and every
// request is logged at debug as it arrives, before anything answers it.
func (h *HooksImpl) Serve(ctx context.Context) (net.Addr, error) {
	if h.listenErr != nil {
		return nil, fmt.Errorf("hooks: %w", h.listenErr)
	}
	if h.listener == nil {
		return nil, nil
	}
	if err := h.configure(); err != nil {
		return nil, fmt.Errorf("hooks: %w", err)
	}
	l := h.listener
	h.listener = nil
	mux := http.NewServeMux()
	mux.Handle(ServicePath, h.Handler())
	for _, p := range h.served {
		mux.HandleFunc(p+"{hook}", h.lifecycle)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.log.Debug("hooks request", "method", r.Method, "path", r.URL.Path, "remote", r.RemoteAddr, "proto", r.Proto)
			mux.ServeHTTP(w, r)
		}),
		ConnState: func(c net.Conn, state http.ConnState) {
			if state == http.StateNew {
				h.log.Debug("hooks connection", "remote", c.RemoteAddr().String())
			}
		},
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(h.log.Handler(), slog.LevelDebug),
	}
	h.serving, h.srv = true, srv
	// Gracefully, as Close does: a run hook still being answered when the run
	// ends is answered with why.
	context.AfterFunc(ctx, func() { _ = h.Close() })
	go func() { _ = srv.Serve(l) }()
	h.log.Info("serving hooks", "addr", l.Addr().String(), "hooks.d", h.hooksDir, "lifecycle", h.served)
	return l.Addr(), nil
}

// closeGrace is how long Close waits on the requests being answered.
const closeGrace = 5 * time.Second

// ServicePath is where HooksService is served on any listener:
// /_tunneld/tunneld.hooks.v1.HooksService/, a method's name after it.
const ServicePath = v1.ControlPath + hooksv1connect.HooksServiceName + "/"

// Handler implements Hooks: HooksService at ServicePath.
func (h *HooksImpl) Handler() http.Handler {
	_, handler := hooksv1connect.NewHooksServiceHandler(h)
	return http.StripPrefix(strings.TrimSuffix(v1.ControlPath, "/"), handler)
}

// Handle implements Hooks: for hooks never served, start at once; for hooks
// served where scripts aren't run, start at once beside the caller, since a
// served start may wait for what the caller has yet to do; for hooks that
// are, start kept for the provider's run hook while ctx, the run's, lasts.
// Each run's replaces the one before.
func (h *HooksImpl) Handle(ctx context.Context, start Start) {
	switch {
	case !h.serving:
		if err := start(ctx, nil); err != nil {
			h.log.Warn("the run did not start", "err", err)
		}
		return
	case !runsScripts:
		go func() {
			if err := start(ctx, nil); err != nil {
				h.log.Warn("the run did not start", "err", err)
			}
		}()
		return
	}
	l := &start
	h.drivenMu.Lock()
	h.driven = l
	h.drivenMu.Unlock()
	h.handleOnce.Do(func() { close(h.handled) })
	context.AfterFunc(ctx, func() {
		h.drivenMu.Lock()
		defer h.drivenMu.Unlock()
		if h.driven == l {
			h.driven = nil
		}
	})
}

// network is what addr is listened on: tcp4 for an IPv4 host, tcp otherwise.
func network(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		if ip := net.ParseIP(host); ip != nil && ip.To4() != nil && !strings.Contains(host, ":") {
			return "tcp4"
		}
	}
	return "tcp"
}
