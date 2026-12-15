// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build unix

package hooks

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/util/envutil"
)

// ran is what one Exec answered: its id, its pid, its output by stream, and
// its exit.
type ran struct {
	id      string
	pid     int64
	stdout  string
	stderr  string
	exited  *hooksv1.ExecResponse_Exited
	order   []string
	started bool
}

// run sends spec, then each of then (stdin or a resize), then closes its
// side, and reads the stream to its end.
func run(t *testing.T, s served, spec *hooksv1.ExecSpec, then ...*hooksv1.ExecRequest) ran {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	stream := s.h2.Exec(ctx)
	if err := stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: spec}}); err != nil {
		t.Fatal(err)
	}
	for _, msg := range then {
		time.Sleep(100 * time.Millisecond)
		if err := stream.Send(msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.CloseRequest(); err != nil {
		t.Fatal(err)
	}
	return received(t, stream)
}

// received is the rest of stream, to its end.
func received(t *testing.T, stream interface {
	Receive() (*hooksv1.ExecResponse, error)
}) ran {
	t.Helper()
	var r ran
	for {
		ev, err := stream.Receive()
		if errors.Is(err, io.EOF) {
			return r
		}
		if err != nil {
			t.Fatalf("Receive: %v", err)
		}
		switch e := ev.Event.(type) {
		case *hooksv1.ExecResponse_CmdId:
			r.id = e.CmdId
			r.order = append(r.order, "id")
		case *hooksv1.ExecResponse_Started_:
			r.pid, r.started = e.Started.Pid, true
			r.order = append(r.order, "started")
		case *hooksv1.ExecResponse_Output_:
			if e.Output.Stream == hooksv1.Stream_STREAM_STDERR {
				r.stderr += string(e.Output.Payload)
			} else {
				r.stdout += string(e.Output.Payload)
			}
		case *hooksv1.ExecResponse_Exited_:
			r.exited = e.Exited
			r.order = append(r.order, "exited")
		}
	}
}

func stdin(s string) *hooksv1.ExecRequest {
	return &hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Stdin{Stdin: []byte(s)}}
}

func code(r ran) int32 {
	if r.exited == nil {
		return -1
	}
	return r.exited.Code
}

// TestExec pins exec(spec) over the stream: its id, its start with a pid,
// its stdout and stderr apart, and how it exited, in that order, each kept
// as a record too; stdin as sent, and an empty one when none is; the spec's
// env and cwd; a missing cwd and a command not found answered as exits, as
// a shell would; a spec that is not first refused.
func TestExec(t *testing.T) {
	s := serve(t)

	r := run(t, s, &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "echo out; echo err >&2; exit 3"}})
	if len(r.id) != 32 || !r.started || r.pid <= 0 || r.stdout != "out\n" || r.stderr != "err\n" || code(r) != 3 {
		t.Errorf("exec = %+v, want an id, a pid, out on stdout, err on stderr, exit 3", r)
	}
	if strings.Join(r.order, " ") != "id started exited" {
		t.Errorf("order = %v, want id, started, exited", r.order)
	}
	if got := s.logged.String(); !strings.Contains(got, `{"tunneld.exec":`) || !strings.Contains(got, r.id) {
		t.Errorf("logged = %q, want the command's records", got)
	}
	if _, err := filepathGlob(filepath.Join(s.dir, "exec", r.id+".jsonl")); err != nil {
		t.Errorf("no records file: %v", err)
	}

	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "cat"}, stdin("hello "), stdin("there")); r.stdout != "hello there" || code(r) != 0 {
		t.Errorf("cat with stdin = %+v, want it echoed, exit 0", r)
	}
	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "cat"}); r.stdout != "" || code(r) != 0 {
		t.Errorf("cat with no stdin = %+v, want an empty stdin, exit 0", r)
	}
	dir := t.TempDir()
	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "echo $GREETING; pwd -P"}, Env: map[string]string{"GREETING": "hi"}, Cwd: &dir}); !strings.HasPrefix(r.stdout, "hi\n") || !strings.HasSuffix(strings.TrimSpace(r.stdout), filepath.Base(dir)) {
		t.Errorf("env and cwd = %q, want hi and the directory", r.stdout)
	}
	missing := filepath.Join(dir, "nope")
	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "true", Cwd: &missing}); code(r) != 1 || !strings.Contains(r.exited.GetMessage(), "Working directory does not exist") || r.started {
		t.Errorf("missing cwd = %+v, want exit 1 saying so, never started", r)
	}
	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "no-such-command-xyz"}); code(r) != 127 || r.exited.GetMessage() == "" {
		t.Errorf("command not found = %+v, want exit 127 saying why", r)
	}

	stream := s.h2.Exec(t.Context())
	_ = stream.Send(stdin("not a spec"))
	_ = stream.CloseRequest()
	if _, err := stream.Receive(); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("stdin before the spec = %v, want InvalidArgument", err)
	}
}

