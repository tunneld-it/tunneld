// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package terminal is the terminal_ tools: what a run's terminals are, and
// acting on one.
package terminal

import (
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/terminal/exec"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/terminal/read"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/terminal/screen"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/terminal/sessions"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/terminal/wait"
)

// Tools is every terminal_ tool, each in a package of its own here.
var Tools = []tool.Tool{sessions.Tool, screen.Tool, read.Tool, wait.Tool, exec.Tool}
