// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package shared is the shared tool: what this machine's tunnel shares.
package shared

import (
	"context"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"go.opentelemetry.io/otel/attribute"
)

// Tool is shared.
var Tool = tool.New(sdk.Tool{
	Name:        "shared",
	Title:       "Shared",
	Description: "Lists everything this machine's tunnel shares: each one's id, scheme, ref and address.",
	// Answered from the run itself: the same each time, reaching nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, types.Shared]{Args: In.attributes, Result: types.Shared.Attributes})

// In is what shared takes: nothing.
type In struct{}

// run lists every origin of the run, with the machine it is on.
func run() tool.RunFunc[In, types.Shared] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, types.Shared, error) {
		start := time.Now()
		if access, byToken := auth.AccessOf(ctx); byToken && access.Unowned {
			c.Logged(ctx, "shared", "refused", start)
			return errors.ErrShare(refusals.Undiscoverable("shared"))
		}
		out := types.Shared{Machine: c.Machine(), Sessions: []v1types.Session{}}
		all := c.All()
		for _, o := range all {
			out.Sessions = append(out.Sessions, v1types.Session{Origin: o, ID: o.ID(), Address: tool.Address(out.Machine.Tunnel, o, len(all))})
		}
		c.Logged(ctx, "shared", "ok", start)
		return nil, out, nil
	}
}

// attributes is what a shared span says of in: nothing.
func (in In) attributes() []attribute.KeyValue { return nil }
