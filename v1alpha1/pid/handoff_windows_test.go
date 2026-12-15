// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package pid

import (
	"errors"
	"testing"
)

// TestHandoff pins that Windows, which has no exec, offers no hand-off.
func TestHandoff(t *testing.T) {
	if err := Handoff("tunneld", nil, nil, []string{"cmd"}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Handoff = %v, want ErrUnsupported", err)
	}
}
