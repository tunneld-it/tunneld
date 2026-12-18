// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package shell is the shell tool: a command run on this machine, in the foreground or the background.
package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
)

// Tool is shell.
var Tool = tool.New(sdk.Tool{
	Name:  "shell",
	Title: "Run a command",
	// OpenCode's, its background wording the one that offers wait, naming
	// this machine's system and the shell $SHELL names when it names one.
	Description: func() string {
		system := map[string]string{"darwin": "macOS", "windows": "Windows", "linux": "Linux"}[runtime.GOOS]
		if system == "" {
			system = runtime.GOOS
		}
		lines := []string{"Execute a shell command and return its output."}
		if sh := os.Getenv("SHELL"); sh != "" {
			lines = append(lines, "Commands run on "+system+" using "+sh+".")
		}
		lines = append(lines,
			"Quote file paths containing spaces or special characters.",
			"Prefer dedicated tools over shell commands when possible.",
			"When output is large, the full result is saved to a file and a truncated preview is returned.",
			"Rely on automatic truncation unless filtering the output is more useful.",
			"Commands still running after their timeout move to the background.",
			"Background commands return immediately, and you will be notified when they complete.",
		)
		return strings.Join(lines, " ")
	}(),
	// Runs anything this machine can.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(true)},
}, run(), tool.Attributes[In, Out]{})

// In is what shell takes.
type In struct {
	Command    string `json:"command" jsonschema:"Shell command string to execute"`
	Workdir    string `json:"workdir,omitempty" jsonschema:"Working directory to execute the command in. Defaults to the current working directory. When possible, avoid changing directories in the command and set the working directory here instead."`
	Timeout    *int   `json:"timeout,omitempty" jsonschema:"Optional timeout in milliseconds. The foreground wait defaults to 120000 and is capped at 600000 (10 minutes). After that, the command moves to the background and you will be notified when it finishes. With background: true, an explicit timeout stops the command."`
	Background bool   "json:\"background,omitempty\" jsonschema:\"Run the command in the background and return immediately (useful for dev servers and long-running builds). You do not need to use '&' at the end of the command when using this parameter. You will be notified when it completes; call `wait` if you need the result before continuing. Don't poll for completion.\""
}

// defaultTimeout and maxTimeout are In.Timeout's, in milliseconds: what it is
// when left out, and the most it can be.
const (
	defaultTimeout = 120000
	maxTimeout     = 600000
)

// turn is the agent shell's: whichever call holds it is the one typing into
// it. A run has one agent shell.
var turn = make(chan struct{}, 1)

// maxSignal is the highest signal number: a status past 128 (256 in ksh93) by
// more than it is the command's own exit code, not a signal.
const maxSignal = 64

// previewLines and previewChars are the most of a command's output an answer
// carries, OpenCode's: past either, the rest is left to fullOutputPath.
const (
	previewLines = 150
	previewChars = 8000
)

// Out is what shell answers, OpenCode's StructuredOutput field for field but
// for shellID and fullOutputPath, in every answer so a command can be traced
// to its output, which is kept, and watch_url, added: a command that ended,
// or one still running in the background.
type Out struct {
	ShellID         string  `json:"shellID,omitempty" jsonschema:"Names the command in every result; its output is kept at fullOutputPath under the same name. A result with an exitCode, signal or killed is final; one without is still running in the background, and you will be notified when it exits."`
	ExitCode        *int    `json:"exitCode" jsonschema:"The exit code once the command has exited: 0 means success. null while it is still running, or when a signal ended it."`
	Signal          string  `json:"signal,omitempty" jsonschema:"The signal that ended the command, if any"`
	Killed          string  `json:"killed,omitempty" jsonschema:"Why the command ended without an exit code, when the reason is known"`
	Truncated       bool    `json:"truncated"`
	FullOutputPath  string  `json:"fullOutputPath,omitempty" jsonschema:"File with the full output, in every result, kept after the command has ended"`
	PID             int     `json:"pid,omitempty" jsonschema:"Process ID while the command is running in the background"`
	WallTimeSeconds float64 `json:"wallTimeSeconds" jsonschema:"Seconds since the command started"`
	WatchURL        string  `json:"watch_url,omitempty" jsonschema:"where a person can watch this terminal, read-only, when it is the agent shell"`
	Output          string  `json:"output" jsonschema:"Combined stdout and stderr as one string; there are no separate stdout or stderr fields. While shellID is present it is a notice instead, and the full output streams to fullOutputPath."`
}

