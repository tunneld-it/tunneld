// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package envutil is tunneld's environment as a process it starts gets it.
package envutil

import (
	"os"
	"slices"
	"strings"
	"sync"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/tunnel"
)

// Environ is tunneld's environment for a program it starts, without the
// tunnel's password, which a viewer at the program could try passwords
// against offline, or the tunnel's token, which holds its secret and its
// identity's token; nor the hooks' address, which a tunneld it starts would try to bind again. Matched
// without case, as Windows reads names. A program running as the same user
// can still read tunneld's own from /proc/<pid>/environ.
func Environ() []string {
	return without(hides)
}

// TerminalEnviron is Environ for a terminal tunneld serves, an exec:// one
// and the program in it, which anyone reaching the page can read: without
// any of tunneld's own TUNNELD_ or LIBTUNNEL_ names either, but
// TUNNELD_ENV, which names the run's token file for the program.
func TerminalEnviron() []string {
	return without(hidesFromTerminal)
}

// TerminalHidden is every name in tunneld's own environment that
// TerminalEnviron leaves out, for a shell in the terminal to unset again once
// its startup files have run, since they may export one back. Only names a
// shell can unset.
func TerminalHidden() []string {
	var names []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if hidesFromTerminal(name) && identifier(name) {
			names = append(names, name)
		}
	}
	return names
}

// hides is whether Environ leaves name out.
func hides(name string) bool {
	_, hid := hidden.Load(name)
	return hid || strings.EqualFold(name, v1.WWWAuthenticateEnv) || strings.EqualFold(name, tunnel.TokenEnv) ||
		name == v1.HooksAddrEnv
}

// hidesFromTerminal is whether TerminalEnviron leaves name out.
func hidesFromTerminal(name string) bool {
	upper := strings.ToUpper(name)
	return hides(name) || (strings.HasPrefix(upper, "TUNNELD_") || strings.HasPrefix(upper, "LIBTUNNEL_")) && upper != v1.CacheFileEnv
}

// without is tunneld's environment less every name hide answers true for.
func without(hide func(string) bool) []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return hide(name)
	})
}

// identifier is whether name is a shell variable's name.
func identifier(name string) bool {
	for i, r := range name {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return name != ""
}

// hidden is every name Hide was given.
var hidden sync.Map

// QuicWarningEnv is what quic-go reads to keep quiet about its receive
// buffer. One set in this process after it started stays out of Environ, and
// one this process was started with passes on.
const QuicWarningEnv = "QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING"

func init() { hideUnlessSet(QuicWarningEnv) }

// hideUnlessSet hides name unless this process has it set now.
func hideUnlessSet(name string) {
	if _, set := os.LookupEnv(name); !set {
		Hide(name)
	}
}

// Hide keeps names out of Environ for the rest of the process: variables
// set for tunneld itself, a run payload's LIBTUNNEL_ and TUNNELD_ among them,
// that no program it starts should see.
func Hide(names ...string) {
	for _, name := range names {
		hidden.Store(name, true)
	}
}
