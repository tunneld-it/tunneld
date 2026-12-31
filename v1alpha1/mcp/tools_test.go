// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package mcp

import (
	"slices"
	"testing"
)

// TestTools pins the surface: the tools tools/list names, which the SDK
// lists by name.
func TestTools(t *testing.T) {
	res, err := connect(t, New()).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	if want := []string{"cancel", "download", "edit", "origin_add", "origin_list", "origin_remove", "read", "share", "shared", "shell", "terminal_exec", "terminal_read", "terminal_screen", "terminal_sessions", "terminal_wait", "unshare", "upload", "wait", "write"}; !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}
}
