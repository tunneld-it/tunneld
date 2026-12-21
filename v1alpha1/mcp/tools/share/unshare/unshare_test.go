// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package unshare

import (
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestUnshareListing pins how unshare is listed: destructive, closed-world,
// and an id it requires.
func TestUnshareListing(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if a := listed.Annotations; a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Errorf("annotations = %+v, want destructive, closed world", a)
	}
	schema, _ := json.Marshal(listed.InputSchema)
	var in struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schema, &in); err != nil || !slices.Equal(in.Required, []string{"id"}) {
		t.Errorf("input schema %s, want id required", schema)
	}
}

// removing stands in for the run's servers: Remove keeps what it was asked
// to end; Announce keeps what it was told.
type removing struct {
	attach.Attached
	removed   []v1.Origin
	announced []string
}

func (r *removing) Remove(o v1.Origin) error { r.removed = append(r.removed, o); return nil }
func (r *removing) Announce(public []string) { r.announced = public }

// run is a run started with :3000, then sharing :4000 and a program served
// on loopback, with a tunnel, a file and servers that record what they are
// asked.
func setup(t *testing.T) (tool.Context, *origins.OriginsImpl, *removing, *cache.CacheImpl, v1.Origin, v1.Origin) {
	t.Helper()
	list := origins.New(origins.WithOrigins(tooltest.Origins(t, "http://localhost:3000").All()...))
	port := list.Append(origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:4000"}))
	program := list.AppendServed(origins.NewOrigin(&url.URL{Scheme: "exec", Path: "/bin/sh"}), &url.URL{Scheme: "http", Host: "127.0.0.1:5000"})
	tracked := cache.New(cache.WithDir(t.TempDir()), cache.WithOrigins(list), cache.WithToken(`{"token":{}}`), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "0tabc.tunneld.domain"}))
	servers := &removing{}
	return tool.Context{Origins: list, Attached: servers, Cache: tracked, Log: slog.New(slog.DiscardHandler)}, list, servers, tracked, port, program
}

// TestUnshare pins an unshare: by id or by address, the origin leaves the
// run and its server is asked to end; the rest keep their ids; every served
// origin is told its address again; the run's file no longer lists it; and
// the answer is what was unshared, at the address it had.
func TestUnshare(t *testing.T) {
	c, list, servers, tracked, port, program := setup(t)

	r, out, err := run()(c, t.Context(), &sdk.CallToolRequest{}, In{ID: port.ID()})
	if err != nil || r != nil || len(out.Sessions) != 1 || out.Sessions[0].ID != port.ID() || out.Sessions[0].Ref != "localhost:4000" {
		t.Fatalf("unshare(port) = %+v, %+v, %v; want the port", r, out, err)
	}
	if want := "https://0tabc.tunneld.domain/?" + port.ID(); out.Sessions[0].Address != want {
		t.Errorf("unshare(port) answered address %q, want %q", out.Sessions[0].Address, want)
	}
	if list.Len() != 2 || list.At(1).ID() != program.ID() {
		t.Errorf("after unshare: %+v, want :3000 and the program, its id unchanged", list.All())
	}
	if want := []string{"https://0tabc.tunneld.domain/?" + list.At(0).ID(), "https://0tabc.tunneld.domain/?" + program.ID()}; !slices.Equal(servers.announced, want) {
		t.Errorf("announced %q, want %q", servers.announced, want)
	}
	if file, _ := os.ReadFile(tracked.Path(list)); strings.Contains(string(file), "localhost:4000") {
		t.Errorf("the run's file =\n%s\nstill lists the unshared port", file)
	}

	r, out, err = run()(c, t.Context(), &sdk.CallToolRequest{}, In{ID: "https://0tabc.tunneld.domain/?" + program.ID()})
	if err != nil || r != nil || len(out.Sessions) != 1 || out.Sessions[0].ID != program.ID() {
		t.Fatalf("unshare(the program's address) = %+v, %+v, %v; want the program", r, out, err)
	}
	if len(servers.removed) != 2 || servers.removed[1].ID() != program.ID() || list.Len() != 1 {
		t.Errorf("servers asked to end %+v, %d origins left; want the program ended, :3000 alone", servers.removed, list.Len())
	}
	if want := []string{"https://0tabc.tunneld.domain/?" + list.At(0).ID()}; !slices.Equal(servers.announced, want) {
		t.Errorf("announced %q, want the one origin left at its ?<id>", servers.announced)
	}
}

// TestUnshareRefuses pins what it will not unshare, each saying why, with the
// run left as it was: no id, an id of nothing, one the run was started with,
// a sign-in ending a program, and a token without tunnel:origins.
func TestUnshareRefuses(t *testing.T) {
	signIn := &auth.Access{Sub: "github:1", Scopes: []string{"mcp", "tunnel:origins"}}
	for name, tc := range map[string]struct {
		access *auth.Access
		id     func(started, port, program v1.Origin) string
		says   string
	}{
		"no id":                    {nil, func(_, _, _ v1.Origin) string { return "" }, "give the id share or shared answered"},
		"an id of nothing":         {nil, func(_, _, _ v1.Origin) string { return "00000000" }, "names nothing this tunnel shares"},
		"one the run started with": {nil, func(s, _, _ v1.Origin) string { return s.ID() }, "is one this run started with"},
		"a sign-in, a program":     {signIn, func(_, _, p v1.Origin) string { return p.ID() }, "This sign-in can't unshare exec:///bin/sh: it is a program"},
		"no scope":                 {&auth.Access{Sub: "github:1", Scopes: []string{"mcp"}}, func(_, p, _ v1.Origin) string { return p.ID() }, "unshare needs the tunnel:origins scope"},
	} {
		t.Run(name, func(t *testing.T) {
			c, list, servers, _, port, program := setup(t)
			args, _ := json.Marshal(map[string]string{"id": tc.id(list.At(0), port, program)})
			status, body := tooltest.Call(t, Tool, c, tc.access, string(args))
			if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, tc.says) {
				t.Errorf("unshare = %d %s, want a tool error saying %q", status, body, tc.says)
			}
			if list.Len() != 3 || len(servers.removed) != 0 {
				t.Errorf("a refusal left %d origins and ended %d, want 3 and none", list.Len(), len(servers.removed))
			}
		})
	}
	c, list, _, _, port, _ := setup(t)
	if status, body := tooltest.Call(t, Tool, c, signIn, `{"id":"`+port.ID()+`"}`); status != 200 || strings.Contains(body, `"isError":true`) || list.Len() != 2 {
		t.Errorf("a sign-in unsharing a port = %d %s, %d origins; want it unshared", status, body, list.Len())
	}
}
