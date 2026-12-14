// Package tunnel puts the router on a public hostname: a tunnel the provider
// creates, or the one a spec resumes, serving one local address until its
// context ends.
//
// The engine is github.com/cnuss/libtunnel, and this package is the only
// place in the run that names it: the run, the cache and the root take a
// Tunnel and the names below, never libtunnel's own.
package tunnel

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"

	"github.com/cnuss/libtunnel"
	ltv1 "github.com/cnuss/libtunnel/v1"
	"github.com/tunnel-pizza/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunnel-pizza/tunneld/v1"
)

// The engine's variables a run reads or sets: the spec a run resumes, the
// hostname it saves beside it, the credential the engine reads on its own,
// and the record a provider creates a hostname back by.
const (
	SpecEnv     = ltv1.SpecEnv
	HostnameEnv = ltv1.HostnameEnv
	TokenEnv    = ltv1.TokenEnv
	RecordIDEnv = ltv1.CloudflareRecordIDEnv
)

// Tunnel is one tunnel, from its create request, or the spec that resumes it, until it
// ends. New starts it; Tunnel reads where it has got to.
type Tunnel interface {
	// Ready closes once the tunnel is up, at its first edge connection, or
	// once it has ended without coming up.
	Ready() <-chan struct{}
	// Done closes once the tunnel has ended and the requests in flight on it
	// have finished. Err says why.
	Done() <-chan struct{}
	// Err is nil until Done, then why the tunnel ended: a create request or edge
	// failure, the edge disowning it, or the context's cause.
	Err() error
	// URL blocks until the tunnel is up and is its public address,
	// https://<hostname>/, or nil when it ends first.
	URL() *url.URL
	// Messages are what the provider said with the create request.
	Messages() []string
	// Headers are the create request's response headers, the owner among them.
	Headers() http.Header
	// Secret is the tunnel's credential, nil until the create request answers.
	Secret() []byte
	// Spec resumes this tunnel on a later run, "" until the create request answers.
	Spec() string
}

// TunnelImpl is the default Tunnel, libtunnel's.
type TunnelImpl struct {
	provider string
	sent     http.Header
	local    *url.URL
	log      *slog.Logger

	tun   libtunnel.TunnelV1
	ready chan struct{}
	done  chan struct{}
}

var _ Tunnel = (*TunnelImpl)(nil)

// Option configures a TunnelImpl.
type Option = v1.Option[*TunnelImpl]

// WithProvider is the host created against, https://<host>/tunnel, or the
// endpoint itself when it carries a scheme. "" leaves the engine's default.
func WithProvider(host string) Option { return func(t *TunnelImpl) { t.provider = host } }

// WithHeader adds a header to the create request.
func WithHeader(key, value string) Option {
	return func(t *TunnelImpl) {
		if t.sent == nil {
			t.sent = http.Header{}
		}
		t.sent.Add(key, value)
	}
}

// WithLocalURL is where each request on the tunnel is sent.
func WithLocalURL(u *url.URL) Option { return func(t *TunnelImpl) { t.local = u } }

// WithLogger is where the tunnel's life is logged. Nil discards it.
func WithLogger(log *slog.Logger) Option { return func(t *TunnelImpl) { t.log = log } }

// New creates a tunnel, or resumes the one spec names ("" creates fresh), and
// serves the local URL on it until ctx ends. It returns at once.
//
// The engine takes its provider and its HTTP/2 path from the environment, so
// they are set there. The path is HooksService's, whose two-way Exec stream
// needs HTTP/2 to the local address; every other request stays HTTP/1.1. A tunnel is up at its first edge connection: the create request
// waits for no DNS and no fetch from here (the provider's hostnames are its
// own Worker's). The engine reports no network errors to the provider.
func New(ctx context.Context, spec string, opts ...Option) *TunnelImpl {
	t := v1.Apply(&TunnelImpl{log: slog.New(slog.DiscardHandler)}, opts...)
	if t.log == nil {
		t.log = slog.New(slog.DiscardHandler)
	}
	if t.provider != "" {
		_ = os.Setenv(ltv1.CloudflareProviderEnv, t.provider)
	}
	_ = os.Setenv(ltv1.CloudflareH2CPathEnv, v1.ControlPath+hooksv1connect.HooksServiceName+"/")
	_ = os.Setenv(ltv1.CloudflareMintWaitEnv, "0")
	_ = os.Setenv(ltv1.NoReportEnv, "1")

	tun := libtunnel.From(spec)
	for key, values := range t.sent {
		for _, value := range values {
			tun = tun.WithHeader(key, value)
		}
	}
	tun = tun.WithLogger(t.log).WithContext(ctx)
	if t.local != nil {
		tun = tun.WithLocalURL(t.local)
	}
	t.tun = tun

	t.ready, t.done = make(chan struct{}), make(chan struct{})
	go func() {
		<-tun.Ready()
		close(t.ready)
	}()
	go func() {
		<-tun.Done()
		close(t.done)
	}()
	return t
}

// Ready implements Tunnel.
func (t *TunnelImpl) Ready() <-chan struct{} { return t.ready }

// Done implements Tunnel.
func (t *TunnelImpl) Done() <-chan struct{} { return t.done }

// Err implements Tunnel.
func (t *TunnelImpl) Err() error { return t.tun.Err() }

// URL implements Tunnel.
func (t *TunnelImpl) URL() *url.URL { return t.tun.URL() }

// Messages implements Tunnel.
func (t *TunnelImpl) Messages() []string { return t.tun.Messages() }

// Headers implements Tunnel.
func (t *TunnelImpl) Headers() http.Header { return t.tun.Headers() }

// Secret implements Tunnel.
func (t *TunnelImpl) Secret() []byte { return t.tun.Secret() }

// Spec implements Tunnel.
func (t *TunnelImpl) Spec() string { return t.tun.Serialize() }
