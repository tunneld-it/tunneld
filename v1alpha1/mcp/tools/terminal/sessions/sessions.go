// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package sessions is the terminal_sessions tool: the machine the
// run is on, and the run's origins of one scheme.
package sessions

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/tunneld-it/tunneld/v1"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"go.opentelemetry.io/otel/attribute"
	"time"
)

// Tool is terminal_sessions.
var Tool = tool.New(sdk.Tool{
	Name:        "terminal_sessions",
	Title:       "Terminal sessions",
	Description: "This machine and its tunnel's public hostname, and its origins of one scheme, each with its index and ref.",
	// Answered from the run itself: the same each time, reaching nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, types.Sessions]{Args: In.attributes, Result: types.Sessions.Attributes})

// In is what terminal_sessions takes.
type In struct {
	Scheme v1.Scheme `json:"scheme" jsonschema:"which of this machine's origins to list: exec for its programs and attach for its containers, the terminals; or http for the web addresses its tunnel forwards to"`
}

// run lists the run's origins of one scheme, with the machine they are on.
func run() tool.RunFunc[In, types.Sessions] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, types.Sessions, error) {
		start := time.Now()
		if access, byToken := auth.AccessOf(ctx); byToken && access.Unowned {
			c.Logged(ctx, "terminal_sessions", "refused", start)
			return errors.ErrSessions(refusals.Undiscoverable("terminal_sessions"))
		}
		switch in.Scheme {
		case v1.ExecScheme, v1.AttachScheme, v1.HttpScheme:
		default:
			c.Logged(ctx, "terminal_sessions", "refused", start)
			return errors.ErrSessions(refusals.UnknownScheme(in.Scheme))
		}
		// Listing needs no scope beyond what let the call in: acting on an
		// origin is what a tool asks a scope for. Each by its index among all
		// the origins, which is what ?n and the other tools name it by.
		out := types.Sessions{Machine: c.Machine(), Sessions: []v1types.Session{}}
		all := c.All()
		for _, o := range all {
			if o.Scheme == in.Scheme {
				out.Sessions = append(out.Sessions, v1types.Session{Origin: o, Address: tool.Address(out.Machine.Tunnel, o.Index, len(all))})
			}
		}
		c.Logged(ctx, "terminal_sessions", "ok", start)
		return nil, out, nil
	}
}

// attributes is what a terminal_sessions span says of in.
func (in In) attributes() []attribute.KeyValue {
	return []attribute.KeyValue{attribute.String("tunneld.sessions.scheme", string(in.Scheme))}
}
