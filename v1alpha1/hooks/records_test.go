// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build unix

package hooks

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
)

// output is Output of id from cursor, waiting up to timeoutMs, over
// HTTP/1.1.
func output(t *testing.T, s served, id string, cursor *string, timeoutMs uint32) *hooksv1.OutputResponse {
	t.Helper()
	res, err := s.h1.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: id, Cursor: cursor, TimeoutMs: &timeoutMs}))
	if err != nil {
		t.Fatalf("Output(%s): %v", id, err)
	}
	return res.Msg
}

// TestRecords pins how a command's output is kept: in pieces of at most the
// chunk, until the limit, then one record saying the rest is dropped; the
// stream itself whole; the exit always kept; and Output reading them back
// from a cursor, by stream, with the exit code, and saying what was dropped.
func TestRecords(t *testing.T) {
	recordChunk, recordLimit = 4, 10
	t.Cleanup(func() { recordChunk, recordLimit = 48<<10, 16<<20 })
	s := serve(t)

	r := run(t, s, &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "printf 0123456789abcdefghij; exit 2"}})
	if r.stdout != "0123456789abcdefghij" {
		t.Errorf("the stream = %q, want it whole", r.stdout)
	}
	all := output(t, s, r.id, nil, 0)
	if string(all.Text) != "0123456789" || !all.Dropped || all.ExitCode == nil || *all.ExitCode != 2 {
		t.Errorf("Output = %+v, want the first 10 bytes kept, dropped, exit 2", all)
	}
	for _, line := range strings.Split(strings.TrimSpace(s.logged.String()), "\n") {
		if !strings.HasPrefix(line, `{"tunneld.exec":`) {
			t.Errorf("logged line %q is not a record", line)
		}
		if strings.Count(line, `"payload"`) == 1 && len(line) > 200 {
			t.Errorf("record %q is longer than a 4-byte piece", line)
		}
	}

	r = run(t, s, &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "echo a; echo b >&2"}})
	first := output(t, s, r.id, nil, 0)
	again := output(t, s, r.id, &first.Cursor, 0)
	if len(again.Text) != 0 || again.Cursor != first.Cursor || again.ExitCode == nil {
		t.Errorf("Output from the end = %+v, want nothing new, the same cursor, the exit", again)
	}
	errOnly, _ := s.h1.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: r.id, Stream: hooksv1.Stream_STREAM_STDERR}))
	if !bytes.Equal(errOnly.Msg.Text, []byte("b\n")) {
		t.Errorf("Output of stderr = %q, want b", errOnly.Msg.Text)
	}

	for id, want := range map[string]connect.Code{"../../etc/passwd": connect.CodeInvalidArgument, "zz": connect.CodeInvalidArgument, strings.Repeat("0", 32): connect.CodeNotFound} {
		if _, err := s.h1.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: id})); connect.CodeOf(err) != want {
			t.Errorf("Output(%q) = %v, want %v", id, err, want)
		}
	}
	bad := "x"
	if _, err := s.h1.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: r.id, Cursor: &bad})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("Output with a bad cursor = %v, want InvalidArgument", err)
	}
}

// TestDropped pins dropped: set only when output was cut, not for output
// that ends exactly at the limit, and kept for a reader whose cursor is past
// the cut.
func TestDropped(t *testing.T) {
	recordChunk, recordLimit = 4, 10
	t.Cleanup(func() { recordChunk, recordLimit = 48<<10, 16<<20 })
	s := serve(t)
	if r := run(t, s, &hooksv1.ExecSpec{Cmd: "printf", Args: []string{"0123456789"}}); output(t, s, r.id, nil, 0).Dropped {
		t.Error("output of exactly the limit says dropped")
	}
	r := run(t, s, &hooksv1.ExecSpec{Cmd: "printf", Args: []string{"0123456789abc"}})
	first := output(t, s, r.id, nil, 0)
	if !first.Dropped {
		t.Error("output past the limit is not dropped")
	}
	if again := output(t, s, r.id, &first.Cursor, 0); !again.Dropped {
		t.Error("a reader past the cut no longer hears it was dropped")
	}
}

// TestOutputWithNoRunDirectory pins Output on a machine that keeps nothing:
// refused as such, never a path relative to wherever tunneld runs.
func TestOutputWithNoRunDirectory(t *testing.T) {
	s := serve(t, WithDir(""))
	r := run(t, s, &hooksv1.ExecSpec{Cmd: "true"})
	if _, err := s.h1.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: r.id})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("Output with no run directory = %v, want FailedPrecondition", err)
	}
}

// TestOutputReadsOnFromItsCursor pins that a read from a cursor starts where
// the last stopped and reads nothing before it: what came before, however
// long its lines, is never read again.
func TestOutputReadsOnFromItsCursor(t *testing.T) {
	s := serve(t)
	r := run(t, s, &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "echo one"}})
	first := output(t, s, r.id, nil, 0)
	path := filepath.Join(s.dir, "exec", r.id+".jsonl")
	body, _ := os.ReadFile(path)
	// A line no scanner would take, put before the cursor.
	junk := strings.Repeat("x", 1<<20) + "\n"
	if err := os.WriteFile(path, append([]byte(junk), body...), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := strconv.Itoa(mustAtoi(t, first.Cursor) + len(junk))
	if again, err := s.h1.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: r.id, Cursor: &moved})); err != nil || len(again.Msg.Text) != 0 || again.Msg.ExitCode == nil {
		t.Errorf("Output from past a line it cannot read = %v, %v; want nothing new and the exit", again, err)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("%q is not a number", s)
	}
	return n
}
