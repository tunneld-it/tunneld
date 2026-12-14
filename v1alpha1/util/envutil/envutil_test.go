package envutil

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/tunnel"
)

// TestEnviron pins the environment a program starts from: tunneld's own,
// without the tunnel's password, the create request token, the tunnel's spec or the
// hooks' address, which a tunneld it starts would bind again, under
// any spelling a case-blind environment would read as it. The hostname,
// which is no secret, stays.
func TestEnviron(t *testing.T) {
	t.Setenv(v1.WWWAuthenticateEnv, "Basic pw=x")
	t.Setenv(tunnel.TokenEnv, "a.create.token")
	t.Setenv(tunnel.SpecEnv, `{"backend":"cloudflare"}`)
	t.Setenv(tunnel.HostnameEnv, "0t8qsb6pq3.tunneld.domain")
	t.Setenv(v1.HooksAddrEnv, ":32768")
	t.Setenv(v1.RecordIDEnv, "rec-1")
	t.Setenv(tunnel.RecordIDEnv, "rec-1")
	t.Setenv("TUNNELD_ENV_FIXTURE", "kept")
	got := Environ()
	for _, want := range []string{"TUNNELD_ENV_FIXTURE=kept", tunnel.HostnameEnv + "=0t8qsb6pq3.tunneld.domain"} {
		if !slices.Contains(got, want) {
			t.Errorf("Environ() lost %q: %q", want, got)
		}
	}
	for _, kv := range got {
		if name, _, _ := strings.Cut(kv, "="); strings.EqualFold(name, v1.WWWAuthenticateEnv) || strings.EqualFold(name, tunnel.TokenEnv) || strings.EqualFold(name, tunnel.SpecEnv) ||
			strings.EqualFold(name, v1.RecordIDEnv) || strings.EqualFold(name, tunnel.RecordIDEnv) || name == v1.HooksAddrEnv {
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

// TestTerminalEnviron pins a served terminal's environment: Environ's, less
// every TUNNELD_ and LIBTUNNEL_ name but TUNNELD_ENV; Environ itself keeps
// them; and TerminalHidden lists exactly those left out that a shell can
// unset.
func TestTerminalEnviron(t *testing.T) {
	t.Setenv(v1.ProviderEnv, "prov")
	t.Setenv(v1.RecordIDEnv, "rec")
	t.Setenv(tunnel.HostnameEnv, "host")
	t.Setenv("LIBTUNNEL_ENV_FIXTURE", "0")
	t.Setenv(v1.SpecPathEnv, "/spec.env")
	t.Setenv("TUNNELD_ENV_FIXTURE", "x")
	t.Setenv("APP_ENV_FIXTURE", "kept")
	terminal := strings.Join(TerminalEnviron(), "\n")
	for _, want := range []string{v1.SpecPathEnv + "=/spec.env", "APP_ENV_FIXTURE=kept"} {
		if !strings.Contains(terminal, want) {
			t.Errorf("TerminalEnviron() lost %q", want)
		}
	}
	for _, name := range []string{v1.ProviderEnv, v1.RecordIDEnv, tunnel.HostnameEnv, "LIBTUNNEL_ENV_FIXTURE", "TUNNELD_ENV_FIXTURE"} {
		if strings.Contains(terminal, name+"=") {
			t.Errorf("TerminalEnviron() kept %s", name)
		}
	}
	programs := strings.Join(Environ(), "\n")
	for _, want := range []string{v1.ProviderEnv + "=prov", tunnel.HostnameEnv + "=host"} {
		if !strings.Contains(programs, want) {
			t.Errorf("Environ() lost %q, which only a terminal leaves out", want)
		}
	}
	hidden := TerminalHidden()
	for _, name := range []string{v1.ProviderEnv, v1.RecordIDEnv, tunnel.HostnameEnv, "LIBTUNNEL_ENV_FIXTURE", "TUNNELD_ENV_FIXTURE"} {
		if !slices.Contains(hidden, name) {
			t.Errorf("TerminalHidden() = %q, missing %s", hidden, name)
		}
	}
	if slices.Contains(hidden, v1.SpecPathEnv) || slices.Contains(hidden, "APP_ENV_FIXTURE") {
		t.Errorf("TerminalHidden() = %q, want neither TUNNELD_ENV nor another program's name", hidden)
	}
}

// TestHide pins a hidden name kept out of Environ from then on, while it
// stays set in tunneld's own environment, and a name never hidden passed on.
func TestHide(t *testing.T) {
	t.Setenv("TUNNELD_TEST_HIDDEN", "secret")
	t.Setenv("TUNNELD_TEST_SHOWN", "plain")
	Hide("TUNNELD_TEST_HIDDEN")
	env := strings.Join(Environ(), "\n")
	if strings.Contains(env, "TUNNELD_TEST_HIDDEN=") || !strings.Contains(env, "TUNNELD_TEST_SHOWN=plain") {
		t.Errorf("Environ = %q, want the hidden name out and the other in", env)
	}
	if os.Getenv("TUNNELD_TEST_HIDDEN") != "secret" {
		t.Error("Hide unset the variable, want it kept for tunneld itself")
	}
}

// TestApplyRecordID pins TUNNELD_RECORD_ID's short circuit: set, the record
// is the engine's and the cache is off; unset, neither is touched.
func TestApplyRecordID(t *testing.T) {
	for _, record := range []string{"rec-1", ""} {
		t.Run("record "+record, func(t *testing.T) {
			t.Setenv(v1.RecordIDEnv, record)
			for _, name := range []string{tunnel.RecordIDEnv, v1.NoCacheEnv} {
				t.Setenv(name, "")
			}
			ApplyRecordID()
			want := map[string]string{tunnel.RecordIDEnv: record, v1.NoCacheEnv: "1"}
			for name, value := range want {
				if record == "" {
					value = ""
				}
				if got := os.Getenv(name); got != value {
					t.Errorf("%s = %q, want %q", name, got, value)
				}
			}
		})
	}
}

// TestHideUnlessSet pins a name hidden unless this process had it when asked:
// set later, as libtunnel sets QuicWarningEnv, it stays out of Environ; set
// already, by whoever started tunneld, it passes on.
func TestHideUnlessSet(t *testing.T) {
	t.Setenv("TUNNELD_TEST_LATE", "")
	os.Unsetenv("TUNNELD_TEST_LATE")
	hideUnlessSet("TUNNELD_TEST_LATE")
	t.Setenv("TUNNELD_TEST_LATE", "true")
	t.Setenv("TUNNELD_TEST_CALLERS", "true")
	hideUnlessSet("TUNNELD_TEST_CALLERS")
	env := strings.Join(Environ(), "\n")
	if strings.Contains(env, "TUNNELD_TEST_LATE=") || !strings.Contains(env, "TUNNELD_TEST_CALLERS=true") {
		t.Errorf("Environ() = %q, want the name set later hidden and the caller's passed on", env)
	}
	if _, hid := hidden.Load(QuicWarningEnv); !hid {
		t.Skipf("%s was set when this test started", QuicWarningEnv)
	}
	t.Setenv(QuicWarningEnv, "true")
	if strings.Contains(strings.Join(Environ(), "\n"), QuicWarningEnv+"=") {
		t.Errorf("Environ() kept %s, set after start", QuicWarningEnv)
	}
}
