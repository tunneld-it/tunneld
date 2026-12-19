// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package wait

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine"
)

// started is a background job of caller's, its subshell a sleep, and end,
// which ends it as shell's would: its output, then its status.
func started(t *testing.T, caller, id, command string) (*machine.Job, func(code int, output string)) {
	t.Helper()
	subshell := exec.Command("sleep", "30")
	if err := subshell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subshell.Process.Kill(); _ = subshell.Wait() })
	dir := t.TempDir()
	files := machine.Files{PID: filepath.Join(dir, id+".pid"), Part: filepath.Join(dir, id+".part"), Code: filepath.Join(dir, id+".code"), Output: filepath.Join(dir, id+".out")}
	if err := os.WriteFile(files.PID, []byte(strconv.Itoa(subshell.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Output, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	job := &machine.Job{ID: id, Command: command, Caller: caller, Started: time.Now(), Files: files}
	machine.Start(job, time.Time{})
	t.Cleanup(func() { machine.Take(job) })
	return job, func(code int, output string) {
		_ = os.WriteFile(files.Output, []byte(output), 0o600)
		_ = os.WriteFile(files.Part, []byte(strconv.Itoa(code)+"\n"), 0o600)
		_ = os.Rename(files.Part, files.Code)
	}
}

// TestWait pins wait: nothing running answers so at once; a job that has
// ended answers at once, its output and exit code, and is let go of; one
// that ends while it waits wakes it; past its window it answers what still
// runs; and another caller's jobs are never its.
func TestWait(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Description == "" || listed.Annotations == nil {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
	if runtime.GOOS == "windows" {
		t.Skip("no sleep to stand for a subshell")
	}
	c := tool.Context{Log: slog.New(slog.DiscardHandler)}
	wait := func() (string, time.Duration) {
		t.Helper()
		start := time.Now()
		status, body := tooltest.Call(t, Tool, c, nil, `{}`)
		if status != 200 || strings.Contains(body, `"isError":true`) {
			t.Fatalf("wait = %d %s, want an answer", status, body)
		}
		return body, time.Since(start)
	}

	// Called without a token, its caller is the secret; another's job is not.
	_, _ = started(t, "sub other", "9", "sleep 9")
	if body, took := wait(); !strings.Contains(body, "No background jobs are currently running.") || took > time.Second {
		t.Errorf("wait with nothing of its own running = %s after %v, want it said at once", body, took)
	}

	_, end := started(t, "secret", "1", "make test")
	end(3, "FAIL\n")
	body, took := wait()
	if !strings.Contains(body, `Job 1 (completed, took `) || !strings.Contains(body, `FAIL\n\n\nExit code: 3`) || !strings.Contains(body, `"exitCode":3`) || took > time.Second {
		t.Errorf("wait with a job ended = %s after %v, want its output and exit code at once", body, took)
	}
	if body, _ := wait(); !strings.Contains(body, "No background jobs are currently running.") {
		t.Errorf("wait after it reported a job = %s, want it let go of", body)
	}

	_, end = started(t, "secret", "2", "npm run build")
	time.AfterFunc(300*time.Millisecond, func() { end(0, "built\n") })
	body, took = wait()
	if !strings.Contains(body, `Job 2 (completed, took `) || !strings.Contains(body, `built`) || took < 200*time.Millisecond {
		t.Errorf("wait for a job that ends = %s after %v, want it woken by that job", body, took)
	}

	// A call whose deadline comes before machine.MAX_WAIT_DURATION stands
	// for one that waits that out.
	_, _ = started(t, "secret", "3", "npm   run\n dev")
	deadline, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	result, out, err := run()(c, deadline, nil, In{})
	took = time.Since(start)
	if err != nil || len(result.Content) != 1 {
		t.Fatalf("wait past its window = %v %v, want an answer", result, err)
	}
	if body := result.Content[0].(*sdk.TextContent).Text; !strings.Contains(body, "Wait timed out after 0s with no jobs finished.") || !strings.Contains(body, "Still running:\n- 3 (shell: npm run dev, running for 0s)") || !out.TimedOut || took < 300*time.Millisecond {
		t.Errorf("wait past its window = %s %+v after %v, want it timed out, naming what still runs", body, out, took)
	}

	// Its listing names the window machine.MAX_WAIT_DURATION is.
	schema, _ := json.Marshal(listed.OutputSchema)
	if seconds := strconv.Itoa(int(machine.MAX_WAIT_DURATION.Seconds())) + " seconds"; !strings.Contains(listed.Description, seconds) || !strings.Contains(string(schema), seconds) {
		t.Errorf("wait's listing = %q %s, want each to name %s", listed.Description, schema, seconds)
	}
}

// TestElapsed pins elapsed: OpenCode's way of writing a duration.
func TestElapsed(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "0s", 12 * time.Second: "12s", 4 * time.Minute: "4m", 90 * time.Second: "1m 30s"} {
		if got := elapsed(d); got != want {
			t.Errorf("elapsed(%v) = %q, want %q", d, got, want)
		}
	}
}
