package envutil

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	ltv1 "github.com/cnuss/libtunnel/v1"
	v1 "github.com/tunnel-pizza/tunneld/v1"
)

// TestEnviron pins the environment a program starts from: tunneld's own,
// without the tunnel's password, the mint token, the tunnel's spec or the
// hooks' address, which a tunneld it starts would bind again, under
// any spelling a case-blind environment would read as it. The hostname,
// which is no secret, stays.
func TestEnviron(t *testing.T) {
	t.Setenv(v1.WWWAuthenticateEnv, "Basic pw=x")
	t.Setenv(ltv1.TokenEnv, "a.mint.token")
	t.Setenv(ltv1.SpecEnv, `{"backend":"cloudflare"}`)
	t.Setenv(ltv1.HostnameEnv, "0t8qsb6pq3.tunneld.domain")
	t.Setenv(v1.HooksAddrEnv, ":32768")
	t.Setenv("TUNNELD_ENV_FIXTURE", "kept")
	got := Environ()
	for _, want := range []string{"TUNNELD_ENV_FIXTURE=kept", ltv1.HostnameEnv + "=0t8qsb6pq3.tunneld.domain"} {
		if !slices.Contains(got, want) {
			t.Errorf("Environ() lost %q: %q", want, got)
		}
	}
	for _, kv := range got {
		if name, _, _ := strings.Cut(kv, "="); strings.EqualFold(name, v1.WWWAuthenticateEnv) || strings.EqualFold(name, ltv1.TokenEnv) || strings.EqualFold(name, ltv1.SpecEnv) || name == v1.HooksAddrEnv {
			t.Errorf("Environ() kept %q", kv)
		}
	}
	if runtime.GOOS != "windows" {
		t.Setenv(strings.ToLower(v1.WWWAuthenticateEnv), "Basic pw=y")
		for _, kv := range Environ() {
			if name, _, _ := strings.Cut(kv, "="); strings.EqualFold(name, v1.WWWAuthenticateEnv) {
				t.Errorf("Environ() kept %q", kv)
			}
		}
	}
}
