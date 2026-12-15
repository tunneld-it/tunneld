// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package fileutil puts files in place for a process that will run or read
// them.
package fileutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// WriteAtomic puts data at path with mode through a temporary file beside
// it and a rename, so nothing ever reads it half written; a file already
// there is replaced. Missing parents are made with dirMode.
func WriteAtomic(path string, data []byte, mode, dirMode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tunneld-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Chmod(mode), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
