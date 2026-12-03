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

// HandedOff is ctx for a run Handoff started, ended once the process it was
// handed off from is gone, as a run left behind by a command that exited
// outside a container would otherwise go on alone, and true; ctx as it is
// for any other run, and false. It reads handoffEnv once and takes it out of the environment,
// so no program an origin starts inherits it.
func HandedOff(ctx context.Context) (context.Context, bool) {
	// Only the process that named itself, still this one's parent: PID 1 in
	// a container, which nothing outlives anyway.
	from, err := strconv.Atoi(os.Getenv(handoffEnv))
	os.Unsetenv(handoffEnv)
	if err != nil || from != os.Getppid() {
		return ctx, false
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
	return ctx, true
}
