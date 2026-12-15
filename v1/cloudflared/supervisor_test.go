// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package cloudflared

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// TestTwoSupervisorsInOneProcess pins that a process builds a second
// supervisor after a first: each registers cloudflared's collectors as it's
// built. Neither reaches a relay, so each ends with its context.
func TestTwoSupervisorsInOneProcess(t *testing.T) {
	log := zerolog.Nop()
	for i := range 2 {
		var tunnel Tunnel
		err := json.Unmarshal([]byte(`{
		  "supervisor": {"protocol": "http2", "hostname": "x.test", "tls": {"ServerName": "x.test"},
		    "relay": {"url": "ws://127.0.0.1:1/cloudflared", "pingInterval": 30000000000, "pingTimeout": 90000000000},
		    "config": {"NamedTunnel": {"Credentials": {"AccountTag": "a", "TunnelSecret": "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LXh4eHg=",
		      "TunnelID": "0b0c8f5e-6a43-4a35-9a0e-6f4f3c1d2e7a"}},
		      "EdgeAddrs": ["127.0.0.1:1"], "HAConnections": 1, "Retries": 1, "MaxEdgeAddrRetries": 1, "RPCTimeout": 1000000000}},
		  "orchestrator": {"version": 1, "config": {"ingress": [{"service": "http://127.0.0.1:1"}]}}
		}`), &tunnel)
		if err != nil {
			t.Fatal(err)
		}
		tunnel.headers = http.Header{}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		if _, err := NewSupervisor(ctx, &tunnel, &log); err == nil {
			t.Errorf("supervisor %d connected to no relay", i+1)
		}
		cancel()
	}
}
