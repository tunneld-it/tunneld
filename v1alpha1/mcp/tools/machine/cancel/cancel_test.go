// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package cancel

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/tooltest"
)

// TestCancelIsNotImplemented pins cancel as listed and called while it is a scaffold:
// listed with its annotations and a description, and refusing every call as
// a tool error saying it is not implemented yet.
func TestCancelIsNotImplemented(t *testing.T) {
	listed := tooltest.Listed(t, Tool)
	if listed.Description == "" || listed.Annotations == nil {
		t.Errorf("listed as %+v, want its annotations and a description", listed)
	}
	status, body := tooltest.Call(t, Tool, tool.Context{Log: slog.New(slog.DiscardHandler)}, nil, `{"ids":["1"]}`)
	if status != 200 || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, "cancel is not implemented yet") {
		t.Errorf("cancel = %d %s, want a tool error saying it is not implemented yet", status, body)
	}
}
