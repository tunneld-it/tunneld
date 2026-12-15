// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package v1alpha1

import (
	"bytes"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	v1 "github.com/tunneld-it/tunneld/v1"

	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestVersionStampWins pins the release-stamp precedence: when the build
// stamps the version (via -ldflags -X), Version returns it verbatim, ahead of
// any build-info resolution.
func TestVersionStampWins(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })

	version = "v9.9.9"
	if got := Version(); got != "v9.9.9" {
		t.Errorf("Version() = %q, want the stamp v9.9.9", got)
	}
}

// TestVersionFallbackNonEmpty pins that Version always self-identifies: with
// no stamp it derives an identifier from build info (module version, main
// version, or "devel") and never returns "".
func TestVersionFallbackNonEmpty(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })

	version = ""
	if got := Version(); got == "" {
		t.Error("Version() = empty with no stamp, want a derived identifier")
	}
}

// TestVersionDevelBeatsUnknown pins the `go run` case. That toolchain path
// skips VCS stamping, so the only thing build info carries is Main.Version
// "(devel)" — and reporting "unknown" there reads as a broken build rather
// than an unreleased one.
func TestVersionDevelBeatsUnknown(t *testing.T) {
	// Version's own "(devel)" branch is what turns that into "devel"; the
	// build running this test may carry a real stamp, so assert the rule
	// rather than the value.
	if got := Version(); got == "" || got == "unknown" {
		t.Errorf("Version() = %q, want a self-identifying value", got)
	}
}

// TestVersionLineNamesTheCache pins the third number a bug report needs. Which
// token a run replayed is the question behind every report of a hostname that
// changed when it should not have, and the key is the whole answer.
// TestUserAgentIsTunneldAndItsVersion pins the product token the create request sees:
// tunneld, a slash, and the release this build is — nothing else, since
// the create request appends the platform comment after it.
func TestUserAgentIsTunneldAndItsVersion(t *testing.T) {
	if got, want := UserAgent(), "tunneld/"+Version(); got != want {
		t.Errorf("UserAgent() = %q, want %q", got, want)
	}
}

func TestVersionLineNamesTheCache(t *testing.T) {
	u, err := url.Parse("http://localhost:3000")
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	o := origins.New(origins.WithDir("/work/project"), origins.WithOrigins(origins.NewOrigin(u)))

	line := VersionLine(o)
	if !strings.Contains(line, "cache "+o.Key()) {
		t.Errorf("VersionLine() = %q, want the cache key %q in it", line, o.Key())
	}
	if !strings.Contains(line, Version()) {
		t.Errorf("VersionLine() = %q, want the version in it", line)
	}

	// Nothing to name before a run has origins — the frame's banner is built
	// in New, before a flag has been parsed.
	for _, empty := range []Origins{nil, origins.New(origins.WithDir("/work/project"))} {
		if got := VersionLine(empty); strings.Contains(got, "cache ") {
			t.Errorf("VersionLine(%v) = %q, want no cache clause", empty, got)
		}
	}
}

// TestBannerLinksTheNameHome pins the build line every shared terminal
// shows along its frame: VersionLine's own words, with tunneld's name, and
// only the name, marked as a link to the provider. The query says a frame
// sent the visit and which release drew it, and nothing else: the tunnel's
// hostname above all is its only credential, and a link on every shared page
// is the last place it may go.
func TestBannerLinksTheNameHome(t *testing.T) {
	t.Setenv(v1.ProviderEnv, "tunneld.it")
	line := (&BuilderImpl{}).banner()
	if got, want := ansi.Strip(line), VersionLine(nil); got != want {
		t.Errorf("banner() reads %q, want VersionLine's %q", got, want)
	}

	target, rest, ok := strings.Cut(strings.TrimPrefix(line, "\x1b]8;;"), "\a")
	if !ok || !strings.HasPrefix(line, "\x1b]8;;") {
		t.Fatalf("banner() = %q, want it opening with a hyperlink", line)
	}
	if name, _, _ := strings.Cut(rest, ansi.ResetHyperlink()); name != "tunneld" {
		t.Errorf("banner() links %q, want tunneld's name alone", name)
	}

	home, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parsing the link %q: %v", target, err)
	}
	if home.Scheme != "https" || home.Host != "tunneld.it" || home.Path != "/" {
		t.Errorf("banner() links %s, want the provider, https://tunneld.it/", home)
	}
	want := url.Values{"utm_source": {"tunneld"}, "utm_medium": {"frame"}, "utm_term": {Version()}}
	if got := home.Query(); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("banner() links with the query %v, want exactly %v", got, want)
	}
}

// TestVersionSubcommandReadsTheEnvironment pins that `tunneld version` reports
// the cache a run here would actually use.
//
// applyEnv binds a variable onto the flag that mirrors it, and cobra hands the
// hook the command being executed — which for a subcommand is the subcommand,
// whose flag set does not hold --no-cache. Without the version command
// applying the environment to its parent, the banner names a key for a cache
// the environment has already turned off.
func TestVersionSubcommandReadsTheEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		cached    bool
	}{
		{name: "unset", cached: true},
		{name: "false", env: "false", cached: true},
		{name: "true", env: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(v1.NoCacheEnv, tc.env)
			var out bytes.Buffer

			cmd := New(WithOrigin(":3000"), WithStdout(&out)).Command()
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"version"})
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatalf("version: %v", err)
			}

			if named := strings.Contains(out.String(), "cache "); named != tc.cached {
				t.Errorf("%s=%q: banner names a cache = %v, want %v: %q", v1.NoCacheEnv, tc.env, named, tc.cached, out.String())
			}
		})
	}
}
