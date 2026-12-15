// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package trustutil is the trust set for the connections tunneld makes on its
// own behalf: the provider, its relay, and the issuer whose tokens it checks.
package trustutil

import (
	"crypto/x509"
	"encoding/pem"
	"sync"

	"github.com/breml/rootcerts/embedded"
)

// Pool is the host's store when it has one, with the Mozilla roots compiled
// into the binary on top, so a scratch, busybox or distroless image without
// ca-certificates still verifies. Parsed once per process. A host with no
// store is not an error: the embedded roots are the pool then.
var Pool = sync.OnceValue(func() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	for rest := []byte(embedded.MozillaCACertificatesPEM()); ; {
		block, remainder := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = remainder
		if block.Type != "CERTIFICATE" {
			continue
		}
		if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
			pool.AddCert(cert)
		}
	}
	return pool
})
