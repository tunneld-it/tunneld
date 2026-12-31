// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package machine holds what the MCP tools that act on this machine itself
// share: the commands shell left running in the background, by the caller
// that started them, for wait to wait on, cancel to stop, and every answer
// to that caller to report once they have ended.
package machine

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
)

// maxSignal is the highest signal number: a status past 128 (256 in ksh93) by
// more than it is the command's own exit code, not a signal.
const maxSignal = 64

// previewLines and previewChars are the most of a command's output an answer
// carries, OpenCode's: past either, the rest is left to the output file.
const (
	previewLines = 150
	previewChars = 8000
)

// Files are a command's, named by its shellID: Script, what shell has the
// agent shell source to run it; Env, its variables, when it has any, which
// Script sources; PID, the pid of the subshell it runs in,
// written as it starts; Part, its status, written as it ends; Code, that
// status moved into place once all it printed is in Output.
type Files struct {
	Script, Env, PID, Part, Code, Output string
}

// Result is what a command left in its Files.
type Result struct {
	// PID is its subshell's, 0 before it started.
	PID int
	// ExitCode is its exit code, nil while it runs or when a signal ended it.
	ExitCode *int
	// Signal is the signal that ended it, by its SIG name, if one did, and
	// SignalNumber its number.
	Signal       string
	SignalNumber int
	// Output is what it printed, cut to previewLines or previewChars with a
	// line naming the output file after.
	Output string
	// Truncated is whether Output was cut.
	Truncated bool
}

// Subshell is the pid of the subshell the command runs in, 0 until it has
// started.
func (f Files) Subshell() int {
	pid, _ := os.ReadFile(f.PID)
	subshell, _ := strconv.Atoi(strings.TrimSpace(string(pid)))
	return subshell
}

// Ended is whether the command is over: ended, its Code there; or
// signalled, its subshell gone with no status written, a signal having
// ended it first.
func (f Files) Ended() (ended, signalled bool) {
	exists := func(name string) bool { _, err := os.Stat(name); return err == nil }
	if exists(f.Code) {
		return true, false
	}
	subshell := f.Subshell()
	if subshell == 0 || !procutil.Exited(subshell) {
		return false, false
	}
	// Its status is written before it ends and moved to Code after: neither
	// there is a subshell that never wrote it.
	if exists(f.Part) {
		return false, false
	}
	if exists(f.Code) {
		return true, false
	}
	return false, true
}

// Read is what the command has left so far: its pid, its status, read as
// the signal that ended it when it is 128 past one (256 in ksh93), and what
// it printed.
func (f Files) Read() (Result, error) {
	var result Result
	result.PID = f.Subshell()
	if code, err := os.ReadFile(f.Code); err == nil {
		if exitCode, err := strconv.Atoi(strings.TrimSpace(string(code))); err == nil {
			switch {
			case exitCode > 256 && exitCode <= 256+maxSignal:
				result.Signal, result.SignalNumber = signalName(exitCode-256), exitCode-256
			case exitCode > 128 && exitCode <= 128+maxSignal:
				result.Signal, result.SignalNumber = signalName(exitCode-128), exitCode-128
			default:
				result.ExitCode = &exitCode
			}
		}
	}
	output, err := os.ReadFile(f.Output)
	if err != nil {
		return result, err
	}
	result.Output = string(output)
	if lines := strings.Split(result.Output, "\n"); len(lines) > previewLines || len(result.Output) > previewChars {
		preview := strings.Join(lines[:min(len(lines), previewLines)], "\n")
		preview = preview[:min(len(preview), previewChars)]
		result.Output = preview + "\n\n[output truncated to preview; full output saved to " + f.Output + "]"
		result.Truncated = true
	}
	return result, nil
}

// RemoveStatus removes all but Output, once nothing is left to read in them.
func (f Files) RemoveStatus() {
	for _, name := range []string{f.Script, f.Env, f.PID, f.Part, f.Code} {
		_ = os.Remove(name)
	}
}

// MAX_WAIT_DURATION is the longest a machine tool's call waits before it
// answers, and what each advertises: under an agent's limit on a tool call
// in the foreground (Claude Code's 120 seconds).
const MAX_WAIT_DURATION = 90 * time.Second

// watchEvery is how often a job's files are looked at for its end.
const watchEvery = 100 * time.Millisecond

