// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package list

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/tunneld-it/tunneld/v1"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
)

// TestOriginListListing pins how origin_list is listed: its title,
// read-only, idempotent and closed-world, no arguments, and the schema and
// description an agent reads to use it.
func TestOriginListListing(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Title != "List origins" {
		t.Errorf("title = %q", listed.Title)
	}
	if a := listed.Annotations; a == nil || !a.ReadOnlyHint || !a.IdempotentHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Errorf("annotations = %+v, want read-only, idempotent, closed-world", a)
	}
	schema, _ := json.Marshal(listed.OutputSchema)
	for _, s := range []string{`"origins"`, `"machine"`, `"id"`, `"ref"`, `"scheme"`, `"address"`} {
		if !strings.Contains(string(schema), s) {
			t.Errorf("outputSchema %s lacks %q", schema, s)
		}
	}
	if input, _ := json.Marshal(listed.InputSchema); strings.Contains(string(input), `"required"`) {
		t.Errorf("inputSchema %s, want nothing required", input)
	}
	for _, s := range []string{"every origin", "of every scheme", "id, scheme, ref and public address"} {
		if !strings.Contains(listed.Description, s) {
			t.Errorf("description %q lacks %q", listed.Description, s)
		}
	}
}

// TestOriginList pins the tool: every origin of the run, of every scheme, in
// order, each by its ID and at its address, to the secret's holder and to any
// token the MCP server admits, whatever its scopes: listing is not acting. A
// token an unowned tunnel let in is refused, with no origin.
func TestOriginList(t *testing.T) {
	origins := tooltest.Origins(t, "http://localhost:3000", "exec:///bin/sh", "attach://dockerd/web", "exec:///usr/bin/k9s?arg=--readonly")
	tracked := cache.New(cache.WithDir(""), cache.WithTracking(map[string]string{
		"TUNNELD_HOSTNAME": "0tabc.tunneld.domain", "HOSTNAME": "box.local", "USERNAME": "christian", "PID": "16653", "PWD": "/Users/christian/cnuss",
	}))
	at := func(i int) string { return "https://0tabc.tunneld.domain/?" + origins.At(i).ID() }
	every := []v1types.Session{
		{Origin: v1.Origin{Scheme: v1.HttpScheme, Ref: "localhost:3000"}, ID: origins.At(0).ID(), Address: at(0)},
		{Origin: v1.Origin{Scheme: v1.ExecScheme, Ref: "/bin/sh"}, ID: origins.At(1).ID(), Address: at(1)},
		{Origin: v1.Origin{Scheme: v1.AttachScheme, Provider: v1.DockerProvider, Ref: "web"}, ID: origins.At(2).ID(), Address: at(2)},
		{Origin: v1.Origin{Scheme: v1.ExecScheme, Ref: "/usr/bin/k9s"}, ID: origins.At(3).ID(), Address: at(3)},
	}
	for name, tc := range map[string]struct {
		access *auth.Access
		want   []v1types.Session
	}{
		"the secret":                       {nil, every},
		"any admitted token":               {&auth.Access{Sub: "github:1", Scopes: []string{"mcp"}}, every},
		"a token with no scope":            {&auth.Access{Sub: "github:1"}, every},
		"a token an unowned tunnel let in": {&auth.Access{Sub: "github:9", Scopes: []string{"mcp"}, Unowned: true}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			status, body := tooltest.Call(t, Tool, tool.Context{Origins: origins, Cache: tracked}, tc.access, `{}`)
			if status != 200 {
				t.Fatalf("status %d: %s", status, body)
			}
			r := result(t, body)
			if r.IsError != (tc.want == nil) {
				t.Errorf("isError = %v: %s", r.IsError, body)
			}
			// An origin's arguments and its URI, which carries them, never
			// leave the machine.
			if strings.Contains(body, "--readonly") || strings.Contains(body, "exec:///") {
				t.Errorf("origin_list = %s, want no arguments and no URI", body)
			}
			if tc.want == nil {
				if !strings.Contains(body, "undiscoverable") || strings.Contains(body, "/bin/sh") {
					t.Errorf("refusal %s, want undiscoverable and no origin", body)
				}
				return
			}
			if r.StructuredContent == nil || !reflect.DeepEqual(r.StructuredContent.Origins, tc.want) {
				t.Fatalf("structuredContent = %+v, want %+v", r.StructuredContent, tc.want)
			}
			machine := v1types.Machine{Tunnel: "0tabc.tunneld.domain", Hostname: "box.local", Username: "christian", PID: 16653, PWD: "/Users/christian/cnuss"}
			if r.StructuredContent.Machine != machine {
				t.Errorf("machine = %+v, want %+v, from the run's .env", r.StructuredContent.Machine, machine)
			}
		})
	}
}

// TestOriginListAddresses pins a run of one origin, at its ?<id>, and
// a run of none, an empty list rather than null, so a client reads "none"
// rather than "unknown".
func TestOriginListAddresses(t *testing.T) {
	tracked := cache.New(cache.WithDir(""), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "0tabc.tunneld.domain"}))
	one := tooltest.Origins(t, "exec:///bin/sh")
	_, body := tooltest.Call(t, Tool, tool.Context{Origins: one, Cache: tracked}, nil, `{}`)
	if r := result(t, body); r.StructuredContent == nil || len(r.StructuredContent.Origins) != 1 || r.StructuredContent.Origins[0].Address != "https://0tabc.tunneld.domain/?"+one.At(0).ID() {
		t.Errorf("origin_list of one origin = %s, want it at its ?<id>", body)
	}
	_, body = tooltest.Call(t, Tool, tool.Context{Origins: tooltest.Origins(t), Cache: tracked}, nil, `{}`)
	if !strings.Contains(body, `"origins":[]`) {
		t.Errorf("origin_list of none = %s, want an empty list", body)
	}
}

// result is the tool result in body, a streamable HTTP answer.
func result(t *testing.T, body string) struct {
	IsError           bool           `json:"isError"`
	StructuredContent *types.Origins `json:"structuredContent"`
} {
	t.Helper()
	var msg struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent *types.Origins `json:"structuredContent"`
		} `json:"result"`
	}
	data, _ := strings.CutPrefix(strings.TrimSpace(body[strings.Index(body, "data: "):]), "data: ")
	if err := json.Unmarshal([]byte(data), &msg); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return msg.Result
}
