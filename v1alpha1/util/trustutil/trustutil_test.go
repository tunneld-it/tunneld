// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package trustutil

import (
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/breml/rootcerts/embedded"
)

// TestPool pins the embedded roots in the pool: a chain to the bundle's first
// root verifies against it, whatever the host's store holds, and Pool is one
// pool per process.
func TestPool(t *testing.T) {
	block, _ := pem.Decode([]byte(embedded.MozillaCACertificatesPEM()))
	if block == nil {
		t.Fatal("the embedded bundle has no certificate")
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.Verify(x509.VerifyOptions{Roots: Pool(), CurrentTime: root.NotBefore.Add(root.NotAfter.Sub(root.NotBefore) / 2)}); err != nil {
		t.Errorf("the bundle's first root does not verify against Pool: %v", err)
	}
	if Pool() != Pool() {
		t.Error("Pool built twice, want one pool per process")
	}
}
