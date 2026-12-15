// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package hooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/util/fileutil"
)

// maxRead bounds what one ReadFile answers: a larger file is read in ranges.
var maxRead = int64(64 << 20)

// ReadFile implements HooksService: path's bytes, from offset, length of
// them, all of it when neither is given; NOT_FOUND for a path that isn't
// there, OUT_OF_RANGE for an offset past its end, FAILED_PRECONDITION for a
// directory, and RESOURCE_EXHAUSTED for more than maxRead at once.
func (h *HooksImpl) ReadFile(_ context.Context, req *connect.Request[hooksv1.ReadFileRequest]) (*connect.Response[hooksv1.ReadFileResponse], error) {
	in := req.Msg
	if in.Path == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("path is empty"))
	}
	f, err := os.Open(in.Path)
	if err != nil {
		return nil, fileError(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fileError(err)
	}
	if info.IsDir() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s is a directory", in.Path))
	}
	size, off := info.Size(), int64(in.GetOffset())
	if off > size {
		return nil, connect.NewError(connect.CodeOutOfRange, fmt.Errorf("offset %d is past the end of %s, %d bytes", off, in.Path, size))
	}
	n := size - off
	if in.Length != nil {
		n = min(n, int64(*in.Length))
	}
	if n > maxRead {
		return nil, connect.NewError(connect.CodeResourceExhausted, fmt.Errorf("%d bytes is more than %d at once: read it in ranges", n, maxRead))
	}
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fileError(err)
	}
	return connect.NewResponse(&hooksv1.ReadFileResponse{Content: buf[:got]}), nil
}

// WriteFile implements HooksService: content put at path whole, through a
// temporary file and a rename, so nothing reads it half written; missing
// parents made 0755. Its permissions are mode when given, a file already
// there keeps its own, and a new one is 0644. It answers the absolute path
// and the permissions the file ended with.
func (h *HooksImpl) WriteFile(_ context.Context, req *connect.Request[hooksv1.WriteFileRequest]) (*connect.Response[hooksv1.WriteFileResponse], error) {
	in := req.Msg
	path, err := absolute(in.Path)
	if err != nil {
		return nil, err
	}
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s is a directory", path))
		}
		mode = info.Mode().Perm()
	}
	if in.Mode != nil {
		if mode, err = permissions(*in.Mode); err != nil {
			return nil, err
		}
	}
	if err := fileutil.WriteAtomic(path, in.Content, mode, 0o755); err != nil {
		return nil, fileError(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fileError(err)
	}
	return connect.NewResponse(&hooksv1.WriteFileResponse{Path: path, Mode: uint32(info.Mode().Perm())}), nil
}

// MkDir implements HooksService: a directory at path, its missing parents
// made, 0755 or mode when given, which a directory already there is set to
// as well. It answers the absolute path and the permissions it ended with.
func (h *HooksImpl) MkDir(_ context.Context, req *connect.Request[hooksv1.MkDirRequest]) (*connect.Response[hooksv1.MkDirResponse], error) {
	in := req.Msg
	path, err := absolute(in.Path)
	if err != nil {
		return nil, err
	}
	// A file in the way is said here: Windows reports it as a path not
	// found.
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s is a file", path))
	}
	mode := fs.FileMode(0o755)
	if in.Mode != nil {
		if mode, err = permissions(*in.Mode); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(path, mode); err != nil {
		return nil, fileError(err)
	}
	// MkdirAll leaves a directory already there as it was, and the umask
	// takes from a new one: a mode asked for is set either way.
	if in.Mode != nil {
		if err := os.Chmod(path, mode); err != nil {
			return nil, fileError(err)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fileError(err)
	}
	return connect.NewResponse(&hooksv1.MkDirResponse{Path: path, Mode: uint32(info.Mode().Perm())}), nil
}

// absolute is path from where a command starts, tunneld's own working
// directory, refused when empty.
func absolute(path string) (string, error) {
	if path == "" {
		return "", connect.NewError(connect.CodeInvalidArgument, errors.New("path is empty"))
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", connect.NewError(connect.CodeInternal, err)
	}
	return abs, nil
}

// permissions is mode as a file's permissions, refused past 0777.
func permissions(mode uint32) (fs.FileMode, error) {
	if mode > 0o777 {
		return 0, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("mode %#o is not permissions, 0000 to 0777", mode))
	}
	return fs.FileMode(mode), nil
}

// fileError is err as the code a caller can act on: a path not there, one
// it may not reach, one in the way, or anything else as it is.
func fileError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, fs.ErrPermission):
		return connect.NewError(connect.CodePermissionDenied, err)
	case errors.Is(err, fs.ErrExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return connect.NewError(connect.CodeInternal, err)
}
