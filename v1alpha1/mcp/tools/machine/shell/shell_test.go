// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package shell

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	attachshell "github.com/tunneld-it/tunneld/v1alpha1/attach/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
)

// TestShellIsListed pins shell's listing: its annotations and a description.
func TestShellIsListed(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	schema, _ := json.Marshal(listed.InputSchema)
	if milliseconds := strconv.FormatInt(machine.MAX_WAIT_DURATION.Milliseconds(), 10); !strings.Contains(string(schema), "defaults to and is capped at "+milliseconds) {
		t.Errorf("shell's timeout is listed as %s, want it to default to and be capped at %s, machine.MAX_WAIT_DURATION", schema, milliseconds)
	}
	if listed.Description == "" || listed.Annotations == nil {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
}

// TestShell pins a call: on a run without an agent shell, refused saying it
// has none; on a run with one, the command typed into it, named by a shellID
// whose files it leaves its pid, status and output in, a workdir that is no
// directory refused first, and a command past its timeout moved to the
// background.
func TestShell(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	log := slog.New(slog.DiscardHandler)
	status, body := tooltest.Call(t, Tool, tool.Context{Log: log}, nil, `{"command":"true"}`)
	if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "has no agent shell") {
		t.Errorf("shell on a run without an agent shell = %d %s, want a tool error saying it has none", status, body)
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
	c := tool.Context{Shell: agentShell, Cache: cache.New(cache.WithDir(""), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "0tabc.tunneld.domain"})), Log: log}
	status, body = tooltest.Call(t, Tool, c, nil, `{"command":"true"}`)
	if status != 200 || strings.Contains(body, `"isError":true`) {
		t.Errorf("shell on a run with an agent shell = %d %s, want an answer", status, body)
	}

	// It names the command by the random part of its output file's name,
	// answers the agent shell's watch page, and keeps only the output file
	// once the command has ended.
	shellID := regexp.MustCompile(`"shellID":"([0-9]+)"`).FindStringSubmatch(body)
	var fullOutputPath []byte
	if shellID != nil {
		fullOutputPath, _ = json.Marshal(filepath.Join(cacheDir, "shell", shellID[1]+".out"))
	}
	if shellID == nil || !strings.Contains(body, `"fullOutputPath":`+string(fullOutputPath)) {
		t.Fatalf("shell = %s, want a shellID naming its output file under %s", body, filepath.Join(cacheDir, "shell"))
	}
	if !strings.Contains(body, `"watch_url":"https://0tabc.tunneld.domain/_tunneld"`) || !strings.Contains(body, `"exitCode":0`) || strings.Contains(body, `"pid":0`) || !strings.Contains(body, `"pid":`) {
		t.Errorf("shell = %s, want its watch_url, exit code 0 and pid", body)
	}
	for _, file := range []string{".sh", ".env", ".pid", ".code", ".part"} {
		if _, err := os.Stat(filepath.Join(cacheDir, "shell", shellID[1]+file)); !os.IsNotExist(err) {
			t.Errorf("%s%s left behind once the command ended: %v", shellID[1], file, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "shell", shellID[1]+".out")); err != nil {
		t.Errorf("%s.out not kept: %v", shellID[1], err)
	}

	// A NUL byte, which a shell cannot carry, is refused, in the command or
	// its workdir.
	for _, args := range []string{`{"command":"echo a\u0000b"}`, `{"command":"true","workdir":"/tmp\u0000"}`} {
		if status, body := tooltest.Call(t, Tool, c, nil, args); status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "NUL byte") {
			t.Errorf("shell %s = %d %s, want a tool error saying it has a NUL byte", args, status, body)
		}
	}

	// Nor is a variable's name that isn't one, or a value with a NUL byte.
	for _, args := range []string{`{"command":"true","env":{"A B":"c"}}`, `{"command":"true","env":{"A;id;B":"c"}}`, `{"command":"true","env":{"":"c"}}`, `{"command":"true","env":{"A":"b\u0000"}}`} {
		if status, body := tooltest.Call(t, Tool, c, nil, args); status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "is not a variable name") {
			t.Errorf("shell %s = %d %s, want a tool error saying the name or its value can't be one", args, status, body)
		}
	}

	// A cache directory others can write, or a shell directory in it, is
	// refused: a script written there could be swapped before it runs.
	for _, open := range []string{"", "shell"} {
		shared := t.TempDir()
		if err := os.MkdirAll(filepath.Join(shared, "shell"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(shared, open), 0o777); err != nil {
			t.Fatal(err)
		}
		t.Setenv(v1.CacheDirEnv, shared)
		if status, body := tooltest.Call(t, Tool, c, nil, `{"command":"true"}`); status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "writable by others") {
			t.Errorf("shell with %s writable by others = %d %s, want a tool error saying so", filepath.Join(shared, open), status, body)
		}
	}
	t.Setenv(v1.CacheDirEnv, cacheDir)

	// A workdir that is no directory is refused, saying which, a relative
	// one by its absolute path.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for workdir, says := range map[string]string{
		"/no/such/dir": "Working directory does not exist: /no/such/dir",
		"no/such/dir":  "Working directory does not exist: " + filepath.Join(wd, "no/such/dir"),
		sh:             "Working directory is not a directory: " + sh,
	} {
		status, body = tooltest.Call(t, Tool, c, nil, `{"command":"true","workdir":"`+workdir+`"}`)
		if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, says) {
			t.Errorf("shell in %s = %d %s, want a tool error saying %q", workdir, status, body, says)
		}
	}

	// Each answer, never a tool error, carries what the command left.
	call := func(args string) Out {
		t.Helper()
		status, body := tooltest.Call(t, Tool, c, nil, args)
		var reply struct {
			Result struct {
				IsError           bool `json:"isError"`
				StructuredContent Out  `json:"structuredContent"`
			} `json:"result"`
		}
		data := strings.TrimSpace(body[strings.Index(body, "data: ")+len("data: "):])
		if status != 200 || json.Unmarshal([]byte(data), &reply) != nil || reply.Result.IsError {
			// The agent shell's screen says what the shell made of it.
			var screen string
			if terminal, err := agentShell.Terminal(); err == nil {
				screen = strings.Join(terminal.Screen().Rows, "\n")
			}
			t.Fatalf("shell %s = %d %s, want an answer; the agent shell's screen:\n%s", args, status, body, screen)
		}
		return reply.Result.StructuredContent
	}
	workdir, err := json.Marshal(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	exitCode := func(out Out) string {
		if out.ExitCode == nil {
			return "null"
		}
		return strconv.Itoa(*out.ExitCode)
	}
	signal := func(out Out) string {
		if out.Signal == nil {
			return "null"
		}
		return *out.Signal
	}
	for _, tc := range []struct {
		args, output, exitCode, signal string
		truncated, killed              bool
	}{
		{args: `{"command":"printf 'a\\nb'"}`, output: "a\nb", exitCode: "0"},
		{args: `{"command":"echo err >&2; exit 3"}`, output: "err\n", exitCode: "3"},
		{args: `{"command":"pwd","workdir":` + string(workdir) + `}`, output: cacheDir + "\n", exitCode: "0"},
		{args: `{"command":"sh -c 'kill -TERM $$'"}`, exitCode: "null", signal: "SIGTERM"},
		// Past 128 by more than any signal: its own exit code.
		{args: `{"command":"exit 200"}`, exitCode: "200"},
		{args: `{"command":"exit 255"}`, exitCode: "255"},
		{args: `{"command":"seq 1 200"}`, output: "1\n2\n3", exitCode: "0", truncated: true},
		// A comment it ends with cuts off nothing.
		{args: `{"command":"echo hi # a note"}`, output: "hi\n", exitCode: "0"},
		// One of several lines runs them all, after a comment naming it.
		{args: `{"command":"echo one\necho two"}`, output: "one\ntwo\n", exitCode: "0"},
		// A question gets no answer, at once, not after its timeout.
		{args: `{"command":"read line; echo \"got:$line\"","timeout":3000}`, output: "got:\n", exitCode: "0"},
		// Its own subshell killed: no status is ever written.
		{args: `{"command":"kill -9 $(cat \"$(ls -t ` + filepath.Join(cacheDir, "shell") + `/*.pid | head -1)\")"}`, exitCode: "null", killed: true},
	} {
		out := call(tc.args)
		if out.WallTimeSeconds > 2 {
			t.Errorf("shell %s took %.1fs, want it over at once", tc.args, out.WallTimeSeconds)
		}
		if !strings.HasPrefix(out.Output, tc.output) || exitCode(out) != tc.exitCode || signal(out) != cmp.Or(tc.signal, "null") || out.Truncated != tc.truncated || (out.Killed != "") != tc.killed || out.PID == 0 {
			t.Errorf("shell %s = %+v, want output %q, exit code %s, signal %q, truncated %v, killed %v and a pid", tc.args, out, tc.output, tc.exitCode, tc.signal, tc.truncated, tc.killed)
		}
		if tc.truncated && !strings.HasSuffix(out.Output, "[output truncated to preview; full output saved to "+out.FullOutputPath+"]") {
			t.Errorf("shell %s = %q, want a preview naming %s", tc.args, out.Output, out.FullOutputPath)
		}
	}

	// One left open never starts: the shell's own parser, run with -n before
	// anything is typed, cannot read it, and it is refused at once with its
	// words; the shell takes the next.
	opened := time.Now()
	status, body = tooltest.Call(t, Tool, c, nil, `{"command":"echo \"open"}`)
	if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "never started: sh could not read it") || time.Since(opened) > 5*time.Second {
		t.Errorf("shell with a quote left open = %d %s after %v, want a tool error saying it never started, at once", status, body, time.Since(opened))
	}
	if next := call(`{"command":"echo closed"}`); next.Output != "closed\n" {
		t.Errorf("shell after one left open = %+v, want it run", next)
	}

	// ended is the background job shellID names once it has ended, called
	// without a token, so its caller is the secret.
	ended := func(shellID string) *machine.Job {
		t.Helper()
		held := machine.Of("secret")
		index := slices.IndexFunc(held, func(job *machine.Job) bool { return job.ID == shellID })
		if index < 0 {
			t.Fatalf("no background job %s", shellID)
		}
		select {
		case <-held[index].Done():
		case <-time.After(10 * time.Second):
			t.Fatalf("background job %s not ended after 10s", shellID)
		}
		machine.Take(held[index])
		return held[index]
	}

	// Past its timeout, the command goes on in the background, and the shell
	// takes the next one at once, not once the first has ended.
	out := call(`{"command":"sleep 2; echo late","timeout":200}`)
	if !strings.Contains(out.Output, "did not finish within its timeout of 0.2 seconds and was moved to the background") || out.ExitCode != nil {
		t.Errorf("shell past its timeout = %+v, want it moved to the background", out)
	}
	if next := call(`{"command":"echo next"}`); next.Output != "next\n" || exitCode(next) != "0" || next.WallTimeSeconds > 1.5 {
		t.Errorf("shell after one moved to the background = %+v, want it run", next)
	}
	if job := ended(out.ShellID); exitCode(Out{ExitCode: job.Result.ExitCode}) != "0" || !strings.Contains(job.Result.Output, "late") {
		t.Errorf("job moved to the background = %+v, want it to have gone on, printed late and exited 0", job.Result)
	}

	// In the background, it answers once the command has started, the shell
	// takes the next one at once, and the command goes on to end; given a
	// timeout, it is stopped when that passes.
	out = call(`{"command":"sleep 1; echo bg","background":true}`)
	if !strings.HasPrefix(out.Output, "Command moved to the background (shell ID: "+out.ShellID+").\nPID: "+strconv.Itoa(out.PID)+"\nOutput is streaming to: "+out.FullOutputPath) || out.PID == 0 || out.ExitCode != nil || out.WallTimeSeconds > 0.9 {
		t.Errorf("shell in the background = %+v, want it answered at once, naming its shell ID, pid and output", out)
	}
	if next := call(`{"command":"echo next"}`); next.Output != "next\n" || next.WallTimeSeconds > 0.9 {
		t.Errorf("shell after one in the background = %+v, want it run at once", next)
	}
	if job := ended(out.ShellID); exitCode(Out{ExitCode: job.Result.ExitCode}) != "0" || job.Result.Output != "bg\n" {
		t.Errorf("job in the background = %+v, want it to have printed bg and exited 0", job.Result)
	}
	if screen, err := agentShell.Terminal(); err != nil || slices.Contains(screen.Screen().Rows, "bg") {
		t.Errorf("the agent shell's screen shows what the command in the background printed: %v", err)
	}
	// One that reads its input reads nothing, and is not stopped for reading
	// the terminal: it ends, before its answer or after.
	out = call(`{"command":"read line; echo read","background":true}`)
	if exitCode(out) != "0" {
		if job := ended(out.ShellID); exitCode(Out{ExitCode: job.Result.ExitCode}) != "0" {
			t.Errorf("job in the background reading its input = %+v, want it ended, exit code 0", job.Result)
		}
	}
	out = call(`{"command":"sleep 5; echo never","background":true,"timeout":300}`)
	for deadline := time.Now().Add(3 * time.Second); !procutil.Exited(out.PID); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("shell in the background with a timeout of 300ms = %+v: still running after 3s", out)
		}
	}
	if output, _ := os.ReadFile(out.FullOutputPath); strings.Contains(string(output), "never") {
		t.Errorf("%s = %q, want the command stopped before it printed", out.FullOutputPath, output)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, err := os.Stat(filepath.Join(cacheDir, "shell", out.ShellID+".pid"))
		if os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s.pid left behind once its command was stopped: %v", out.ShellID, err)
		}
	}

	// Its env is the command's alone, each value as it is, and never on the
	// screen: not in the box, nor when the shell says the command was
	// stopped, moved to the background or is done. Its file goes with it.
	const secret = `s3cr'et $HOME "x"`
	env := `"env":{"KEY":` + strconv.Quote(secret) + `,"OTHER":"two\nlines"}`
	if out := call(`{"command":"printf %s \"$KEY|$OTHER\" | wc -c; sh -c 'test -n \"$KEY\"'",` + env + `}`); strings.TrimSpace(out.Output) != strconv.Itoa(len(secret+"|two\nlines")) || exitCode(out) != "0" {
		t.Errorf("shell with env = %+v, want its values whole, in what it starts too", out)
	}
	if out := call(`{"command":"echo \"[$KEY$OTHER]\""}`); out.Output != "[]\n" {
		t.Errorf("shell after one with env = %+v, want none of it left", out)
	}
	for _, args := range []string{`{"command":"sleep 0.6; test -n \"$KEY\"","timeout":200,` + env + `}`, `{"command":"sleep 0.1; test -n \"$KEY\"","background":true,` + env + `}`} {
		out := call(args)
		if job := ended(out.ShellID); exitCode(Out{ExitCode: job.Result.ExitCode}) != "0" {
			t.Errorf("job %s = %+v, want it to have its env", args, job.Result)
		}
		call(`{"command":"true"}`)
		if _, err := os.Stat(filepath.Join(cacheDir, "shell", out.ShellID+".env")); !os.IsNotExist(err) {
			t.Errorf("%s.env left behind once the command ended: %v", out.ShellID, err)
		}
	}
	if screen, err := agentShell.Terminal(); err != nil || strings.Contains(strings.Join(screen.Screen().Rows, ""), "s3cr") {
		t.Errorf("the agent shell's screen shows a command's env: %v", err)
	}

	// Two calls at once take turns: each runs its own command and answers
	// its own output, every time.
	for range 3 {
		reads, echoes := make(chan string), make(chan string)
		go func() {
			_, body := tooltest.Call(t, Tool, c, nil, `{"command":"read line; echo \"read:$line\""}`)
			reads <- body
		}()
		go func() { _, body := tooltest.Call(t, Tool, c, nil, `{"command":"echo b"}`); echoes <- body }()
		read, echo := <-reads, <-echoes
		if !strings.Contains(read, `"output":"read:\n"`) || !strings.Contains(echo, `"output":"b\n"`) {
			t.Errorf("shell twice at once = %s and %s, want each its own command's output", read, echo)
		}
	}

	// A shellID in _meta that Run would not make, or with no .out file made
	// for it, is not taken: the files stay in shell's directory, named by
	// one of its own.
	for _, given := range []string{"../../escape", "123"} {
		meta := sdk.Meta{ShellIDMetaKey: given}
		_, got, err := Run(c, t.Context(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: "shell", Meta: meta}}, In{Command: "true"})
		if err != nil || got.ShellID == given || strings.Trim(got.ShellID, "0123456789") != "" || filepath.Dir(got.FullOutputPath) != filepath.Join(cacheDir, "shell") {
			t.Errorf("Run given shellID %q = %+v, %v; want one of its own, in %s", given, got, err, filepath.Join(cacheDir, "shell"))
		}
	}

	// A cancelled call stops its command with Ctrl-C, and the shell takes the
	// next one at once.
	cancelled, cancel := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, cancel)
	_, out, err = Run(c, cancelled, &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: "shell"}}, In{Command: "sleep 5"})
	if err != nil || out.Killed != "the call was cancelled, so it was stopped with Ctrl-C" {
		t.Errorf("shell cancelled = %+v, %v, want it killed", out, err)
	}
	if next := call(`{"command":"echo after"}`); next.Output != "after\n" || next.WallTimeSeconds > 1.5 {
		t.Errorf("shell after one cancelled = %+v, want it run", next)
	}
}

