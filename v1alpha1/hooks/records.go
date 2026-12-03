package hooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunnel-pizza/tunneld/gen/tunneld/hooks/v1"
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
// directory's exec/<cmd_id>.jsonl and to the hooks' stdout, a line each.
type records struct {
	h    *HooksImpl
	id   string
	file *os.File

	mu      sync.Mutex
	seq     uint64
	kept    int
	dropped bool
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

// write keeps ev: output in pieces, until the limit, then one record saying
// the rest is dropped; anything else as it is.
func (r *records) write(ev *hooksv1.ExecResponse) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := ev.GetOutput()
	if out == nil {
		r.line(ev, false)
		return
	}
	if r.dropped {
		return
	}
	for p := out.Payload; len(p) > 0; {
		n := min(len(p), recordChunk, recordLimit-r.kept)
		r.line(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_Output_{Output: &hooksv1.ExecResponse_Output{Stream: out.Stream, Payload: p[:n]}}}, false)
		r.kept += n
		p = p[n:]
		if r.kept >= recordLimit {
			r.dropped = true
			r.line(&hooksv1.ExecResponse{Event: &hooksv1.ExecResponse_Output_{Output: &hooksv1.ExecResponse_Output{Stream: out.Stream}}}, true)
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
// looks again while it does.
var (
	outputWait  = 25 * time.Second
	outputEvery = 100 * time.Millisecond
)

// Output implements HooksService: the command's kept output from cursor on,
// both streams or the one asked for, with the cursor to read on from, its
// exit code once it has one, and whether any was dropped. With timeout_ms and
// nothing new yet, it waits that long, at most outputWait, for more or the
// exit.
func (h *HooksImpl) Output(ctx context.Context, req *connect.Request[hooksv1.OutputRequest]) (*connect.Response[hooksv1.OutputResponse], error) {
	in := req.Msg
	if b, err := hex.DecodeString(in.CmdId); err != nil || len(b) != 16 {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%q is not a command's id", in.CmdId))
	}
	var from uint64
	if in.Cursor != nil {
		n, err := strconv.ParseUint(*in.Cursor, 10, 64)
		if err != nil {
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

// read is the records at path from seq from on: the output of stream, or of
// both when unspecified, the cursor after the last record, the exit code if
// the file has one, whether any output was dropped, and whether any of that
// output, or the exit, is past from. A last line not yet ended is left for
// the next read.
func read(path string, from uint64, stream hooksv1.Stream) (*hooksv1.OutputResponse, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	out := &hooksv1.OutputResponse{Cursor: strconv.FormatUint(from, 10)}
	var text bytes.Buffer
	fresh := false
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), 4*recordChunk)
	for scanner.Scan() {
		line := scanner.Bytes()
		body, ok := bytes.CutPrefix(line, []byte(`{"`+recordKey+`":`))
		if !ok || !bytes.HasSuffix(body, []byte("}")) {
			continue
		}
		var rec hooksv1.ExecRecord
		if protojson.Unmarshal(body[:len(body)-1], &rec) != nil {
			continue
		}
		ex := rec.Event.GetExited()
		if ex != nil {
			code := ex.Code
			out.ExitCode = &code
		}
		if rec.Seq < from {
			continue
		}
		out.Cursor = strconv.FormatUint(rec.Seq+1, 10)
		out.Dropped = out.Dropped || rec.Dropped
		if o := rec.Event.GetOutput(); o != nil && (stream == hooksv1.Stream_STREAM_UNSPECIFIED || o.Stream == stream) {
			text.Write(o.Payload)
			fresh = fresh || len(o.Payload) > 0
		}
		fresh = fresh || ex != nil
	}
	out.Text = text.Bytes()
	return out, fresh, scanner.Err()
}