// Job is a command shell left running in the background.
type Job struct {
	// ID is its shellID.
	ID string
	// Command is the command it runs, as given.
	Command string
	// Caller is whose it is: only theirs see it.
	Caller string
	// Started is when the call that started it began.
	Started time.Time
	// Files are where it leaves what it did.
	Files Files

	// Set once it has ended, before Done closes.

	// Result is what it left.
	Result Result
	// Status is how it ended, OpenCode's: completed, once it has exited;
	// error, when a signal ended it.
	Status string
	// Killed is why it ended without an exit code, when that is known.
	Killed string
	// Took is how long it ran.
	Took time.Duration

	done chan struct{}
}

// Done closes once the job has ended.
func (j *Job) Done() <-chan struct{} { return j.done }

// registry is every job held, oldest first, and changed, which closes, and is
// replaced, each time one ends.
var registry = struct {
	sync.Mutex
	jobs    []*Job
	changed chan struct{}
}{changed: make(chan struct{})}

// Start holds job for its caller and watches it until it ends; at stopAt,
// when it is not zero, it stops it, unless it has ended by then.
func Start(job *Job, stopAt time.Time) {
	job.done = make(chan struct{})
	registry.Lock()
	registry.jobs = append(registry.jobs, job)
	registry.Unlock()
	go watch(job, stopAt)
}

// Of is caller's jobs, oldest first, ended or not.
func Of(caller string) []*Job {
	registry.Lock()
	defer registry.Unlock()
	var jobs []*Job
	for _, job := range registry.jobs {
		if job.Caller == caller {
			jobs = append(jobs, job)
		}
	}
	return jobs
}

// Changed closes the next time a job ends.
func Changed() <-chan struct{} {
	registry.Lock()
	defer registry.Unlock()
	return registry.changed
}

// Take lets go of job: wait has reported it, or cancel has stopped it.
func Take(job *Job) {
	registry.Lock()
	defer registry.Unlock()
	registry.jobs = slices.DeleteFunc(registry.jobs, func(held *Job) bool { return held == job })
}

// watch looks at job's files until it has ended, stopping it at stopAt, then
// sets what it left and closes Done.
func watch(job *Job, stopAt time.Time) {
	stopped := false
	for {
		ended, signalled := job.Files.Ended()
		if ended || signalled {
			job.Result, _ = job.Files.Read()
			job.Files.RemoveStatus()
			job.Took = time.Since(job.Started)
			job.Status = "completed"
			if job.Result.ExitCode == nil {
				job.Status = "error"
			}
			switch {
			case stopped && job.Result.ExitCode == nil:
				job.Killed = "stopped at its timeout"
			case signalled:
				job.Killed = "a signal ended it before it could write its exit code"
			}
			close(job.done)
			registry.Lock()
			close(registry.changed)
			registry.changed = make(chan struct{})
			registry.Unlock()
			return
		}
		// Without its pid there is nothing to stop: a pid of 0 would be
		// tunneld's own process group.
		if !stopped && !stopAt.IsZero() && time.Now().After(stopAt) {
			if subshell := job.Files.Subshell(); subshell > 0 {
				_ = Terminate(subshell)
				stopped = true
			}
		}
		time.Sleep(watchEvery)
	}
}

// Report is what the model reads of a job that has ended, OpenCode's: what
// it printed, or that it printed nothing, then how it ended, unless with an
// exit code of 0.
func (j *Job) Report() string {
	output := j.Result.Output
	if strings.TrimSpace(output) == "" {
		output = "(no output)"
		if j.Result.ExitCode != nil && *j.Result.ExitCode == 0 {
			output = "(no output, exit code 0)"
		}
	}
	switch {
	case j.Killed != "":
		return output + "\n\n" + j.Killed
	case j.Result.Signal != "":
		return output + "\n\nExit code: " + strconv.Itoa(128+j.Result.SignalNumber) + " (" + j.Result.Signal + ")"
	case j.Result.ExitCode != nil && *j.Result.ExitCode != 0:
		return output + "\n\nExit code: " + strconv.Itoa(*j.Result.ExitCode)
	}
	return output
}

// Notifications is OpenCode's <background-result> of each of caller's jobs
// that has ended, letting go of each: what the next answer to caller carries,
// as OpenCode's session gets it, there being no other way to reach them.
func Notifications(caller string) []string {
	var notifications []string
	for _, job := range Of(caller) {
		select {
		case <-job.Done():
		default:
			continue
		}
		Take(job)
		notifications = append(notifications, `<background-result kind="shell" id="`+job.ID+`" state="`+job.Status+`" command="`+job.Command+`">`+"\n"+job.Report()+"\n</background-result>")
	}
	return notifications
}
