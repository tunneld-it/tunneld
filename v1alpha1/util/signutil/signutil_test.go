// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package signutil

import (
	"strconv"
	"testing"
	"time"
)

// TestValid pins Valid: a signature for its path, secret and expiry, before
// then; never another path's, another secret's, after its expiry, one whose
// expiry was changed, or with no secret.
func TestValid(t *testing.T) {
	secret, now := []byte("secret"), time.Unix(1000, 0)
	expires := now.Add(10 * time.Minute)
	signature := Signature(secret, "/_tunneld/files/read/1.png", expires)
	until := strconv.FormatInt(expires.Unix(), 10)
	for name, tc := range map[string]struct {
		secret        []byte
		path, expires string
		signature     string
		now           time.Time
		want          bool
	}{
		"as signed":      {secret, "/_tunneld/files/read/1.png", until, signature, now, true},
		"another path":   {secret, "/_tunneld/files/read/2.png", until, signature, now, false},
		"another secret": {[]byte("other"), "/_tunneld/files/read/1.png", until, signature, now, false},
		"expired":        {secret, "/_tunneld/files/read/1.png", until, signature, expires, false},
		"expiry changed": {secret, "/_tunneld/files/read/1.png", strconv.FormatInt(expires.Unix()+600, 10), signature, now, false},
		"no secret":      {nil, "/_tunneld/files/read/1.png", until, signature, now, false},
		"garbled":        {secret, "/_tunneld/files/read/1.png", until, "!!", now, false},
	} {
		if got := Valid(tc.secret, tc.path, tc.expires, tc.signature, tc.now); got != tc.want {
			t.Errorf("Valid %s = %v, want %v", name, got, tc.want)
		}
	}
}
