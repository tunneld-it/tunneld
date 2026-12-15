// The tests for run.go. Most of what a run does is driven through the builder,
// against its fakes, in TestRun; what is pinned here is this package's own.
package run

import (
	"context"
	"net/url"
	"testing"
	"time"

	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/lifecycle"
	"github.com/tunnel-pizza/tunneld/v1alpha1/origins"
	"github.com/tunnel-pizza/tunneld/v1alpha1/router"
	"github.com/tunnel-pizza/tunneld/v1alpha1/tunnel"
)

// TestPublicURL pins the routing contract: with more than one origin every
// address carries a bare ?i, the parameter the tunnel's proxy consumes — the
// default origin included, since a plain URL routes by referer and cookie and
// so stops reaching origin 0 once a browser has visited ?1. A valued parameter
// ("?1=x") would be application data and route nowhere, so the bareness is
// half the assertion and the explicit ?0 is the other half.
//
// A lone origin has nothing to route between and gets the plain URL. The
// tunnel URL itself must survive unmodified either way, since every later call
// derives from it.
func TestPublicURL(t *testing.T) {
	public, err := url.Parse("https://foo.tunneld.domain/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	cases := []struct {
		name string
		i, n int
		want string
	}{
		{"lone origin is plain", 0, 1, "https://foo.tunneld.domain/"},
		{"default origin is explicit when it can be confused", 0, 2, "https://foo.tunneld.domain/?0"},
		{"second origin", 1, 2, "https://foo.tunneld.domain/?1"},
		{"double digits", 12, 13, "https://foo.tunneld.domain/?12"},
	}
	for _, tc := range cases {
		if got := publicURL(public, tc.i, tc.n); got != tc.want {
			t.Errorf("%s: publicURL(_, %d, %d) = %q, want %q", tc.name, tc.i, tc.n, got, tc.want)
		}
	}
	if public.RawQuery != "" {
		t.Errorf("publicURL mutated its argument: RawQuery = %q, want empty", public.RawQuery)
	}
}

// TestSameToken pins what counts as the token a tunnel already has: the same
// JSON, however it is spaced or its keys ordered, with numbers compared as
// written — and anything that is not JSON compared as it is.
func TestSameToken(t *testing.T) {
	const saved = `{"backend":"cloudflare","token":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0","port":7844}}`
	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{"byte for byte", saved, saved, true},
		{"keys reordered", saved, `{"token":{"port":7844,"secret":"c2VjcmV0","hostname":"0tk.tunneld.domain"},"backend":"cloudflare"}`, true},
		{"spaced out", saved, "{ \"backend\" : \"cloudflare\",\n \"token\": {\"hostname\":\"0tk.tunneld.domain\", \"secret\":\"c2VjcmV0\", \"port\": 7844} }\n", true},
		{"another secret", saved, `{"backend":"cloudflare","token":{"hostname":"0tk.tunneld.domain","secret":"b3RoZXI=","port":7844}}`, false},
		{"a key missing", saved, `{"backend":"cloudflare","token":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0"}}`, false},
		{"a number as written", `{"n":1}`, `{"n":1.0}`, false},
		{"numbers past a float's precision", `{"n":9007199254740993}`, `{"n":9007199254740992}`, false},
		{"empty against a token", "", saved, false},
		{"not JSON, equal", "patched", "patched", true},
		{"not JSON, different", "patched", "other", false},
		{"two values are not one token", saved + saved, saved, false},
	} {
		if got := sameToken(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: sameToken = %v, want %v", tc.name, got, tc.want)
		}
		if got := sameToken(tc.b, tc.a); got != tc.want {
			t.Errorf("%s, swapped: sameToken = %v, want %v", tc.name, got, tc.want)
		}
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
