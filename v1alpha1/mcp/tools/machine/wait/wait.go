// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package wait is the wait tool: until a background command shell started finishes.
package wait

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine"
)

// Tool is wait.
var Tool = tool.New(sdk.Tool{
	Name:        "wait",
	Title:       "Wait for background commands",
	Description: "Pause until a background job you started finishes. Call it only when you have no other work. It returns as soon as a job finishes, with that job's result, or right away if nothing is running. After 90 seconds it returns with the jobs still running and how long each has run; call it again to keep waiting.",
	// Waits, and changes nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, Out]{})

// In is what wait takes: nothing.
type In struct{}

// Out is what wait answers: OpenCode's sections as data, the jobs that
// finished, those still running, and whether the wait ran out its window. The
// text the model reads is OpenCode's, each finished job's output cut to 150
// lines or 8000 characters, the sections a blank line apart:
//
//	Job <id> (<status>, took 12s):
//	<its output, or (no output)>
//
//	Still running:
//	- <id> (shell: <command, 60 characters>, running for 1m 5s)
//
// "Wait timed out after 4m 30s with no jobs finished." first when it waited
// out its window with nothing finished, and "No background jobs are currently
// running." when there is nothing to say.
type Out struct {
	Finished []struct {
		ID             string  `json:"id" jsonschema:"The job's id, as shell answered it in shellID"`
		Status         string  `json:"status" jsonschema:"How it ended"`
		ExitCode       *int    `json:"exitCode" jsonschema:"The exit code once the command has exited: 0 means success. null when a signal ended it."`
		TookSeconds    float64 `json:"tookSeconds" jsonschema:"How long it ran"`
		Output         string  `json:"output" jsonschema:"Combined stdout and stderr as one string, cut to 150 lines or 8000 characters"`
		Truncated      bool    `json:"truncated" jsonschema:"Whether output was cut"`
		FullOutputPath string  `json:"fullOutputPath,omitempty" jsonschema:"File with the full output, kept after the job has ended"`
	} `json:"finished" jsonschema:"Each background job that finished, with its result"`
	Running []struct {
		ID             string  `json:"id" jsonschema:"The job's id, as shell answered it in shellID"`
		Command        string  `json:"command" jsonschema:"The command it runs"`
		RunningSeconds float64 `json:"runningSeconds" jsonschema:"How long it has run"`
	} `json:"running" jsonschema:"Each background job still running"`
	TimedOut bool `json:"timedOut" jsonschema:"Whether the wait ran out its window, 90 seconds, with no job finished"`
}

// maxWait is the longest a wait waits: under an agent's limit on a tool call
// in the foreground (Claude Code's 120 seconds).
var maxWait = 90 * time.Second

// run waits for one of its caller's background jobs to end, the call to end,
// or maxWait, whichever is first, and answers each job that has ended, which
// it lets go of, and each still running. One that had already ended answers
// at once; with none running, so does it.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, _ In) (*sdk.CallToolResult, Out, error) {
		start := time.Now()
		caller := c.Caller(ctx)
		window := time.NewTimer(maxWait)
		defer window.Stop()
		var out Out
		var finished, running []*machine.Job
		for {
			changed := machine.Changed()
			finished, running = nil, nil
			for _, job := range machine.Of(caller) {
				select {
				case <-job.Done():
					finished = append(finished, job)
				default:
					running = append(running, job)
				}
			}
			if len(finished) > 0 || len(running) == 0 || out.TimedOut || ctx.Err() != nil {
				break
			}
			select {
			case <-changed:
			case <-window.C:
				out.TimedOut = true
			case <-ctx.Done():
			}
		}

		var sections []string
		if out.TimedOut && len(finished) == 0 {
			sections = append(sections, "Wait timed out after "+elapsed(maxWait)+" with no jobs finished.")
		}
		for _, job := range finished {
			machine.Take(job)
			out.Finished = slices.Grow(out.Finished, 1)[:len(out.Finished)+1]
			entry := &out.Finished[len(out.Finished)-1]
			entry.ID, entry.Status, entry.ExitCode, entry.TookSeconds = job.ID, job.Status, job.Result.ExitCode, job.Took.Seconds()
			entry.Output, entry.Truncated, entry.FullOutputPath = job.Result.Output, job.Result.Truncated, job.Files.Output
			sections = append(sections, fmt.Sprintf("Job %s (%s, took %s):\n%s", job.ID, job.Status, elapsed(job.Took), job.Report()))
		}
		if len(running) > 0 {
			lines := []string{"Still running:"}
			for _, job := range running {
				out.Running = slices.Grow(out.Running, 1)[:len(out.Running)+1]
				entry := &out.Running[len(out.Running)-1]
				entry.ID, entry.Command, entry.RunningSeconds = job.ID, job.Command, time.Since(job.Started).Seconds()
				command := strings.Join(strings.Fields(job.Command), " ")
				lines = append(lines, fmt.Sprintf("- %s (shell: %s, running for %s)", job.ID, command[:min(len(command), 60)], elapsed(time.Since(job.Started))))
			}
			sections = append(sections, strings.Join(lines, "\n"))
		}
		text := strings.Join(sections, "\n\n")
		if text == "" {
			text = "No background jobs are currently running."
		}
		c.Logged(ctx, "wait", "waited", start)
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, out, nil
	}
}

// elapsed is d as OpenCode writes it: 12s, 4m, 4m 30s.
func elapsed(d time.Duration) string {
	seconds := max(0, int(d.Round(time.Second)/time.Second))
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds%60 == 0:
		return fmt.Sprintf("%dm", seconds/60)
	default:
		return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	}
}
