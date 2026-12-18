// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package machine

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
)

// filesIn is a command's Files in a directory of the test's own.
func filesIn(t *testing.T) Files {
	t.Helper()
	dir := t.TempDir()
	files := Files{PID: filepath.Join(dir, "1.pid"), Part: filepath.Join(dir, "1.code.part"), Code: filepath.Join(dir, "1.code"), Output: filepath.Join(dir, "1.out")}
	if err := os.WriteFile(files.Output, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return files
}

// sleeping is a sleep standing for a command's subshell, killed when the
// test ends.
func sleeping(t *testing.T) *exec.Cmd {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no sleep to stand for a subshell")
	}
	subshell := exec.Command("sleep", "30")
	if err := subshell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subshell.Process.Kill(); _ = subshell.Wait() })
	return subshell
}

// TestFiles pins Files: no pid before the subshell starts; running while it
// runs; ended once Code is there; signalled when it is gone with no status
// written, and not while Part is there; Read's exit code, signal and preview;
// and RemoveStatus keeping only Output.
func TestFiles(t *testing.T) {
	files := filesIn(t)
	if files.Subshell() != 0 {
		t.Errorf("Subshell() before it started = %d, want 0", files.Subshell())
	}
	subshell := sleeping(t)
	_ = os.WriteFile(files.PID, []byte(strconv.Itoa(subshell.Process.Pid)+"\n"), 0o600)
	if ended, signalled := files.Ended(); ended || signalled || files.Subshell() != subshell.Process.Pid {
		t.Errorf("Ended() while it runs = %v, %v, Subshell() = %d, want false, false, %d", ended, signalled, files.Subshell(), subshell.Process.Pid)
	}
	_ = subshell.Process.Kill()
	_ = subshell.Wait()
	_ = os.WriteFile(files.Part, []byte("0\n"), 0o600)
	if ended, signalled := files.Ended(); ended || signalled {
		t.Errorf("Ended() gone with its status not yet moved = %v, %v, want false, false", ended, signalled)
	}
	_ = os.Remove(files.Part)
	if ended, signalled := files.Ended(); ended || !signalled {
		t.Errorf("Ended() gone with no status = %v, %v, want false, true", ended, signalled)
	}

	for code, want := range map[string]struct {
		exitCode int
		signal   string
	}{"0": {0, ""}, "3": {3, ""}, "143": {-1, "SIGTERM"}, "271": {-1, "SIGTERM"}, "200": {200, ""}, "255": {255, ""}} {
		_ = os.WriteFile(files.Code, []byte(code+"\n"), 0o600)
		if ended, _ := files.Ended(); !ended {
			t.Errorf("Ended() with Code %s = false, want true", code)
		}
		result, err := files.Read()
		got := -1
		if result.ExitCode != nil {
			got = *result.ExitCode
		}
		if err != nil || got != want.exitCode || result.Signal != want.signal {
			t.Errorf("Read() of status %s = exit code %d, signal %q, %v; want %d, %q", code, got, result.Signal, err, want.exitCode, want.signal)
		}
	}

	_ = os.WriteFile(files.Output, []byte(strings.Repeat("line\n", 200)), 0o600)
	if result, _ := files.Read(); !result.Truncated || strings.Count(result.Output, "line") != previewLines || !strings.HasSuffix(result.Output, "full output saved to "+files.Output+"]") {
		t.Errorf("Read() of 200 lines = %d lines, truncated %v, want %d and a line naming the output file", strings.Count(result.Output, "line"), result.Truncated, previewLines)
	}

	files.RemoveStatus()
	for _, name := range []string{files.PID, files.Part, files.Code} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Errorf("%s left after RemoveStatus: %v", name, err)
		}
	}
	if _, err := os.Stat(files.Output); err != nil {
		t.Errorf("Output removed by RemoveStatus: %v", err)
	}
}

// TestJobs pins the registry: a job is its caller's alone; Changed and Done
// close as it ends, with how; one past stopAt is stopped; Take lets go of it;
// and Notifications reports each ended job once, as OpenCode does.
func TestJobs(t *testing.T) {
	files := filesIn(t)
	subshell := sleeping(t)
	_ = os.WriteFile(files.PID, []byte(strconv.Itoa(subshell.Process.Pid)+"\n"), 0o600)
	job := &Job{ID: "1", Command: "make test", Caller: "a", Started: time.Now(), Files: files}
	changed := Changed()
	Start(job, time.Time{})
	t.Cleanup(func() { Take(job) })
	if !slices.Contains(Of("a"), job) || slices.Contains(Of("b"), job) {
		t.Errorf("Of = %v and %v, want the job its caller's alone", Of("a"), Of("b"))
	}
	if notifications := Notifications("a"); len(notifications) != 0 {
		t.Errorf("Notifications while it runs = %v, want none", notifications)
	}
	_ = os.WriteFile(files.Output, []byte("FAIL\n"), 0o600)
	_ = os.WriteFile(files.Part, []byte("3\n"), 0o600)
	_ = os.Rename(files.Part, files.Code)
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("Changed did not close as the job ended")
	}
	<-job.Done()
	if job.Status != "completed" || job.Result.ExitCode == nil || *job.Result.ExitCode != 3 || job.Took <= 0 {
		t.Errorf("job ended = %s, %+v, took %v; want completed, exit code 3", job.Status, job.Result, job.Took)
	}
	if _, err := os.Stat(files.Code); !os.IsNotExist(err) {
		t.Errorf("status files kept once the job ended: %v", err)
	}
	want := "<background-result kind=\"shell\" id=\"1\" state=\"completed\" command=\"make test\">\nFAIL\n\n\nExit code: 3\n</background-result>"
	if notifications := Notifications("a"); len(notifications) != 1 || notifications[0] != want {
		t.Errorf("Notifications = %q, want %q", notifications, want)
	}
	if notifications := Notifications("a"); len(notifications) != 0 || slices.Contains(Of("a"), job) {
		t.Errorf("Notifications again = %v, want the job reported once and let go of", notifications)
	}

	stopped := filesIn(t)
	subshell = sleeping(t)
	_ = os.WriteFile(stopped.PID, []byte(strconv.Itoa(subshell.Process.Pid)+"\n"), 0o600)
	job = &Job{ID: "2", Command: "sleep 30", Caller: "a", Started: time.Now(), Files: stopped}
	Start(job, time.Now().Add(200*time.Millisecond))
	select {
	case <-job.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("job past stopAt still running after 5s")
	}
	if !procutil.Exited(subshell.Process.Pid) || job.Status != "error" || job.Killed != "stopped at its timeout" {
		t.Errorf("job past stopAt = %s, killed %q, want error, stopped at its timeout", job.Status, job.Killed)
	}
}

// TestReport pins Report: OpenCode's words for what a job printed and how it
// ended.
func TestReport(t *testing.T) {
	zero, three := 0, 3
	for _, tc := range []struct {
		job  Job
		want string
	}{
		{Job{Result: Result{ExitCode: &zero, Output: "ok\n"}}, "ok\n"},
		{Job{Result: Result{ExitCode: &zero}}, "(no output, exit code 0)"},
		{Job{Result: Result{ExitCode: &three}}, "(no output)\n\nExit code: 3"},
		{Job{Result: Result{Signal: "SIGTERM", SignalNumber: 15}}, "(no output)\n\nExit code: 143 (SIGTERM)"},
		{Job{Killed: "stopped at its timeout"}, "(no output)\n\nstopped at its timeout"},
	} {
		if got := tc.job.Report(); got != tc.want {
			t.Errorf("Report() of %+v = %q, want %q", tc.job.Result, got, tc.want)
		}
	}
}
