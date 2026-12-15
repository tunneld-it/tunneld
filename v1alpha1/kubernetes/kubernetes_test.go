// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package kubernetes

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestPod pins a pod: both of the kubelet's service variables set, and
// neither alone.
func TestPod(t *testing.T) {
	for _, tc := range []struct {
		host, port string
		want       bool
	}{{"10.96.0.1", "443", true}, {"10.96.0.1", "", false}, {"", "443", false}, {"", "", false}} {
		t.Setenv("KUBERNETES_SERVICE_HOST", tc.host)
		t.Setenv("KUBERNETES_SERVICE_PORT", tc.port)
		if got := New().Pod(); got != tc.want {
			t.Errorf("host %q port %q: Pod = %v, want %v", tc.host, tc.port, got, tc.want)
		}
	}
}

// TestServiceLinks pins service links: the kubernetes service's address and
// port both set.
func TestServiceLinks(t *testing.T) {
	t.Setenv("KUBERNETES_PORT_443_TCP_ADDR", "10.96.0.1")
	t.Setenv("KUBERNETES_PORT_443_TCP_PORT", "")
	if New().ServiceLinks() {
		t.Error("ServiceLinks with a port missing, want false")
	}
	t.Setenv("KUBERNETES_PORT_443_TCP_PORT", "443")
	if !New().ServiceLinks() {
		t.Error("ServiceLinks with both, want true")
	}
}

// TestServiceAccount pins the token: a file there, and not a directory or
// nothing.
func TestServiceAccount(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if New(WithToken(token)).ServiceAccount() {
		t.Error("no token, want false")
	}
	if New(WithToken(dir)).ServiceAccount() {
		t.Error("a directory, want false")
	}
	if err := os.WriteFile(token, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !New(WithToken(token)).ServiceAccount() {
		t.Error("a token, want true")
	}
}

// TestPiped pins kubectl debug -i: a pipe on stdin in a pod; not outside one,
// and not a file or a reader that is no file.
func TestPiped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no pod's container is Windows")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	file, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })

	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if New().Piped(r) {
		t.Error("a pipe outside a pod, want false")
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	if !New().Piped(r) {
		t.Error("a pipe in a pod, want true")
	}
	if New().Piped(file) || New().Piped(strings.NewReader("")) {
		t.Error("a file or a reader in a pod, want false")
	}
}
