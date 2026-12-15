// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package share is the share tools: what this machine's tunnel shares, and
// changing it.
package share

import (
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	sharetool "github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/share/share"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/share/shared"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/share/unshare"
)

// Tools is every share tool, each in a package of its own here.
var Tools = []tool.Tool{sharetool.Tool, shared.Tool, unshare.Tool}
