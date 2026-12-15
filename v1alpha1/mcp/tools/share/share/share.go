// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package share is the share tool: a program, a port, or both, shared on the
// running tunnel the way the command line takes them.
package share

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/tunneld-it/tunneld/v1"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	mcperrors "github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
	"github.com/tunneld-it/tunneld/v1alpha1/util/shellutil"
	"go.opentelemetry.io/otel/attribute"
)

// Tool is share.
var Tool = tool.New(sdk.Tool{
	Name:  "share",
	Title: "Share",
	Description: "Shares a program, a port on this machine, or both, on this machine's tunnel. " +
		`Examples: {"exec":"npm run dev","port":3000}, {"exec":"claude"}, {"port":8080}. ` +
		"Answers each one's id and address.",
	// Shares, starting a program, and takes nothing away.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(true)},
}, run(), tool.Attributes[In, types.Shared]{Args: In.attributes, Result: types.Shared.Attributes})

// In is what share takes: exec, port, or both.
type In struct {
	Exec    string            `json:"exec,omitempty" jsonschema:"a program and its arguments, no operators or redirection, e.g. 'npm run dev', 'python manage.py runserver'"`
	Port    any               `json:"port,omitempty" jsonschema:"a port on this machine, e.g. 3000"`
	Workdir string            `json:"workdir,omitempty" jsonschema:"the absolute directory exec runs in"`
	Env     map[string]string `json:"env,omitempty" jsonschema:"environment variables for exec"`
}

// run shares exec's program, then port's address.
func run() tool.RunFunc[In, types.Shared] {
	return func(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, types.Shared, error) {
		start := time.Now()
		if err := c.ChangesOrigins(ctx, req, "share", start); err != nil {
			return mcperrors.ErrShare(err)
		}
		refuse := func(err error) (*sdk.CallToolResult, types.Shared, error) {
			c.Logged(ctx, "share", "refused", start)
			return mcperrors.ErrShare(err)
		}
		if c.Origins == nil {
			return refuse(refusals.Fixed("share"))
		}
		program, address, err := read(c, in)
		if err != nil {
			return refuse(err)
		}
		// A program is a terminal on this machine: a sign-in shares a port,
		// and only the client that started this tunneld, over stdio, or the
		// tunnel's secret starts one.
		if program != nil && !tool.Stdio(req) {
			if _, byToken := auth.AccessOf(ctx); byToken {
				return refuse(refusals.PortsOnly("share", *program))
			}
		}

		// Everything is checked before anything is shared, and the program,
		// the one thing that can still fail, goes first, so a refusal shares
		// nothing. It is served on loopback first and added with that
		// address, so the router never dials it before it answers; the port
		// after it is dialed where it is. Order says nothing about the bare
		// address, which is the first port's wherever it is listed.
		var added []v1.Origin
		if program != nil {
			if c.Attached == nil {
				return refuse(refusals.Fixed("share"))
			}
			tool.Event(ctx, "Starting the program")
			served, err := c.Attached.Add(*program)
			if err != nil {
				return refuse(refusals.Unserved(*program, err))
			}
			added = append(added, served)
		}
		if address != nil {
			added = append(added, c.Origins.Append(*address))
		}

		machine := c.Changed()
		n := c.Origins.Len()
		out := types.Shared{Machine: machine, Sessions: []v1types.Session{}}
		for _, o := range added {
			out.Sessions = append(out.Sessions, v1types.Session{Origin: o, ID: o.ID(), Address: tool.Address(machine.Tunnel, o, n)})
		}
		c.Logged(ctx, "share", "ok", start)
		return nil, out, nil
	}
}

// read is in as what it shares: exec's program, nil without one, and port's
// address, nil without one; a refusal naming the argument when one is not
// what it says, when neither is given, or when workdir or env come without a
// program to give them to.
func read(c tool.Context, in In) (program, address *v1.Origin, err error) {
	portGiven := in.Port != nil && in.Port != ""
	switch {
	case in.Exec == "" && !portGiven:
		return nil, nil, refusals.BadArgument("exec", errors.New("give exec, port, or both"))
	case in.Exec == "" && in.Workdir != "":
		return nil, nil, refusals.BadArgument("workdir", errors.New("only with exec"))
	case in.Exec == "" && len(in.Env) > 0:
		return nil, nil, refusals.BadArgument("env", errors.New("only with exec"))
	}
	if portGiven {
		// A number or its text, ":3000" too: whatever an agent sends.
		var port int
		switch p := in.Port.(type) {
		case float64:
			if p == float64(int(p)) {
				port = int(p)
			}
		case string:
			port, _ = strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(p), ":"))
		}
		if port < 1 || port > 65535 {
			return nil, nil, refusals.BadArgument("port", fmt.Errorf("%v is not a port from 1 to 65535", in.Port))
		}
		o := origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:" + strconv.Itoa(port)})
		address = &o
	}
	if in.Exec != "" {
		if _, err := shellutil.Argv(in.Exec); err != nil {
			return nil, nil, refusals.BadArgument("exec", fmt.Errorf("%w; for a shell, exec bash -c '...'", err))
		}
		parsed := origins.Parse(c.Log, []string{in.Exec}).All()
		if len(parsed) != 1 || parsed[0].Scheme != v1.ExecScheme {
			return nil, nil, refusals.BadArgument("exec", fmt.Errorf("%q names no program on this machine", in.Exec))
		}
		o := parsed[0]
		if in.Workdir != "" {
			if !filepath.IsAbs(in.Workdir) {
				return nil, nil, refusals.BadArgument("workdir", fmt.Errorf("%q is not absolute", in.Workdir))
			}
			if info, err := os.Stat(in.Workdir); err != nil || !info.IsDir() {
				return nil, nil, refusals.BadArgument("workdir", fmt.Errorf("%q is no directory here", in.Workdir))
			}
			o.Dir = in.Workdir
		}
		for name, value := range in.Env {
			if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
				return nil, nil, refusals.BadArgument("env", fmt.Errorf("%q is not a variable name", name))
			}
			o.Env = append(o.Env, name+"="+value)
		}
		program = &o
	}
	return program, address, nil
}

// attributes is what a share span says of in: what was given and how many
// variables, never a program, its arguments, its directory or a value.
func (in In) attributes() []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.Bool("tunneld.share.exec", in.Exec != ""),
		attribute.Bool("tunneld.share.port", in.Port != nil && in.Port != ""),
		attribute.Bool("tunneld.share.workdir", in.Workdir != ""),
		attribute.Int("tunneld.share.env.count", len(in.Env)),
	}
}
