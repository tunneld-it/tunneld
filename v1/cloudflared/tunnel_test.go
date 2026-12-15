// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package cloudflared

import (
	"context"
	"encoding/json"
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
