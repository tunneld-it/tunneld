// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package pid

import (
	"context"
	"os"
	"strconv"
	"time"
)

// handoffEnv names, to the run Handoff starts, the process that started it
// and is now the command it handed off to.
const handoffEnv = "TUNNELD_HANDOFF_PID"

// orphanedEvery is how often a handed-off run looks for its parent.
var orphanedEvery = time.Second

// handedFrom is the process handoffEnv names when it is this one's parent,
// the command a hand-off left this run behind for, or 0. It takes handoffEnv
// out of the environment, so no program an origin starts inherits it.
func handedFrom() int {
	// Only the process that named itself, still this one's parent: PID 1 in
	// a container, which nothing outlives anyway.
	from, err := strconv.Atoi(os.Getenv(handoffEnv))
	os.Unsetenv(handoffEnv)
	if err != nil || from != os.Getppid() {
		return 0
	}
	return from
}

// HandedOff implements Pid.
func (p *PidImpl) HandedOff() bool { return p.handedFrom != 0 }

// Orphaned implements Pid: ctx, ended once the command a hand-off left this
// run behind for is gone, as a run left behind by a command that exited
// outside a container would otherwise go on alone; ctx as it is for any
// other run.
func (p *PidImpl) Orphaned(ctx context.Context) context.Context {
	from := p.handedFrom
	if from == 0 {
		return ctx
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		t := time.NewTicker(orphanedEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if os.Getppid() != from {
					return
				}
			}
		}
	}()
	return ctx
}
