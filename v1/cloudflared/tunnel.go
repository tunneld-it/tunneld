// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package cloudflared is a tunnel from the provider, and cloudflared on it: NewTunnel asks for one at its /cloudflared,
// Tunnel is its answer, decoded onto cloudflared's own types, and NewSupervisor runs cloudflared's supervisor on it.
package cloudflared

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/cloudflare/cloudflared/config"
	"github.com/cloudflare/cloudflared/connection"
	"github.com/cloudflare/cloudflared/ingress"
	"github.com/cloudflare/cloudflared/supervisor"
	"github.com/cloudflare/cloudflared/tunnelrpc/pogs"
	"golang.org/x/oauth2"
)

// URLHeader is the answer's header naming the tunnel's public address in full, ending in "/". A provider may send none
// (Tunnel.URL).
const URLHeader = "X-Tunneld-Url"

// Tunnel is a tunnel, as POST /cloudflared answers it: what cloudflared's supervisor and orchestrator run on.
type Tunnel struct {
	// The provider's /cloudflared it was created at.
	provider *url.URL
	// What every request to the provider is sent with (Client).
	client *http.Client
	// The answer's headers: the tunnel token (Authorization) and who's asking, carried back (Headers).
	headers http.Header

	Supervisor struct {
		Protocol string `json:"protocol"`
		// The tunnel's hostname, where it serves its origin.
		Hostname string `json:"hostname"`
		// The tunnel's relay, which each of its connections goes through, and how each is kept: a WebSocket ping every
		// PingInterval, the connection given up when a pong takes longer than PingTimeout.
		Relay struct {
			URL          string        `json:"url"`
			PingInterval time.Duration `json:"pingInterval"`
			PingTimeout  time.Duration `json:"pingTimeout"`
		} `json:"relay"`
		// client.Config's Version and Arch, as the provider read them from the User-Agent.
		Client struct {
			Version string `json:"Version"`
			Arch    string `json:"Arch"`
		} `json:"client"`
		// The TLS the supervisor dials its edge with, for http2: the forwarder's certificate is for its server name.
		TLS connection.TLSSettings `json:"tls"`
		// The DNS resolvers its origins are resolved with.
		Resolvers []netip.AddrPort `json:"resolvers"`
		// Decoded onto cloudflared's own type, by its Go field names: only its plain fields are sent.
		Config supervisor.TunnelConfig `json:"config"`
	} `json:"supervisor"`
	Orchestrator struct {
		// cloudflared's remote configuration, as an update-configuration stream carries it: decoding it parses and
		// validates its ingress rules, as cloudflared does.
		Config ingress.RemoteConfig `json:"config"`
		// NewOrchestrator's other inputs, as the answer names them.
		Tags          []pogs.Tag     `json:"tags"`
		InternalRules []ingress.Rule `json:"internalRules"`
	} `json:"orchestrator"`
}

