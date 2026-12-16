// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package tunnel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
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

// TestOrigin pins the origin a cache file names: its HTTP_ORIGIN line's scheme,
// host and port, or https on its hostname for a file without a usable one.
func TestOrigin(t *testing.T) {
	for name, tc := range map[string]struct{ origin, hostname, want string }{
		"nothing":                {"", "", ""},
		"a hostname alone":       {"", "t.example", "https://t.example"},
		"an origin":              {"https://t.example", "t.example", "https://t.example"},
		"a scheme and port":      {"http://t.localhost:8787", "t.localhost", "http://t.localhost:8787"},
		"a trailing slash":       {"http://t.localhost:8787/", "t.localhost", "http://t.localhost:8787"},
		"an origin that is none": {"t.example", "t.example", "https://t.example"},
	} {
		file := map[string]string{"HTTP_ORIGIN": tc.origin, HostnameEnv: tc.hostname}
		if got := Origin(func(name string) string { return file[name] }); got != tc.want {
			t.Errorf("%s: Origin = %q, want %q", name, got, tc.want)
		}
	}
}