// TestShellBusy pins shell beside a person at the agent shell: a command
// they started is waited out, in a shell that marks when its commands start,
// and a full-screen program they have open is refused.
func TestShellBusy(t *testing.T) {
	t.Setenv(v1.CacheDirEnv, t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("no shell to serve")
	}
	program, err := exec.LookPath("zsh")
	if err != nil {
		if program, err = exec.LookPath("bash"); err != nil {
			t.Skip("no zsh or bash on $PATH")
		}
	}
	log := slog.New(slog.DiscardHandler)
	attached, err := attach.New(attach.WithTargets(attachshell.New())).Attach(t.Context(), origins.New(), log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = attached.Close() }()
	agentShell, err := attached.AgentShell(origins.NewOrigin(&url.URL{Scheme: "exec", Path: program}))
	if err != nil {
		t.Fatal(err)
	}
	call := func(args string) (int, string) {
		return tooltest.Call(t, Tool, tool.Context{Shell: agentShell, Log: log}, nil, args)
	}
	person, err := agentShell.Terminal()
	if err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, until func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !until(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the agent shell never showed %s", what)
			}
		}
	}
	if _, err := person.Send("person", attach.Input{Text: "sleep 1"}, attach.Input{Key: "Enter"}); err != nil {
		t.Fatal(err)
	}
	waitFor("the person's command running", func() bool { _, running := person.Running(); return running })
	started := time.Now()
	if status, body := call(`{"command":"echo after"}`); status != 200 || strings.Contains(body, `"isError":true`) || !strings.Contains(body, `"output":"after\n"`) || time.Since(started) < 300*time.Millisecond {
		t.Errorf("shell while a person's command runs = %d %s after %v, want it run once theirs has ended", status, body, time.Since(started))
	}
	// The box naming it is printed on the screen.
	// Read as one run of text without spaces: a long prompt, a runner's
	// hostname in it, wraps a line anywhere.
	rows := strings.Join(person.Screen().Rows, "\n")
	screen := strings.Join(strings.Fields(strings.Join(person.Screen().Rows, "")), "")
	// The client is named by its User-Agent, a stateless request of an
	// older protocol carrying no name of its own.
	for _, want := range []string{"╭──Go-http-client/1.1·shell", "│echoafter"} {
		if !strings.Contains(screen, want) || strings.Contains(screen, "notfound") {
			t.Errorf("the agent shell's screen = %s, want %q in it, the comments naming the call and the command, and no error for them", rows, want)
		}
	}
	// The session the call's _meta names is in the box's bottom border, as
	// it is, after its timeout: one too long for the border is what's cut.
	session := `{"mcp.tunneld.it/SessionID":"v1.spec` + strings.Repeat("x", 200) + `"}`
	if status, body := tooltest.CallWithMeta(t, Tool, tool.Context{Shell: agentShell, Log: log}, nil, `{"command":"echo session","timeout":5000}`, session); status != 200 || !strings.Contains(body, `"output":"session\n"`) {
		t.Errorf("shell with a session = %d %s, want it run", status, body)
	}
	if screen := strings.Join(strings.Fields(strings.Join(person.Screen().Rows, "")), ""); !strings.Contains(screen, "╰──timeout5s·sessionv1.specxxx") {
		t.Errorf("the agent shell's screen = %s, want the session in the box's bottom border", strings.Join(person.Screen().Rows, "\n"))
	}
	// A command longer than the terminal is wide wraps inside the box, each
	// of whose rows is as wide as the terminal, a tab it starts with
	// included.
	long := strings.Repeat("x", 150)
	if status, body := call(`{"command":"\techo ` + long + `"}`); status != 200 || !strings.Contains(body, `"output":"`+long+`\n"`) {
		t.Errorf("shell of a long command = %d %s, want it run", status, body)
	}
	wide := strings.Repeat("日本語", 20)
	if status, body := call(`{"command":"echo ` + wide + `"}`); status != 200 || !strings.Contains(body, `"output":"`+wide+`\n"`) {
		t.Errorf("shell of a command of wide characters = %d %s, want it run", status, body)
	}
	shown := person.Screen()
	var boxed int
	for _, row := range shown.Rows {
		if strings.HasPrefix(row, "╭") || strings.HasPrefix(row, "│ x") || strings.HasPrefix(row, "│         echo x") || strings.HasPrefix(row, "│ echo 日") || strings.HasPrefix(row, "│ 日") || strings.HasPrefix(row, "╰") {
			boxed++
			if width := ansi.StringWidth(row); width != shown.Width {
				t.Errorf("box row %q is %d wide, want the terminal's %d", row, width, shown.Width)
			}
		}
	}
	if boxed < 4 {
		t.Errorf("the agent shell's screen = %s, want the long command wrapped in a box of at least 4 rows", strings.Join(shown.Rows, "\n"))
	}
	// A control character in a command is shown in the box, never acted on:
	// a clear-screen sequence leaves the screen as it was.
	if status, body := call(`{"command":": '\u001b[2J\u001b[H'"}`); status != 200 || strings.Contains(body, `"isError":true`) {
		t.Errorf("shell of a command holding escapes = %d %s, want it run", status, body)
	}
	rows = strings.Join(person.Screen().Rows, "\n")
	if !strings.Contains(rows, "│ : '^[[2J^[[H'") || !strings.Contains(rows, wide[:9]) {
		t.Errorf("the agent shell's screen = %s, want the escapes shown as ^[ and what was there before still there", rows)
	}
	// One that reads its input never gets this call's line: the call is
	// refused once its timeout passes.
	if _, err := person.Send("person", attach.Input{Text: "read line"}, attach.Input{Key: "Enter"}); err != nil {
		t.Fatal(err)
	}
	waitFor("the person's read running", func() bool { _, running := person.Running(); return running })
	if status, body := call(`{"command":"echo typed","timeout":300}`); status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "was running another command") {
		t.Errorf("shell while a person's command reads its input = %d %s, want a tool error saying the shell was running another command", status, body)
	}
	if _, err := person.Send("person", attach.Input{Key: "Enter"}); err != nil {
		t.Fatal(err)
	}
	waitFor("the person's read ended", func() bool { _, running := person.Running(); return !running })
	if _, err := person.Send("person", attach.Input{Text: `printf '\033[?1049h'; sleep 1; printf '\033[?1049l'`}, attach.Input{Key: "Enter"}); err != nil {
		t.Fatal(err)
	}
	waitFor("the full-screen program", func() bool { return person.Screen().AltScreen })
	if status, body := call(`{"command":"echo refused"}`); status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "full-screen program") {
		t.Errorf("shell while a full-screen program is open = %d %s, want a tool error saying so", status, body)
	}
	waitFor("the full-screen program gone", func() bool { _, running := person.Running(); return !running && !person.Screen().AltScreen })

}

// TestCells pins cells: a character each as it is safe to draw, a tab to
// the next stop of eight and a control character in cat -v's notation.
func TestCells(t *testing.T) {
	for line, want := range map[string]string{
		"plain":       "plain",
		"a\tb":        "a       b",
		"\x1b[2J":     "^[[2J",
		"over\rwrite": "over^Mwrite",
		"del\x7f":     "del^?",
		"c1\u009b":    "c1M-^[",
		"日本":          "日本",
	} {
		if got := strings.Join(cells(line), ""); got != want {
			t.Errorf("cells(%q) = %q, want %q", line, got, want)
		}
	}
}

// TestOutSignal pins signal in every answer, null unless a signal ended the
// command, as exitCode is: a client tells a final answer from a running one by
// both, and an absent key reads as neither.
func TestOutSignal(t *testing.T) {
	exited := 0
	for _, out := range []Out{{ExitCode: &exited}, {}} {
		data, err := json.Marshal(out)
		if err != nil || !strings.Contains(string(data), `"signal":null`) {
			t.Errorf("Out %+v marshals to %s, %v; want \"signal\":null", out, data, err)
		}
	}
}