// NewTunnel is a new tunnel to the ingress rules' services, from provider ("tunneld.to", or "localhost:8787" for
// npm run local's Worker), as tunneld asks for one: the ingress it wants, as cloudflared's remote configuration before
// it's validated. Asked without a token, the provider's 401 names its metadata (RFC 6750); that names the authorization
// server (RFC 9728), whose metadata names its token endpoint (RFC 8414); and there, GET with the resource is an anonymous
// identity's token (RFC 6749's token response). Asked again with it, the provider answers the ingress it will run, with
// everything else the supervisor and orchestrator run on, decoded onto cloudflared's types, with its headers (Headers),
// whose Authorization is the tunnel's own token, cloudflared's TunnelToken: every request after carries it, and so
// would a POST resuming the tunnel after a restart, in place of signing in.
func NewTunnel(ctx context.Context, provider string, rules []config.UnvalidatedIngressRule, product string, token string) (*Tunnel, error) {
	// The provider's /cloudflared: https, but http on localhost, any port, where npm run local's Worker serves no TLS.
	tunnel := &Tunnel{
		provider: &url.URL{Scheme: "https", Host: provider, Path: "/cloudflared"},
		client:   &http.Client{Timeout: 30 * time.Second},
	}
	if tunnel.provider.Hostname() == "localhost" {
		tunnel.provider.Scheme = "http"
	}
	ingressJSON, _ := json.Marshal(ingress.RemoteConfigJSON{
		IngressRules: rules,
	})

	// Asked with the tunnel's token, when there's one: that tunnel, as it was, its ingress this one.
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, tunnel.provider.String(), bytes.NewReader(ingressJSON))
	if err != nil {
		return nil, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	// Who's asking, as tunneld names itself to the provider: its product token, and the platform comment
	// (GOOS/GOARCH; go version), which the provider answers as client.Config's Version and Arch.
	request.Header.Set("User-Agent", fmt.Sprintf("%s (%s/%s; %s)", product, runtime.GOOS, runtime.GOARCH, runtime.Version()))
	response, err := tunnel.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	// No tunnel's token, or one for a tunnel that's gone: the provider's challenge, to sign in for a new tunnel.
	if response.StatusCode == http.StatusUnauthorized {
		challenge := regexp.MustCompile(`resource_metadata="([^"]*)"`).FindStringSubmatch(response.Header.Get("WWW-Authenticate"))
		if challenge == nil {
			return nil, fmt.Errorf("POST %s: 401, not a WWW-Authenticate challenge", tunnel.provider)
		}

		// The protected resource's metadata, its authorization server's, and a token there.
		// The protected resource's metadata (RFC 9728): what it is, and who issues its tokens.
		var resourceMetadata struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
		}
		response, err = tunnel.client.Get(challenge[1])
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&resourceMetadata); err != nil || response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d %v", challenge[1], response.StatusCode, err)
		}
		if len(resourceMetadata.AuthorizationServers) == 0 {
			return nil, fmt.Errorf("%s names no authorization server", challenge[1])
		}
		// The authorization server's metadata (RFC 8414), as far as a client without a browser needs it.
		var serverMetadata struct {
			TokenEndpoint string `json:"token_endpoint"`
		}
		serverMetadataURL := strings.TrimSuffix(resourceMetadata.AuthorizationServers[0], "/") + "/.well-known/oauth-authorization-server"
		response, err = tunnel.client.Get(serverMetadataURL)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&serverMetadata); err != nil || response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d %v", serverMetadataURL, response.StatusCode, err)
		}
		var accessToken oauth2.Token
		tokenURL := serverMetadata.TokenEndpoint + "?" + url.Values{"resource": {resourceMetadata.Resource}}.Encode()
		response, err = tunnel.client.Get(tokenURL)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&accessToken); err != nil || response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d %v", serverMetadata.TokenEndpoint, response.StatusCode, err)
		}

		// Asked again, with the access token: a new tunnel.
		request = request.Clone(ctx)
		request.Body, _ = request.GetBody()
		request.Header.Set("Authorization", accessToken.Type()+" "+accessToken.AccessToken)
		if response, err = tunnel.client.Do(request); err != nil {
			return nil, err
		}
		defer response.Body.Close()
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("POST %s: %d %s", tunnel.provider, response.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, tunnel); err != nil {
		return nil, fmt.Errorf("decode the answer onto cloudflared's types: %w", err)
	}
	tunnel.headers = response.Header
	return tunnel, nil
}

// Token is the tunnel's own token, cloudflared's TunnelToken of its credentials: kept, it's the same tunnel again after a
// restart (NewTunnel's token), with no sign-in.
func (t *Tunnel) Token() string {
	credentials := t.Supervisor.Config.NamedTunnel.Credentials
	token, _ := connection.TunnelToken{
		AccountTag:   credentials.AccountTag,
		TunnelSecret: credentials.TunnelSecret,
		TunnelID:     credentials.TunnelID,
	}.Encode()
	return token
}

// Headers is the answer's headers, which every request after carries as they are: the tunnel token, as Authorization,
// and who's asking.
func (t *Tunnel) Headers() http.Header { return t.headers }

// TunnelID is the tunnel's id, as cloudflared registers it: its token's t, and its edge's.
func (t *Tunnel) TunnelID() string {
	return t.Supervisor.Config.NamedTunnel.Credentials.TunnelID.String()
}

// Hostname is the tunnel's hostname, where it serves its origin.
func (t *Tunnel) Hostname() string { return t.Supervisor.Hostname }

// URL is the tunnel's public address, what its links append to: the answer's URLHeader as given, or, when that isn't a
// full URL, the tunnel's hostname on the provider's scheme and port.
func (t *Tunnel) URL() string {
	given := t.headers.Get(URLHeader)
	if public, err := url.Parse(given); err == nil && public.Scheme != "" && public.Host != "" {
		return given
	}
	host := t.Supervisor.Hostname
	if t.provider.Port() != "" {
		host += ":" + t.provider.Port()
	}
	return (&url.URL{Scheme: t.provider.Scheme, Host: host, Path: "/"}).String()
}

// Client is what every request to the provider is sent with, and any to the tunnel.
func (t *Tunnel) Client() *http.Client { return t.client }

// Delete deletes the tunnel, by its token, with the headers its answer carried; its edge closes its connections.
func (t *Tunnel) Delete(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, t.provider.String(), nil)
	if err != nil {
		return err
	}
	request.Header = t.headers
	response, err := t.client.Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("DELETE %s: %d", t.provider, response.StatusCode)
	}
	return nil
}
