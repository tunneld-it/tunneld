// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package hooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// recordKey is what each record's line is keyed by, so a reader can pick
// tunneld's out of a log that holds others.
const recordKey = "tunneld.exec"

// How a command's output is kept: in pieces of at most recordChunk, a line
// under CloudWatch's size for an event once in base64, and no more than
// recordLimit of stdout and stderr together, since the log is billed by the
// GB. The exit is always kept.
var (
	recordChunk = 48 << 10
	recordLimit = 16 << 20
)

// records is one command's ExecRecords, written as they happen to the run
// directory's exec/<cmd_id>.jsonl and to the hooks' log stream, stderr, a
// line each.
type records struct {
	h    *HooksImpl
	id   string
	file *os.File

	mu   sync.Mutex
	seq  uint64
	kept int
	// full is output kept up to the limit exactly, and dropped output cut.
	full, dropped bool
}

// recordsFor is cmd_id's records. A file that cannot be made is said and
// gone without: losing it must not stop the command.
func (h *HooksImpl) recordsFor(id string) *records {
	r := &records{h: h, id: id}
	if h.dir == "" {
		return r
	}
	dir := filepath.Join(h.dir, "exec")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.log.Warn("exec output not kept", "cmd_id", id, "error", err)
		return r
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		h.log.Warn("exec output not kept", "cmd_id", id, "error", err)
		return r
	}
	r.file = f
	return r
}

// write keeps ev: output in pieces, up to the limit, then, once output
// past it is cut, one record saying so; anything else as it is.
func (r *records) write(ev *hooksv1.ExecResponse) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := ev.GetOutput()
	if out == nil {
		r.line(ev, false)
		return
	}
	cut := func() {
		r.dropped = true
		r.line(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_Output_{Output: &hooksv1.ExecResponse_Output{Stream: out.Stream}}}, true)
	}
	switch {
	case r.dropped || len(out.Payload) == 0:
		return
	case r.full:
		cut()
		return
	}
	for p := out.Payload; len(p) > 0; {
		n := min(len(p), recordChunk, recordLimit-r.kept)
		r.line(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_Output_{Output: &hooksv1.ExecResponse_Output{Stream: out.Stream, Payload: p[:n]}}}, false)
		r.kept += n
		p = p[n:]
		if r.kept >= recordLimit {
			if len(p) > 0 {
				cut()
			} else {
				r.full = true
			}
			return
		}
	}
}

// line writes one record. Called with mu held.
func (r *records) line(ev *hooksv1.ExecResponse, dropped bool) {
	body, err := protojson.Marshal(&hooksv1.ExecRecord{CmdId: r.id, Seq: r.seq, Event: ev, Dropped: dropped})
	if err != nil {
		r.h.log.Warn("exec record not written", "cmd_id", r.id, "error", err)
		return
	}
	r.seq++
	line := append(append([]byte(`{"`+recordKey+`":`), body...), "}\n"...)
	if r.file != nil {
		_, _ = r.file.Write(line)
	}
	r.h.outMu.Lock()
	_, _ = r.h.out.Write(line)
	r.h.outMu.Unlock()
}

// close ends the file, its records on disk.
func (r *records) close() {
	if r.file != nil {
		_ = r.file.Sync()
		_ = r.file.Close()
	}
}

// outputWait bounds how long Output waits, and outputEvery how often it
// looks again while it does; outputTail is how much of a file's end is read
// for its exit and a cut, which are its last records.
var (
	outputWait  = 25 * time.Second
	outputEvery = 100 * time.Millisecond
	outputTail  = int64(4 * recordChunk)
)

// Output implements HooksService: the command's kept output from cursor on,
// both streams or the one asked for, with the cursor to read on from, its
// exit code once it has one, and whether any was dropped. The cursor is
// where in the command's file the last read stopped, so a read from one
// reads only what follows it. With timeout_ms and nothing new yet, it waits
// that long, at most outputWait, for more or the exit.
func (h *HooksImpl) Output(ctx context.Context, req *connect.Request[hooksv1.OutputRequest]) (*connect.Response[hooksv1.OutputResponse], error) {
	in := req.Msg
	if h.dir == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("this machine keeps no command output: it has no run directory"))
	}
	if b, err := hex.DecodeString(in.CmdId); err != nil || len(b) != 16 {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%q is not a command's id", in.CmdId))
	}
	var from int64
	if in.Cursor != nil {
		n, err := strconv.ParseInt(*in.Cursor, 10, 64)
		if err != nil || n < 0 {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%q is not a cursor", *in.Cursor))
		}
		from = n
	}
	wait := time.Duration(in.GetTimeoutMs()) * time.Millisecond
	deadline := time.Now().Add(min(wait, outputWait))
	path := filepath.Join(h.dir, "exec", in.CmdId+".jsonl")
	for {
		out, fresh, err := read(path, from, in.Stream)
		if errors.Is(err, os.ErrNotExist) {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no command %s", in.CmdId))
		}
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		if fresh || out.ExitCode != nil || !time.Now().Before(deadline) {
			return connect.NewResponse(out), nil
		}
		select {
		case <-ctx.Done():
			return connect.NewResponse(out), nil
		case <-time.After(outputEvery):
		}
	}
}

// read is the records at path from byte from on: the output of stream, or
// of both when unspecified, the cursor after the last whole record, and
// whether any of that output is new; then, from the file's end, its exit
// code and whether output was cut, whatever the cursor. A last line not yet
// ended is left for the next read.
func read(path string, from int64, stream hooksv1.Stream) (*hooksv1.OutputResponse, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	from = min(from, info.Size())
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, false, err
	}
	out := &hooksv1.OutputResponse{}
	var text bytes.Buffer
	fresh := false
	at := from
	lines := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			break
		}
		at += int64(len(line))
		rec, ok := record(line)
		if !ok {
			continue
		}
		if o := rec.Event.GetOutput(); o != nil && (stream == hooksv1.Stream_STREAM_UNSPECIFIED || o.Stream == stream) {
			text.Write(o.Payload)
			fresh = fresh || len(o.Payload) > 0
		}
		out.Dropped = out.Dropped || rec.Dropped
		if ex := rec.Event.GetExited(); ex != nil {
			out.ExitCode, fresh = &ex.Code, true
		}
	}
	out.Text, out.Cursor = text.Bytes(), strconv.FormatInt(at, 10)

	// The exit and a cut are the last records, so the end of the file has
	// them, read before the cursor or not.
	start := max(0, info.Size()-outputTail)
	tail := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(tail, start); err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	for _, line := range bytes.Split(tail, []byte("\n")) {
		if rec, ok := record(line); ok {
			out.Dropped = out.Dropped || rec.Dropped
			if ex := rec.Event.GetExited(); ex != nil {
				out.ExitCode = &ex.Code
			}
		}
	}
	return out, fresh, nil
}

// record is the ExecRecord on line, and whether it holds one.
func record(line []byte) (*hooksv1.ExecRecord, bool) {
	body, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte(`{"`+recordKey+`":`))
	if !ok || !bytes.HasSuffix(body, []byte("}")) {
		return nil, false
	}
	var rec hooksv1.ExecRecord
	if protojson.Unmarshal(body[:len(body)-1], &rec) != nil {
		return nil, false
	}
	return &rec, true
}
