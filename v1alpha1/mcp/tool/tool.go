// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package tool is what every MCP tool shares: its shape, an sdk.Tool and
// the handler that runs it, the run it reads, the terminal a call names and
// the one log line a call leaves. Each tool is its own package under
// tools/, and the server adds them all.
package tool

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/tunneld-it/tunneld/v1"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/tunnel"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
	"github.com/tunneld-it/tunneld/v1alpha1/util/signutil"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Context is the run a tool reads: its origins, nil when it was given none,
// the servers standing in for the ones it serves, nil when none, its cache,
// nil when it has none, and where a call is logged.
type Context struct {
	Origins  v1.Origins
	Attached attach.Attached
	// Shell is the run's agent shell, whose terminal no url names, served
	// the first time it is asked for; nil without one.
	Shell *attach.AgentShell
	Cache cache.Cache
	Log   v1.Logger
}

// Tool is one MCP tool: how tools/list shows it, and how it is added to a
// server.
type Tool struct {
	sdk.Tool
	add func(*sdk.Server, Context)
}

// RunFunc runs a tool on a call: the run's Context, the call's, its request
// and its input, answering a tool error, or the output.
type RunFunc[In, Out any] func(Context, context.Context, *sdk.CallToolRequest, In) (*sdk.CallToolResult, Out, error)

// New is the tool def, run by run with the run's Context, its span carrying
// attrs. In and Out are what the SDK infers the input and output schemas
// from.
//
// Every call is a span, tools/call and the tool's name, continuing the trace
// its HTTP request named: who called, then attrs, an error status for a tool
// error or a Go one, and what run marked with Event. A call whose client
// asked for progress is sent it, the spans with it, and the records logged
// with its context.
func New[In, Out any](def sdk.Tool, run RunFunc[In, Out], attrs Attributes[In, Out]) Tool {
	return Tool{Tool: def, add: func(s *sdk.Server, c Context) {
		if c.Log != nil {
			c.Log = slog.New(logs{Handler: c.Log.Handler()})
		}
		listed := def
		sdk.AddTool(s, &listed, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
			by := "secret"
			called := []attribute.KeyValue{
				attribute.String("mcp.method.name", "tools/call"),
				attribute.String("gen_ai.operation.name", "execute_tool"),
				attribute.String("gen_ai.tool.name", def.Name),
			}
			if access, byToken := auth.AccessOf(ctx); Stdio(req) {
				by = "stdio"
			} else if byToken {
				by = "token"
				called = append(called, attribute.String("tunneld.auth.sub", access.Sub))
				if access.Actor != "" {
					called = append(called, attribute.String("tunneld.auth.act", access.Actor))
				}
			}
			called = append(called, attribute.String("tunneld.auth.by", by))
			if attrs.Args != nil {
				called = append(called, attrs.Args(in)...)
			}
			ctx, span := tracer.Start(parent(ctx, req), "tools/call "+def.Name, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(called...))
			p := startProgress(ctx, req, def.Name, span)

			res, out, err := run(c, ctx, req, in)
			if attrs.Result != nil {
				span.SetAttributes(attrs.Result(out)...)
			}
			switch {
			case err != nil:
				span.RecordError(err)
				span.SetStatus(codes.Error, err.Error())
			case res != nil && res.IsError:
				span.SetStatus(codes.Error, "refused")
			}
			p.close(func() { span.End() })
			return res, out, err
		})
	}}
}

// Add adds the tool to s, reading c.
func (t Tool) Add(s *sdk.Server, c Context) { t.add(s, c) }

// All is the run's origins, none when it was given none.
func (c Context) All() []v1.Origin {
	if c.Origins == nil {
		return nil
	}
	return c.Origins.All()
}

