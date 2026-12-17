// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package cancel is the cancel tool: background commands shell started, stopped.
package cancel

import (
	"context"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
)

// Tool is cancel.
var Tool = tool.New(sdk.Tool{
	Name:        "cancel",
	Title:       "Cancel background commands",
	Description: "Cancel background work by the id from the call that started it.",
	// Ends commands this caller started.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, Out]{})

// In is what cancel takes.
type In struct {
	IDs []string `json:"ids" jsonschema:"Ids of the background work to cancel."`
}

// Out is what cancel answers: each id it was given, in order, and what became
// of it, with the command it ran, as Claude Code's TaskStopOutput names a
// stopped task's. The text the model reads is OpenCode's, a line for each id:
//
//	Cancelled <id>.
//	<id> had already finished.
//	No running background work with id <id>.
type Out struct {
	Jobs []struct {
		ID      string `json:"id" jsonschema:"The id given"`
		Status  string `json:"status" jsonschema:"cancelled; finished, when it had already finished; or missing, when no running background work of this caller's has that id"`
		Command string `json:"command,omitempty" jsonschema:"The command it ran, when it was one of this caller's"`
	} `json:"jobs" jsonschema:"Each id given, in order"`
}

// run refuses, as OpenCode's ToolFailure does, a tool error saying why: cancel
// is not implemented yet.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "cancel", "refused", time.Now())
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "cancel is not implemented yet"}}}, Out{}, nil
	}
}
