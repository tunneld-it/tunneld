// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package edit

import (
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	attachshell "github.com/tunneld-it/tunneld/v1alpha1/attach/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestEdit pins edit, its result written through the agent shell: OpenCode's
// refusals; a unique match replaced, every one with replaceAll; matches past
// typographic variants and trailing whitespace; a file's CRLF endings kept,
// or changed by an edit that differs only in \r; and the patch and text it
// answers.
func TestEdit(t *testing.T) {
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
	t.Setenv(v1.CacheDirEnv, t.TempDir())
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
	c := tool.Context{Shell: agentShell, Log: log}
	type reply struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError           bool `json:"isError"`
		StructuredContent Out  `json:"structuredContent"`
	}
	edit := func(in In) reply {
		t.Helper()
		args, _ := json.Marshal(in)
		status, body := tooltest.Call(t, Tool, c, nil, string(args))
		var answer struct {
			Result reply `json:"result"`
		}
		if status != 200 || json.Unmarshal([]byte(strings.TrimSpace(body[strings.Index(body, "data: ")+len("data: "):])), &answer) != nil {
			t.Fatalf("edit %+v = %d %s", in, status, body)
		}
		return answer.Result
	}
	dir := t.TempDir()
	file := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	read := func(path string) string {
		t.Helper()
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}

	// OpenCode's refusals, the file untouched.
	code := file("code.go", "package main\n\nfunc a() {}\nfunc a() {}\n")
	quoted := file("quoted.txt", "say ‘hi’\n")
	for name, tc := range map[string]struct {
		in   In
		says string
	}{
		"identical":          {In{Path: code, OldString: "x", NewString: "x"}, "No changes to apply: oldString and newString are identical."},
		"empty":              {In{Path: code, OldString: "", NewString: "x"}, "oldString must not be empty. Use write to create or overwrite a file."},
		"missing":            {In{Path: filepath.Join(dir, "missing.go"), OldString: "a", NewString: "b"}, "File not found: " + filepath.Join(dir, "missing.go")},
		"a directory":        {In{Path: dir, OldString: "a", NewString: "b"}, "Path is a directory, not a file: " + dir},
		"more than one":      {In{Path: code, OldString: "func a() {}", NewString: "func b() {}"}, "Found 2 matches for oldString, but expected exactly one. Add more surrounding context to make oldString unique, or set replaceAll to true to replace every occurrence."},
		"not there":          {In{Path: code, OldString: "func c() {}", NewString: "func d() {}"}, "Could not find oldString in " + code + ". It must match exactly, including whitespace and indentation."},
		"close lines":        {In{Path: code, OldString: "package  main\n\nfunc zzz() {}", NewString: "x"}, "The closest lines in the file:\n1: package main"},
		"already applied":    {In{Path: code, OldString: "func q() {}", NewString: "package main\n\nfunc a() {}"}, "newString is already in the file, so this edit may already be applied."},
		"leaves it as it is": {In{Path: quoted, OldString: "say 'hi'", NewString: "say ‘hi’"}, "No changes to apply: the edit leaves " + quoted + " unchanged. Line endings follow the file; to change them, write \\r explicitly in oldString or newString."},
	} {
		if got := edit(tc.in); !got.IsError || !strings.Contains(got.Content[0].Text, tc.says) {
			t.Errorf("edit %s = %+v, want a tool error saying %q", name, got, tc.says)
		}
	}
	if read(code) != "package main\n\nfunc a() {}\nfunc a() {}\n" || read(quoted) != "say ‘hi’\n" {
		t.Errorf("a refused edit changed a file: %q, %q", read(code), read(quoted))
	}

	for name, tc := range map[string]struct {
		before, oldString, newString string
		replaceAll                   bool
		after, says                  string
	}{
		"unique":              {"a\nb\nc\n", "b", "B", false, "a\nB\nc\n", "(1 replacement)"},
		"every one":           {"x y x z x\n", "x", "w", true, "w y w z w\n", "(3 replacements)"},
		"typographic quotes":  {"say ‘hi’ — now\n", "say 'hi' - now", "say \"hi\"", false, "say \"hi\"\n", "(1 replacement)"},
		"trailing whitespace": {"one  \ntwo\t\nthree\n", "one\ntwo\n", "1\n2\n", false, "1\n2\nthree\n", "(1 replacement)"},
		"CRLF kept":           {"a\r\nb\r\nc\r\n", "a\nb", "a\nB\nb", false, "a\r\nB\r\nb\r\nc\r\n", "(1 replacement)"},
		"endings changed":     {"a\r\nb\r\n", "a\r\n", "a\n", false, "a\nb\r\n", "(1 replacement)"},
	} {
		path := file(strings.ReplaceAll(name, " ", "-")+".txt", tc.before)
		got := edit(In{Path: path, OldString: tc.oldString, NewString: tc.newString, ReplaceAll: tc.replaceAll})
		if got.IsError || got.Content[0].Text != "Edited "+path+" "+tc.says || read(path) != tc.after {
			t.Errorf("edit %s = %+v, file %q; want %q, saying Edited %s %s", name, got, read(path), tc.after, path, tc.says)
		}
		if got.StructuredContent.FilePath != path || len(got.StructuredContent.StructuredPatch) == 0 || got.StructuredContent.OldString != tc.oldString {
			t.Errorf("edit %s answered %+v, want its path, its patch and what it was given", name, got.StructuredContent)
		}
	}

	// The agent shell shows the whole file written, in a box naming edit.
	terminal, err := agentShell.Terminal()
	if err != nil {
		t.Fatal(err)
	}
	logged, err := terminal.Read("edit", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.Text, " · edit ") || !strings.Contains(logged.Text, "<<'EOF'") {
		t.Errorf("the agent shell's output = %s, want a box naming edit, writing the file", logged.Text)
	}
}

// TestLineEnding pins lineEnding and withRegionEndings: the ending text has
// most of, and a replacement keeping the endings of the lines it keeps, in a
// region of mixed endings.
func TestLineEnding(t *testing.T) {
	for text, want := range map[string]string{"a": "?", "a\nb\n": "\n", "a\r\nb\r\n": "\r\n", "a\r\nb\n": "?", "a\r\nb\r\nc\n": "\r\n"} {
		if got := lineEnding(text, "?"); got != want {
			t.Errorf("lineEnding(%q) = %q, want %q", text, got, want)
		}
	}
	if got := withRegionEndings("one\r\ntwo\nthree", "one\nnew\ntwo\nthree", "\n"); got != "one\r\nnew\ntwo\nthree" {
		t.Errorf("withRegionEndings in a mixed region = %q, want the kept lines' own endings", got)
	}
}

// TestMissHint pins missHint: the closest lines, numbered from 1, only from
// the first that matched to the last, and nothing when too few agree.
func TestMissHint(t *testing.T) {
	source := "alpha\nbeta\ngamma\ndelta\nepsilon\n"
	if got := missHint(source, "beta\ngama\ndelta", "x"); got != "The closest lines in the file:\n2: beta\n3: gamma\n4: delta" {
		t.Errorf("missHint = %q, want lines 2 to 4", got)
	}
	if got := missHint(source, "nothing\nlike\nit", "x"); got != "" {
		t.Errorf("missHint of nothing close = %q, want none", got)
	}
}