// run refuses, as OpenCode's ToolFailure does, a tool error saying why: shell
// is not implemented yet. It already finds the terminal it will type its
// commands into, as a person at it would: the run's agent shell, refused on a
// run without one.
func run() tool.RunFunc[In, Out] {
	return func(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		start := time.Now()
		var out Out
		timeout := defaultTimeout
		if in.Timeout != nil && *in.Timeout > 0 {
			timeout = min(*in.Timeout, maxTimeout)
		}
		// In the background the call waits only for the command to start, as
		// long as one in the foreground would by default; its timeout is the
		// command's, which stops it.
		callTimeout := timeout
		if in.Background {
			callTimeout = defaultTimeout
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(callTimeout)*time.Millisecond)
		defer cancel()

		terminal, err := c.Shell.Terminal()
		if err != nil {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
		}
		out.WatchURL = c.WatchURL("")
		// A workdir that is no directory is refused before anything is typed,
		// as OpenCode's is, rather than left to the shell's cd, whose status
		// for it differs from shell to shell. A relative one is resolved
		// against tunneld's own directory, where the agent shell starts, and
		// cd is given that absolute path, so wherever the shell has moved
		// since does not change where the command runs.
		workdir := in.Workdir
		if workdir != "" {
			if workdir, err = filepath.Abs(workdir); err != nil {
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
			}
			switch info, err := os.Stat(workdir); {
			case err != nil:
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "Working directory does not exist: " + workdir}}}, out, nil
			case !info.IsDir():
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "Working directory is not a directory: " + workdir}}}, out, nil
			}
		}

		// One call at a time types into the agent shell, its turn held until
		// it has its answer, so no call's keys reach another's command; and
		// none into a full-screen program a person has open there, nor while
		// a command still runs, until it ends. Either waits no longer than
		// the call's own timeout.
		select {
		case turn <- struct{}{}:
			defer func() { <-turn }()
		case <-ctx.Done():
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The agent shell was busy with another call's command for all of this call's timeout."}}}, out, nil
		}
		for {
			if terminal.Screen().AltScreen {
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The agent shell is showing a full-screen program; it takes no command until that program exits."}}}, out, nil
			}
			if _, running := terminal.Running(); !running {
				break
			}
			select {
			case <-ctx.Done():
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The agent shell was running another command for all of this call's timeout."}}}, out, nil
			case <-time.After(25 * time.Millisecond):
			}
		}

		// What a person at the shell would type: the command in a subshell of
		// its own, inside one that cds to its workdir, so the cd moves this one
		// command and not the shell every later one runs in, and an exit in
		// the command still lets its status be written. Its status goes to a
		// .code file beside its output, as tee's would stand for it in the
		// pipeline's; its output and errors together through tee into the
		// .out file; then Enter. It reads nothing: no one is there to answer a
		// question it asks, and one moved to the background would be stopped
		// for reading the terminal. Single-quoted, a ' written '\'', so
		// nothing in a path is expanded.
		quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
		cacheDir := cacheutil.Dir()
		if cacheDir == "" {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "shell: this machine has no cache directory to keep a command's output in"}}}, out, nil
		}
		outputDir := filepath.Join(cacheDir, req.Params.Name)
		if err := os.MkdirAll(outputDir, 0o700); err != nil {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
		}
		outputFile, err := os.CreateTemp(outputDir, "*.out")
		if err != nil {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
		}
		_ = outputFile.Close()
		// The random part of the .out file's name is the command's shellID,
		// and names its other files: .pid, the pid of the subshell it runs in,
		// as sh reports its parent's; .code.part, its status, written as the
		// subshell ends; and .code, that status moved into place once tee has
		// written the last of its output, so a .code there means the command
		// is over and all it printed is in the .out file.
		out.ShellID = strings.TrimSuffix(filepath.Base(outputFile.Name()), ".out")
		out.FullOutputPath = outputFile.Name()
		pidFile := filepath.Join(outputDir, out.ShellID+".pid")
		codeFile := filepath.Join(outputDir, out.ShellID+".code")
		partFile := codeFile + ".part"
		// removeStatusFiles removes all but the .out file, once nothing is
		// left to read in them.
		removeStatusFiles := func() {
			for _, name := range []string{pidFile, partFile, codeFile} {
				_ = os.Remove(name)
			}
		}
		opening := "( sh -c 'echo $PPID' > " + quote(pidFile) + "; ( " + in.Command
		if workdir != "" {
			opening = "( sh -c 'echo $PPID' > " + quote(pidFile) + "; cd -- " + quote(workdir) + " && ( " + in.Command
		}
		closing := "); echo $? > " + quote(partFile) + " ) < /dev/null 2>&1 | { tee " + quote(out.FullOutputPath) + "; mv -f " + quote(partFile) + " " + quote(codeFile) + "; }"
		// In the background, as OpenCode's: a job of its own, &, its output
		// into the .out file alone and not onto the screen, the subshell
		// moving its own status into place once it is done writing.
		if in.Background {
			closing = "); echo $? > " + quote(partFile) + "; mv -f " + quote(partFile) + " " + quote(codeFile) + " ) < /dev/null > " + quote(out.FullOutputPath) + " 2>&1 &"
		}
		// Comments first, so a person reads what runs, for whom and how,
		// before what is wrapped around it: the client that called, its
		// shellID and when; the command, each of its lines; and where, its
		// timeout and whether in the background, when it says. Then the
		// command, and on a line of its own what closes it, so a comment the
		// command ends with cannot reach that.
		client := "an agent"
		if req.Session != nil {
			if params := req.Session.InitializeParams(); params != nil && params.ClientInfo != nil && params.ClientInfo.Name != "" {
				client = params.ClientInfo.Name
			}
		}
		comments := []string{"# ── " + client + " · shell " + out.ShellID + " · " + start.Format("15:04:05") + " ──"}
		for i, commandLine := range strings.Split(in.Command, "\n") {
			if i == 0 {
				comments = append(comments, "# $ "+commandLine)
			} else {
				comments = append(comments, "# > "+commandLine)
			}
		}
		var how []string
		if workdir != "" {
			how = append(how, "in "+workdir)
		}
		if in.Timeout != nil && *in.Timeout > 0 {
			how = append(how, "timeout "+(time.Duration(timeout)*time.Millisecond).String())
		}
		if in.Background {
			how = append(how, "in the background")
		}
		if len(how) > 0 {
			comments = append(comments, "# "+strings.Join(how, " · "))
		}
		var input []attach.Input
		for _, line := range append(comments, opening, closing) {
			input = append(input, attach.Input{Text: line}, attach.Input{Key: "Enter"})
		}
		_, err = terminal.Send(c.Caller(ctx), input...)
		if err != nil {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
		}

		// Wait for the command to end, its .code there, or for its subshell
		// to be gone with no status written, a signal having ended it, or
		// for the call to be over; in the background, only for its subshell
		// to have started.
		exists := func(name string) bool { _, err := os.Stat(name); return err == nil }
		ended, signalled := false, false
		for !ended && !signalled && ctx.Err() == nil {
			ended = exists(codeFile)
			if !ended {
				pid, _ := os.ReadFile(pidFile)
				subshell, err := strconv.Atoi(strings.TrimSpace(string(pid)))
				if err == nil && in.Background {
					break
				}
				if err == nil && !alive(subshell) {
					// Its status is written before it ends and moved to .code
					// after: neither there is a subshell that never wrote it.
					signalled = !exists(partFile) && !exists(codeFile)
					ended = exists(codeFile)
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(25 * time.Millisecond):
			}
		}
		running := !ended && !signalled
		timedOut := running && !in.Background && errors.Is(ctx.Err(), context.DeadlineExceeded)
		cancelled := running && !in.Background && errors.Is(ctx.Err(), context.Canceled)

		switch {
		// The timeout passed: the command is moved to the background as a
		// person would move it, Ctrl-Z to stop it and bg to go on with it, so
		// the shell is free for the next.
		//
		// Ctrl-Z stops only a command already running: until its subshell has
		// written its pid the shell may still be reading the line, and takes
		// no Ctrl-Z. So it waits for that, for up to two seconds.
		case timedOut:
			for waited := time.Now(); !exists(pidFile) && time.Since(waited) < 2*time.Second; {
				time.Sleep(10 * time.Millisecond)
			}
			// Never started: the shell is still reading the line, waiting for
			// a quote or bracket the command left open. Ctrl-C throws it away,
			// so the next call is not typed into it.
			if !exists(pidFile) {
				if _, err := terminal.Send(c.Caller(ctx), attach.Input{Key: "Ctrl-C"}); err != nil {
					c.Logged(ctx, "shell", "refused", start)
					return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
				}
				removeStatusFiles()
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The command never started: the shell was still waiting for more of it, a quote or bracket left open. It was discarded."}}}, out, nil
			}
			if _, err := terminal.Send(c.Caller(ctx), attach.Input{Key: "Ctrl-Z"}, attach.Input{Text: "bg"}, attach.Input{Key: "Enter"}); err != nil {
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
			}
		// The call was cancelled: the command is stopped as a person would
		// stop it, Ctrl-C.
		case cancelled:
			if _, err := terminal.Send(c.Caller(ctx), attach.Input{Key: "Ctrl-C"}); err != nil {
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
			}
			out.Killed = "killed"
		case signalled:
			out.Killed = "a signal ended it before it could write its exit code"
		}

		// What the command left in its files: its pid, its status, read as
		// the signal that ended it when it is 128 past one (256 in ksh93),
		// signals going no higher than 64, and
		// what it printed, a preview of it past previewLines or previewChars.
		// One still running in the background answers a notice in place of
		// its output, which goes on into fullOutputPath.
		if pid, err := os.ReadFile(pidFile); err == nil {
			out.PID, _ = strconv.Atoi(strings.TrimSpace(string(pid)))
		}
		if code, err := os.ReadFile(codeFile); err == nil {
			if exitCode, err := strconv.Atoi(strings.TrimSpace(string(code))); err == nil {
				switch {
				case exitCode > 256 && exitCode <= 256+maxSignal:
					out.Signal = signalName(exitCode - 256)
				case exitCode > 128 && exitCode <= 128+maxSignal:
					out.Signal = signalName(exitCode - 128)
				default:
					out.ExitCode = &exitCode
				}
			}
		}
		// Over, or stopped: nothing more will be written to them. One still
		// running keeps them.
		if !running || cancelled {
			removeStatusFiles()
		}
		output, err := os.ReadFile(out.FullOutputPath)
		if err != nil {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
		}
		out.Output = string(output)
		if lines := strings.Split(out.Output, "\n"); len(lines) > previewLines || len(out.Output) > previewChars {
			preview := strings.Join(lines[:min(len(lines), previewLines)], "\n")
			preview = preview[:min(len(preview), previewChars)]
			out.Output = preview + "\n\n[output truncated to preview; full output saved to " + out.FullOutputPath + "]"
			out.Truncated = true
		}
		if timedOut {
			out.Output = fmt.Sprintf("The command did not finish within its timeout of %g seconds and was moved to the background. Do not start another copy while it is running.", float64(timeout)/1000)
		}
		// In the background, OpenCode's notice; given a timeout, the command
		// is stopped once it passes, unless it has ended by then.
		if in.Background && running {
			out.Output = fmt.Sprintf("Command moved to the background (shell ID: %s).\nPID: %d\nOutput is streaming to: %s", out.ShellID, out.PID, out.FullOutputPath)
			// Without its pid there is nothing to stop: a pid of 0 would be
			// tunneld's own process group.
			if in.Timeout != nil && *in.Timeout > 0 && out.PID > 0 {
				subshell, shellID := out.PID, out.ShellID
				time.AfterFunc(time.Until(start.Add(time.Duration(timeout)*time.Millisecond)), func() {
					if exists(codeFile) {
						return
					}
					if err := terminate(subshell); err != nil {
						c.Log.Warn("shell", "shellID", shellID, "stopped", false, "error", err)
						return
					}
					removeStatusFiles()
				})
			}
		}
		out.WallTimeSeconds = time.Since(start).Seconds()

		// An answer, not a tool error, whatever its exit code, as OpenCode's.
		switch {
		case in.Background && running:
			c.Logged(ctx, "shell", "backgrounded", start)
		case timedOut:
			c.Logged(ctx, "shell", "timed out", start)
		case cancelled:
			c.Logged(ctx, "shell", "cancelled", start)
		default:
			c.Logged(ctx, "shell", "ran", start)
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: out.Output}}}, out, nil
	}
}

// alive is whether the process pid is still running: false once it has
// ended, and true for anything else, one this process may not signal
// included.
func alive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH)
}
