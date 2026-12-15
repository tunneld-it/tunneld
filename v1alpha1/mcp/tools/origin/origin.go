// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package origin is the origin_ tools: what a running tunnel serves, and
// changing it.
package origin

import (
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/origin/add"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/origin/list"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/origin/remove"
)

// Tools is every origin_ tool, each in a package of its own here.
var Tools = []tool.Tool{add.Tool, list.Tool, remove.Tool}
