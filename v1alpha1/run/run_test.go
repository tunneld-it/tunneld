// The tests for run.go. Most of what a run does is driven through the builder,
// against its fakes, in TestRun; what is pinned here is this package's own.
package run

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	ltv1 "github.com/cnuss/libtunnel/v1"
	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/auth"
	"github.com/tunnel-pizza/tunneld/v1alpha1/origins"
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/envutil"
	"net/http"
)

// TestPublicURL pins the routing contract: with more than one origin every
// address carries a bare ?i, the parameter the tunnel's proxy consumes — the
// default origin included, since a plain URL routes by referer and cookie and
// so stops reaching origin 0 once a browser has visited ?1. A valued parameter
// ("?1=x") would be application data and route nowhere, so the bareness is
// half the assertion and the explicit ?0 is the other half.
//
// A lone origin has nothing to route between and gets the plain URL. The
// tunnel URL itself must survive unmodified either way, since every later call
// derives from it.
func TestPublicURL(t *testing.T) {
	public, err := url.Parse("https://foo.tunneld.domain/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	cases := []struct {
		name string
		i, n int
		want string
	}{
		{"lone origin is plain", 0, 1, "https://foo.tunneld.domain/"},
		{"default origin is explicit when it can be confused", 0, 2, "https://foo.tunneld.domain/?0"},
		{"second origin", 1, 2, "https://foo.tunneld.domain/?1"},
		{"double digits", 12, 13, "https://foo.tunneld.domain/?12"},
	}
	for _, tc := range cases {
		if got := publicURL(public, tc.i, tc.n); got != tc.want {
			t.Errorf("%s: publicURL(_, %d, %d) = %q, want %q", tc.name, tc.i, tc.n, got, tc.want)
		}
	}
	if public.RawQuery != "" {
		t.Errorf("publicURL mutated its argument: RawQuery = %q, want empty", public.RawQuery)
	}
}

