// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package write is the write tool: a file on this machine written whole.
package write

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
}, run, tool.Attributes[In, Out]{})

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

// hunk is a unified diff's hunk header: @@ -oldStart,oldLines +newStart,newLines @@,
// a count of 1 left out.
var hunk = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// run writes in.Content to in.Path as a person at the agent shell would,
// through shell, with nothing hidden: it makes the file's directory, keeps the
// file as it was, writes the content from a here-document, verbatim, and
// shows what changed, diff -u for a file that was there and wc -l for a new
// one, its patch then built from the content, the diff shown with each
// control character a ? so nothing in the content is acted on by the
// terminal. A content with a NUL byte is
// refused, a shell having no way to carry one; a file that began with a
// byte-order mark keeps it, as OpenCode's does.
func run(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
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

	cacheDir := cacheutil.Dir()
	if cacheDir == "" {
		return refuse("write: this machine has no cache directory to keep the file as it was in")
	}
	keptDir := filepath.Join(cacheDir, req.Params.Name)
	if err := os.MkdirAll(keptDir, 0o700); err != nil {
		return refuse(err.Error())
	}
	kept, err := os.CreateTemp(keptDir, "*.orig")
	if err != nil {
		return refuse(err.Error())
	}
	_ = kept.Close()
	diffed := strings.TrimSuffix(kept.Name(), ".orig") + ".diff"
	defer func() { _ = os.Remove(kept.Name()); _ = os.Remove(diffed) }()

	// The here-document ends at a line no line of the content is.
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	contentLines := strings.Split(content, "\n")
	end := "TUNNELD_" + strings.TrimSuffix(filepath.Base(kept.Name()), ".orig")
	for slices.Contains(contentLines, end) {
		end += "_"
	}
	command := []string{"mkdir -p -- " + quote(filepath.Dir(path)) + " &&"}
	if existed {
		command = append(command, "cp -- "+quote(path)+" "+quote(kept.Name())+" &&")
	}
	// A here-document ends with a newline: content that ends with one gives
	// it; content that does not is cut to its length in bytes by head -c,
	// never read back through $(...), whose here-document bash can misread
	// as code; empty content is : >, head -c 0 being refused by BSD's head.
	switch {
	case content == "":
		command = append(command, ": > "+quote(path)+" &&")
	case strings.HasSuffix(content, "\n"):
		command = append(command, "cat > "+quote(path)+" <<'"+end+"' &&")
		command = append(command, contentLines[:len(contentLines)-1]...)
		command = append(command, end)
	default:
		command = append(command, "cat <<'"+end+"' | head -c "+strconv.Itoa(len(content))+" > "+quote(path)+" &&")
		command = append(command, contentLines...)
		command = append(command, end)
	}
	// The diff is kept as it is, for its patch, and shown with each control
	// character a ?, so none the content holds is acted on by the terminal;
	// byte by byte, a UTF-8 character's bytes, none a control, pass as they
	// are.
	if existed {
		command = append(command, "{ diff -u "+quote(kept.Name())+" "+quote(path)+" > "+quote(diffed)+"; [ $? -le 1 ]; } && LC_ALL=C tr '\\001-\\010\\013-\\037\\177' '?' < "+quote(diffed))
	} else {
		command = append(command, "wc -l "+quote(path))
	}

	result, ran, err := shell.Run(c, ctx, req, shell.In{Command: strings.Join(command, "\n")})
	if err != nil || result.IsError {
		c.Logged(ctx, "write", "refused", start)
		return result, out, err
	}
	if ran.ExitCode == nil || *ran.ExitCode != 0 {
		return refuse(ran.Output)
	}

	// The patch: diff -u's hunks for a file that was there; for a new one,
	// one hunk of every line of the content.
	out.StructuredPatch = slices.Grow(out.StructuredPatch, 1)[:0]
	if existed {
		diff, err := os.ReadFile(diffed)
		if err != nil {
			return refuse(err.Error())
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(diff), "\n"), "\n") {
			if match := hunk.FindStringSubmatch(line); match != nil {
				count := func(s string) int {
					if s == "" {
						return 1
					}
					n, _ := strconv.Atoi(s)
					return n
				}
				out.StructuredPatch = slices.Grow(out.StructuredPatch, 1)[:len(out.StructuredPatch)+1]
				patch := &out.StructuredPatch[len(out.StructuredPatch)-1]
				patch.OldStart, _ = strconv.Atoi(match[1])
				patch.NewStart, _ = strconv.Atoi(match[3])
				patch.OldLines, patch.NewLines, patch.Lines = count(match[2]), count(match[4]), nil
				continue
			}
			if len(out.StructuredPatch) > 0 && line != "" && strings.ContainsRune(" -+\\", rune(line[0])) {
				patch := &out.StructuredPatch[len(out.StructuredPatch)-1]
				patch.Lines = append(patch.Lines, line)
			}
		}
	} else if content != "" {
		added := contentLines
		if strings.HasSuffix(content, "\n") {
			added = added[:len(added)-1]
		}
		out.StructuredPatch = out.StructuredPatch[:1]
		patch := &out.StructuredPatch[0]
		patch.NewStart, patch.NewLines = 1, len(added)
		for _, line := range added {
			patch.Lines = append(patch.Lines, "+"+line)
		}
	}

	text := "Wrote file successfully: " + path
	if !existed {
		text = "Created file successfully: " + path
	}
	c.Logged(ctx, "write", "wrote", start)
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, out, nil
}