// Terminal is the terminal at url, or why not, logged: url names an origin
// of the run, the run serves it with a terminal, and the caller holds the
// scope of its scheme (tunnel:exec for a program). No url is the agent shell,
// when the run has one, with a program's scope.
func (c Context) Terminal(ctx context.Context, tool, url string, start time.Time) (attach.Terminal, error) {
	if c.Origins == nil || c.Attached == nil {
		c.Logged(ctx, tool, "refused", start)
		return nil, refusals.NoTerminal()
	}
	if url == "" && c.Shell != nil {
		scope := auth.Scope(v1.ExecScheme)
		if access, byToken := auth.AccessOf(ctx); byToken && !access.Has(scope) {
			c.Logged(ctx, tool, "refused", start)
			return nil, refusals.NoScope(tool, scope)
		}
		term, err := c.Shell.Terminal()
		if err != nil {
			c.Logged(ctx, tool, "refused", start)
			c.Log.WarnContext(ctx, "the agent shell could not be served", "error", err)
			return nil, refusals.NoTerminal()
		}
		return term, nil
	}
	origin, err := c.Origins.From(url)
	if err != nil {
		c.Logged(ctx, tool, "refused", start)
		return nil, refusals.Unlisted(url, err)
	}
	term, ok := c.Attached.Terminal(origin.Index)
	if !ok {
		c.Logged(ctx, tool, "refused", start)
		return nil, refusals.NotATerminal(url, origin)
	}
	// A provider token reaches it only holding its scheme's scope; the
	// tunnel's secret opens everything.
	scope := auth.Scope(origin.Scheme)
	if access, byToken := auth.AccessOf(ctx); byToken && !access.Has(scope) {
		c.Logged(ctx, tool, "refused", start)
		return nil, refusals.NoScope(tool, scope)
	}
	return term, nil
}

// Changed is what a tool does once it has changed the run's origins: the
// run's file saved, for -l, every served origin told its address again, a
// program just started among them, and the machine answered.
func (c Context) Changed() v1types.Machine {
	if c.Cache != nil {
		c.Cache.Save()
	}
	if c.Attached != nil && c.base() != "" && c.Origins != nil {
		all := c.Origins.All()
		public := make([]string, len(all))
		for i, o := range all {
			public[i] = c.Address(o)
		}
		c.Attached.Announce(public)
	}
	return c.Machine()
}

// ChangesOrigins is nil when the caller may change the run's origins, else
// why not, logged: the client that started this tunneld, over stdio, the
// tunnel's secret, which opens every tool, or a token holding
// auth.OriginsScope, never one an unowned tunnel let in.
func (c Context) ChangesOrigins(ctx context.Context, req *sdk.CallToolRequest, tool string, start time.Time) error {
	access, byToken := auth.AccessOf(ctx)
	if Stdio(req) || !byToken {
		return nil
	}
	if access.Unowned {
		c.Logged(ctx, tool, "refused", start)
		return refusals.Unowned(tool)
	}
	if !access.Has(auth.OriginsScope) {
		c.Logged(ctx, tool, "refused", start)
		return refusals.NoScope(tool, auth.OriginsScope)
	}
	return nil
}

// Stdio is whether req came over stdio, from the client that started this
// tunneld, rather than over HTTP through the tunnel: the HTTP transport
// hands every request it carries its header, and stdio hands none.
func Stdio(req *sdk.CallToolRequest) bool {
	return req.Extra == nil
}

// Caller is whose read position a call moves in a terminal's output: the
// sign-in's grant (code_jti), one per connected app install; a token with
// no grant, its person and the client acting for them; the tunnel's
// secret, a caller of its own. Parallel agents on one sign-in share it, and
// keep apart by the cursors the terminal tools answer.
func (c Context) Caller(ctx context.Context) string {
	access, byToken := auth.AccessOf(ctx)
	switch {
	case !byToken:
		return "secret"
	case access.Grant != "":
		return "grant " + access.Grant
	default:
		return "sub " + access.Sub + " act " + access.Actor
	}
}

// MaxText is the most output text a tool hands an agent, so a log dump
// cannot flood its context.
const MaxText = 64 << 10

// Capped is text cut to its last MaxText bytes, from a whole character, and
// whether it was cut.
func Capped(text string) (string, bool) {
	if len(text) <= MaxText {
		return text, false
	}
	text = text[len(text)-MaxText:]
	for len(text) > 0 && !utf8.RuneStart(text[0]) {
		text = text[1:]
	}
	return text, true
}

