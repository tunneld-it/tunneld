// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// The tests for run.go. Most of what a run does is driven through the builder,
// against its fakes, in TestRun; what is pinned here is this package's own.
package run

import (
	"context"
	"net/url"
	"testing"
	"time"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/lifecycle"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
	"github.com/tunneld-it/tunneld/v1alpha1/router"
	"github.com/tunneld-it/tunneld/v1alpha1/tunnel"
)

// TestPublicURL pins the routing contract: with more than one origin every
// address carries a bare ?<id>, the parameter the tunnel's proxy consumes —
// the default origin included, since a plain URL routes by referer and cookie
// and so stops reaching the first once a browser has visited another. A
// valued parameter would be application data and route nowhere, so the
// bareness is half the assertion and the explicit first is the other half.
//
// A lone origin is named by its ?<id> too; a run with none has nothing to
// name and gets the plain URL. The tunnel URL itself must survive unmodified either way, since every
// later call derives from it.
func TestPublicURL(t *testing.T) {
	public, err := url.Parse("https://foo.tunneld.domain/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	two := origins.New(origins.WithOrigins(
		origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:3000"}),
		origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:4000"}),
	)).All()

	cases := []struct {
		name string
		all  []v1.Origin
		i    int
		want string
	}{
		{"no origin is plain", nil, 0, "https://foo.tunneld.domain/"},
		{"lone origin is explicit", two[:1], 0, "https://foo.tunneld.domain/?" + two[0].ID()},
		{"default origin is explicit", two, 0, "https://foo.tunneld.domain/?" + two[0].ID()},
		{"second origin", two, 1, "https://foo.tunneld.domain/?" + two[1].ID()},
	}
	for _, tc := range cases {
		if got := publicURL(public, tc.all, tc.i); got != tc.want {
			t.Errorf("%s: publicURL(_, %d origins, %d) = %q, want %q", tc.name, len(tc.all), tc.i, got, tc.want)
		}
	}
	if public.RawQuery != "" {
		t.Errorf("publicURL mutated its argument: RawQuery = %q, want empty", public.RawQuery)
	}
}

// TestWithLifecycle pins a run told by its stage to wait: it says Serving to
// it once it waits on Started, before anything is created, and a run stopped
// there ends quietly. The tunnel-up side is driven through the builder.
func TestWithLifecycle(t *testing.T) {
	stage := &waitingStage{serving: make(chan struct{})}
	set := make(chan v1.Origins, 1)
	set <- origins.New(origins.WithOrigins(origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:3000"})))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- New().Run(ctx,
			WithLifecycle(stage),
			WithRouter(cancelRouter{}),
			WithOrigins(set),
			WithTunnel(func(context.Context, string, ...tunnel.Option) tunnel.Tunnel {
				t.Error("created before Started")
				return nil
			}),
		)
	}()
	select {
	case <-stage.serving:
	case <-time.After(5 * time.Second):
		t.Fatal("never said Serving while it waited on Started")
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}

// waitingStage is a stage whose start never comes; serving closes at
// Serving.
type waitingStage struct {
	lifecycle.Lifecycle
	serving chan struct{}
}

func (w *waitingStage) Started() <-chan struct{} { return nil }

func (w *waitingStage) Serving() { close(w.serving) }

func (w *waitingStage) Piped() bool { return false }

func (w *waitingStage) Serve(context.Context) error { return nil }

func (w *waitingStage) Origin() string { return "" }

// cancelRouter is a router the run only ever cancels.
type cancelRouter struct{ router.Router }

func (cancelRouter) Cancel() {}
