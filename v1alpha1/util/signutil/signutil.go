// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package signutil signs a path under the tunnel's control path for a while,
// so a URL to it opens without the tunnel's secret until it expires.
package signutil

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"time"
)

// Signature is path's signature until expires, base64url: an HMAC-SHA256 keyed
// by secret over the version, path and expiry, so neither can be changed.
func Signature(secret []byte, path string, expires time.Time) string {
	return base64.RawURLEncoding.EncodeToString(mac(secret, path, expires.Unix()))
}

// Valid is whether signature is path's until expires, given as the unix
// seconds a URL carries, and now is before then: false for anything else,
// a secret of none included.
func Valid(secret []byte, path, expires, signature string, now time.Time) bool {
	if len(secret) == 0 {
		return false
	}
	until, err := strconv.ParseInt(expires, 10, 64)
	if err != nil || now.Unix() >= until {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(signature)
	return err == nil && hmac.Equal(got, mac(secret, path, until))
}

// mac is the HMAC of the version, path and expiry, one per line.
func mac(secret []byte, path string, expires int64) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("v1.file\n" + path + "\n" + strconv.FormatInt(expires, 10)))
	return m.Sum(nil)
}
