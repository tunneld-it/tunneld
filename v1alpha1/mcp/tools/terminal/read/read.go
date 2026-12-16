// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package read is the terminal_read tool: what one of the run's terminals
// has printed, read on from where this sign-in stopped or from a cursor,
// without waiting.
package read

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"go.opentelemetry.io/otel/attribute"
	"time"
)

// Tool is terminal_read.
var Tool = tool.New(sdk.Tool{
	Name:        "terminal_read",
	Title:       "Read a terminal's output",
	Description: "What the program in a terminal on this machine, at url, has printed since this sign-in last read, or since cursor, answered at once. Needs the scope of the origin's scheme: tunnel:exec for a program.",
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, types.Read]{Args: In.attributes, Result: types.Read.Attributes})

// In is what terminal_read takes.
type In struct {
	URL    string `json:"url,omitempty" jsonschema:"the address of a terminal on this machine: https://hostname/?<id> for the origin with that id; left out, the agent shell, when the run has one"`
	Cursor string `json:"cursor,omitempty" jsonschema:"where to read on from: a cursor a terminal tool answered; left out, from where this sign-in last stopped"`
}

// run reads the output of the terminal url names, for the caller.
func run() tool.RunFunc[In, types.Read] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, types.Read, error) {
		start := time.Now()
		term, err := c.Terminal(ctx, "terminal_read", in.URL, start)
		if err != nil {
			return errors.ErrRead(err)
		}
		got, err := term.Read(c.Caller(ctx), in.Cursor)
		if err != nil {
			c.Logged(ctx, "terminal_read", "refused", start)
			return errors.ErrRead(refusals.Unreadable(in.Cursor, err))
		}
		out := types.Read{Output: got}
		if state, ok := term.Command(in.Cursor); ok {
			out.Command = &state
		}
		if program, ok := term.Program(); ok {
			out.Program = &program
		}
		out.Text, out.Truncated = tool.Capped(out.Text)
		out.WatchURL = c.WatchURL(in.URL)
		c.Logged(ctx, "terminal_read", "read", start)
		return nil, out, nil
	}
}

// attributes is what a terminal_read span says of in.
func (in In) attributes() []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("tunneld.terminal.url", in.URL),
		attribute.Bool("tunneld.cursor.given", in.Cursor != ""),
	}
}
