// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package shell is the shell tool: a command run on this machine, in the foreground or the background.
package shell

import (
	"context"
	"os"
	"runtime"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
)

// Tool is shell.
var Tool = tool.New(sdk.Tool{
	Name:        "shell",
	Title:       "Run a command",
	Description: description(),
	// Runs anything this machine can.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(true)},
}, run(), tool.Attributes[In, Out]{})

// In is what shell takes.
type In struct {
	Command    string `json:"command" jsonschema:"Shell command string to execute"`
	Workdir    string `json:"workdir,omitempty" jsonschema:"Working directory to execute the command in. Defaults to the current working directory. When possible, avoid changing directories in the command and set the working directory here instead."`
	Timeout    *int   `json:"timeout,omitempty" jsonschema:"Optional timeout in milliseconds. The foreground wait defaults to 120000 and is capped at 600000 (10 minutes). After that, the command moves to the background and you will be notified when it finishes. With background: true, an explicit timeout stops the command."`
	Background bool   "json:\"background,omitempty\" jsonschema:\"Run the command in the background and return immediately (useful for dev servers and long-running builds). You do not need to use '&' at the end of the command when using this parameter. You will be notified when it completes; call `wait` if you need the result before continuing. Don't poll for completion.\""
}

// Out is what shell answers, OpenCode's StructuredOutput field for field: a
// command that ended, or one still running in the background.
type Out struct {
	ShellID         string  `json:"shellID,omitempty" jsonschema:"Present only while the command is still running in the background. You will be notified when it exits. A result without shellID is final."`
	ExitCode        *int    `json:"exitCode" jsonschema:"The exit code once the command has exited: 0 means success. null while it is still running, or when a signal ended it."`
	Signal          string  `json:"signal,omitempty" jsonschema:"The signal that ended the command, if any"`
	Killed          string  `json:"killed,omitempty" jsonschema:"Why the command ended without an exit code, when the reason is known"`
	Truncated       bool    `json:"truncated"`
	FullOutputPath  string  `json:"fullOutputPath,omitempty" jsonschema:"File with the full output, when output was truncated or the command is running in the background"`
	PID             int     `json:"pid,omitempty" jsonschema:"Process ID while the command is running in the background"`
	WallTimeSeconds float64 `json:"wallTimeSeconds" jsonschema:"Seconds since the command started"`
	Output          string  `json:"output" jsonschema:"Combined stdout and stderr as one string; there are no separate stdout or stderr fields. While shellID is present it is a notice instead, and the full output streams to fullOutputPath."`
}

// run refuses, as OpenCode's ToolFailure does, a tool error saying why: shell
// is not implemented yet.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "shell", "refused", time.Now())
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "shell is not implemented yet"}}}, Out{}, nil
	}
}

// description is what the model reads of shell: OpenCode's, its background
// wording the one that offers wait, naming this machine's system and the
// shell $SHELL names when it names one.
func description() string {
	system := map[string]string{"darwin": "macOS", "windows": "Windows", "linux": "Linux"}[runtime.GOOS]
	if system == "" {
		system = runtime.GOOS
	}
	lines := []string{"Execute a shell command and return its output."}
	if sh := os.Getenv("SHELL"); sh != "" {
		lines = append(lines, "Commands run on "+system+" using "+sh+".")
	}
	lines = append(lines,
		"Quote file paths containing spaces or special characters.",
		"Prefer dedicated tools over shell commands when possible.",
		"When output is large, the full result is saved to a file and a truncated preview is returned.",
		"Rely on automatic truncation unless filtering the output is more useful.",
		"Commands still running after their timeout move to the background.",
		"Background commands return immediately, and you will be notified when they complete.",
	)
	return strings.Join(lines, " ")
}
