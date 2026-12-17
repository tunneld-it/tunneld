// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package write is the write tool: a file on this machine written whole.
package write

import (
	"context"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
)

// Tool is write.
var Tool = tool.New(sdk.Tool{
	Name:        "write",
	Title:       "Write a file",
	Description: "Writes a file to the local filesystem, overwriting if one exists.\n\nMissing parent directories are created automatically.\n\nUse this tool to create new files or overwrite existing files. For partial changes, use the edit tool instead.",
	// Replaces a file whole; writing it again changes nothing more.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, Out]{})

// In is what write takes.
type In struct {
	Path    string `json:"path" jsonschema:"Path to the file to write to"`
	Content string `json:"content" jsonschema:"Content to write to the file"`
}

// Out is what write answers: Claude Code's FileWriteOutput, less what only its
// own UI reads (userModified, gitDiff, staged) and the whole file, before
// (originalFile) and after (content). The text the model reads is OpenCode's,
// by whether the file was there before:
//
//	Created file successfully: <path>
//	Wrote file successfully: <path>
type Out struct {
	Type            string `json:"type" jsonschema:"Whether a new file was created or an existing file was updated: create or update"`
	FilePath        string `json:"filePath" jsonschema:"The path to the file that was written"`
	StructuredPatch []struct {
		OldStart int      `json:"oldStart"`
		OldLines int      `json:"oldLines"`
		NewStart int      `json:"newStart"`
		NewLines int      `json:"newLines"`
		Lines    []string `json:"lines"`
	} `json:"structuredPatch" jsonschema:"Diff patch showing the changes (empty when nothing changed)"`
}

// run refuses, as OpenCode's ToolFailure does, a tool error saying why: write
// is not implemented yet.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "write", "refused", time.Now())
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "write is not implemented yet"}}}, Out{}, nil
	}
}
