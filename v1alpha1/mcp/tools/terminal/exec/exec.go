// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package exec is the terminal_exec tool: running something in one of the
// run's terminals, typed as the person at it would, with the files it needs
// written first, and reading the reply.
package exec

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool/output"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"go.opentelemetry.io/otel/attribute"
	"slices"
	"strings"
	"time"
)

// Tool is terminal_exec.
var Tool = tool.New(sdk.Tool{
	Name:        "terminal_exec",
	Title:       "Run in a terminal",
	Description: "Types input into a terminal on this machine, at url, then waits for the reply as terminal_wait does. It first writes attachments, files such as a script, to this machine; that write is not shown in the terminal, so the command should name what it runs (sh /tmp/probe.sh). In a shell that marks its commands, as tunneld's own shell does, a command line is answered with command_cursor, running and exit_code, the wait lasts until the command ends unless idle_ms says otherwise, and a command line sent while one runs is refused; input alone, an answer or Ctrl-C, still goes through. Needs the scope of the origin's scheme: tunnel:exec for a program.",
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, types.Reply]{Args: In.attributes, Result: types.Reply.Attributes})

// In is what terminal_exec takes.
type In struct {
	URL         string         `json:"url,omitempty" jsonschema:"the address of a terminal on this machine: https://hostname/?<id> for the origin with that id; left out, the agent shell, when the run has one"`
	Attachments []Attachment   `json:"attachments,omitempty" jsonschema:"files written to this machine before anything is typed, 1 MiB in all"`
	Input       []attach.Input `json:"input,omitempty" jsonschema:"what to send, in order: each step exactly one of text or key"`
	Command     string         `json:"command,omitempty" jsonschema:"a line typed after input, then Enter"`
	output.For
}

// run writes the attachments, types the input and then the command into the
// terminal url names, then waits for the reply from where this sign-in last
// read (where the input went in, the first time), unless told to answer at
// once or there was nothing to type.
func run() tool.RunFunc[In, types.Reply] {
	return func(c tool.Context, ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, types.Reply, error) {
		start := time.Now()
		if len(in.Input) == 0 && in.Command == "" && len(in.Attachments) == 0 {
			c.Logged(ctx, "terminal_exec", "refused", start)
			return errors.ErrExec(refusals.NothingToSend())
		}
		// Checked before anything is typed: a pattern refused after would leave
		// the input sent and its reply unread.
		until, err := in.Pattern()
		if err != nil {
			c.Logged(ctx, "terminal_exec", "refused", start)
			return errors.ErrExec(refusals.NotAPattern(in.Until, err))
		}
		term, err := c.Terminal(ctx, "terminal_exec", in.URL, start)
		if err != nil {
			return errors.ErrExec(err)
		}
		// A command line would be typed into the command running, not the
		// shell; input alone goes through, to answer it or press Ctrl-C.
		if running, busy := term.Running(); busy && in.Command != "" {
			c.Logged(ctx, "terminal_exec", "refused", start)
			return errors.ErrExec(refusals.Busy(in.URL, running.CommandCursor))
		}
		files, refused, err := prepare(in.Attachments)
		if err != nil {
			c.Logged(ctx, "terminal_exec", "refused", start)
			return errors.ErrExec(refusals.BadAttachment(refused, err))
		}
		if err := write(files); err != nil {
			c.Logged(ctx, "terminal_exec", "refused", start)
			return errors.ErrExec(refusals.Unwritable(err))
		}
		input := in.Input
		if in.Command != "" {
			input = append(slices.Clip(input), attach.Input{Text: in.Command}, attach.Input{Key: "Enter"})
		}
		if len(input) == 0 {
			c.Logged(ctx, "terminal_exec", "wrote", start)
			return nil, types.Reply{WatchURL: c.WatchURL(in.URL)}, nil
		}
		reader := c.Caller(ctx)
		var sent, typed string
		if in.Command != "" {
			sent, typed, err = term.Run(reader, input...)
		} else {
			sent, err = term.Send(reader, input...)
		}
		if err != nil {
			c.Logged(ctx, "terminal_exec", "refused", start)
			return errors.ErrExec(refusals.Unsendable(err))
		}
		if in.Until == "" && in.IdleMs != nil && *in.IdleMs == 0 {
			c.Logged(ctx, "terminal_exec", "sent", start)
			reply := types.Reply{Output: attach.Output{Cursor: sent}, WatchURL: c.WatchURL(in.URL)}
			if state, ok := term.Command(typed); ok {
				reply.Command = &state
			}
			if program, ok := term.Program(); ok {
				reply.Program = &program
			}
			return nil, reply, nil
		}
		reply, err := output.Wait(c, ctx, "terminal_exec", term, reader, sent, typed, until, in.For, start)
		if err != nil {
			return errors.ErrExec(err)
		}
		reply.WatchURL = c.WatchURL(in.URL)
		c.Logged(ctx, "terminal_exec", "sent", start)
		return nil, reply, nil
	}
}

// attributes is what a terminal_exec span says of in: the terminal, how many
// input steps and attachments, a command line's program and how many words
// follow it, never the words themselves, and what the wait is for.
func (in In) attributes() []attribute.KeyValue {
	kv := append([]attribute.KeyValue{
		attribute.String("tunneld.terminal.url", in.URL),
		attribute.Int("tunneld.input.steps", len(in.Input)),
		attribute.Int("tunneld.attachments.count", len(in.Attachments)),
	}, in.For.Attributes()...)
	// A first word carrying = is an assignment, VAR=value, maybe a secret.
	if words := strings.Fields(in.Command); len(words) > 0 && !strings.Contains(words[0], "=") {
		kv = append(kv, attribute.String("tunneld.command.name", words[0]), attribute.Int("tunneld.command.args.count", len(words)-1))
	}
	return kv
}
