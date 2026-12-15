// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package share

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strconv"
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

// TestShareListing pins how share is listed: it changes the run, adds and
// takes nothing away, reaches out past the machine, and takes exec, port,
// workdir and env, none required, port of no one type and env an object of
// strings.
func TestShareListing(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if a := listed.Annotations; a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.OpenWorldHint == nil || !*a.OpenWorldHint {
		t.Errorf("annotations = %+v, want a change, destructive: false, open world", a)
	}
	schema, _ := json.Marshal(listed.InputSchema)
	var in struct {
		Properties map[string]struct {
			Type                 any `json:"type"`
			AdditionalProperties struct {
				Type any `json:"type"`
			} `json:"additionalProperties"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schema, &in); err != nil {
		t.Fatalf("input schema %s: %v", schema, err)
	}
	for _, name := range []string{"exec", "port", "workdir", "env"} {
		if _, ok := in.Properties[name]; !ok {
			t.Errorf("input schema %s lacks %s", schema, name)
		}
	}
	if p := in.Properties["port"]; p.Type != nil {
		t.Errorf("input schema %s, want port of no one type: a number and its text both", schema)
	}
	if e := in.Properties["env"]; e.Type != "object" || e.AdditionalProperties.Type != "string" {
		t.Errorf("input schema %s, want env an object of strings", schema)
	}
	if len(in.Required) != 0 {
		t.Errorf("input schema %s, want nothing required", schema)
	}
	for _, s := range []string{`{"exec":"npm run dev","port":3000}`, `{"exec":"claude"}`, `{"port":8080}`} {
		if !strings.Contains(listed.Description, s) {
			t.Errorf("description %q lacks %q", listed.Description, s)
		}
	}
}

// TestShareGate pins who may call it over the tunnel: a token without
// tunnel:origins is refused, saying why; the secret and a token with the
// scope share a port.
func TestShareGate(t *testing.T) {
	c := tool.Context{Origins: tooltest.Origins(t, "exec:///bin/sh"), Log: slog.New(slog.DiscardHandler)}
	for name, tc := range map[string]struct {
		access *auth.Access
		says   string
	}{
		"the tunnel's secret":         {nil, ""},
		"a token without the scope":   {&auth.Access{Sub: "github:1", Scopes: []string{"mcp", "tunnel:exec"}}, "share needs the tunnel:origins scope"},
		"a token with tunnel:origins": {&auth.Access{Sub: "github:1", Scopes: []string{"mcp", "tunnel:origins"}}, ""},
	} {
		status, body := tooltest.Call(t, Tool, c, tc.access, `{"port":3000}`)
		if tc.says == "" {
			if status != 200 || strings.Contains(body, `"isError":true`) || !strings.Contains(body, `"ref":"localhost:3000"`) {
				t.Errorf("share over the tunnel, %s = %d %s, want localhost:3000 shared", name, status, body)
			}
			continue
		}
		if status != 200 || !strings.Contains(body, tc.says) || !strings.Contains(body, `"isError":true`) {
			t.Errorf("share over the tunnel, %s = %d %s, want a tool error saying %q", name, status, body, tc.says)
		}
	}
}

// TestShareAPort pins a port alone, a number or its text: localhost at that
// port joins the run after the rest, marked added, answered as one session at
// its ?<id>; the run's file then lists it, for -l.
func TestShareAPort(t *testing.T) {
	list := origins.New(origins.WithOrigins(tooltest.Origins(t, "http://localhost:3000").All()...))
	tracked := cache.New(cache.WithDir(t.TempDir()), cache.WithOrigins(list), cache.WithToken(`{"token":{}}`), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "0tabc.tunneld.domain"}))
	c := tool.Context{Origins: list, Cache: tracked, Log: slog.New(slog.DiscardHandler)}

	for i, port := range []any{"8080", ":9090", 7070.0} {
		r, out, err := run()(c, t.Context(), &sdk.CallToolRequest{}, In{Port: port})
		if err != nil || r != nil || len(out.Sessions) != 1 {
			t.Fatalf("share(port %v) = %+v, %+v, %v; want one session", port, r, out, err)
		}
		at := list.At(1 + i)
		want := "localhost:" + strings.TrimPrefix(strings.TrimSuffix(strconv.FormatFloat(asFloat(port), 'f', -1, 64), ".0"), ":")
		if s := out.Sessions[0]; s.Scheme != v1.HttpScheme || s.Ref != want || s.ID != at.ID() || s.Address != "https://0tabc.tunneld.domain/?"+at.ID() || !at.Added {
			t.Errorf("session = %+v, origin %+v; want %s at its ?<id>, added", s, at, want)
		}
	}
	if status, body := tooltest.Call(t, Tool, c, nil, `{"port":6060}`); status != 200 || !strings.Contains(body, `"ref":"localhost:6060"`) {
		t.Errorf("share({port: 6060}) over the wire = %d %s, want localhost:6060 shared", status, body)
	}
	if file, _ := os.ReadFile(tracked.Path(list)); !strings.Contains(string(file), "TUNNELD_ADDED_ORIGINS='http://localhost:8080,http://localhost:9090,http://localhost:7070,http://localhost:6060'") {
		t.Errorf("the run's file =\n%s\nwant the shared ports", file)
	}
}

// asFloat is port as a number, a text one read as one.
func asFloat(port any) float64 {
	if f, ok := port.(float64); ok {
		return f
	}
	f, _ := strconv.ParseFloat(strings.TrimPrefix(port.(string), ":"), 64)
	return f
}

// served stands in for the run's servers: Add keeps what it was handed and
// appends it as served at a loopback address, or fails with err; Announce
// keeps what it was told.
type served struct {
	attach.Attached
	list      *origins.OriginsImpl
	err       error
	handed    []v1.Origin
	announced []string
}

func (s *served) Add(o v1.Origin) (v1.Origin, error) {
	s.handed = append(s.handed, o)
	if s.err != nil {
		return v1.Origin{}, s.err
	}
	return s.list.AppendServed(o, &url.URL{Scheme: "http", Host: "127.0.0.1:5000"}), nil
}

func (s *served) Announce(public []string) { s.announced = public }

// TestShareAProgramAndItsPort pins exec with port, the command line's
// `tunneld 'go run . --port 3000' :3000`: the program, with its arguments,
// handed to the run's servers in workdir with env, then the port, two
// sessions in that order; every served origin told its address again; and
// env's values and workdir nowhere in the answer or the run's file.
func TestShareAProgramAndItsPort(t *testing.T) {
	list := origins.New(origins.WithOrigins(tooltest.Origins(t, "exec:///bin/sh").All()...))
	tracked := cache.New(cache.WithDir(t.TempDir()), cache.WithOrigins(list), cache.WithToken(`{"token":{}}`), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "0tabc.tunneld.domain"}))
	servers := &served{list: list}
	c := tool.Context{Origins: list, Attached: servers, Cache: tracked, Log: slog.New(slog.DiscardHandler)}
	work := t.TempDir()

	r, out, err := run()(c, t.Context(), &sdk.CallToolRequest{}, In{
		Exec: "go run . --port 3000", Port: 3000.0, Workdir: work, Env: map[string]string{"API_KEY": "s3cret"},
	})
	if err != nil || r != nil || len(out.Sessions) != 2 {
		t.Fatalf("share = %+v, %+v, %v; want two sessions", r, out, err)
	}
	program, port := out.Sessions[0], out.Sessions[1]
	if program.Scheme != v1.ExecScheme || program.ID != list.At(1).ID() || program.Address != "https://0tabc.tunneld.domain/?"+list.At(1).ID() {
		t.Errorf("first session = %+v, want the program at its ?<id>", program)
	}
	if port.Ref != "localhost:3000" || port.ID != list.At(2).ID() {
		t.Errorf("second session = %+v, want localhost:3000", port)
	}
	if len(servers.handed) != 1 {
		t.Fatalf("the servers were handed %d origins, want the program", len(servers.handed))
	}
	if h := servers.handed[0]; !slices.Equal(h.Args, []string{"run", ".", "--port", "3000"}) || h.Dir != work || !slices.Equal(h.Env, []string{"API_KEY=s3cret"}) {
		t.Errorf("handed %+v, want its arguments, workdir and env", h)
	}
	var want []string
	for _, o := range list.All() {
		want = append(want, "https://0tabc.tunneld.domain/?"+o.ID())
	}
	if !slices.Equal(servers.announced, want) {
		t.Errorf("announced %q, want %q", servers.announced, want)
	}
	if answer, _ := json.Marshal(out); strings.Contains(string(answer), "s3cret") || strings.Contains(string(answer), work) {
		t.Errorf("answer %s carries env or workdir", answer)
	}
	if file, _ := os.ReadFile(tracked.Path(list)); strings.Contains(string(file), "s3cret") {
		t.Errorf("the run's file =\n%s\ncarries env", file)
	}
}

// TestShareRefuses pins what it will not share, each saying why, with the run
// left as it was and nothing handed to its servers.
func TestShareRefuses(t *testing.T) {
	work := t.TempDir()
	for name, tc := range map[string]struct {
		in   In
		says string
	}{
		"nothing":                   {In{}, "exec: give exec, port, or both"},
		"workdir with no program":   {In{Port: "3000", Workdir: work}, "workdir: only with exec"},
		"env with no program":       {In{Port: "3000", Env: map[string]string{"A": "b"}}, "env: only with exec"},
		"a port that is a word":     {In{Port: "web"}, "port: web is not a port from 1 to 65535"},
		"port 0":                    {In{Port: "0"}, "port: 0 is not a port"},
		"a port past 65535":         {In{Port: 70000.0}, "port: 70000 is not a port"},
		"a fractional port":         {In{Port: 3000.5}, "port: 3000.5 is not a port"},
		"a port that is true":       {In{Port: true}, "port: true is not a port"},
		"no such program":           {In{Exec: "definitely-not-a-program-tunneld"}, `exec: "definitely-not-a-program-tunneld" names no program`},
		"a container is no program": {In{Exec: "attach://dockerd/web"}, `exec: "attach://dockerd/web" names no program`},
		"a shell line":              {In{Exec: "clear; do-something 2>&1; tail -f /x; $!"}, "exec: more than one command (;); for a shell, exec bash -c"},
		"a redirection":             {In{Exec: "go run . 2>&1"}, "a redirection (>&)"},
		"a parameter":               {In{Exec: "go run . $PORT"}, "a parameter expansion ($)"},
		"a relative workdir":        {In{Exec: "exec:///bin/bash", Workdir: "app"}, `workdir: "app" is not absolute`},
		"a workdir not there":       {In{Exec: "exec:///bin/bash", Workdir: work + "/nope"}, "is no directory here"},
		"a variable with =":         {In{Exec: "exec:///bin/bash", Env: map[string]string{"A=B": "c"}}, `env: "A=B" is not a variable name`},
		"a bad port with a program": {In{Exec: "exec:///bin/bash", Port: "web"}, "port: web is not a port"},
	} {
		t.Run(name, func(t *testing.T) {
			list := origins.New()
			servers := &served{list: list}
			c := tool.Context{Origins: list, Attached: servers, Log: slog.New(slog.DiscardHandler)}
			r, _, err := run()(c, t.Context(), &sdk.CallToolRequest{}, tc.in)
			if err != nil || r == nil || !r.IsError || !strings.Contains(r.Content[0].(*sdk.TextContent).Text, tc.says) {
				t.Errorf("share(%+v) = %+v, %v; want a tool error saying %q", tc.in, r, err, tc.says)
			}
			if list.Len() != 0 || len(servers.handed) != 0 {
				t.Errorf("a refusal left %d origins and handed %d, want none", list.Len(), len(servers.handed))
			}
		})
	}
	for name, c := range map[string]tool.Context{
		"a run with no origins to change": {Log: slog.New(slog.DiscardHandler)},
		"a program, no server":            {Origins: origins.New(), Log: slog.New(slog.DiscardHandler)},
	} {
		r, _, _ := run()(c, t.Context(), &sdk.CallToolRequest{}, In{Exec: "exec:///bin/bash"})
		if r == nil || !r.IsError || !strings.Contains(r.Content[0].(*sdk.TextContent).Text, "This run's origins are fixed") {
			t.Errorf("share on %s = %+v, want it refused", name, r)
		}
	}
}

// TestShareProgramsForStdioAndTheSecret pins who may start a program: the
// stdio client and the tunnel's secret; a sign-in, whatever its scopes, is
// refused and nothing is shared, its port included, while it may still share
// a port alone.
func TestShareProgramsForStdioAndTheSecret(t *testing.T) {
	signIn := &auth.Access{Sub: "github:1", Scopes: []string{"mcp", "tunnel:origins", "tunnel:exec"}}
	for name, tc := range map[string]struct {
		access *auth.Access
		args   string
		says   string
		count  int
	}{
		"the secret, a program":          {nil, `{"exec":"exec:///bin/bash"}`, `"id":"{1}"`, 2},
		"a sign-in, a program":           {signIn, `{"exec":"exec:///bin/bash"}`, "This sign-in can't share exec:///bin/bash: it is a program", 1},
		"a sign-in, a program and port":  {signIn, `{"exec":"exec:///bin/bash","port":3000}`, "This sign-in can't share exec:///bin/bash", 1},
		"a sign-in, a port":              {signIn, `{"port":4000}`, `"id":"{1}"`, 2},
		"the secret, a program and port": {nil, `{"exec":"exec:///bin/bash","port":3000}`, `"id":"{2}"`, 3},
	} {
		t.Run(name, func(t *testing.T) {
			list := origins.New(origins.WithOrigins(tooltest.Origins(t, "http://localhost:3000").All()...))
			c := tool.Context{Origins: list, Attached: &served{list: list}, Log: slog.New(slog.DiscardHandler)}
			status, body := tooltest.Call(t, Tool, c, tc.access, tc.args)
			// {i} is the ID of the origin at i.
			for i, o := range list.All() {
				tc.says = strings.ReplaceAll(tc.says, "{"+strconv.Itoa(i)+"}", o.ID())
			}
			if status != 200 || !strings.Contains(body, tc.says) {
				t.Errorf("share(%s) = %d %s, want %q", tc.args, status, body, tc.says)
			}
			if list.Len() != tc.count {
				t.Errorf("share(%s) left %d origins, want %d", tc.args, list.Len(), tc.count)
			}
		})
	}
}

// TestShareUnserved pins a program the run's servers cannot stand up:
// refused, saying why, and its port not shared either.
func TestShareUnserved(t *testing.T) {
	list := origins.New(origins.WithOrigins(tooltest.Origins(t, "exec:///bin/sh").All()...))
	servers := &served{list: list, err: errors.New("no such program")}
	c := tool.Context{Origins: list, Attached: servers, Log: slog.New(slog.DiscardHandler)}
	r, _, _ := run()(c, t.Context(), &sdk.CallToolRequest{}, In{Exec: "exec:///bin/zsh", Port: "3000"})
	if r == nil || !r.IsError || r.Content[0].(*sdk.TextContent).Text != "Could not serve exec:///bin/zsh: no such program" || list.Len() != 1 {
		t.Errorf("share of a program that cannot be served = %+v, %d origins; want it refused, nothing shared", r, list.Len())
	}
}