// TestExecTerminal pins a command on a terminal: of the spec's size, with
// TERM, its output as stdout, resized as asked once it has said its first
// size.
func TestExecTerminal(t *testing.T) {
	s := serve(t)
	term := "xterm-test"
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	stream := s.h2.Exec(ctx)
	_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", `[ -t 0 ] && echo tty; echo "$TERM"; stty size; read x; stty size`}, Tty: &hooksv1.Size{Rows: 30, Cols: 100}, Term: &term}}})
	// The resize goes once the first size is out, however slow the start.
	var out strings.Builder
	for !strings.Contains(out.String(), "30 100") {
		ev, err := stream.Receive()
		if err != nil {
			t.Fatalf("before the first size: %v; output %q", err, out.String())
		}
		out.Write(ev.GetOutput().GetPayload())
	}
	_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Resize{Resize: &hooksv1.Size{Rows: 40, Cols: 120}}})
	_ = stream.Send(stdin("\n"))
	_ = stream.CloseRequest()
	r := received(t, stream)
	all := out.String() + r.stdout
	for _, want := range []string{"tty", "xterm-test", "30 100", "40 120"} {
		if !strings.Contains(all, want) {
			t.Errorf("terminal output %q lacks %q", all, want)
		}
	}
	if r.stderr != "" || code(r) != 0 {
		t.Errorf("terminal = %+v, want everything on stdout, exit 0", r)
	}
}

// TestExecHangUp pins a hang-up: the command and its group are ended, and
// how is still kept; a detached command's stream ends once it has started,
// and it runs on, kept for Output.
func TestExecHangUp(t *testing.T) {
	s := serve(t)
	s.h.grace = time.Second

	ctx, cancel := context.WithCancel(t.Context())
	stream := s.h2.Exec(ctx)
	_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "sleep", Args: []string{"30"}}}})
	first, _ := stream.Receive()
	id := first.GetCmdId()
	if _, err := stream.Receive(); err != nil {
		t.Fatalf("no start: %v", err)
	}
	cancel()
	_ = stream.CloseResponse()
	out := output(t, s, id, nil, 5000)
	if out.ExitCode == nil || *out.ExitCode != 128+15 {
		t.Errorf("after a hang-up, Output = %+v, want exit 143, SIGTERM", out)
	}

	stream = s.h2.Exec(t.Context())
	_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "sleep 0.3; echo later; exit 5"}, Detached: true}}})
	_ = stream.CloseRequest()
	r := received(t, stream)
	if strings.Join(r.order, " ") != "id started" || r.stdout != "" {
		t.Fatalf("detached stream = %+v, want its id and start, then its end", r)
	}
	// Read on from each cursor, as a caller does, until the exit.
	var text string
	var cursor *string
	for range 10 {
		out = output(t, s, r.id, cursor, 5000)
		text, cursor = text+string(out.Text), &out.Cursor
		if out.ExitCode != nil {
			break
		}
	}
	if text != "later\n" || out.ExitCode == nil || *out.ExitCode != 5 {
		t.Errorf("a detached command's Output = %q, exit %v; want later, exit 5", text, out.ExitCode)
	}
}

