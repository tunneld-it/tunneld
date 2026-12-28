// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package hooks is HooksService: running commands on this machine, reading
// their output, and reading and writing files, as gRPC (Connect), for the
// provider holding the tunnel's token.
package hooks

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
)

// Hooks is HooksService, for a listener to serve: Handler is it at
// ServicePath, unguarded, so the listener's to guard. The router serves it
// behind the tunnel's secret.
type Hooks interface {
	Handler() http.Handler
}

// Option configures a HooksImpl at construction.
type Option = v1.Option[*HooksImpl]

// HooksImpl is the default: commands run on this machine, their records
// kept in tunneld's run directory and logged to stderr.
type HooksImpl struct {
	hooksv1connect.UnimplementedHooksServiceHandler

	// dir is where exec/<cmd_id>.jsonl go: tunneld's run directory.
	dir string
	// out is where every record is logged as well: stderr, beside tunneld's
	// own lines, leaving stdout to a run's addresses.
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

// WithLog sets where the service's own lines go.
func WithLog(log v1.Logger) Option { return func(h *HooksImpl) { h.log = log } }

// ServicePath is where HooksService is served:
// /_tunneld/tunneld.hooks.v1.HooksService/, a method's name after it.
const ServicePath = v1.ControlPath + hooksv1connect.HooksServiceName + "/"

// Handler implements Hooks: HooksService at ServicePath.
func (h *HooksImpl) Handler() http.Handler {
	_, handler := hooksv1connect.NewHooksServiceHandler(h)
	return http.StripPrefix(strings.TrimSuffix(v1.ControlPath, "/"), handler)
}
