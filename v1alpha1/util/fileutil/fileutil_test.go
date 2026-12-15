// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package fileutil

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestWriteAtomic pins a file put in place: a file already there replaced,
// missing parents made with the directory mode, the file's mode applied, and
// no temporary file left beside it.
func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "probe.sh")
	if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]fs.FileMode{old: 0o600, filepath.Join(dir, "a", "b", "run.sh"): 0o755} {
		if err := WriteAtomic(path, []byte("new "+path), mode, 0o700); err != nil {
			t.Fatalf("WriteAtomic(%s) = %v", path, err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, []byte("new "+path)) {
			t.Errorf("%s holds %q, %v", path, got, err)
		}
		if info, err := os.Stat(path); runtime.GOOS != "windows" && (err != nil || info.Mode().Perm() != mode) {
			t.Errorf("%s mode %v, %v; want %v", path, info.Mode().Perm(), err, mode)
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "a")); err == nil && runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("made directory mode %v, want 0700", info.Mode().Perm())
	}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, _ error) error {
		if strings.Contains(d.Name(), ".tunneld-") {
			t.Errorf("a temporary file was left: %s", path)
		}
		return nil
	})
}
