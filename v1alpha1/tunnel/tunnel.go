// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package tunnel puts the router on a public hostname: a tunnel the provider
// creates at its /cloudflared, served by cloudflared's own supervisor and
// orchestrator (package cloudflared) until its context ends.
package tunnel

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/cloudflare/cloudflared/config"
	"github.com/cloudflare/cloudflared/connection"
	"github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1/cloudflared"
)

// The lines of a run's cache file that are the tunnel's: the token a run
// resumes it by, and the hostname and public URL it saves beside it.
const (
	TokenEnv     = "TUNNELD_TOKEN"
	HostnameEnv  = "TUNNELD_HOSTNAME"
	PublicURLEnv = "TUNNELD_PUBLIC_URL"
)

// BaseURL is what a run's links are made from by appending to it, any path kept
// and always ending in "/": its cache file's PublicURLEnv line, or https:// on
// its HostnameEnv line for a file with no usable URL. "" for neither. get is a
// line of the file by name.
func BaseURL(get func(name string) string) string {
	base := get(PublicURLEnv)
	if u, err := url.Parse(base); err != nil || u.Scheme == "" || u.Host == "" {
		host := get(HostnameEnv)
		if host == "" {
			return ""
		}
		base = "https://" + host
	}
	return strings.TrimSuffix(base, "/") + "/"
}

// Tunnel is one tunnel, from its create request until it ends. New starts
// it; Tunnel reads where it has got to.
type Tunnel interface {
	// Ready closes once the tunnel is up, at its first edge connection, or
	// once it has ended without coming up.
	Ready() <-chan struct{}
	// Done closes once the tunnel has ended. Err says why.
	Done() <-chan struct{}
	// Err is nil until Done, then why the tunnel ended: a create request or
	// edge failure, the tunnel deleted, or the context's cause.
	Err() error
	// URL blocks until the tunnel is up and is its public address, or nil
	// when it ends first.
	URL() *url.URL
	// Secret is the tunnel's secret, its token's s: what the control path,
	// the hooks and the sign-in cookies are checked against. Nil until there
	// is a token.
	Secret() []byte
	// Token is the tunnel's token, cloudflared's TunnelToken, which resumes
	// it on a later run: the one New was given until the tunnel is up, then
	// the provider's.
	Token() string
}

// TunnelImpl is the default Tunnel.
type TunnelImpl struct {
	provider  string
	userAgent string
	local     *url.URL
	log       *slog.Logger

	ready, done chan struct{}

	mu     sync.Mutex
	token  string
	public *url.URL
	err    error
}

var _ Tunnel = (*TunnelImpl)(nil)

// Option configures a TunnelImpl.
type Option = v1.Option[*TunnelImpl]

// WithProvider is the host created against: https://<host>/cloudflared,
// http on localhost. "" is v1.DefaultProvider.
func WithProvider(host string) Option { return func(t *TunnelImpl) { t.provider = host } }

// WithUserAgent is the product token the create request names tunneld by.
func WithUserAgent(product string) Option { return func(t *TunnelImpl) { t.userAgent = product } }

// WithLocalURL is where each request on the tunnel is sent.
func WithLocalURL(u *url.URL) Option { return func(t *TunnelImpl) { t.local = u } }

// WithLogger is where cloudflared's log goes. Nil discards it.
func WithLogger(log *slog.Logger) Option { return func(t *TunnelImpl) { t.log = log } }

// New creates a tunnel, or takes up the one token is for ("" for a new one),
// and serves the local URL on it until ctx ends. It returns at once.
func New(ctx context.Context, token string, opts ...Option) *TunnelImpl {
	t := v1.Apply(&TunnelImpl{token: token, ready: make(chan struct{}), done: make(chan struct{})}, opts...)
	if t.log == nil {
		t.log = slog.New(slog.DiscardHandler)
	}
	go func() {
		err := t.serve(ctx)
		t.mu.Lock()
		t.err = cmp.Or(err, context.Cause(ctx))
		t.mu.Unlock()
		// Ready before Done, so whoever sees Done sees Ready too. A URL woken
		// by Ready alone answers nil: public is set only once the tunnel is up.
		select {
		case <-t.ready:
		default:
			close(t.ready)
		}
		close(t.done)
	}()
	return t
}

// serve creates the tunnel and runs cloudflared on it until ctx ends or the
// tunnel does.
func (t *TunnelImpl) serve(ctx context.Context) error {
	if t.local == nil {
		return errors.New("tunnel: no local URL")
	}
	// The router's one loopback TLS listener, its certificate self-signed:
	// HooksService over HTTP/2, everything else as cloudflared sends it.
	origin := (&url.URL{Scheme: t.local.Scheme, Host: t.local.Host}).String()
	yes := true
	rules := []config.UnvalidatedIngressRule{
		{Path: "^" + regexp.QuoteMeta(v1.ControlPath+hooksv1connect.HooksServiceName+"/"), Service: origin,
			OriginRequest: config.OriginRequestConfig{Http2Origin: &yes, NoTLSVerify: &yes}},
		{Service: origin, OriginRequest: config.OriginRequestConfig{NoTLSVerify: &yes}},
	}
	tunnel, err := cloudflared.NewTunnel(ctx, cmp.Or(t.provider, v1.DefaultProvider), rules, t.userAgent, t.token)
	if err != nil {
		return err
	}
	if given := tunnel.Headers().Get(cloudflared.URLHeader); given != "" && given != tunnel.URL() {
		t.log.Warn("the provider's "+cloudflared.URLHeader+" is not a full URL; using the tunnel's hostname", "given", given, "url", tunnel.URL())
	}
	public, err := url.Parse(tunnel.URL())
	if err != nil {
		return err
	}
	supervisor, err := cloudflared.NewSupervisor(ctx, tunnel, zerologger(t.log))
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.token, t.public = tunnel.Token(), public
	t.mu.Unlock()
	close(t.ready)
	select {
	case <-ctx.Done():
		return supervisor.Stop()
	case <-supervisor.Done():
		return cmp.Or(supervisor.Stop(), errors.New("tunnel: the tunnel is gone"))
	}
}

// Ready implements Tunnel.
func (t *TunnelImpl) Ready() <-chan struct{} { return t.ready }

// Done implements Tunnel.
func (t *TunnelImpl) Done() <-chan struct{} { return t.done }

// Err implements Tunnel.
func (t *TunnelImpl) Err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// URL implements Tunnel.
func (t *TunnelImpl) URL() *url.URL {
	<-t.ready
	select {
	case <-t.done:
		return nil
	default:
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.public
}

// Secret implements Tunnel: the token decoded as connection.TunnelToken
// encodes it, standard base64 of its JSON.
func (t *TunnelImpl) Secret() []byte {
	raw, err := base64.StdEncoding.DecodeString(t.Token())
	if err != nil {
		return nil
	}
	var token connection.TunnelToken
	if json.Unmarshal(raw, &token) != nil {
		return nil
	}
	return token.TunnelSecret
}

// Token implements Tunnel.
func (t *TunnelImpl) Token() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.token
}
