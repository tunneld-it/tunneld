// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package machine is the MCP tools that act on this machine itself, in
// tunneld's own process, with no terminal between: OpenCode's shell, read,
// edit, write, wait and cancel, under OpenCode's names.
package machine

import (
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/cancel"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/edit"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/read"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/wait"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/write"
)

// Tools is every machine tool, in the order the issue lists them.
var Tools = []tool.Tool{shell.Tool, read.Tool, edit.Tool, write.Tool, wait.Tool, cancel.Tool}
