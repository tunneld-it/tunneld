// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package edit is the edit tool: a string in a file on this machine replaced.
package edit

import (
	"context"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
)

// Tool is edit.
var Tool = tool.New(sdk.Tool{
	Name:        "edit",
	Title:       "Edit a file",
	Description: "Edit the contents of a file by finding and replacing exact text. When editing text from Read output, preserve the exact indentation (tabs or spaces) and omit the line-number prefix, such as `1: `. Never include the prefix in oldString or newString. Write line breaks as \\n; the file's existing CRLF or LF line endings are matched and preserved. To change line endings themselves, make oldString and newString differ only in \\r; that edit applies to the exact bytes. If there is no exact match, the edit retries while ignoring typographic quote, dash, and space variants, then trailing whitespace on each line. The edit fails if oldString is not found. By default, oldString must identify a UNIQUE location. Multiple matches FAIL unless replaceAll is true. Add more surrounding context to disambiguate, or set replaceAll to true to replace every occurrence. Use replaceAll when the change should apply to every occurrence, such as renaming a variable.",
	// Changes a file in place.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, Out]{})

// In is what edit takes.
type In struct {
	Path       string `json:"path" jsonschema:"File to edit"`
	OldString  string `json:"oldString" jsonschema:"Exact text to find and replace"`
	NewString  string `json:"newString" jsonschema:"Text to replace oldString with (must differ from oldString)"`
	ReplaceAll bool   `json:"replaceAll,omitempty" jsonschema:"Whether to replace every occurrence of oldString. When false, oldString must match exactly once. Defaults to false."`
}

// Out is what edit answers: Claude Code's FileEditOutput, less what only its
// own UI reads (userModified, gitDiff, staged) and originalFile, the whole file
// before, with how many occurrences were replaced, which OpenCode says. The
// text the model reads is OpenCode's:
//
//	Edited <path> (1 replacement)
//	Edited <path> (3 replacements)
type Out struct {
	FilePath        string `json:"filePath" jsonschema:"The file path that was edited"`
	OldString       string `json:"oldString" jsonschema:"The original string that was replaced"`
	NewString       string `json:"newString" jsonschema:"The new string that replaced it"`
	ReplaceAll      bool   `json:"replaceAll" jsonschema:"Whether all occurrences were replaced"`
	Replacements    int    `json:"replacements" jsonschema:"How many occurrences were replaced"`
	StructuredPatch []struct {
		OldStart int      `json:"oldStart"`
		OldLines int      `json:"oldLines"`
		NewStart int      `json:"newStart"`
		NewLines int      `json:"newLines"`
		Lines    []string `json:"lines"`
	} `json:"structuredPatch" jsonschema:"Diff patch showing the changes"`
}

// run refuses, as OpenCode's ToolFailure does, a tool error saying why: edit
// is not implemented yet.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "edit", "refused", time.Now())
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "edit is not implemented yet"}}}, Out{}, nil
	}
}
