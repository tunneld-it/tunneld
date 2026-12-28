// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// The tests for run.go. Most of what a run does is driven through the builder,
// against its fakes, in TestRun; what is pinned here is this package's own.
package run

import (
	"net/url"
	"testing"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestPublicURL pins the routing contract: with more than one origin every
// address carries a bare ?<id>, the parameter the tunnel's proxy consumes —
// the default origin included, since a plain URL routes by referer and cookie
// and so stops reaching the first once a browser has visited another. A
// valued parameter would be application data and route nowhere, so the
// bareness is half the assertion and the explicit first is the other half.
//
// A lone origin is named by its ?<id> too; a run with none has nothing to
// name and gets the plain URL. The tunnel URL itself must survive unmodified either way, since every
// later call derives from it.
func TestPublicURL(t *testing.T) {
	public, err := url.Parse("https://foo.tunneld.domain/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	two := origins.New(origins.WithOrigins(
		origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:3000"}),
		origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:4000"}),
	)).All()

	cases := []struct {
		name string
		all  []v1.Origin
		i    int
		want string
	}{
		{"no origin is plain", nil, 0, "https://foo.tunneld.domain/"},
		{"lone origin is explicit", two[:1], 0, "https://foo.tunneld.domain/?" + two[0].ID()},
		{"default origin is explicit", two, 0, "https://foo.tunneld.domain/?" + two[0].ID()},
		{"second origin", two, 1, "https://foo.tunneld.domain/?" + two[1].ID()},
	}
	for _, tc := range cases {
		if got := publicURL(public, tc.all, tc.i); got != tc.want {
			t.Errorf("%s: publicURL(_, %d origins, %d) = %q, want %q", tc.name, len(tc.all), tc.i, got, tc.want)
		}
	}
	if public.RawQuery != "" {
		t.Errorf("publicURL mutated its argument: RawQuery = %q, want empty", public.RawQuery)
	}
}
