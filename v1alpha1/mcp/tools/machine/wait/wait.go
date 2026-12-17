// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package wait is the wait tool: until a background command shell started finishes.
package wait

import (
	"context"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
)

// Tool is wait.
var Tool = tool.New(sdk.Tool{
	Name:        "wait",
	Title:       "Wait for background commands",
	Description: "Pause until a background job you started finishes. Call it only when you have no other work. It returns as soon as a job finishes, with that job's result, or right away if nothing is running. After about 4.5 minutes it returns with the jobs still running and how long each has run; call it again to keep waiting.",
	// Waits, and changes nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, Out]{})

// In is what wait takes: nothing.
type In struct{}

// Out is what wait answers: OpenCode's sections as data, the jobs that
// finished, those still running, and whether the wait ran out its window. The
// text the model reads is OpenCode's, each finished job's output cut to 150
// lines or 8000 characters, the sections a blank line apart:
//
//	Job <id> (<status>, took 12s):
//	<its output, or (no output)>
//
//	Still running:
//	- <id> (shell: <command, 60 characters>, running for 1m 5s)
//
// "Wait timed out after 4m 30s with no jobs finished." first when it waited
// out its window with nothing finished, and "No background jobs are currently
// running." when there is nothing to say.
type Out struct {
	Finished []struct {
		ID             string  `json:"id" jsonschema:"The job's id, as shell answered it in shellID"`
		Status         string  `json:"status" jsonschema:"How it ended"`
		ExitCode       *int    `json:"exitCode" jsonschema:"The exit code once the command has exited: 0 means success. null when a signal ended it."`
		TookSeconds    float64 `json:"tookSeconds" jsonschema:"How long it ran"`
		Output         string  `json:"output" jsonschema:"Combined stdout and stderr as one string, cut to 150 lines or 8000 characters"`
		Truncated      bool    `json:"truncated" jsonschema:"Whether output was cut"`
		FullOutputPath string  `json:"fullOutputPath,omitempty" jsonschema:"File with the full output, when output was cut"`
	} `json:"finished" jsonschema:"Each background job that finished, with its result"`
	Running []struct {
		ID             string  `json:"id" jsonschema:"The job's id, as shell answered it in shellID"`
		Command        string  `json:"command" jsonschema:"The command it runs"`
		RunningSeconds float64 `json:"runningSeconds" jsonschema:"How long it has run"`
	} `json:"running" jsonschema:"Each background job still running"`
	TimedOut bool `json:"timedOut" jsonschema:"Whether the wait ran out its window, about 4.5 minutes, with no job finished"`
}

// run refuses, as OpenCode's ToolFailure does, a tool error saying why: wait
// is not implemented yet.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "wait", "refused", time.Now())
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "wait is not implemented yet"}}}, Out{}, nil
	}
}
