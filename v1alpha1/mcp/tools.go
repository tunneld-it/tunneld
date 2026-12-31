// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package mcp

import (
	"slices"

	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/cancel"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/download"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/edit"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/read"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/upload"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/wait"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/write"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/origin"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/share"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/terminal"
)

// tools is every tool the server offers: each group under tools/ hands over
// its own, a tool's name's parts being its directories (tools/terminal/exec
// is terminal_exec), but for the share group's, named as a person says them
// (share, shared, unshare), and the machine group's, named as OpenCode names
// them (shell, read, edit, write, wait, cancel), and download and upload,
// which it has none of, named here one by one, as package machine is what
// they share.
// tools/list names them in the SDK's order, by name.
var tools = slices.Concat(origin.Tools, share.Tools, terminal.Tools, []tool.Tool{shell.Tool, read.Tool, edit.Tool, write.Tool, wait.Tool, cancel.Tool, download.Tool, upload.Tool})
