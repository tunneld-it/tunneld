// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package pid

import (
	"errors"
	"io"
)

// Stop is not offered on Windows, which cannot deliver a Ctrl+C to a process
// on another console, so a stop would skip the run's teardown.
func Stop(io.Writer, string, []Run, int) error { return errors.ErrUnsupported }
