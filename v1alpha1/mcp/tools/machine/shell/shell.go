// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package shell is the shell tool: a command run on this machine, in the foreground or the background.
package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine"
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
}, Run, tool.Attributes[In, Out]{})

// In is what shell takes.
type In struct {
	Command    string            `json:"command" jsonschema:"Shell command string to execute"`
	Workdir    string            `json:"workdir,omitempty" jsonschema:"Working directory to execute the command in. Defaults to the current working directory. When possible, avoid changing directories in the command and set the working directory here instead."`
	Env        map[string]string `json:"env,omitempty" jsonschema:"Environment variables for the command alone. Their values are not shown on the terminal, unlike the command's own text, so put a secret here rather than in the command."`
	Timeout    *int              `json:"timeout,omitempty" jsonschema:"Optional timeout in milliseconds. The foreground wait defaults to and is capped at 90000 (90 seconds). After that, the command moves to the background and you will be notified when it finishes. With background: true, an explicit timeout stops the command."`
	Background bool              "json:\"background,omitempty\" jsonschema:\"Run the command in the background and return immediately (useful for dev servers and long-running builds). You do not need to use '&' at the end of the command when using this parameter. You will be notified when it completes; call `wait` if you need the result before continuing. Don't poll for completion.\""
}

// ShellIDMetaKey is what a tool running its command through Run, write,
// passes in its request's _meta: the shellID whose .out file it has made
// already, every file named by it. One not as Run would make it, digits
// naming an .out file there, is not taken.
const ShellIDMetaKey = "mcp.tunneld.it/ShellID"

// turn is the agent shell's: whichever call holds it is the one typing into
// it. A run has one agent shell.
var turn = make(chan struct{}, 1)

// variableName is what every shell takes as a variable's name, which its
// export names unquoted.
var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// sessionIDMetaKey is the session a call's _meta names, as its caller gives
// it, which the box around each command shows as it is: one agent's commands,
// by its session.
const sessionIDMetaKey = "mcp.tunneld.it/SessionID"

// Out is what shell answers, OpenCode's StructuredOutput field for field but
// for shellID and fullOutputPath, in every answer so a command can be traced
// to its output, which is kept, and watch_url, added: a command that ended,
// or one still running in the background.
type Out struct {
	ShellID         string  `json:"shellID,omitempty" jsonschema:"Names the command in every result; its output is kept at fullOutputPath under the same name. A result whose exitCode or signal isn't null, or with killed, is final; one without is still running in the background, and you will be notified when it exits."`
	ExitCode        *int    `json:"exitCode" jsonschema:"The exit code once the command has exited: 0 means success. null while it is still running, or when a signal ended it."`
	Signal          *string `json:"signal" jsonschema:"The signal that ended the command. null when it exited, or while it is still running."`
	Killed          string  `json:"killed,omitempty" jsonschema:"A sentence saying why the command ended without an exit code, when tunneld knows it: a cancelled call, a timeout or a signal. Absent otherwise; check signal too."`
	Truncated       bool    `json:"truncated"`
	FullOutputPath  string  `json:"fullOutputPath,omitempty" jsonschema:"File with the full output, in every result, kept after the command has ended"`
	PID             int     `json:"pid,omitempty" jsonschema:"Process ID while the command is running in the background"`
	WallTimeSeconds float64 `json:"wallTimeSeconds" jsonschema:"Seconds since the command started"`
	WatchURL        string  `json:"watch_url,omitempty" jsonschema:"where a person can watch this terminal, read-only, when it is the agent shell"`
	Output          string  `json:"output" jsonschema:"Combined stdout and stderr as one string; there are no separate stdout or stderr fields. While shellID is present it is a notice instead, and the full output streams to fullOutputPath."`
}

