// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package hooks

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
)

func u64(n uint64) *uint64 { return &n }
func u32(n uint32) *uint32 { return &n }

// TestReadFile pins reading a file: all of it, or the range asked for, cut
// at its end; an offset at the end empty, one past it OUT_OF_RANGE; a path
// not there NOT_FOUND, a directory FAILED_PRECONDITION, an empty path
// INVALID_ARGUMENT, and more than maxRead at once RESOURCE_EXHAUSTED.
func TestReadFile(t *testing.T) {
	s := serve(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(in *hooksv1.ReadFileRequest) (string, error) {
		res, err := s.h1.ReadFile(t.Context(), connect.NewRequest(in))
		if err != nil {
			return "", err
		}
		return string(res.Msg.Content), nil
	}
	for name, tc := range map[string]struct {
		in   *hooksv1.ReadFileRequest
		want string
	}{
		"all of it":       {&hooksv1.ReadFileRequest{Path: path}, "0123456789"},
		"a range":         {&hooksv1.ReadFileRequest{Path: path, Offset: u64(2), Length: u64(3)}, "234"},
		"from an offset":  {&hooksv1.ReadFileRequest{Path: path, Offset: u64(7)}, "789"},
		"past the end":    {&hooksv1.ReadFileRequest{Path: path, Offset: u64(8), Length: u64(10)}, "89"},
		"at the very end": {&hooksv1.ReadFileRequest{Path: path, Offset: u64(10)}, ""},
	} {
		if got, err := read(tc.in); err != nil || got != tc.want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		in   *hooksv1.ReadFileRequest
		want connect.Code
	}{
		"an offset past the end": {&hooksv1.ReadFileRequest{Path: path, Offset: u64(11)}, connect.CodeOutOfRange},
		"no such file":           {&hooksv1.ReadFileRequest{Path: filepath.Join(dir, "nope")}, connect.CodeNotFound},
		"a directory":            {&hooksv1.ReadFileRequest{Path: dir}, connect.CodeFailedPrecondition},
		"no path":                {&hooksv1.ReadFileRequest{}, connect.CodeInvalidArgument},
	} {
		if _, err := read(tc.in); connect.CodeOf(err) != tc.want {
			t.Errorf("%s = %v, want %v", name, err, tc.want)
		}
	}
	maxRead = 4
	t.Cleanup(func() { maxRead = 64 << 20 })
	if _, err := read(&hooksv1.ReadFileRequest{Path: path}); connect.CodeOf(err) != connect.CodeResourceExhausted || !strings.Contains(err.Error(), "ranges") {
		t.Errorf("more than maxRead = %v, want RESOURCE_EXHAUSTED saying to read in ranges", err)
	}
	if got, err := read(&hooksv1.ReadFileRequest{Path: path, Length: u64(4)}); err != nil || got != "0123" {
		t.Errorf("a range within maxRead = %q, %v", got, err)
	}
}

// TestWriteFile pins writing a file: whole, with its missing parents made;
// 0644 when new and no mode is given, its own kept when it was already
// there, the mode given applied; a relative path from tunneld's working
// directory; the answer its absolute path and the permissions it ended
// with; a directory in the way, a mode past 0777 and an empty path refused.
func TestWriteFile(t *testing.T) {
	s := serve(t)
	dir := t.TempDir()
	write := func(in *hooksv1.WriteFileRequest) (*hooksv1.WriteFileResponse, error) {
		res, err := s.h1.WriteFile(t.Context(), connect.NewRequest(in))
		if err != nil {
			return nil, err
		}
		return res.Msg, nil
	}
	posix := runtime.GOOS != "windows"

	path := filepath.Join(dir, "a", "b", "new.txt")
	res, err := write(&hooksv1.WriteFileRequest{Path: path, Content: []byte("hello")})
	if got, _ := os.ReadFile(path); err != nil || string(got) != "hello" || res.Path != path {
		t.Fatalf("a new file = %+v, %v, holding %q; want hello at %s", res, err, got, path)
	}
	if posix && res.Mode != 0o644 {
		t.Errorf("a new file's mode = %#o, want 0644", res.Mode)
	}
	if info, _ := os.Stat(filepath.Join(dir, "a")); posix && info.Mode().Perm() != 0o755 {
		t.Errorf("a made parent's mode = %v, want 0755", info.Mode().Perm())
	}

	if posix {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if res, err := write(&hooksv1.WriteFileRequest{Path: path, Content: []byte("again")}); err != nil || res.Mode != 0o600 {
			t.Errorf("rewriting a 0600 file with no mode = %+v, %v; want it kept 0600", res, err)
		}
		if res, err := write(&hooksv1.WriteFileRequest{Path: path, Content: []byte("x"), Mode: u32(0o755)}); err != nil || res.Mode != 0o755 {
			t.Errorf("with mode 0755 = %+v, %v; want 0755", res, err)
		}
	}

	t.Chdir(dir)
	if res, err := write(&hooksv1.WriteFileRequest{Path: "rel.txt", Content: []byte("r")}); err != nil || res.Path != filepath.Join(dir, "rel.txt") {
		t.Errorf("a relative path = %+v, %v; want it written under the working directory, answered absolute", res, err)
	}

	for name, tc := range map[string]struct {
		in   *hooksv1.WriteFileRequest
		want connect.Code
	}{
		"a directory in the way": {&hooksv1.WriteFileRequest{Path: dir}, connect.CodeFailedPrecondition},
		"a mode past 0777":       {&hooksv1.WriteFileRequest{Path: filepath.Join(dir, "m"), Mode: u32(0o4755)}, connect.CodeInvalidArgument},
		"no path":                {&hooksv1.WriteFileRequest{}, connect.CodeInvalidArgument},
	} {
		if _, err := write(tc.in); connect.CodeOf(err) != tc.want {
			t.Errorf("%s = %v, want %v", name, err, tc.want)
		}
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
		if strings.Contains(d.Name(), ".tunneld-") {
			t.Errorf("a temporary file was left: %s", p)
		}
		return nil
	})
}

// TestMkDir pins making a directory: its missing parents made, 0755 when no
// mode is given, the mode given set even on one already there; the answer
// its absolute path and the permissions it ended with; a file in the way
// refused.
func TestMkDir(t *testing.T) {
	s := serve(t)
	dir := t.TempDir()
	mkdir := func(in *hooksv1.MkDirRequest) (*hooksv1.MkDirResponse, error) {
		res, err := s.h1.MkDir(t.Context(), connect.NewRequest(in))
		if err != nil {
			return nil, err
		}
		return res.Msg, nil
	}
	posix := runtime.GOOS != "windows"

	path := filepath.Join(dir, "x", "y", "z")
	res, err := mkdir(&hooksv1.MkDirRequest{Path: path})
	if info, statErr := os.Stat(path); err != nil || statErr != nil || !info.IsDir() || res.Path != path {
		t.Fatalf("a nested directory = %+v, %v; want it made at %s", res, err, path)
	}
	if posix && res.Mode != 0o755 {
		t.Errorf("its mode = %#o, want 0755", res.Mode)
	}
	if posix {
		if res, err := mkdir(&hooksv1.MkDirRequest{Path: path, Mode: u32(0o700)}); err != nil || res.Mode != 0o700 {
			t.Errorf("one already there, with mode 0700 = %+v, %v; want it set 0700", res, err)
		}
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mkdir(&hooksv1.MkDirRequest{Path: file}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("a file in the way = %v, want FAILED_PRECONDITION", err)
	}
	if _, err := mkdir(&hooksv1.MkDirRequest{}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("no path = %v, want INVALID_ARGUMENT", err)
	}
}