// TestRun pins Run, Exec for a caller that can't stream its request, over
// HTTP/1.1 as a fetch-only caller reaches it: the same events in the same
// order, an empty stdin, a detached command's stream ending at its start,
// the request ending as a hang-up, and a spec with no cmd refused.
func TestRun(t *testing.T) {
	s := serve(t)
	s.h.grace = time.Second
	runs := func(ctx context.Context, spec *hooksv1.ExecSpec) (*connect.ServerStreamForClient[hooksv1.ExecResponse], error) {
		if spec == nil {
			spec = &hooksv1.ExecSpec{}
		}
		return s.h1.Run(ctx, connect.NewRequest(spec))
	}
	receive := func(stream *connect.ServerStreamForClient[hooksv1.ExecResponse]) func() (*hooksv1.ExecResponse, error) {
		return func() (*hooksv1.ExecResponse, error) {
			if !stream.Receive() {
				if err := stream.Err(); err != nil {
					return nil, err
				}
				return nil, io.EOF
			}
			return stream.Msg(), nil
		}
	}
	read := func(spec *hooksv1.ExecSpec) ran {
		t.Helper()
		stream, err := runs(t.Context(), spec)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		defer stream.Close()
		return received(t, receiveFunc(receive(stream)))
	}

	if r := read(&hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "echo out; echo err >&2; exit 3"}}); len(r.id) != 32 || r.pid <= 0 || r.stdout != "out\n" || r.stderr != "err\n" || code(r) != 3 || strings.Join(r.order, " ") != "id started exited" {
		t.Errorf("Run = %+v, want id, started, out and err apart, exit 3", r)
	}
	if r := read(&hooksv1.ExecSpec{Cmd: "cat"}); r.stdout != "" || code(r) != 0 {
		t.Errorf("Run cat = %+v, want an empty stdin, exit 0", r)
	}
	if r := read(&hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "sleep 0.3; echo later"}, Detached: true}); strings.Join(r.order, " ") != "id started" {
		t.Errorf("a detached Run = %+v, want its id and start, then its end", r)
	} else {
		// Read on from each cursor, as a caller does, until the exit: a wait
		// answers as soon as output comes, which may be before the exit.
		var text string
		var cursor *string
		var out *hooksv1.OutputResponse
		for range 10 {
			out = output(t, s, r.id, cursor, 5000)
			text, cursor = text+string(out.Text), &out.Cursor
			if out.ExitCode != nil {
				break
			}
		}
		if text != "later\n" || out.ExitCode == nil || *out.ExitCode != 0 {
			t.Errorf("a detached Run's Output = %q, exit %v; want later, exit 0", text, out.ExitCode)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	stream, err := runs(ctx, &hooksv1.ExecSpec{Cmd: "sleep", Args: []string{"30"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	next := receive(stream)
	first, _ := next()
	if _, err := next(); err != nil {
		t.Fatalf("no start: %v", err)
	}
	cancel()
	_ = stream.Close()
	if out := output(t, s, first.GetCmdId(), nil, 5000); out.ExitCode == nil || *out.ExitCode != 128+15 {
		t.Errorf("after the request ended, Output = %+v, want exit 143, SIGTERM", out)
	}

	stream, err = runs(t.Context(), nil)
	if err == nil {
		_, err = receive(stream)()
	}
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("Run with no cmd = %v, want InvalidArgument", err)
	}
}

// receiveFunc is a server stream's reads as received takes them.
type receiveFunc func() (*hooksv1.ExecResponse, error)

func (f receiveFunc) Receive() (*hooksv1.ExecResponse, error) { return f() }

// filepathGlob is the one file at path, or why not.
func filepathGlob(path string) (string, error) {
	matches, err := filepath.Glob(path)
	if err != nil || len(matches) != 1 {
		return "", errors.Join(err, errors.New("no file "+path))
	}
	return matches[0], nil
}

// TestExecOrder pins that a command's output never comes before its start:
// the caller learns its pid first.
func TestExecOrder(t *testing.T) {
	// Long enough after the start for the command to have printed.
	afterStart = func() { time.Sleep(50 * time.Millisecond) }
	t.Cleanup(func() { afterStart = func() {} })
	s := serve(t)
	for range 5 {
		stream := s.h2.Exec(t.Context())
		_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "echo", Args: []string{"hi"}}}})
		_ = stream.CloseRequest()
		var order []string
		for {
			ev, err := stream.Receive()
			if err != nil {
				break
			}
			switch ev.Event.(type) {
			case *hooksv1.ExecResponse_Started_:
				order = append(order, "started")
			case *hooksv1.ExecResponse_Output_:
				order = append(order, "output")
			}
		}
		if len(order) < 2 || order[0] != "started" {
			t.Fatalf("events = %v, want started before any output", order)
		}
	}
}