// TestSameSpec pins what counts as the spec a tunnel already has: the same
// JSON, however it is spaced or its keys ordered, with numbers compared as
// written — and anything that is not JSON compared as it is.
func TestSameSpec(t *testing.T) {
	const saved = `{"backend":"cloudflare","spec":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0","port":7844}}`
	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{"byte for byte", saved, saved, true},
		{"keys reordered", saved, `{"spec":{"port":7844,"secret":"c2VjcmV0","hostname":"0tk.tunneld.domain"},"backend":"cloudflare"}`, true},
		{"spaced out", saved, "{ \"backend\" : \"cloudflare\",\n \"spec\": {\"hostname\":\"0tk.tunneld.domain\", \"secret\":\"c2VjcmV0\", \"port\": 7844} }\n", true},
		{"another secret", saved, `{"backend":"cloudflare","spec":{"hostname":"0tk.tunneld.domain","secret":"b3RoZXI=","port":7844}}`, false},
		{"a key missing", saved, `{"backend":"cloudflare","spec":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0"}}`, false},
		{"a number as written", `{"n":1}`, `{"n":1.0}`, false},
		{"numbers past a float's precision", `{"n":9007199254740993}`, `{"n":9007199254740992}`, false},
		{"empty against a spec", "", saved, false},
		{"not JSON, equal", "patched", "patched", true},
		{"not JSON, different", "patched", "other", false},
		{"two values are not one spec", saved + saved, saved, false},
	} {
		if got := sameSpec(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: sameSpec = %v, want %v", tc.name, got, tc.want)
		}
		if got := sameSpec(tc.b, tc.a); got != tc.want {
			t.Errorf("%s, swapped: sameSpec = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestMessagesOnly pins what is a change to the messages alone, which the
// run applies live, and what is a new tunnel: every other field is compared
// as JSON, so a reformatted envelope with the same messages is neither.
func TestMessagesOnly(t *testing.T) {
	const saved = `{"backend":"cloudflare","hostname":"0tk.tunneld.domain","spec":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0"},"metadata":{"record_id":"r1"},"messages":["warn","tip"]}`
	for _, tc := range []struct {
		name, next string
		want       bool
		messages   []string
	}{
		{"the warning dropped", `{"backend":"cloudflare","hostname":"0tk.tunneld.domain","spec":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0"},"metadata":{"record_id":"r1"},"messages":["tip"]}`, true, []string{"tip"}},
		{"all messages gone", `{"backend":"cloudflare","hostname":"0tk.tunneld.domain","spec":{"secret":"c2VjcmV0","hostname":"0tk.tunneld.domain"},"metadata":{"record_id":"r1"}}`, true, nil},
		{"reordered, same messages", `{"messages":["warn","tip"],"metadata":{"record_id":"r1"},"spec":{"secret":"c2VjcmV0","hostname":"0tk.tunneld.domain"},"hostname":"0tk.tunneld.domain","backend":"cloudflare"}`, false, nil},
		{"another secret", `{"backend":"cloudflare","hostname":"0tk.tunneld.domain","spec":{"hostname":"0tk.tunneld.domain","secret":"b3RoZXI="},"metadata":{"record_id":"r1"},"messages":["tip"]}`, false, nil},
		{"another record", `{"backend":"cloudflare","hostname":"0tk.tunneld.domain","spec":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0"},"metadata":{"record_id":"r2"},"messages":["tip"]}`, false, nil},
		{"another hostname", `{"backend":"cloudflare","hostname":"0tz.tunneld.domain","spec":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0"},"metadata":{"record_id":"r1"},"messages":["tip"]}`, false, nil},
		{"another backend", `{"backend":"other","hostname":"0tk.tunneld.domain","spec":{"hostname":"0tk.tunneld.domain","secret":"c2VjcmV0"},"metadata":{"record_id":"r1"},"messages":["tip"]}`, false, nil},
		{"not JSON", "patched", false, nil},
	} {
		got, ok := messagesOnly(tc.next, saved)
		if ok != tc.want || ok && !slices.Equal(got, tc.messages) {
			t.Errorf("%s: messagesOnly = %q, %v; want %q, %v", tc.name, got, ok, tc.messages, tc.want)
		}
	}
}

// gateOf is an Auth whose header carries gate.
type gateOf string

// The rest of auth.Auth, which the run never asks of it.
func (gateOf) Handler(next http.Handler) http.Handler                              { return next }
func (gateOf) Handlers(string) map[string]func(http.ResponseWriter, *http.Request) { return nil }
func (gateOf) Set(string) error                                                    { return nil }
func (gateOf) Value() string                                                       { return "" }
func (gateOf) Unauthorized(http.ResponseWriter, *http.Request)                     {}
func (gateOf) ResourceMetadata(http.ResponseWriter, *http.Request)                 {}
func (gateOf) Bearer(*http.Request, string) (auth.Access, bool, error) {
	return auth.Access{}, false, nil
}
func (g gateOf) Header() (string, string) { return v1.AuthenticateHeader, string(g) }

// TestAuth pins the gate a mint is told about: the auth's own public form,
// public ("") by default, and a nil auth keeps that rather than leaving mint
// a nil to call.
func TestAuth(t *testing.T) {
	for name, tc := range map[string]struct {
		opts []Option
		want string
	}{
		"by default, public": {nil, ""},
		"given":              {[]Option{WithAuth(gateOf(`Basic charset="UTF-8"`))}, `Basic charset="UTF-8"`},
		"nil keeps public":   {[]Option{WithAuth(nil)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if name, got := New(tc.opts...).auth.Header(); name != v1.AuthenticateHeader || got != tc.want {
				t.Errorf("auth.Header() = %q, %q; want %s, %q", name, got, v1.AuthenticateHeader, tc.want)
			}
		})
	}
}

// TestOriginsHeader pins what a mint tells the provider about the origins:
// every one, in order, as scheme, host and path only. Credentials, a query
// and a fragment can carry secrets, so they never leave the machine.
func TestOriginsHeader(t *testing.T) {
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	for name, tc := range map[string]struct {
		urls []string
		want string
	}{
		"one exec":  {[]string{"exec:///bin/bash"}, "exec:///bin/bash"},
		"in order":  {[]string{"http://localhost:3000", "exec:///usr/bin/htop"}, "http://localhost:3000, exec:///usr/bin/htop"},
		"no secret": {[]string{"http://user:pw@localhost:3000/app?token=x#frag"}, "http://localhost:3000/app"},
		"none":      {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var opts []origins.Option
			for _, raw := range tc.urls {
				opts = append(opts, origins.WithOrigins(origins.NewOrigin(parse(raw))))
			}
			key, got := originsHeader(origins.New(opts...))
			if key != v1.OriginsHeader || got != tc.want {
				t.Errorf("originsHeader = %q, %q; want %s, %q", key, got, v1.OriginsHeader, tc.want)
			}
		})
	}
}

// TestHostHeader pins what a mint tells the provider about the machine: its
// hostname, the HOSTNAME a run saves, so localhost in an origin has a name.
func TestHostHeader(t *testing.T) {
	want, err := os.Hostname()
	if err != nil {
		t.Skipf("os.Hostname: %v", err)
	}
	key, got := hostHeader()
	if key != v1.HostHeader || got != want {
		t.Errorf("hostHeader = %q, %q; want %s, %q", key, got, v1.HostHeader, want)
	}
}

// TestAgentHeader pins what a mint tells the provider about the agent host
// that started the run: AI_AGENT as it is, and empty when nothing set it.
func TestAgentHeader(t *testing.T) {
	for _, want := range []string{"", "opencode"} {
		t.Setenv("AI_AGENT", want)
		key, got := agentHeader()
		if key != v1.AgentHeader || got != want {
			t.Errorf("agentHeader = %q, %q; want %s, %q", key, got, v1.AgentHeader, want)
		}
	}
}

// TestWithToken pins the mint's credential: anonymous by default, what the
// token finds once one is set, and a nil token leaving it as it was.
func TestWithToken(t *testing.T) {
	if got := New().token(t.Context()); got != "" {
		t.Errorf("the default credential = %q, want anonymous", got)
	}
	found := WithToken(func(context.Context) string { return "c" })
	if got := New(found).token(t.Context()); got != "c" {
		t.Errorf("credential = %q, want the token's", got)
	}
	if got := New(found, WithToken(nil)).token(t.Context()); got != "c" {
		t.Errorf("credential after WithToken(nil) = %q, want it kept", got)
	}
}

// TestSetEnv pins a run payload's env applied before the first mint: the
// password to the live gate and the cache, never the environment; the
// provider as libtunnel's; every other name set in tunneld's own environment,
// those named LIBTUNNEL_ or TUNNELD_ hidden from the programs it starts, the
// rest passed on, any other TUNNELD_ one said to come too late, and a name
// the environment won't take skipped.
func TestSetEnv(t *testing.T) {
	for _, name := range []string{"LIBTUNNEL__TEST_RECORD_ID", "TUNNELD_TEST_PAYLOAD", "APP_TEST_PAYLOAD", v1.WWWAuthenticateEnv, v1.ProviderEnv, ltv1.CloudflareProviderEnv} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	const password = `Basic pw="$pbkdf2-sha256$i=600000$dHVubmVsLnBpenphL3YwMQ$UFtjhDQ2L2Fb/DQXWXQx19Nx2YTuaTLDIhGHp3Vdn24"`
	var logged strings.Builder
	gate := auth.New()
	r := New(WithAuth(gate), WithLog(slog.New(slog.NewTextHandler(&logged, nil))))
	r.setEnv(map[string]string{
		"LIBTUNNEL__TEST_RECORD_ID": "abc",
		"TUNNELD_TEST_PAYLOAD":      "t",
		"APP_TEST_PAYLOAD":          "a",
		"BAD=NAME":                  "x",
		v1.WWWAuthenticateEnv:       password,
		v1.ProviderEnv:              "example.test",
	})
	for name, want := range map[string]string{"LIBTUNNEL__TEST_RECORD_ID": "abc", "TUNNELD_TEST_PAYLOAD": "t", "APP_TEST_PAYLOAD": "a", ltv1.CloudflareProviderEnv: "example.test"} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if gate.Value() != password {
		t.Errorf("the gate = %q, want the payload's password", gate.Value())
	}
	if _, set := os.LookupEnv(v1.WWWAuthenticateEnv); set {
		t.Error("the password reached the environment, which the programs inherit")
	}
	env := strings.Join(envutil.Environ(), "\n")
	if strings.Contains(env, "LIBTUNNEL__TEST_RECORD_ID=") || strings.Contains(env, "TUNNELD_TEST_PAYLOAD=") || !strings.Contains(env, "APP_TEST_PAYLOAD=a") {
		t.Errorf("programs' environment = %q, want LIBTUNNEL_ and TUNNELD_ hidden, the rest passed on", env)
	}
	if !strings.Contains(logged.String(), "TUNNELD_TEST_PAYLOAD") || strings.Contains(logged.String(), "name="+v1.ProviderEnv) {
		t.Errorf("logged %q, want the late TUNNELD_ variable said, and not the provider, which is applied", logged.String())
	}
}

// TestCheckEnv pins what a run payload's env is refused for: a password
// that won't parse. Public ("") and a well-formed one pass, as does no
// password at all.
func TestCheckEnv(t *testing.T) {
	for value, ok := range map[string]bool{"": true, `Basic pw="$pbkdf2-sha256$i=600000$dHVubmVsLnBpenphL3YwMQ$UFtjhDQ2L2Fb/DQXWXQx19Nx2YTuaTLDIhGHp3Vdn24"`: true, "Nonsense scheme": false} {
		err := checkEnv(map[string]string{v1.WWWAuthenticateEnv: value})
		if (err == nil) != ok {
			t.Errorf("checkEnv(%q) = %v, want ok %v", value, err, ok)
		}
	}
	if err := checkEnv(map[string]string{"APP": "x"}); err != nil {
		t.Errorf("checkEnv with no password = %v", err)
	}
}
