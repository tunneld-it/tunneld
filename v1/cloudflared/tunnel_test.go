// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package cloudflared

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cloudflare/cloudflared/ingress"
	"github.com/cloudflare/cloudflared/orchestration"
	"github.com/rs/zerolog"
)

// An answer as src/edge/cloudflared/cloudflared.ts makes one decodes onto cloudflared's own types, and an orchestrator
// serves its configuration.
func TestAnswer(t *testing.T) {
	var given Tunnel
	err := json.Unmarshal([]byte(`{
	  "supervisor": {"protocol": "http2", "hostname": "crater-biscuit-acorn.tunneld.to", "resolvers": ["1.1.1.1:53"], "config": {
	    "NamedTunnel": {
	      "Credentials": {"AccountTag": "tunneld", "TunnelSecret": "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LXh4eHg=",
	        "TunnelID": "0b0c8f5e-6a43-4a35-9a0e-6f4f3c1d2e7a"},
	      "QuickTunnelUrl": "crater-biscuit-acorn.tunneld.to"},
	    "EdgeAddrs": ["wss://tunneld.to/cloudflared?tunnel=0b0c8f5e-6a43-4a35-9a0e-6f4f3c1d2e7a"],
	    "HAConnections": 2, "GracePeriod": 30000000000, "Retries": 5, "MaxEdgeAddrRetries": 8, "RPCTimeout": 5000000000}},
	  "orchestrator": {"version": 1, "config": {"ingress": [{"service": "http://127.0.0.1:8080"}]}}
	}`), &given)
	if err != nil {
		t.Fatal(err)
	}
	config := given.Supervisor.Config
	if config.NamedTunnel.Credentials.TunnelID.String() != "0b0c8f5e-6a43-4a35-9a0e-6f4f3c1d2e7a" ||
		len(config.NamedTunnel.Credentials.TunnelSecret) != 32 || config.HAConnections != 2 ||
		config.GracePeriod.Seconds() != 30 {
		t.Fatalf("decoded %+v", config)
	}
	if resolvers := given.Supervisor.Resolvers; len(resolvers) != 1 || resolvers[0].String() != "1.1.1.1:53" {
		t.Fatalf("resolvers %v", resolvers)
	}

	log := zerolog.Nop()
	_, err = orchestration.NewOrchestrator(context.Background(), &orchestration.Config{
		Ingress:     &given.Orchestrator.Config.Ingress,
		WarpRouting: given.Orchestrator.Config.WarpRouting,
		OriginDialerService: ingress.NewOriginDialer(ingress.OriginConfig{
			DefaultDialer: ingress.NewDialer(ingress.WarpRoutingConfig{}),
		}, &log),
	}, nil, nil, &log)
	if err != nil {
		t.Fatal(err)
	}
}

// A provider that makes no request URL is an error, not a panic.
func TestNewTunnelRefusesAProviderItCannotAsk(t *testing.T) {
	if _, err := NewTunnel(context.Background(), "http://127.0.0.1:9", nil, "tunneld/test", ""); err == nil {
		t.Fatal("NewTunnel(an endpoint URL) = nil error, want the request's")
	}
}

// The tunnel's URL is the answer's X-Tunneld-Url as given, any path included, or its hostname on the provider's scheme
// and port when the header is missing or not a full URL: for a new tunnel, signed in to, and a resumed one.
func TestNewTunnelURL(t *testing.T) {
	var header string
	var provider *httptest.Server
	provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/resource":
			_, _ = fmt.Fprintf(w, `{"resource": "r", "authorization_servers": [%q]}`, provider.URL)
		case r.URL.Path == "/.well-known/oauth-authorization-server":
			_, _ = fmt.Fprintf(w, `{"token_endpoint": %q}`, provider.URL+"/token")
		case r.URL.Path == "/token":
			_, _ = fmt.Fprint(w, `{"access_token": "access", "token_type": "Bearer"}`)
		case r.Header.Get("Authorization") == "":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+provider.URL+`/resource"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			if header != "" {
				w.Header().Set("X-Tunneld-Url", header)
			}
			_, _ = fmt.Fprint(w, `{"supervisor": {"hostname": "a.localhost"}}`)
		}
	}))
	defer provider.Close()
	port := provider.URL[strings.LastIndex(provider.URL, ":")+1:]
	derived := "http://a.localhost:" + port + "/"
	for name, tc := range map[string]struct{ header, want string }{
		"as given":       {"https://a.test/", "https://a.test/"},
		"a port":         {"http://a.localhost:8787/", "http://a.localhost:8787/"},
		"a path":         {"https://a.test/t/", "https://a.test/t/"},
		"missing":        {"", derived},
		"a bare host":    {"a.test", derived},
		"not a URL":      {"http://[", derived},
		"without a host": {"https:///t/", derived},
	} {
		for kind, token := range map[string]string{"new": "", "resumed": "token"} {
			t.Run(name+", "+kind, func(t *testing.T) {
				header = tc.header
				tunnel, err := NewTunnel(t.Context(), "localhost:"+port, nil, "tunneld/test", token)
				if err != nil {
					t.Fatal(err)
				}
				if got := tunnel.URL(); got != tc.want {
					t.Errorf("URL() = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// Derived, a hosted provider's tunnel is on https, with no port.
func TestURLOfAHostedProvider(t *testing.T) {
	tunnel := Tunnel{provider: &url.URL{Scheme: "https", Host: "tunneld.to", Path: "/cloudflared"}}
	tunnel.Supervisor.Hostname = "a.tunneld.to"
	if got := tunnel.URL(); got != "https://a.tunneld.to/" {
		t.Errorf("URL() = %q, want https://a.tunneld.to/", got)
	}
}
