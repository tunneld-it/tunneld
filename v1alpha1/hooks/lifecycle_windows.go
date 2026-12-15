// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package hooks

import (
	"context"
	"errors"
	"io/fs"
	"time"
)

// runsScripts is false: Windows has no sessions to end a script's children
// by, and every lifecycle hook is a 501, as Exec is Unimplemented.
const runsScripts = false

// run is never reached on Windows.
func (h *HooksImpl) run(context.Context, time.Time, time.Duration, time.Duration, string, string, []string, []byte) outcome {
	return outcome{}.failed(1, errors.ErrUnsupported)
}

// executable is true: Windows keeps no bit for it.
func executable(fs.FileInfo) bool { return true }