// Run runs in.Command in the run's agent shell as a person at it would, and
// answers what it left: shell's own, and what write runs its commands
// through. Its files are filed under the name of the tool req called.
func Run(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
	start := time.Now()
	var out Out
	// In the foreground the call waits for the command for its timeout, at
	// most machine.MAX_WAIT_DURATION. In the background it waits only for
	// the command to start, and the timeout is the command's, which stops
	// it.
	timeout := machine.MAX_WAIT_DURATION
	if in.Timeout != nil && *in.Timeout > 0 {
		timeout = time.Duration(*in.Timeout) * time.Millisecond
	}
	callTimeout := machine.MAX_WAIT_DURATION
	if !in.Background {
		timeout = min(timeout, machine.MAX_WAIT_DURATION)
		callTimeout = timeout
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	// A shell cannot carry a NUL byte: each reads one its own way.
	if strings.ContainsRune(in.Command, 0) || strings.ContainsRune(in.Workdir, 0) {
		c.Logged(ctx, "shell", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The command or its workdir has a NUL byte, which a shell cannot carry."}}}, out, nil
	}
	for name, value := range in.Env {
		if !variableName.MatchString(name) || strings.ContainsRune(value, 0) {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf("env: %q is not a variable name, or its value has a NUL byte, which a shell cannot carry.", name)}}}, out, nil
		}
	}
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

	// What runs: the command in a subshell of its own, inside one that cds
	// to its workdir, so the cd moves this one command and not the shell
	// every later one runs in, and an exit in the command still lets its
	// status be written. Its status goes to a .code file beside its
	// output, as tee's would stand for it in the pipeline's; its output
	// and errors together through tee into the .out file. It reads
	// nothing: no one is there to answer a question it asks, and one moved
	// to the background would be stopped for reading the terminal.
	// Single-quoted, a ' written '\'', so nothing in a path is expanded.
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
	// The script is written, then sourced: a directory another can write,
	// or one whose parent another can, would let them swap it between the
	// two, and run what they put there as this user. Windows has no agent
	// shell, nor these bits.
	if runtime.GOOS != "windows" {
		for _, dir := range []string{cacheDir, outputDir} {
			if info, err := os.Stat(dir); err != nil || info.Mode().Perm()&0o022 != 0 {
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "shell: " + dir + " is writable by others, so a script written there could be swapped before it runs; make it writable by its owner alone (chmod go-w)."}}}, out, nil
			}
		}
	}
	shellID, _ := req.Params.Meta[ShellIDMetaKey].(string)
	outputPath := filepath.Join(outputDir, shellID+".out")
	if _, err := os.Stat(outputPath); shellID == "" || strings.Trim(shellID, "0123456789") != "" || err != nil {
		outputFile, err := os.CreateTemp(outputDir, "*.out")
		if err != nil {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
		}
		_ = outputFile.Close()
		outputPath = outputFile.Name()
	}
	// The random part of the .out file's name is the command's shellID,
	// and names its other files: .pid, the pid of the subshell it runs in,
	// as sh reports its parent's; .part, its status, written as the
	// subshell ends; and .code, that status moved into place once tee has
	// written the last of its output, so a .code there means the command
	// is over and all it printed is in the .out file.
	out.ShellID = strings.TrimSuffix(filepath.Base(outputPath), ".out")
	out.FullOutputPath = outputPath
	files := machine.Files{
		Script: filepath.Join(outputDir, out.ShellID+".sh"),
		Env:    filepath.Join(outputDir, out.ShellID+".env"),
		PID:    filepath.Join(outputDir, out.ShellID+".pid"),
		Code:   filepath.Join(outputDir, out.ShellID+".code"),
		Part:   filepath.Join(outputDir, out.ShellID+".part"),
		Output: out.FullOutputPath,
	}

	// The script: first, printed on the terminal and not into the output,
	// a box as wide as the terminal: its top naming the client that
	// called, its shellID and when; each line of the command inside,
	// wrapped to fit; its bottom where, its timeout and whether in the
	// background, when it says. Then what opens the command's subshells,
	// the command on lines of its own, and what closes them. Its env is
	// sourced from a file of its own: the shell prints the script's text
	// when it says a job was stopped or is done.
	// The client by the name it gives: in each request's _meta, or its
	// initialize, which a stateless server is sent by none but a client of
	// the newest protocol; else by its User-Agent.
	client := "an agent"
	if info := req.ClientInfo(); info != nil && info.Name != "" {
		client = info.Name
	} else if req.Extra != nil && req.Extra.Header.Get("User-Agent") != "" {
		client = req.Extra.Header.Get("User-Agent")
	}
	var how []string
	if workdir != "" {
		how = append(how, "in "+workdir)
	}
	if in.Timeout != nil && *in.Timeout > 0 {
		how = append(how, "timeout "+timeout.String())
	}
	if in.Background {
		how = append(how, "in the background")
	}
	// Last, as the caller gives it: the border cuts it to fit, never what's
	// before it.
	if session, _ := req.Params.Meta[sessionIDMetaKey].(string); session != "" {
		how = append(how, "session "+session)
	}
	width := terminal.Screen().Width
	if width < 20 {
		width = 80
	}
	// edge is a border: its corners, a label after two dashes when
	// there is one, cut to fit, and dashes to the width.
	edge := func(left, label, right string) string {
		line, used := left+"──", 3
		if label != "" {
			for _, cell := range cells(" " + label + " ") {
				if used+ansi.StringWidth(cell) > width-1 {
					break
				}
				line, used = line+cell, used+ansi.StringWidth(cell)
			}
		}
		return line + strings.Repeat("─", width-1-used) + right
	}
	box := []string{edge("╭", client+" · "+req.Params.Name+" "+out.ShellID+" · "+start.Format("15:04:05"), "╮")}
	inside := width - 4
	for _, commandLine := range strings.Split(in.Command, "\n") {
		row, used := "", 0
		for _, cell := range cells(commandLine) {
			if used+ansi.StringWidth(cell) > inside {
				box = append(box, "│ "+row+strings.Repeat(" ", inside-used)+" │")
				row, used = "", 0
			}
			row, used = row+cell, used+ansi.StringWidth(cell)
		}
		box = append(box, "│ "+row+strings.Repeat(" ", inside-used)+" │")
	}
	box = append(box, edge("╰", strings.Join(how, " · "), "╯"))
	printBox := "printf '%s\\n'"
	for _, line := range box {
		printBox += " " + quote(line)
	}
	printBox += " > /dev/tty 2> /dev/null"
	opening := "( sh -c 'echo $PPID' > " + quote(files.PID) + "; ("
	if workdir != "" {
		opening = "( sh -c 'echo $PPID' > " + quote(files.PID) + "; cd -- " + quote(workdir) + " && ("
	}
	if len(in.Env) > 0 {
		opening += " . " + quote(files.Env)
	}
	closing := "); echo $? > " + quote(files.Part) + " ) < /dev/null 2>&1 | { tee " + quote(out.FullOutputPath) + "; mv -f " + quote(files.Part) + " " + quote(files.Code) + "; }"
	if in.Background {
		closing = "); echo $? > " + quote(files.Part) + "; mv -f " + quote(files.Part) + " " + quote(files.Code) + " ) < /dev/null > " + quote(out.FullOutputPath) + " 2>&1 &"
	}
	script := strings.Join([]string{printBox, opening, in.Command, closing}, "\n") + "\n"
	if len(in.Env) > 0 {
		var exports strings.Builder
		for name, value := range in.Env {
			exports.WriteString("export " + name + "=" + quote(value) + "\n")
		}
		if err := os.WriteFile(files.Env, []byte(exports.String()), 0o600); err != nil {
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
		}
	}
	if err := os.WriteFile(files.Script, []byte(script), 0o600); err != nil {
		files.RemoveStatus()
		c.Logged(ctx, "shell", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
	}

	// A script the agent shell cannot read is refused before anything is
	// typed, as its own parser says: read with -n, which runs nothing, by
	// the program the agent shell runs, outside the terminal.
	program, err := c.Shell.Program()
	if err != nil {
		files.RemoveStatus()
		c.Logged(ctx, "shell", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
	}
	if parsed, err := exec.CommandContext(ctx, program, "-n", files.Script).CombinedOutput(); err != nil {
		files.RemoveStatus()
		c.Logged(ctx, "shell", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The command never started: " + filepath.Base(program) + " could not read it:\n" + strings.TrimSpace(string(parsed))}}}, out, nil
	}

	// The script is sourced, so it runs in the agent shell itself, its
	// aliases and functions included, Ctrl-Z and bg working on it as on
	// any line typed there.
	if _, err := terminal.Send(c.Caller(ctx), attach.Input{Text: ". " + quote(files.Script)}, attach.Input{Key: "Enter"}); err != nil {
		files.RemoveStatus()
		c.Logged(ctx, "shell", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
	}

	ended, signalled := false, false
	for !ended && !signalled && ctx.Err() == nil {
		if in.Background && files.Subshell() > 0 {
			break
		}
		ended, signalled = files.Ended()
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
		for waited := time.Now(); files.Subshell() == 0 && time.Since(waited) < 2*time.Second; {
			time.Sleep(10 * time.Millisecond)
		}
		// Never started: the shell is still reading the line, waiting for
		// a quote or bracket the command left open. Ctrl-C throws it away,
		// so the next call is not typed into it.
		if files.Subshell() == 0 {
			if _, err := terminal.Send(c.Caller(ctx), attach.Input{Key: "Ctrl-C"}); err != nil {
				c.Logged(ctx, "shell", "refused", start)
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
			}
			files.RemoveStatus()
			c.Logged(ctx, "shell", "refused", start)
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The command never started: the shell was still waiting for more of it, a quote or bracket left open perhaps. It was discarded."}}}, out, nil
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
		out.Killed = "the call was cancelled, so it was stopped with Ctrl-C"
	case signalled:
		out.Killed = "a signal ended it before it could write its exit code"
	}

	// What the command left in its files: its pid, its status, and what
	// it printed, a preview of it past OpenCode's 150 lines or 8000
	// characters. Over, or stopped, nothing more will be written to its
	// status files; one still running keeps them. One still running in
	// the background answers a notice in place of its output, which goes
	// on into fullOutputPath.
	result, err := files.Read()
	if !running || cancelled {
		files.RemoveStatus()
	}
	if err != nil {
		c.Logged(ctx, "shell", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, out, nil
	}
	out.PID, out.ExitCode, out.Output, out.Truncated = result.PID, result.ExitCode, result.Output, result.Truncated
	if result.Signal != "" {
		out.Signal = &result.Signal
	}
	if timedOut {
		out.Output = fmt.Sprintf("The command did not finish within its timeout of %g seconds and was moved to the background. Do not start another copy while it is running.", timeout.Seconds())
	}
	// In the background, OpenCode's notice.
	if in.Background && running {
		out.Output = fmt.Sprintf("Command moved to the background (shell ID: %s).\nPID: %d\nOutput is streaming to: %s", out.ShellID, out.PID, out.FullOutputPath)
	}
	// Still running, it is a job its caller can wait on or cancel. Given
	// a timeout in the background, it is stopped once that passes, unless
	// it has ended by then.
	if running && !cancelled {
		var stopAt time.Time
		if in.Background && in.Timeout != nil && *in.Timeout > 0 {
			stopAt = start.Add(timeout)
		}
		machine.Start(&machine.Job{ID: out.ShellID, Command: in.Command, Caller: c.Caller(ctx), Started: start, Files: files}, stopAt)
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

// cells is line as it is safe to draw, a character each, so no character in
// it is acted on by the terminal: a tab as spaces to the next stop of eight;
// a control character in cat -v's notation, ESC as ^[, CR as ^M, DEL as ^?,
// one of C1 as M-^ and its letter; every other character as itself.
func cells(line string) []string {
	var drawn []string
	column := 0
	for _, r := range line {
		cell := string(r)
		switch {
		case r == '\t':
			for range 8 - column%8 {
				drawn, column = append(drawn, " "), column+1
			}
			continue
		case r < 0x20:
			cell = "^" + string(r+'@')
		case r == 0x7f:
			cell = "^?"
		case r >= 0x80 && r < 0xa0:
			cell = "M-^" + string(r-0x80+'@')
		}
		drawn, column = append(drawn, cell), column+ansi.StringWidth(cell)
	}
	return drawn
}
