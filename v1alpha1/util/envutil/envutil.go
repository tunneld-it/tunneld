// Package envutil is tunneld's environment as a process it starts gets it.
package envutil

import (
	"os"
	"slices"
	"strings"
	"sync"

	ltv1 "github.com/cnuss/libtunnel/v1"
	v1 "github.com/tunnel-pizza/tunneld/v1"
)

// Environ is tunneld's environment for a program it starts, without the
// tunnel's password, which a viewer at the program could try passwords
// against offline, the mint credential, which mints in its owner's name, the
// spec libtunnel exports, which holds the tunnel's secret, or a record id,
// tunneld's or libtunnel's, which mints that secret back; nor the hooks'
// address, which a tunneld it starts would try to bind again. Matched
// without case, as Windows reads names. A program running as the same user
// can still read tunneld's own from /proc/<pid>/environ.
func Environ() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		_, hid := hidden.Load(name)
		return hid || strings.EqualFold(name, v1.WWWAuthenticateEnv) || strings.EqualFold(name, ltv1.TokenEnv) || strings.EqualFold(name, ltv1.SpecEnv) ||
			strings.EqualFold(name, v1.RecordIDEnv) || strings.EqualFold(name, ltv1.CloudflareRecordIDEnv) || name == v1.HooksAddrEnv
	})
}

// ApplyRecordID is TUNNELD_RECORD_ID's short circuit, from a provider that
// knows the run's environment: set, the record is libtunnel's
// (LIBTUNNEL__CLOUDFLARE_RECORD_ID), the cache is off, the mint waits for no
// DNS to spread, and the tunnel is up at its first edge connection. Unset, it
// touches nothing. Called at startup and again once a run payload's env is
// set, so a record id from either mints the same way.
func ApplyRecordID() {
	record := os.Getenv(v1.RecordIDEnv)
	if record == "" {
		return
	}
	_ = os.Setenv(ltv1.CloudflareRecordIDEnv, record)
	_ = os.Setenv(v1.NoCacheEnv, "1")
	_ = os.Setenv(ltv1.CloudflareMintWaitEnv, "0")
	_ = os.Setenv(v1.ReadyOnConnectEnv, "true")
}

// hidden is every name Hide was given.
var hidden sync.Map

// QuicWarningEnv is what quic-go reads to keep quiet about its receive
// buffer. libtunnel sets it in this process when unset; one it set stays out
// of Environ, and one this process was started with passes on.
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
