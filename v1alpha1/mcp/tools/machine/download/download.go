// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package download is the download tool: a link a person downloads a file or
// directory of this machine by.
package download

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
)

// Tool is download.
var Tool = tool.New(sdk.Tool{
	Name:        "download",
	Title:       "Download a file",
	Description: "Get a link a person can download a file or directory by, for ten minutes. Works for any file, of any type and size; a directory downloads whole, as one archive. Use read to see what a file says.",
	// Hands out a link, and changes nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
}, run, tool.Attributes[In, Out]{})

// In is what download takes.
type In struct {
	Path string `json:"path" jsonschema:"File or directory to download"`
}

// Out is what download answers.
type Out struct {
	Name string `json:"name" jsonschema:"The name it downloads as"`
	Size *int64 `json:"size,omitempty" jsonschema:"The file's size in bytes. Absent for a directory, whose archive is made as it downloads."`
	URI  string `json:"uri" jsonschema:"Where it downloads from, for ten minutes"`
}

// targetKeptFor is how long the file naming what a link downloads is kept:
// as long as the link's signature is good for.
const targetKeptFor = 10 * time.Minute

// run answers a URL on the tunnel, signed for ten minutes, that downloads
// what is at in.Path when it is fetched: nothing is copied, only named, by a
// .file or .dir in download's cache folder the router finds it by. The agent
// shell lists it first, so a person watching sees what was handed out, and
// one the shell cannot list is refused.
func run(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
	start := time.Now()
	refuse := func(text string) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "download", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}}, Out{}, nil
	}
	if strings.ContainsRune(in.Path, 0) {
		return refuse("the path has a NUL byte, which a shell cannot carry")
	}
	path, err := filepath.Abs(in.Path)
	if err != nil {
		return refuse(err.Error())
	}
	result, listed, err := shell.Run(c, ctx, req, shell.In{Command: "ls -ld '" + strings.ReplaceAll(path, "'", `'\''`) + "'"})
	if err != nil || result.IsError {
		c.Logged(ctx, "download", "refused", start)
		return result, Out{}, err
	}
	if listed.ExitCode == nil || *listed.ExitCode != 0 {
		return refuse(listed.Output)
	}
	info, err := os.Stat(path)
	if err != nil {
		return refuse("Unable to download " + in.Path + ": " + err.Error())
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return refuse("Path is not a file or directory: " + in.Path)
	}

	// shell made the folder, for its output.
	dir := filepath.Join(cacheutil.Dir(), req.Params.Name)
	sweep(dir, start)
	kind := ".file"
	if info.IsDir() {
		kind = ".dir"
	}
	target, err := os.CreateTemp(dir, "*"+kind)
	if err != nil {
		return refuse(err.Error())
	}
	_, err = target.WriteString(path)
	if closed := target.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return refuse(err.Error())
	}

	out := Out{Name: filepath.Base(path)}
	served := strings.TrimSuffix(target.Name(), kind)
	if info.IsDir() {
		archive := ".tar.gz"
		if runtime.GOOS == "windows" {
			archive = ".zip"
		}
		out.Name += archive
		served += archive
	} else {
		size := info.Size()
		out.Size = &size
	}
	if out.URI = c.FileURL(served); out.URI == "" {
		return refuse("There is no link to download it by: the tunnel is not up yet.")
	}
	c.Logged(ctx, "download", "linked", start)
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: out.Name + " downloads from " + out.URI + " for ten minutes."}}}, out, nil
}

// sweep removes the .file and .dir files in dir whose links have expired.
func sweep(dir string, now time.Time) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if kind := filepath.Ext(entry.Name()); kind != ".file" && kind != ".dir" {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > targetKeptFor {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
