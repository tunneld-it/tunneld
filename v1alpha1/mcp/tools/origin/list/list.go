// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package list is the origin_list tool: the machine the run is on, and every
// origin of the run.
package list

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"go.opentelemetry.io/otel/attribute"
	"time"
)

// Tool is origin_list.
var Tool = tool.New(sdk.Tool{
	Name:        "origin_list",
	Title:       "List origins",
	Description: "This machine and its tunnel's public hostname, and every origin of its tunnel, of every scheme, in the order they joined, each with its id, scheme, ref and public address. All of them, in one answer.",
	// Answered from the run itself: the same each time, reaching nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, types.Origins]{Args: In.attributes, Result: types.Origins.Attributes})

// In is what origin_list takes: nothing.
type In struct{}

// run lists every origin of the run, with the machine it is on.
func run() tool.RunFunc[In, types.Origins] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, types.Origins, error) {
		start := time.Now()
		if access, byToken := auth.AccessOf(ctx); byToken && access.Unowned {
			c.Logged(ctx, "origin_list", "refused", start)
			return errors.ErrOriginList(refusals.Undiscoverable("origin_list"))
		}
		// Listing needs no scope beyond what let the call in: acting on an
		// origin is what a tool asks a scope for.
		out := types.Origins{Machine: c.Machine(), Origins: []v1types.Session{}}
		all := c.All()
		for _, o := range all {
			out.Origins = append(out.Origins, v1types.Session{Origin: o, ID: o.ID(), Address: tool.Address(out.Machine.Tunnel, o, len(all))})
		}
		c.Logged(ctx, "origin_list", "ok", start)
		return nil, out, nil
	}
}

// attributes is what an origin_list span says of in: nothing.
func (in In) attributes() []attribute.KeyValue { return nil }
