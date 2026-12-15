// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build unix

package hooks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/creack/pty"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/util/envutil"
	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
	"golang.org/x/sys/unix"
)

// drain is how long a command's output may still arrive after it has
// exited: what a child it left holding its stdout or terminal writes, until
// the stream is closed on it.
var drain = 2 * time.Second

// afterStart runs between a command starting and its start being sent; a
// test stands in for it.
var afterStart = func() {}

// Exec implements HooksService: a command, as one two-way stream.
//
// The first message is the spec. The command starts from the spec's cwd,
// in tunneld's environment for a program it starts (envutil.Environ) with
// the spec's env over it, leading a process group of its own, on pipes, or
// on a terminal of the spec's tty size with TERM. The stream answers its id,
// then when it started and its pid, its output as it comes, stdout and
// stderr apart (a terminal's is stdout), and how it exited; each is kept as
// an ExecRecord too.
//
// What the caller sends after the spec is stdin and resizes; closing its
// side closes the command's stdin, so a caller that sends nothing gives it an
// empty one, and on a terminal types its end of input. A hang-up ends the
// command's session, every group a shell made in it, SIGTERM then SIGKILL
// after the grace, unless it is detached: a detached command's stream ends
// once it has started, and it runs on, kept for Output.
func (h *HooksImpl) Exec(ctx context.Context, stream *connect.BidiStream[hooksv1.ExecRequest, hooksv1.ExecResponse]) error {
	first, err := stream.Receive()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return h.exec(ctx, first.GetSpec(), stream.Receive, stream.Send)
}

// Run implements HooksService: Exec with the spec alone, for a caller with
// nothing to send after it. The command's stdin is empty, the same events
// come back, and a detached one's stream ends once it has started; the
// request ending is a hang-up, as Exec's is.
func (h *HooksImpl) Run(ctx context.Context, req *connect.Request[hooksv1.ExecSpec], stream *connect.ServerStream[hooksv1.ExecResponse]) error {
	return h.exec(ctx, req.Msg, func() (*hooksv1.ExecRequest, error) { return nil, io.EOF }, stream.Send)
}

