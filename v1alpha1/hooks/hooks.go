// Package hooks is tunneld's side of a microVM's hooks: HooksService,
// running commands, reading their output, and reading and writing files, as
// gRPC (Connect), on a listener of its own, for the VM's caller. The router's listener, which the tunnel reaches, never serves
// them.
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

// Hooks serves HooksService at addr until ctx ends, answering where it
// listens once it does.
type Hooks interface {
	Serve(ctx context.Context, addr string) (net.Addr, error)
}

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
	// SIGKILL.
	grace time.Duration
}

var _ Hooks = (*HooksImpl)(nil)

// New returns a HooksImpl configured by opts: records in tunneld's run
// directory and on stderr, and a log that discards.
func New(opts ...Option) *HooksImpl {
	return v1.Apply(&HooksImpl{
		dir:   cacheutil.Dir(),
		out:   os.Stderr,
		log:   slog.New(slog.DiscardHandler),
		grace: 5 * time.Second,
	}, opts...)
}

// WithDir replaces the directory exec/<cmd_id>.jsonl go in.
func WithDir(dir string) Option { return func(h *HooksImpl) { h.dir = dir } }

// WithRecordsTo replaces where every record is logged as well.
func WithRecordsTo(w io.Writer) Option { return func(h *HooksImpl) { h.out = w } }

// WithLog sets where the server's own lines go.
func WithLog(log v1.Logger) Option { return func(h *HooksImpl) { h.log = log } }

// Serve implements Hooks: HooksService at v1.ControlPath plus its own path,
// /_tunneld/tunneld.hooks.v1.HooksService/<Method>, over HTTP/1.1 and over
// HTTP/2 without TLS, which Exec's two-way stream needs; any other path is a
// 404. Nothing but the listener guards it: what reaches addr, a token on
// AWS's endpoint, a host-only tap, is the gate. It returns once listening.
func (h *HooksImpl) Serve(ctx context.Context, addr string) (net.Addr, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("hooks: listen: %w", err)
	}
	path, handler := hooksv1connect.NewHooksServiceHandler(h)
	mux := http.NewServeMux()
	mux.Handle(v1.ControlPath+strings.TrimPrefix(path, "/"), http.StripPrefix(strings.TrimSuffix(v1.ControlPath, "/"), handler))
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:           mux,
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(h.log.Handler(), slog.LevelDebug),
	}
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	go func() { _ = srv.Serve(l) }()
	h.log.Info("serving hooks", "addr", l.Addr().String())
	return l.Addr(), nil
}
