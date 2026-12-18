// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package write is the write tool: a file on this machine written whole.
package write

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	udiff "github.com/aymanbagabas/go-udiff"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
)

// Tool is write.
var Tool = tool.New(sdk.Tool{
	Name:        "write",
	Title:       "Write a file",
	Description: "Writes a file to the local filesystem, overwriting if one exists.\n\nMissing parent directories are created automatically.\n\nUse this tool to create new files or overwrite existing files. For partial changes, use the edit tool instead.",
	// Replaces a file whole; writing it again changes nothing more.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
}, Run, tool.Attributes[In, Out]{})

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

// bom is UTF-8's byte-order mark: a file that starts with it keeps it.
const bom = "\ufeff"

// Run writes in.Content to in.Path as a person at the agent shell would,
// through shell: the content from a here-document, verbatim, the command
// nothing more. tunneld makes the file's directory, keeps the file as it
// was, and works out what changed, which the patch answers. A content or
// path with a NUL byte is refused, a shell having no way to carry one; a
// file that began with a byte-order mark keeps it, as OpenCode's does.
// write's own, and what edit writes its result through.
func Run(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
	start := time.Now()
	var out Out
	refuse := func(text string) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "write", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}}, out, nil
	}
	if strings.ContainsRune(in.Content, 0) {
		return refuse("write takes text: the content has a NUL byte, which a shell cannot carry")
	}
	if strings.ContainsRune(in.Path, 0) {
		return refuse("the path has a NUL byte, which a shell cannot carry")
	}
	path, err := filepath.Abs(in.Path)
	if err != nil {
		return refuse(err.Error())
	}
	out.FilePath = path
	was, err := os.ReadFile(path)
	existed := err == nil
	out.Type = "create"
	content := in.Content
	if existed {
		out.Type = "update"
		if strings.HasPrefix(string(was), bom) && !strings.HasPrefix(content, bom) {
			content = bom + content
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return refuse(err.Error())
	}

	cacheDir := cacheutil.Dir()
	if cacheDir == "" {
		return refuse("write: this machine has no cache directory to keep its output in")
	}
	outputDir := filepath.Join(cacheDir, req.Params.Name)
	if err := os.MkdirAll(outputDir, 0o700); err != nil {
		return refuse(err.Error())
	}
	// The id shell runs under, its .out made here so the box and the files
	// are named by one.
	outputFile, err := os.CreateTemp(outputDir, "*.out")
	if err != nil {
		return refuse(err.Error())
	}
	_ = outputFile.Close()
	shellID := strings.TrimSuffix(filepath.Base(outputFile.Name()), ".out")

	// The here-document ends at EOF, or EOF_, EOF__ and on, whichever no line
	// of the content is: every shell ends one only at a line that is exactly
	// its word. It ends with a newline: content that ends with one gives it;
	// content that does not is cut to its length in bytes by head -c, never
	// read back through $(...), whose here-document bash can misread as
	// code; empty content is : >, head -c 0 being refused by BSD's head.
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	contentLines := strings.Split(content, "\n")
	end := "EOF"
	for slices.Contains(contentLines, end) {
		end += "_"
	}
	var command []string
	switch {
	case content == "":
		command = []string{": > " + quote(path)}
	case strings.HasSuffix(content, "\n"):
		command = append([]string{"cat > " + quote(path) + " <<'" + end + "'"}, contentLines[:len(contentLines)-1]...)
		command = append(command, end)
	default:
		command = append([]string{"cat <<'" + end + "' | head -c " + strconv.Itoa(len(content)) + " > " + quote(path)}, contentLines...)
		command = append(command, end)
	}

	// The id goes to shell in the request's _meta, on a copy, the request
	// given left as it was.
	params := *req.Params
	params.Meta = maps.Clone(params.Meta)
	if params.Meta == nil {
		params.Meta = sdk.Meta{}
	}
	params.Meta[shell.ShellIDMetaKey] = shellID
	shellRequest := *req
	shellRequest.Params = &params
	result, ran, err := shell.Run(c, ctx, &shellRequest, shell.In{Command: strings.Join(command, "\n")})
	if err != nil || result.IsError {
		c.Logged(ctx, "write", "refused", start)
		return result, out, err
	}
	if ran.ExitCode == nil || *ran.ExitCode != 0 {
		return refuse(ran.Output)
	}

	// The patch, from the file as it was to the file as it now reads: a
	// hunk's start is 0 where it has no lines, as diff -u's is, and a last
	// line with no newline is followed by diff's word for that.
	written, err := os.ReadFile(path)
	if err != nil {
		return refuse(err.Error())
	}
	diff, err := udiff.ToUnifiedDiff(path, path, string(was), udiff.Lines(string(was), string(written)), 3)
	if err != nil {
		return refuse(err.Error())
	}
	out.StructuredPatch = slices.Grow(out.StructuredPatch, len(diff.Hunks)+1)[:0]
	for _, hunk := range diff.Hunks {
		out.StructuredPatch = out.StructuredPatch[:len(out.StructuredPatch)+1]
		patch := &out.StructuredPatch[len(out.StructuredPatch)-1]
		patch.OldStart, patch.NewStart, patch.OldLines, patch.NewLines, patch.Lines = hunk.FromLine, hunk.ToLine, 0, 0, nil
		for _, line := range hunk.Lines {
			prefix := " "
			switch line.Kind {
			case udiff.Delete:
				prefix = "-"
				patch.OldLines++
			case udiff.Insert:
				prefix = "+"
				patch.NewLines++
			default:
				patch.OldLines++
				patch.NewLines++
			}
			patch.Lines = append(patch.Lines, prefix+strings.TrimSuffix(line.Content, "\n"))
			if !strings.HasSuffix(line.Content, "\n") {
				patch.Lines = append(patch.Lines, "\\ No newline at end of file")
			}
		}
		if patch.OldLines == 0 {
			patch.OldStart = 0
		}
		if patch.NewLines == 0 {
			patch.NewStart = 0
		}
	}

	text := "Wrote file successfully: " + path
	if !existed {
		text = "Created file successfully: " + path
	}
	c.Logged(ctx, "write", "wrote", start)
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, out, nil
}
