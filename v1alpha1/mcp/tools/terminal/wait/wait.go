// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package wait is the terminal_wait tool: what one of the run's terminals
// prints, read on from where this sign-in stopped or from a cursor, waiting
// until it prints what was asked for, falls quiet, or the wait runs out.
package wait

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/output"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"go.opentelemetry.io/otel/attribute"
	"time"
)

// Tool is terminal_wait.
var Tool = tool.New(sdk.Tool{
	Name:        "terminal_wait",
	Title:       "Wait for a terminal's output",
	Description: "terminal_read on this machine, once until matches, the program falls quiet for idle_ms, or timeout_ms passes. Needs the scope of the origin's scheme: tunnel:exec for a program.",
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, types.Reply]{Args: In.attributes, Result: types.Reply.Attributes})

// In is what terminal_wait takes.
type In struct {
	URL    string `json:"url,omitempty" jsonschema:"the address of a terminal on this machine: https://hostname/?<id> for the origin with that id; left out, the agent shell, when the run has one"`
	Cursor string `json:"cursor,omitempty" jsonschema:"where to read on from: a cursor a terminal tool answered; left out, from where this sign-in last stopped"`
	output.For
}

// run waits on the output of the terminal url names, for the caller.
func run() tool.RunFunc[In, types.Reply] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, types.Reply, error) {
		start := time.Now()
		until, err := in.Pattern()
		if err != nil {
			c.Logged(ctx, "terminal_wait", "refused", start)
			return errors.ErrWait(refusals.NotAPattern(in.Until, err))
		}
		term, err := c.Terminal(ctx, "terminal_wait", in.URL, start)
		if err != nil {
			return errors.ErrWait(err)
		}
		reply, err := output.Wait(c, ctx, "terminal_wait", term, c.Caller(ctx), in.Cursor, in.Cursor, until, in.For, start)
		if err != nil {
			return errors.ErrWait(err)
		}
		reply.WatchURL = c.WatchURL(in.URL)
		c.Logged(ctx, "terminal_wait", "read", start)
		return nil, reply, nil
	}
}

// attributes is what a terminal_wait span says of in: the terminal, whether
// it reads from a cursor, and what the wait is for.
func (in In) attributes() []attribute.KeyValue {
	return append([]attribute.KeyValue{
		attribute.String("tunneld.terminal.url", in.URL),
		attribute.Bool("tunneld.cursor.given", in.Cursor != ""),
	}, in.For.Attributes()...)
}
