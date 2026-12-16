// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package tunnel

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudflare/cloudflared/connection"
	"github.com/google/uuid"
)

// TestNewEndsWhenRefused pins a tunnel the provider never creates: it ends,
// Ready and Done both closed, with the refusal as its Err and no URL; its
// Token is the one it was given, and its Secret that token's s, or nothing
// without one.
func TestNewEndsWhenRefused(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	t.Cleanup(provider.Close)
	host := "localhost:" + provider.URL[strings.LastIndex(provider.URL, ":")+1:]
	secret := []byte("0123456789abcdef0123456789abcdef")
	token, _ := connection.TunnelToken{AccountTag: "a", TunnelSecret: secret, TunnelID: uuid.New()}.Encode()

	for name, tc := range map[string]struct {
		token  string
		secret []byte
	}{
		"no token":  {"", nil},
		"a token":   {token, secret},
		"not a one": {"not-base64!", nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			tun := New(ctx, tc.token, WithProvider(host), WithLocalURL(&url.URL{Scheme: "http", Host: "127.0.0.1:1"}))
			select {
			case <-tun.Done():
			case <-ctx.Done():
				t.Fatal("the tunnel never ended")
			}
			select {
			case <-tun.Ready():
			default:
				t.Error("Ready stayed open after the tunnel ended")
			}
			if err := tun.Err(); err == nil || !strings.Contains(err.Error(), "503") {
				t.Errorf("Err() = %v, want the provider's 503", err)
			}
			if tun.URL() != nil {
				t.Errorf("URL() = %v for a tunnel never created, want nil", tun.URL())
			}
			if tun.Token() != tc.token || !slices.Equal(tun.Secret(), tc.secret) {
				t.Errorf("Token() = %q, Secret() = %x; want %q and %x", tun.Token(), tun.Secret(), tc.token, tc.secret)
			}
		})
	}
}

// TestBaseURL pins what a cache file's links are made from: its public URL
// whole, path included, ending in one slash, or https on its hostname for a
// file without a usable one.
func TestBaseURL(t *testing.T) {
	for name, tc := range map[string]struct{ public, hostname, want string }{
		"nothing":            {"", "", ""},
		"a hostname alone":   {"", "t.example", "https://t.example/"},
		"a URL":              {"https://t.example/", "t.example", "https://t.example/"},
		"a scheme and port":  {"http://t.localhost:8787/", "t.localhost", "http://t.localhost:8787/"},
		"a path":             {"https://t.example/a/b/", "t.example", "https://t.example/a/b/"},
		"no trailing slash":  {"http://t.localhost:8787", "t.localhost", "http://t.localhost:8787/"},
		"a URL that is none": {"t.example", "t.example", "https://t.example/"},
	} {
		file := map[string]string{PublicURLEnv: tc.public, HostnameEnv: tc.hostname}
		if got := BaseURL(func(name string) string { return file[name] }); got != tc.want {
			t.Errorf("%s: BaseURL = %q, want %q", name, got, tc.want)
		}
	}
}

// lockedBuffer is a log the tunnel may still be writing to while it is read.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestMalformedURLWarns pins the log on the provider's X-Tunneld-Url: a warning
// for one that is not a full URL, nothing for one missing or as it should be.
func TestMalformedURLWarns(t *testing.T) {
	for name, tc := range map[string]struct {
		header string
		warned bool
	}{
		"malformed": {"a.test", true},
		"missing":   {"", false},
		"full":      {"https://a.test/", false},
	} {
		t.Run(name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set("X-Tunneld-Url", tc.header)
				}
				_, _ = w.Write([]byte(`{
				  "supervisor": {"protocol": "http2", "hostname": "a.localhost", "tls": {"ServerName": "a.localhost"},
				    "relay": {"url": "ws://127.0.0.1:1/cloudflared", "pingInterval": 30000000000, "pingTimeout": 90000000000},
				    "config": {"NamedTunnel": {"Credentials": {"AccountTag": "a", "TunnelSecret": "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LXh4eHg=",
				      "TunnelID": "0b0c8f5e-6a43-4a35-9a0e-6f4f3c1d2e7a"}},
				      "EdgeAddrs": ["127.0.0.1:1"], "HAConnections": 1, "Retries": 1, "MaxEdgeAddrRetries": 1, "RPCTimeout": 1000000000}},
				  "orchestrator": {"version": 1, "config": {"ingress": [{"service": "http://127.0.0.1:1"}]}}
				}`))
			}))
			defer provider.Close()
			host := "localhost:" + provider.URL[strings.LastIndex(provider.URL, ":")+1:]
			var log lockedBuffer
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			tun := New(ctx, "token", WithProvider(host), WithLocalURL(&url.URL{Scheme: "http", Host: "127.0.0.1:1"}),
				WithLogger(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))))
			<-tun.Done()
			if got := strings.Contains(log.String(), "X-Tunneld-Url"); got != tc.warned {
				t.Errorf("warned = %v, want %v; log %q", got, tc.warned, log.String())
			}
		})
	}
}
