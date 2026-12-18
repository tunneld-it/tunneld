// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package write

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
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestWrite pins write, run through the agent shell: a new file, its
// directories made, written verbatim and patched whole; an existing one
// diffed, its byte-order mark kept; content a shell cannot carry, a path it
// cannot write, and a run without an agent shell refused; and only the
// output file kept.
func TestWrite(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Description == "" || listed.Annotations == nil {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	log := slog.New(slog.DiscardHandler)
	status, body := tooltest.Call(t, Tool, tool.Context{Log: log}, nil, `{"path":"x","content":"x"}`)
	if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "has no agent shell") {
		t.Errorf("write on a run without an agent shell = %d %s, want a tool error saying it has none", status, body)
	}

	if runtime.GOOS == "windows" {
		t.Skip("no shell to serve")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on $PATH")
	}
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
	write := func(path, content string) reply {
		t.Helper()
		args, _ := json.Marshal(In{Path: path, Content: content})
		status, body := tooltest.Call(t, Tool, c, nil, string(args))
		var answer struct {
			Result reply `json:"result"`
		}
		if status != 200 || json.Unmarshal([]byte(strings.TrimSpace(body[strings.Index(body, "data: ")+len("data: "):])), &answer) != nil {
			t.Fatalf("write %s = %d %s", path, status, body)
		}
		return answer.Result
	}
	read := func(path string) string {
		t.Helper()
		written, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(written)
	}

	dir := t.TempDir()
	// What bash can misread as code when it sits in a here-document inside
	// $(...): it is written as it is, and runs nothing.
	hostile := "a ) ' \" ` $(touch " + filepath.Join(dir, "ran") + ")\nx)\"; touch " + filepath.Join(dir, "ran too") + " #"
	for name, content := range map[string]string{
		"hostile":   hostile,
		"lines":     "a\nb\n",
		"unended":   "no newline at the end",
		"empty":     "",
		"blank":     "\n\n",
		"verbatim":  "echo $HOME `date` 'single' \"double\" \\ EOF\nEOF\n",
		"its own":   "cat > config <<EOF\nkey=value\nEOF\nEOF_\n",
		"crlf":      "one\r\ntwo\r\n",
		"no ending": "trailing\n\nlines",
	} {
		path := filepath.Join(dir, "new", name, "file.txt")
		got := write(path, content)
		if got.IsError || got.StructuredContent.Type != "create" || got.StructuredContent.FilePath != path || got.Content[0].Text != "Created file successfully: "+path {
			t.Errorf("write of a new file %s = %+v, want it created", name, got)
		}
		if written := read(path); written != content {
			t.Errorf("new file %s holds %q, want %q", name, written, content)
		}
		patch := got.StructuredContent.StructuredPatch
		if content == "" && len(patch) != 0 || content != "" && (len(patch) != 1 || patch[0].OldStart != 0 || patch[0].NewStart != 1 || patch[0].NewLines != len(slices.DeleteFunc(slices.Clone(patch[0].Lines), func(line string) bool { return !strings.HasPrefix(line, "+") })) || patch[0].Lines[0] != "+"+strings.SplitN(content, "\n", 2)[0]) {
			t.Errorf("new file %s patched %+v, want one hunk of every line added", name, patch)
		}
	}

	for _, ran := range []string{"ran", "ran too"} {
		if _, err := os.Stat(filepath.Join(dir, ran)); !os.IsNotExist(err) {
			t.Errorf("writing the content %q ran what it holds: %s is there", hostile, ran)
		}
	}

	path := filepath.Join(dir, "update.txt")
	_ = os.WriteFile(path, []byte("\ufeffa\nb\nc\n"), 0o600)
	got := write(path, "a\nB\nc\n")
	if got.IsError || got.StructuredContent.Type != "update" || got.Content[0].Text != "Wrote file successfully: "+path {
		t.Errorf("write of a file that was there = %+v, want it updated", got)
	}
	if written := read(path); written != "\ufeffa\nB\nc\n" {
		t.Errorf("updated file holds %q, want the new content, its byte-order mark kept", written)
	}
	if patch := got.StructuredContent.StructuredPatch; len(patch) != 1 || patch[0].OldStart != 1 || patch[0].OldLines != 3 || patch[0].NewLines != 3 || strings.Join(patch[0].Lines, "|") != " \ufeffa|-b|+B| c" {
		t.Errorf("updated file patched %+v, want diff -u's one hunk", patch)
	}
	if got := write(path, "\ufeffa\nB\nc\n"); got.IsError || got.StructuredContent.StructuredPatch == nil || len(got.StructuredContent.StructuredPatch) != 0 {
		t.Errorf("write of what the file already holds = %+v, want an empty patch", got)
	}

	// An escape in the content is written as it is, and its patch carries
	// it, but the box on the screen draws it as ^[, UTF-8 as it is.
	if got := write(path, "\x1b[2Jcleared\n日本語\n"); got.IsError || !slices.Contains(got.StructuredContent.StructuredPatch[0].Lines, "+\ufeff\x1b[2Jcleared") || read(path) != "\ufeff\x1b[2Jcleared\n日本語\n" {
		t.Errorf("write of content holding an escape = %+v, want it written and patched as it is", got)
	}
	terminal, err := agentShell.Terminal()
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Join(terminal.Screen().Rows, "\n")
	if !strings.Contains(rows, "│ ^[[2Jcleared") || !strings.Contains(rows, "│ 日本語") {
		t.Errorf("the agent shell's screen = %s, want the escape drawn as ^[ and UTF-8 as it is", rows)
	}
	// What the screen shows is the whole command, read whole from the
	// terminal's output: the here-document ended at EOF, or past each line
	// of the content that is EOF already.
	logged, err := terminal.Read("ids", "")
	if err != nil {
		t.Fatal(err)
	}
	// Read with box edges, spaces and line breaks squeezed out: the box wraps
	// a long line anywhere.
	squeezed := func(text string) string {
		return strings.NewReplacer("│", "", " ", "", "\n", "", "\r", "").Replace(text)
	}
	for _, want := range []string{"<<'EOF'", "<<'EOF_'", "<<'EOF__'"} {
		if !strings.Contains(squeezed(logged.Text), squeezed(want)) {
			t.Errorf("the agent shell's output has no %q", want)
		}
	}
	for _, unwanted := range []string{"mkdir", ".orig", "diff -u"} {
		if strings.Contains(logged.Text, unwanted) {
			t.Errorf("the agent shell's output has %q, which tunneld does itself", unwanted)
		}
	}

	t.Chdir(dir)
	if got := write("relative.txt", "here\n"); got.IsError || got.StructuredContent.FilePath != filepath.Join(dir, "relative.txt") || read(filepath.Join(dir, "relative.txt")) != "here\n" {
		t.Errorf("write of a relative path = %+v, want it written beside the working directory", got)
	}

	for name, args := range map[string][2]string{
		"a NUL byte":        {filepath.Join(dir, "nul.txt"), "a\x00b"},
		"a NUL in its path": {filepath.Join(dir, "nul\x00.txt"), "x"},
		"a path under file": {filepath.Join(path, "under.txt"), "x"},
	} {
		if got := write(args[0], args[1]); !got.IsError {
			t.Errorf("write of %s = %+v, want a tool error", name, got)
		}
	}

	kept, _ := filepath.Glob(filepath.Join(cacheDir, "write", "*"))
	for _, name := range kept {
		if !strings.HasSuffix(name, ".out") {
			t.Errorf("%s kept in the write directory, want only its .out files", name)
		}
	}
}
