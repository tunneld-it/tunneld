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

	"github.com/tunnel-pizza/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/cacheutil"
)

// Hooks serves HooksService and the lifecycle hooks at addr until ctx ends,
// answering where it listens once it does; and starts the run with the start
// handed to Handle: at once for hooks never served, on the provider's run
// hook for hooks that are.
type Hooks interface {
	Serve(ctx context.Context, addr string) (net.Addr, error)
	Handle(ctx context.Context, start Start)
}

// Start starts a run's tunnel, with env set before its first mint (a run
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
}

var _ Hooks = (*HooksImpl)(nil)

// New returns a HooksImpl configured by opts: records in tunneld's run
// directory and on stderr, and a log that discards.
func New(opts ...Option) *HooksImpl {
	return v1.Apply(&HooksImpl{
		dir:     cacheutil.Dir(),
		out:     os.Stderr,
		log:     slog.New(slog.DiscardHandler),
		grace:   5 * time.Second,
		life:    make(chan struct{}, 1),
		handled: make(chan struct{}),
	}, opts...)
}

// WithDir replaces the directory exec/<cmd_id>.jsonl go in.
func WithDir(dir string) Option { return func(h *HooksImpl) { h.dir = dir } }

// WithRecordsTo replaces where every record is logged as well.
func WithRecordsTo(w io.Writer) Option { return func(h *HooksImpl) { h.out = w } }

// WithLog sets where the server's own lines go.
func WithLog(log v1.Logger) Option { return func(h *HooksImpl) { h.log = log } }

// Serve implements Hooks: HooksService at v1.ControlPath plus its own path,
// /_tunneld/tunneld.hooks.v1.HooksService/<Method>, and the lifecycle hooks
// at each of LifecyclePaths and any other lifecycle path, over HTTP/1.1 and over HTTP/2 without TLS, which Exec's
// two-way stream needs; any other path is a 404. A lifecycle path or a
// hook's timeout variable that won't parse is refused before anything
// listens. Nothing but the listener guards it: what reaches addr, a token on
// the provider's endpoint, a host-only tap, is the gate. It returns once listening.
func (h *HooksImpl) Serve(ctx context.Context, addr string) (net.Addr, error) {
	if err := h.configure(); err != nil {
		return nil, fmt.Errorf("hooks: %w", err)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("hooks: listen: %w", err)
	}
	path, handler := hooksv1connect.NewHooksServiceHandler(h)
	mux := http.NewServeMux()
	mux.Handle(v1.ControlPath+strings.TrimPrefix(path, "/"), http.StripPrefix(strings.TrimSuffix(v1.ControlPath, "/"), handler))
	for _, p := range h.served {
		mux.HandleFunc(p+"{hook}", h.lifecycle)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:           mux,
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(h.log.Handler(), slog.LevelDebug),
	}
	h.serving = true
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	go func() { _ = srv.Serve(l) }()
	h.log.Info("serving hooks", "addr", l.Addr().String(), "hooks.d", h.hooksDir, "lifecycle", h.served)
	return l.Addr(), nil
}

// Handle implements Hooks: for hooks never served, or served where scripts
// aren't run, start at once; for hooks that are, start kept for the
// provider's run hook while ctx, the run's, lasts. Each run's replaces the
// one before.
func (h *HooksImpl) Handle(ctx context.Context, start Start) {
	if !h.serving || !runsScripts {
		if err := start(ctx, nil); err != nil {
			h.log.Warn("the run did not start", "err", err)
		}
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