// TestExecHangUpWhileStdinIsFull pins that a caller hanging up is noticed
// even while stdin is full, a command that never reads it.
func TestExecHangUpWhileStdinIsFull(t *testing.T) {
	s := serve(t)
	s.h.grace = time.Second
	ctx, cancel := context.WithCancel(t.Context())
	stream := s.h2.Exec(ctx)
	_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "sleep", Args: []string{"30"}}}})
	first, _ := stream.Receive()
	_, _ = stream.Receive()
	chunk := strings.Repeat("x", 64<<10)
	for range 8 {
		_ = stream.Send(stdin(chunk))
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	_ = stream.CloseResponse()
	if out := output(t, s, first.GetCmdId(), nil, 5000); out.ExitCode == nil {
		t.Errorf("after a hang-up with stdin full, Output = %+v, want the command ended", out)
	}
}

// TestExecTerminalEnds pins two ends on a terminal: closing the caller's
// side is an end of input to what reads it, and a hang-up reaches the whole
// session, a job its shell put in a group of its own included.
func TestExecTerminalEnds(t *testing.T) {
	s := serve(t)
	s.h.grace = time.Second
	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "cat", Tty: &hooksv1.Size{Rows: 24, Cols: 80}}); code(r) != 0 {
		t.Errorf("cat on a terminal, its caller's side closed = %+v, want it ended, exit 0", r)
	}

	shell := "bash"
	if _, err := exec.LookPath(shell); err != nil {
		t.Skip("no bash")
	}
	ctx, cancel := context.WithCancel(t.Context())
	stream := s.h2.Exec(ctx)
	_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: shell, Args: []string{"-c", "set -m; sleep 30 & echo job:$!; wait"}, Tty: &hooksv1.Size{Rows: 24, Cols: 80}}}})
	var job int
	for job == 0 {
		ev, err := stream.Receive()
		if err != nil {
			t.Fatal(err)
		}
		if o := ev.GetOutput(); o != nil {
			if _, after, ok := strings.Cut(string(o.Payload), "job:"); ok {
				job, _ = strconv.Atoi(strings.TrimSpace(after))
			}
		}
	}
	cancel()
	_ = stream.CloseResponse()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if syscall.Kill(job, 0) != nil {
			return
		}
	}
	_ = syscall.Kill(job, syscall.SIGKILL)
	t.Errorf("the job in a group of its own, pid %d, outlived the hang-up", job)
}

// TestExecLeavesOutTheQuicWarning pins a command Exec starts not seeing
// envutil.QuicWarningEnv when it was set after tunneld started, as libtunnel
// sets it.
func TestExecLeavesOutTheQuicWarning(t *testing.T) {
	if _, set := os.LookupEnv(envutil.QuicWarningEnv); set {
		t.Skipf("%s was set when this test started", envutil.QuicWarningEnv)
	}
	t.Setenv(envutil.QuicWarningEnv, "true")
	s := serve(t)
	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", `printf %s "${` + envutil.QuicWarningEnv + `-unset}"`}}); r.stdout != "unset" {
		t.Errorf("the command saw %s = %q, want it unset", envutil.QuicWarningEnv, r.stdout)
	}
}
