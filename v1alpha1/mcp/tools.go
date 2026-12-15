// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package mcp

import (
	"slices"

	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/origin"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/terminal"
)

// tools is every tool the server offers: each group under tools/ hands over
// its own, a tool's name's parts being its directories (tools/terminal/exec
// is terminal_exec). tools/list names them in the SDK's order, by name.
var tools = slices.Concat(origin.Tools, terminal.Tools)