// exec is Exec's and Run's command: spec run, what receive answers after it
// being stdin and resizes until io.EOF, and every event handed to send until
// it fails.
func (h *HooksImpl) exec(ctx context.Context, spec *hooksv1.ExecSpec, receive func() (*hooksv1.ExecRequest, error), send func(*hooksv1.ExecResponse) error) error {
	var err error
	if spec == nil || spec.Cmd == "" {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("the first message is the spec, and names cmd"))
	}

	id := make([]byte, 16)
	_, _ = rand.Read(id)
	rec := h.recordsFor(hex.EncodeToString(id))
	// A detached command's records outlive the stream: finish closes them.
	detached := false
	defer func() {
		if !detached {
			rec.close()
		}
	}()

	// The stream is sent to until it is let go: once a detached command has
	// started, or its caller has hung up. Records are kept either way.
	var sendMu sync.Mutex
	attached := true
	emit := func(ev *hooksv1.ExecResponse) {
		rec.write(ev)
		sendMu.Lock()
		defer sendMu.Unlock()
		if attached && send(ev) != nil {
			attached = false
		}
	}
	letGo := func() {
		sendMu.Lock()
		attached = false
		sendMu.Unlock()
	}
	exited := func(code int32, signal, message string) {
		ex := &hooksv1.ExecResponse_Exited{Code: code}
		if signal != "" {
			ex.Signal = &signal
		}
		if message != "" {
			ex.Message = &message
		}
		emit(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_Exited_{Exited: ex}})
	}
	emit(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_CmdId{CmdId: rec.id}})

	cmd := exec.Command(spec.Cmd, spec.Args...)
	cmd.Env = envutil.Environ()
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+spec.Env[k])
	}
	if spec.Cwd != nil {
		cmd.Dir = *spec.Cwd
		if info, err := os.Stat(cmd.Dir); err != nil || !info.IsDir() {
			exited(1, "", "Working directory does not exist: "+cmd.Dir)
			return nil
		}
	}

	// Output waits for the start to be sent, so the caller has the pid
	// first.
	startSent := make(chan struct{})
	var sentOnce sync.Once
	sent := func() { sentOnce.Do(func() { close(startSent) }) }
	defer sent()
	output := func(s hooksv1.Stream) io.Writer {
		return writerFunc(func(p []byte) (int, error) {
			<-startSent
			emit(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_Output_{Output: &hooksv1.ExecResponse_Output{Stream: s, Payload: slices.Clone(p)}}})
			return len(p), nil
		})
	}

	// Started on a terminal or on pipes: stdin is where the caller's goes,
	// and copied is closed once the output has all been read.
	var stdin io.WriteCloser
	var terminal *os.File
	copied := make(chan struct{})
	if spec.Tty != nil {
		term := spec.GetTerm()
		if term == "" {
			term = "xterm-256color"
		}
		cmd.Env = append(cmd.Env, "TERM="+term)
		terminal, err = pty.StartWithAttrs(cmd, size(spec.Tty), &syscall.SysProcAttr{Setsid: true, Setctty: true})
		if err == nil {
			stdin = terminal
			go func() {
				defer close(copied)
				_, _ = io.Copy(output(hooksv1.Stream_STREAM_STDOUT), terminal)
			}()
		}
	} else {
		cmd.Stdout, cmd.Stderr = output(hooksv1.Stream_STREAM_STDOUT), output(hooksv1.Stream_STREAM_STDERR)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = drain
		if stdin, err = cmd.StdinPipe(); err == nil {
			err = cmd.Start()
		}
		close(copied)
	}
	if err != nil {
		exited(startCode(err), "", err.Error())
		return nil
	}
	afterStart()
	emit(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_Started_{Started: &hooksv1.ExecResponse_Started{Pid: int64(cmd.Process.Pid), AtUnixMs: time.Now().UnixMilli()}}})
	sent()

	// Whatever the caller sends now, until it closes its side or goes.
	hungUp := make(chan struct{})
	if spec.Detached {
		if terminal == nil {
			_ = stdin.Close()
		}
		letGo()
	} else {
		go func() {
			defer close(hungUp)
			for {
				msg, err := receive()
				if errors.Is(err, io.EOF) {
					// The end of input: a terminal's is its EOF character.
					if terminal == nil {
						_ = stdin.Close()
					} else {
						_, _ = terminal.Write([]byte{4})
					}
					<-ctx.Done()
					return
				}
				if err != nil {
					return
				}
				switch {
				case msg.GetResize() != nil && terminal != nil:
					_ = pty.Setsize(terminal, size(msg.GetResize()))
				case msg.GetStdin() != nil:
					_, _ = stdin.Write(msg.GetStdin())
				}
			}
		}()
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if spec.Detached {
		// The stream ends here; the command runs on, kept for Output.
		detached = true
		go h.finish(cmd, done, terminal, copied, exited, rec)
		return nil
	}
	// Hung up is the request ending, or its stream breaking: watched here
	// too, since the loop above can be held in a write to a full stdin.
	select {
	case err := <-done:
		h.end(cmd, err, terminal, copied, exited)
		return nil
	case <-hungUp:
	case <-ctx.Done():
	}
	// Hung up: the command's session is ended, every group a shell made in
	// it, and its end still kept.
	letGo()
	_ = procutil.SignalSession(cmd.Process, syscall.SIGTERM)
	select {
	case err := <-done:
		h.end(cmd, err, terminal, copied, exited)
	case <-time.After(h.grace):
		_ = procutil.SignalSession(cmd.Process, syscall.SIGKILL)
		h.end(cmd, <-done, terminal, copied, exited)
	}
	return ctx.Err()
}

// finish is end for a detached command, which records alone hear of.
func (h *HooksImpl) finish(cmd *exec.Cmd, done chan error, terminal *os.File, copied chan struct{}, exited func(int32, string, string), rec *records) {
	h.end(cmd, <-done, terminal, copied, exited)
	rec.close()
}

// end says how cmd exited, once its output has been read: a terminal's for
// at most drain after the exit, then closed on whatever still holds it.
func (h *HooksImpl) end(cmd *exec.Cmd, err error, terminal *os.File, copied chan struct{}, exited func(int32, string, string)) {
	if terminal != nil {
		select {
		case <-copied:
		case <-time.After(drain):
		}
		_ = terminal.Close()
		<-copied
	}
	if cmd.ProcessState == nil {
		exited(1, "", fmt.Sprint(err))
		return
	}
	code, signal := status(cmd.ProcessState)
	exited(code, signal, "")
}

// status is how a process ended, as a shell says it: its code, or 128 plus
// the signal that ended it, with the signal's name.
func status(state *os.ProcessState) (int32, string) {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return int32(128 + int(ws.Signal())), unix.SignalName(ws.Signal())
	}
	return int32(state.ExitCode()), ""
}

// startCode is a shell's status for a command that would not start: 127
// for one not found, 126 for one it may not run, 1 otherwise.
func startCode(err error) int32 {
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return 127
	case errors.Is(err, fs.ErrPermission):
		return 126
	}
	return 1
}

// size is s as the terminal takes it, 24 by 80 when unset.
func size(s *hooksv1.Size) *pty.Winsize {
	if s == nil || s.Rows == 0 || s.Cols == 0 {
		return &pty.Winsize{Rows: 24, Cols: 80}
	}
	return &pty.Winsize{Rows: uint16(s.Rows), Cols: uint16(s.Cols)}
}

// writerFunc is a func as an io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
