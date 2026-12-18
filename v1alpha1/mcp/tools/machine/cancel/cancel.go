// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package cancel is the cancel tool: background commands shell started, stopped.
package cancel

import (
	"context"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine"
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

// run stops each of its caller's background jobs ids names that is still
// running, letting go of it so no wait reports it; one that has ended is left
// for wait, and any other id is missing, another caller's included.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		start := time.Now()
		var out Out
		if len(in.IDs) == 0 {
			c.Logged(ctx, "cancel", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "ids must name at least one job"}}}, out, nil
		}
		held := machine.Of(c.Caller(ctx))
		var lines []string
		for _, id := range in.IDs {
			out.Jobs = slices.Grow(out.Jobs, 1)[:len(out.Jobs)+1]
			entry := &out.Jobs[len(out.Jobs)-1]
			entry.ID, entry.Status = id, "missing"
			index := slices.IndexFunc(held, func(job *machine.Job) bool { return job.ID == id })
			if index < 0 {
				lines = append(lines, "No running background work with id "+id+".")
				continue
			}
			job := held[index]
			entry.Command = job.Command
			select {
			case <-job.Done():
				entry.Status = "finished"
				lines = append(lines, id+" had already finished.")
				continue
			default:
			}
			machine.Take(job)
			// Without its pid there is nothing to stop: a pid of 0 would be
			// tunneld's own process group.
			if subshell := job.Files.Subshell(); subshell > 0 {
				if err := machine.Terminate(subshell); err != nil {
					c.Log.WarnContext(ctx, "cancel", "shellID", id, "stopped", false, "error", err)
				}
			}
			entry.Status = "cancelled"
			lines = append(lines, "Cancelled "+id+".")
		}
		c.Logged(ctx, "cancel", "cancelled", start)
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: strings.Join(lines, "\n")}}}, out, nil
	}
}
