// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package upload

import (
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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

// TestUpload pins upload: a link for a new file and for one to replace, each
// signed, naming the path it writes, how and until when, the file's directory
// made; the agent shell showing where a file is to come; a file there
// already, a directory, a run without an agent shell and one without a tunnel
// refused.
func TestUpload(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Description == "" || listed.Annotations == nil || listed.Annotations.ReadOnlyHint || !*listed.Annotations.DestructiveHint {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	log := slog.New(slog.DiscardHandler)
	status, body := tooltest.Call(t, Tool, tool.Context{Log: log}, nil, `{"path":"x"}`)
	if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "has no agent shell") {
		t.Errorf("upload on a run without an agent shell = %d %s, want a tool error saying it has none", status, body)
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
	upload := func(c tool.Context, in In) (reply, string) {
		t.Helper()
		args, _ := json.Marshal(in)
		status, body := tooltest.Call(t, Tool, c, nil, string(args))
		var answer struct {
			Result reply `json:"result"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(body[strings.Index(body, "data: ")+len("data: "):])), &answer); status != 200 || err != nil {
			t.Fatalf("upload %s = %d %s", in.Path, status, body)
		}
		return answer.Result, body
	}

	project := filepath.Join(t.TempDir(), "it's a project")
	report := filepath.Join(project, "docs", "report.pdf")
	for _, tc := range []struct {
		in   In
		kept string
	}{
		{In{Path: report}, ".create"},
		{In{Path: report, Overwrite: true}, ".overwrite"},
	} {
		got, body := upload(c, tc.in)
		out := got.StructuredContent
		uri, err := url.Parse(out.URI)
		if got.IsError || err != nil || out.Method != "PUT" || uri.Host != "0tabc.tunneld.domain" || uri.Query().Get("signature") == "" {
			t.Fatalf("upload %+v = %s, want a signed URL on the tunnel, to PUT to", tc.in, body)
		}
		expires, err := time.Parse(time.RFC3339, out.ExpiresAt)
		if left := time.Until(expires); err != nil || left < 9*time.Minute || left > 10*time.Minute || strconv.FormatInt(expires.Unix(), 10) != uri.Query().Get("expires") {
			t.Errorf("upload %+v expires at %s (%v), want the URL's, in ten minutes", tc.in, out.ExpiresAt, err)
		}
		id, ok := strings.CutPrefix(uri.Path, "/_tunneld/files/upload/")
		if named, err := os.ReadFile(filepath.Join(cacheDir, "upload", id+tc.kept)); !ok || err != nil || string(named) != report {
			t.Errorf("%s names %q (%v), want %s", uri.Path, named, err, report)
		}
		// There for the one that replaces it.
		if err := os.WriteFile(report, nil, 0o600); err != nil {
			t.Fatalf("the file's directory was not made: %v", err)
		}
	}
	terminal, err := agentShell.Terminal()
	if err != nil {
		t.Fatal(err)
	}
	if shown, err := terminal.Read("upload", ""); err != nil || !strings.Contains(shown.Text, "docs") {
		t.Errorf("the agent shell shows %q (%v), want where a file is to come", shown.Text, err)
	}
	for _, tc := range []struct {
		c    tool.Context
		in   In
		want string
	}{
		{c, In{Path: report}, "Set overwrite"},
		{c, In{Path: project, Overwrite: true}, "not a file"},
		{c, In{Path: filepath.Join(report, "under-a-file")}, "report.pdf"},
		{tool.Context{Shell: agentShell, Cache: cache.New(cache.WithDir("")), Log: log}, In{Path: filepath.Join(project, "new")}, "the tunnel is not up yet"},
	} {
		if got, body := upload(tc.c, tc.in); !got.IsError || !strings.Contains(body, tc.want) {
			t.Errorf("upload %+v = %s, want a tool error saying %q", tc.in, body, tc.want)
		}
	}
}
