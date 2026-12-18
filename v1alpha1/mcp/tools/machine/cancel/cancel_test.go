// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package cancel

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine"
	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
)

// started is a background job of caller's, its subshell a sleep, and end,
// which ends it as shell's would: its output, then its status.
func started(t *testing.T, caller, id, command string) (*machine.Job, *exec.Cmd, func(code int, output string)) {
	t.Helper()
	subshell := exec.Command("sleep", "30")
	if err := subshell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subshell.Process.Kill(); _ = subshell.Wait() })
	dir := t.TempDir()
	files := machine.Files{PID: filepath.Join(dir, id+".pid"), Part: filepath.Join(dir, id+".code.part"), Code: filepath.Join(dir, id+".code"), Output: filepath.Join(dir, id+".out")}
	if err := os.WriteFile(files.PID, []byte(strconv.Itoa(subshell.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Output, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	job := &machine.Job{ID: id, Command: command, Caller: caller, Started: time.Now(), Files: files}
	machine.Start(job, time.Time{})
	t.Cleanup(func() { machine.Take(job) })
	return job, subshell, func(code int, output string) {
		_ = os.WriteFile(files.Output, []byte(output), 0o600)
		_ = os.WriteFile(files.Part, []byte(strconv.Itoa(code)+"\n"), 0o600)
		_ = os.Rename(files.Part, files.Code)
	}
}

// TestCancel pins cancel: a running job of its caller's is stopped and let
// go of; one that has ended is left for wait; any other id, another caller's
// included, is missing; and no ids at all is refused.
func TestCancel(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Description == "" || listed.Annotations == nil {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
	c := tool.Context{Log: slog.New(slog.DiscardHandler)}
	status, body := tooltest.Call(t, Tool, c, nil, `{"ids":[]}`)
	if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "at least one") {
		t.Errorf("cancel of no ids = %d %s, want a tool error", status, body)
	}
	if runtime.GOOS == "windows" {
		t.Skip("no sleep to stand for a subshell")
	}

	// Called without a token, its caller is the secret.
	running, subshell, _ := started(t, "secret", "1", "npm run dev")
	ended, _, end := started(t, "secret", "2", "make")
	end(0, "done\n")
	<-ended.Done()
	_, _, _ = started(t, "sub other", "3", "sleep 3")

	status, body = tooltest.Call(t, Tool, c, nil, `{"ids":["1","2","3","4"]}`)
	want := `Cancelled 1.\n2 had already finished.\nNo running background work with id 3.\nNo running background work with id 4.`
	if status != 200 || strings.Contains(body, `"isError":true`) || !strings.Contains(body, want) || !strings.Contains(body, `{"command":"npm run dev","id":"1","status":"cancelled"}`) {
		t.Errorf("cancel = %d %s, want %s", status, body, want)
	}
	for deadline := time.Now().Add(5 * time.Second); !procutil.Exited(subshell.Process.Pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("job 1's subshell still running 5s after it was cancelled")
		}
	}
	held := machine.Of("secret")
	if slices.Contains(held, running) || !slices.Contains(held, ended) {
		t.Errorf("jobs held after cancel = %v, want the cancelled one let go of and the ended one kept for wait", held)
	}
}
