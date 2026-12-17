// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package read is the read tool: a file or a directory on this machine, a page at a time.
package read

import (
	"context"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
)

// Tool is read.
var Tool = tool.New(sdk.Tool{
	Name:        "read",
	Title:       "Read a file",
	Description: "Read the contents of a file or directory. Supports text files, images, and PDFs. Each text line is prefixed by its 1-based line number as <line>: <content>. The prefix is for reference and is not part of the file content. Directory entries are returned one per line. Use offset and limit to read large files or directories in sections. Prefer one larger read over many small slices, and use grep to find specific content in large files.",
	// Reads, and changes nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, Out]{})

// In is what read takes.
type In struct {
	Path   string `json:"path" jsonschema:"File or directory to read"`
	Offset *int   `json:"offset,omitempty" jsonschema:"The line or directory entry to start reading from (1-based)"`
	Limit  *int   `json:"limit,omitempty" jsonschema:"The maximum number of lines or directory entries to read (defaults to and capped at 2000)"`
}

// Out is what read answers, OpenCode's TextContent, DirectoryContent and
// MediaContent as one, told apart by Type: a page of a text file, a page of a
// directory's entries, or an image or a PDF.
type Out struct {
	Type    string   `json:"type,omitempty" jsonschema:"text, directory or media"`
	Offset  int      `json:"offset,omitempty"`
	Next    *int     `json:"next,omitempty" jsonschema:"The line, or for a directory the entry, to continue reading from. Absent when the content reaches the end of the file, or the listing its last entry."`
	Content string   `json:"content,omitempty"`
	Entries []string `json:"entries,omitempty"`
	Mime    string   `json:"mime,omitempty"`
	Name    string   `json:"name,omitempty"`
	URI     string   `json:"uri,omitempty"`
}

// run refuses, as OpenCode's ToolFailure does, a tool error saying why: read
// is not implemented yet.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "read", "refused", time.Now())
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "read is not implemented yet"}}}, Out{}, nil
	}
}
