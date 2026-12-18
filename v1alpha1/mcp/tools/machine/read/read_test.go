// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package read

import (
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	attachshell "github.com/tunneld-it/tunneld/v1alpha1/attach/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestRead pins read, run through the agent shell: a text file's page,
// numbered as OpenCode numbers it, paged by offset and limit, by bytes, past
// its end and back from it; a directory's listing; an image or a PDF, by a
// URL on the tunnel; OpenCode's refusals and its suggestions for a path not
// there; the screen saying how much; and which snapshots are kept.
func TestRead(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Description == "" || listed.Annotations == nil {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
	if runtime.GOOS == "windows" {
		t.Skip("no shell to serve")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on $PATH")
	}
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	log := slog.New(slog.DiscardHandler)
	attached, err := attach.New(attach.WithTargets(attachshell.New())).Attach(t.Context(), origins.New(), log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = attached.Close() }()
	agentShell, err := attached.AgentShell(origins.NewOrigin(&url.URL{Scheme: "exec", Path: sh}))
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("the tunnel's secret")
	c := tool.Context{Shell: agentShell, Cache: cache.New(cache.WithDir(""), cache.WithSecret(secret), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "0tabc.tunneld.domain"})), Log: log}
	type reply struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MIMEType string `json:"mimeType"`
		} `json:"content"`
		IsError           bool `json:"isError"`
		StructuredContent Out  `json:"structuredContent"`
	}
	read := func(path string, offset, limit int) reply {
		t.Helper()
		in := In{Path: path}
		if offset != 0 {
			in.Offset = &offset
		}
		if limit != 0 {
			in.Limit = &limit
		}
		args, _ := json.Marshal(in)
		status, body := tooltest.Call(t, Tool, c, nil, string(args))
		var answer struct {
			Result reply `json:"result"`
		}
		if status != 200 || json.Unmarshal([]byte(strings.TrimSpace(body[strings.Index(body, "data: ")+len("data: "):])), &answer) != nil {
			t.Fatalf("read %s = %d %s", path, status, body)
		}
		return answer.Result
	}
	dir := t.TempDir()
	file := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	three := file("three.txt", "\ufeffa\r\nb\r\nc\r\n")
	long := strings.Repeat("x", 30*1024)
	for name, tc := range map[string]struct {
		path          string
		offset, limit int
		text          string
		next          int
	}{
		"whole":            {three, 0, 0, "Read file " + three + ", lines 1-3\n1: a\n2: b\n3: c", 0},
		"a page":           {three, 2, 1, "Read file " + three + ", lines 2-2\n2: b\n[Output truncated. Continue reading with offset: 3]", 3},
		"from the end":     {three, -2, 0, "Read file " + three + ", lines 2-3\n2: b\n3: c", 0},
		"past the end":     {three, 10, 0, "Read file " + three + ", lines 1-3 (offset 10 is past the end; the file has 3 lines)\n1: a\n2: b\n3: c", 0},
		"empty":            {file("empty.txt", ""), 0, 0, "Read file " + filepath.Join(dir, "empty.txt") + ", 0 lines", 0},
		"bytes end a page": {file("long.txt", long+"\n"+long+"\n"), 0, 0, "Read file " + filepath.Join(dir, "long.txt") + ", lines 1-1\n1: " + long + "\n[Output truncated. Continue reading with offset: 2]", 2},
		"a line too long":  {file("huge.txt", strings.Repeat("y", 60*1024)+"\nafter\n"), 0, 0, "Read file " + filepath.Join(dir, "huge.txt") + ", line 1\n1: [line 1 is 60 KB; only its first 2,000 characters are shown below]\n" + strings.Repeat("y", 2000) + "\n[Output truncated. Continue reading with offset: 2]", 2},
	} {
		got := read(tc.path, tc.offset, tc.limit)
		next := 0
		if got.StructuredContent.Next != nil {
			next = *got.StructuredContent.Next
		}
		if got.IsError || len(got.Content) != 1 || got.Content[0].Text != tc.text || got.StructuredContent.Type != "text" || next != tc.next {
			t.Errorf("read %s = %+v, want %q, next %d", name, got, tc.text, tc.next)
		}
	}

	file("tree/b.txt", "")
	file("tree/A.txt", "")
	file("tree/z/inner.txt", "")
	tree := filepath.Join(dir, "tree")
	got := read(tree, 0, 0)
	if got.IsError || !slices.Equal(got.StructuredContent.Entries, []string{"z/", "A.txt", "b.txt"}) || got.Content[0].Text != "Read directory "+tree+", entries 1-3\nz/\nA.txt\nb.txt" {
		t.Errorf("read of a directory = %+v, want its folders first, then its files", got)
	}
	// Its uri is the directory as a tarball when fetched, from a .dir naming it.
	tarball, _ := url.Parse(got.StructuredContent.URI)
	if tarball == nil || tarball.Host != "0tabc.tunneld.domain" || !strings.HasSuffix(tarball.Path, ".tar.gz") || tarball.Query().Get("signature") == "" {
		t.Errorf("read of a directory's uri = %q, want a signed URL to its tarball", got.StructuredContent.URI)
	} else if named, err := os.ReadFile(filepath.Join(cacheDir, strings.TrimSuffix(strings.TrimPrefix(tarball.Path, "/_tunneld/files/"), ".tar.gz")+".dir")); err != nil || string(named) != tree {
		t.Errorf("the .dir for %s = %q, %v; want it naming %s", tarball.Path, named, err, tree)
	}
	if got := read(tree, 2, 1); got.IsError || got.Content[0].Text != "Read directory "+tree+", entries 2-2\nA.txt\n[Output truncated. Continue reading with offset: 3]" {
		t.Errorf("read of a directory's page = %+v", got)
	}

	png := file("logo.png", "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR rest of it")
	got = read(png, 0, 0)
	uri, _ := url.Parse(got.StructuredContent.URI)
	if got.IsError || len(got.Content) != 2 || got.Content[0].Text != "Image read successfully" || got.Content[1].Type != "image" || got.Content[1].MIMEType != "image/png" ||
		got.StructuredContent.Type != "media" || got.StructuredContent.Name != "logo.png" || uri == nil || uri.Host != "0tabc.tunneld.domain" || !strings.HasPrefix(uri.Path, "/_tunneld/files/read/") || uri.Query().Get("signature") == "" {
		t.Errorf("read of an image = %+v, want it as an image, by a signed URL on the tunnel", got)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, strings.TrimPrefix(uri.Path, "/_tunneld/files/"))); err != nil {
		t.Errorf("the image's snapshot is not kept for its URL: %v", err)
	}
	pdf := file("doc.pdf", "%PDF-1.4\n%rest\n")
	if got := read(pdf, 0, 0); got.IsError || len(got.Content) != 2 || got.Content[0].Text != "PDF read successfully" || got.Content[1].Type != "resource" || got.StructuredContent.Mime != "application/pdf" {
		t.Errorf("read of a PDF = %+v, want it as a resource", got)
	}

	// Any other file is media too, as the browser's sniffing types it:
	// audio as audio, and what a model cannot take by its URL alone.
	for name, tc := range map[string]struct {
		content, mime, kind, said string
	}{
		"audio":          {"RIFF\x24\x00\x00\x00WAVEfmt ", "audio/wave", "audio", "Audio read successfully"},
		"a zip":          {"PK\x03\x04rest of the archive", "application/zip", "resource_link", "File read successfully"},
		"unknown binary": {"a\x00b\n", "application/octet-stream", "resource_link", "File read successfully"},
	} {
		got := read(file(strings.ReplaceAll(name, " ", "-")+".bin", tc.content), 0, 0)
		if got.IsError || len(got.Content) != 2 || got.Content[0].Text != tc.said || got.Content[1].Type != tc.kind || got.StructuredContent.Mime != tc.mime {
			t.Errorf("read of %s = %+v, want %s as %s, %q", name, got, tc.mime, tc.kind, tc.said)
		}
	}

	file("src/main.go", "package main\n")
	for name, tc := range map[string]struct {
		path string
		says string
	}{
		"text, NUL past its head":          {file("bin.txt", strings.Repeat("a", 600)+"\x00b\n"), "Cannot read binary file: " + filepath.Join(dir, "bin.txt")},
		"a typo":                           {filepath.Join(dir, "src", "maim.go"), "File not found: " + filepath.Join(dir, "src", "maim.go") + "\n\nDid you mean one of these?\n" + filepath.Join(dir, "src", "main.go")},
		"a missing folder":                 {filepath.Join(dir, "srd", "main.go"), "File not found: " + filepath.Join(dir, "srd", "main.go") + "\n\nThe folder " + filepath.Join(dir, "srd") + " does not exist. The nearest folder that does is " + dir + ".\n\nDid you mean one of these?\n" + filepath.Join(dir, "src")},
		"a negative offset of a directory": {tree, "A negative offset only works for files, and " + tree + " is a directory"},
	} {
		offset := 0
		if strings.HasPrefix(name, "a negative") {
			offset = -1
		}
		if got := read(tc.path, offset, 0); !got.IsError || got.Content[0].Text != tc.says {
			t.Errorf("read %s = %+v, want a tool error saying %q", name, got, tc.says)
		}
	}

	// The screen says how much of a page was read, not what; a directory's
	// listing; media's type and size. Only media's snapshots, and the .out
	// files, are kept.
	terminal, err := agentShell.Terminal()
	if err != nil {
		t.Fatal(err)
	}
	logged, err := terminal.Read("read", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 lines, ", "z/", "A.txt", "b.txt", "image/png, ", "application/pdf, ", "sed -n '1,2001p'", "ls -1Ap", "cp '"} {
		if !strings.Contains(logged.Text, want) {
			t.Errorf("the agent shell's output has no %q", want)
		}
	}
	kept, _ := filepath.Glob(filepath.Join(cacheDir, "read", "*.txt"))
	if len(kept) != 0 {
		t.Errorf("text snapshots kept: %v", kept)
	}
}

// TestSimilar pins similar, OpenCode's ranking of names close to one not
// there: the same but for case, the same stem, one containing the other, a
// typo; at most three.
func TestSimilar(t *testing.T) {
	names := []string{"Main.go", "main.ts", "mainline.go", "mian.go", "other.go", "readme.md"}
	if got := similar(names, "main.go"); !slices.Equal(got, []string{"Main.go", "main.ts", "mainline.go"}) {
		t.Errorf("similar = %v", got)
	}
	if got := similar(names, "xyz"); len(got) != 0 {
		t.Errorf("similar of nothing close = %v, want none", got)
	}
}

// TestExtension pins extension: a file's own extension, letters and digits
// alone, or .bin.
func TestExtension(t *testing.T) {
	for path, want := range map[string]string{"/a/logo.png": ".png", "/a/archive.tar.gz": ".gz", "/a/noext": ".bin", "/a/odd.p n": ".bin", "/a/.hidden": ".hidden"} {
		if got := extension(path); got != want {
			t.Errorf("extension(%q) = %q, want %q", path, got, want)
		}
	}
}
