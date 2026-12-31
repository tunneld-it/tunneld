// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package upload is the upload tool: a link a file is sent to this machine by.
package upload

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
)

// Tool is upload.
var Tool = tool.New(sdk.Tool{
	Name:        "upload",
	Title:       "Upload a file",
	Description: "Get a link to send a file to this machine by, for ten minutes: PUT the file's bytes to it, as they are, from where the file is (curl --fail --upload-file <file> <uri>), not from this machine's shell. Works for any file, of any type. The PUT answers the size and SHA-256 of what was written. Use write for text you have at hand.",
	// The file sent may replace one; sending it again changes nothing more.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
}, run, tool.Attributes[In, Out]{})

// In is what upload takes.
type In struct {
	Path      string `json:"path" jsonschema:"Path of the file to write what is sent to. Missing parent directories are created."`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"Replace a file already at path. Without it, one there is refused."`
}

// Out is what upload answers.
type Out struct {
	URI       string `json:"uri" jsonschema:"Where to send the file, for ten minutes"`
	Method    string `json:"method" jsonschema:"The HTTP method to send it with: PUT"`
	ExpiresAt string `json:"expiresAt" jsonschema:"When uri stops taking the file, as an RFC 3339 time"`
}

// run answers a URL on the tunnel, signed for ten minutes, that writes what
// is PUT to it to in.Path: a .create or .overwrite in upload's cache folder
// names the path, which the router finds it by. The agent shell makes the
// file's directory, so a person watching sees where a file is to come.
func run(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
	start := time.Now()
	refuse := func(text string) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "upload", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}}, Out{}, nil
	}
	if strings.ContainsRune(in.Path, 0) {
		return refuse("the path has a NUL byte, which a shell cannot carry")
	}
	path, err := filepath.Abs(in.Path)
	if err != nil {
		return refuse(err.Error())
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return refuse(err.Error())
	case !info.Mode().IsRegular():
		return refuse("Path is not a file: " + in.Path + ". Give the path of the file itself, its name included.")
	case !in.Overwrite:
		return refuse("There is a file at " + in.Path + " already. Set overwrite to replace it.")
	}
	result, made, err := shell.Run(c, ctx, req, shell.In{Command: "mkdir -p '" + strings.ReplaceAll(filepath.Dir(path), "'", `'\''`) + "'"})
	if err != nil || result.IsError {
		c.Logged(ctx, "upload", "refused", start)
		return result, Out{}, err
	}
	if made.ExitCode == nil || *made.ExitCode != 0 {
		return refuse(made.Output)
	}

	kind := ".create"
	if in.Overwrite {
		kind = ".overwrite"
	}
	// shell made the folder, for its output.
	target, err := tool.KeepTarget(filepath.Join(cacheutil.Dir(), req.Params.Name), kind, path)
	if err != nil {
		return refuse(err.Error())
	}
	out := Out{Method: http.MethodPut, URI: c.FileURL(strings.TrimSuffix(target, kind))}
	link, err := url.Parse(out.URI)
	if out.URI == "" || err != nil {
		return refuse("There is no link to upload it by: the tunnel is not up yet.")
	}
	expires, err := strconv.ParseInt(link.Query().Get("expires"), 10, 64)
	if err != nil {
		return refuse(err.Error())
	}
	out.ExpiresAt = time.Unix(expires, 0).UTC().Format(time.RFC3339)
	c.Logged(ctx, "upload", "linked", start)
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "PUT the file to " + out.URI + " by " + out.ExpiresAt + ", and it is written to " + path + "."}}}, out, nil
}
