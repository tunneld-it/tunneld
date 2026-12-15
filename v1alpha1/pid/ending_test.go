// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package pid

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestEnding pins a process's last line: on stderr always, none when empty;
// for PID 1 on the console too unless the console is stderr, and the exit held
// lastWait, a quiet one included.
func TestEnding(t *testing.T) {
	for name, tc := range map[string]struct {
		init, consoleIsStderr bool
		line                  string
		stderr, console       string
		held                  bool
	}{
		"not PID 1":        {false, false, "tunneld: boom", "tunneld: boom\n", "", false},
		"PID 1":            {true, false, "tunneld: boom", "tunneld: boom\n", "tunneld: boom\n", true},
		"PID 1, one file":  {true, true, "tunneld: boom", "tunneld: boom\n", "tunneld: boom\n", true},
		"PID 1, quiet":     {true, false, "", "", "", true},
		"not PID 1, quiet": {false, false, "", "", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stderr, err := os.Create(filepath.Join(dir, "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stderr.Close() })
			path := filepath.Join(dir, "console")
			if tc.consoleIsStderr {
				path = stderr.Name()
			} else if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			wasInit, wasConsole, wasWait := isInit, console, lastWait
			t.Cleanup(func() { isInit, console, lastWait = wasInit, wasConsole, wasWait })
			isInit, console, lastWait = func() bool { return tc.init }, path, 300*time.Millisecond

			start := time.Now()
			Ending(stderr, tc.line)
			took := time.Since(start)

			got, _ := os.ReadFile(stderr.Name())
			if string(got) != tc.stderr {
				t.Errorf("stderr = %q, want %q", got, tc.stderr)
			}
			if !tc.consoleIsStderr {
				if got, _ := os.ReadFile(path); string(got) != tc.console {
					t.Errorf("console = %q, want %q", got, tc.console)
				}
			}
			if held := took >= lastWait; held != tc.held {
				t.Errorf("held %v, want held %v", took, tc.held)
			}
		})
	}
}
