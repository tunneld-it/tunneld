// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package download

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
	"time"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	attachshell "github.com/tunneld-it/tunneld/v1alpha1/attach/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestDownload pins download: a file's link, text or not, and a directory's,
// each signed and naming what it downloads; the agent shell showing what was
// handed out; a path not there, a run without an agent shell and one without
// a tunnel refused; and an expired link's file removed.
func TestDownload(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Description == "" || listed.Annotations == nil || !listed.Annotations.ReadOnlyHint {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	log := slog.New(slog.DiscardHandler)
	status, body := tooltest.Call(t, Tool, tool.Context{Log: log}, nil, `{"path":"x"}`)
	if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "has no agent shell") {
		t.Errorf("download on a run without an agent shell = %d %s, want a tool error saying it has none", status, body)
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
	c := tool.Context{Shell: agentShell, Cache: cache.New(cache.WithDir(""), cache.WithSecret([]byte("the tunnel's secret")), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "0tabc.tunneld.domain"})), Log: log}
	type reply struct {
		IsError           bool `json:"isError"`
		StructuredContent Out  `json:"structuredContent"`
	}
	download := func(c tool.Context, path string) (reply, string) {
		t.Helper()
		args, _ := json.Marshal(In{Path: path})
		status, body := tooltest.Call(t, Tool, c, nil, string(args))
		var answer struct {
			Result reply `json:"result"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(body[strings.Index(body, "data: ")+len("data: "):])), &answer); status != 200 || err != nil {
			t.Fatalf("download %s = %d %s", path, status, body)
		}
		return answer.Result, body
	}

	// An expired link's file, and shell's output, which is kept.
	folder := filepath.Join(cacheDir, "download")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"1.file", "1.out"} {
		if err := os.WriteFile(filepath.Join(folder, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		expired := time.Now().Add(-targetKeptFor - time.Minute)
		if err := os.Chtimes(filepath.Join(folder, name), expired, expired); err != nil {
			t.Fatal(err)
		}
	}

	project := filepath.Join(t.TempDir(), "it's a project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	csv := filepath.Join(project, "report.csv")
	if err := os.WriteFile(csv, []byte("a,b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, name, served, kept string
		size                     int64
	}{
		{csv, "report.csv", "", ".file", 4},
		{project, "it's a project.tar.gz", ".tar.gz", ".dir", -1},
	} {
		got, body := download(c, tc.path)
		uri, err := url.Parse(got.StructuredContent.URI)
		if got.IsError || err != nil || got.StructuredContent.Name != tc.name || uri.Host != "0tabc.tunneld.domain" || uri.Query().Get("signature") == "" || uri.Query().Get("expires") == "" {
			t.Fatalf("download %s = %s, want %s by a signed URL on the tunnel", tc.path, body, tc.name)
		}
		if size := got.StructuredContent.Size; (size == nil) != (tc.size < 0) || size != nil && *size != tc.size {
			t.Errorf("download %s's size = %v, want %d, none for a directory", tc.path, size, tc.size)
		}
		id, ok := strings.CutPrefix(strings.TrimSuffix(uri.Path, tc.served), "/_tunneld/files/download/")
		if named, err := os.ReadFile(filepath.Join(folder, id+tc.kept)); !ok || err != nil || string(named) != tc.path {
			t.Errorf("%s names %q (%v), want %s", uri.Path, named, err, tc.path)
		}
	}
	if _, err := os.Stat(filepath.Join(folder, "1.file")); !os.IsNotExist(err) {
		t.Errorf("an expired link's file = %v, want it removed", err)
	}
	if _, err := os.Stat(filepath.Join(folder, "1.out")); err != nil {
		t.Errorf("a command's output = %v, want it kept", err)
	}
	terminal, err := agentShell.Terminal()
	if err != nil {
		t.Fatal(err)
	}
	if shown, err := terminal.Read("download", ""); err != nil || !strings.Contains(shown.Text, "report.csv") {
		t.Errorf("the agent shell shows %q (%v), want what was handed out", shown.Text, err)
	}
	if got, body := download(c, filepath.Join(project, "gone")); !got.IsError || !strings.Contains(body, "gone") {
		t.Errorf("download of a path not there = %s, want a tool error naming it", body)
	}
	if got, body := download(tool.Context{Shell: agentShell, Cache: cache.New(cache.WithDir("")), Log: log}, csv); !got.IsError || !strings.Contains(body, "the tunnel is not up yet") {
		t.Errorf("download with no tunnel = %s, want a tool error saying so", body)
	}
}
