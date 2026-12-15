// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build unix

package pid

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestHandedOff pins the run's side, as New reads it: named by its parent,
// it is handed off, the name taken out of the environment, and Orphaned ends
// once that parent is gone; a name that is not its parent's, or none, is no
// hand-off, and Orphaned is ctx as it is.
func TestHandedOff(t *testing.T) {
	for name, value := range map[string]string{"none": "", "not its parent": "1", "not a pid": "x"} {
		t.Setenv(handoffEnv, value)
		p := New(WithDir(""))
		if ctx := context.Background(); p.HandedOff() || p.Orphaned(ctx) != ctx {
			t.Errorf("%s: handed off, want not", name)
		}
	}

	t.Setenv(handoffEnv, strconv.Itoa(os.Getppid()))
	p := New(WithDir(""))
	ok, ctx := p.HandedOff(), p.Orphaned(t.Context())
	if !ok || ctx.Err() != nil || os.Getenv(handoffEnv) != "" {
		t.Errorf("named by its parent = %v, %v, env %q; want handed off, going, the name gone", ok, ctx.Err(), os.Getenv(handoffEnv))
	}

	// A helper whose parent, a shell, exits as soon as it has started it.
	out := filepath.Join(t.TempDir(), "out")
	sh := exec.Command("sh", "-c", `TUNNELD_HANDOFF_PID=$$ "$0" -test.run='^TestHelper$' & sleep 0.5; exit 0`, os.Args[0])
	sh.Env = append(os.Environ(), helper+"=handed", "OUT="+out)
	if err := sh.Run(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(out); string(b) == "ended" {
			return
		}
	}
	t.Error("the handed-off run never ended after its parent went")
}