// Logged is a call's one log line: the tool, who, the client acting for
// them, how it ended and how long it took. Never its arguments or its
// answer.
func (c Context) Logged(ctx context.Context, tool, ended string, start time.Time) {
	access, _ := auth.AccessOf(ctx)
	c.Log.InfoContext(ctx, "mcp: call", "tool", tool, "sub", access.Sub, "actor", access.Actor, "ended", ended, "took", time.Since(start).Round(time.Millisecond))
}

// fileLife is how long FileURL's URL opens its file for.
const fileLife = 10 * time.Minute

// FileURL is where the file at path, in a machine tool's cache folder, is
// fetched from, or in upload's sent to, over the tunnel for the next ten minutes, by a URL signed for
// it: <base>_tunneld/files/<folder>/<name>?expires=…&signature=…. "" while
// the tunnel or its secret is not known, or for a file not in such a folder.
func (c Context) FileURL(path string) string {
	base := c.base()
	if base == "" || c.Cache == nil || len(c.Cache.Secret()) == 0 {
		return ""
	}
	rel, err := filepath.Rel(cacheutil.Dir(), path)
	if folder, name, ok := strings.Cut(filepath.ToSlash(rel), "/"); err != nil || !ok || folder == ".." || strings.Contains(name, "/") {
		return ""
	}
	controlled := v1.ControlPath + "files/" + filepath.ToSlash(rel)
	expires := time.Now().Add(fileLife)
	return base + strings.TrimPrefix(controlled, "/") + "?expires=" + strconv.FormatInt(expires.Unix(), 10) + "&signature=" + signutil.Signature(c.Cache.Secret(), controlled, expires)
}

// targetKinds are what a file KeepTarget keeps ends in, by what the link does
// with the path it holds: downloads the file or the directory there, or
// writes a file there, new or over one.
var targetKinds = []string{".file", ".dir", ".create", ".overwrite"}

// KeepTarget keeps path, which a link is to, in a new file in dir, a machine
// tool's cache folder, ending in kind, one of targetKinds, and answers that
// file's own path: the router finds what a link is to by it. Those in dir
// whose links have expired are removed.
func KeepTarget(dir, kind, path string) (string, error) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !slices.Contains(targetKinds, filepath.Ext(entry.Name())) {
			continue
		}
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > fileLife {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	target, err := os.CreateTemp(dir, "*"+kind)
	if err != nil {
		return "", err
	}
	_, err = target.WriteString(path)
	return target.Name(), errors.Join(err, target.Close())
}

// WatchURL is where a person watches the terminal url names, read-only: the
// agent shell's page, <base>_tunneld, when url is none and the run
// has one; "" for any other, or while the tunnel is not known.
func (c Context) WatchURL(url string) string {
	if url != "" || c.Shell == nil {
		return ""
	}
	base := c.base()
	if base == "" {
		return ""
	}
	return base + strings.Trim(v1.ControlPath, "/")
}

// Address is origin's public address on the run's tunnel, named by its ?<id>
// as the run prints it, the first's and a lone one's included. Empty while the
// tunnel is not known.
func (c Context) Address(origin v1.Origin) string {
	base := c.base()
	if base == "" {
		return ""
	}
	return base + "?" + origin.ID()
}

// base is the tunnel's public URL as the run's .env holds it, ending in "/":
// what its links append to. "" while the tunnel is not known.
func (c Context) base() string {
	if c.Cache == nil {
		return ""
	}
	return tunnel.BaseURL(c.Cache.Get)
}

// Machine is the run's own process as its .env holds it, read from the
// cache rather than worked out again; nothing without a cache.
func (c Context) Machine() v1types.Machine {
	if c.Cache == nil {
		return v1types.Machine{}
	}
	pid, _ := strconv.Atoi(c.Cache.Get("PID"))
	return v1types.Machine{
		Tunnel:   c.Cache.Get(tunnel.HostnameEnv),
		Hostname: c.Cache.Get("HOSTNAME"),
		Username: c.Cache.Get("USERNAME"),
		PID:      pid,
		PWD:      c.Cache.Get("PWD"),
	}
}
