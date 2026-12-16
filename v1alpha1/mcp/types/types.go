// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package types is what the MCP tools answer: the output each one returns,
// named once so the tool and the tool error that answers for it agree. On a
// tool error, Refusal is why, and the rest is empty.
package types

import (
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"go.opentelemetry.io/otel/attribute"
)

// Reply is what terminal_wait and terminal_exec answer: the output read, and
// how the wait ended.
type Reply struct {
	attach.Output
	// The command line typed, when there was one in a shell that marks its
	// commands: where, whether it still runs, and how it exited.
	*attach.Command
	// The program, for a terminal that runs one: whether it has exited, and
	// how.
	Program   *attach.Program  `json:"program,omitempty" jsonschema:"the terminal's program, absent for a container: whether it has exited and how"`
	Matched   bool             `json:"matched" jsonschema:"whether until matched"`
	TimedOut  bool             `json:"timed_out" jsonschema:"whether timeout_ms passed first; neither this nor matched means the program fell quiet, or exited"`
	Truncated bool             `json:"truncated" jsonschema:"whether text was cut to its last 64 KiB"`
	WatchURL  string           `json:"watch_url,omitempty" jsonschema:"where a person can watch this terminal, read-only, when it is the agent shell"`
	Refusal   *refusals.Detail `json:"refusal,omitempty" jsonschema:"why the call was refused, as data, on a tool error and only then"`
}

// Screen is what terminal_screen answers: the terminal's screen as it is.
type Screen struct {
	attach.Screen
	WatchURL string           `json:"watch_url,omitempty" jsonschema:"where a person can watch this terminal, read-only, when it is the agent shell"`
	Refusal  *refusals.Detail `json:"refusal,omitempty" jsonschema:"why the call was refused, as data, on a tool error and only then"`
}

// Read is what terminal_read answers.
type Read struct {
	attach.Output
	// The command line read from, when cursor is one terminal_exec answered
	// in a shell that marks its commands.
	*attach.Command
	// The program, for a terminal that runs one: whether it has exited, and
	// how.
	Program   *attach.Program  `json:"program,omitempty" jsonschema:"the terminal's program, absent for a container: whether it has exited and how"`
	Truncated bool             `json:"truncated" jsonschema:"whether text was cut to its last 64 KiB"`
	WatchURL  string           `json:"watch_url,omitempty" jsonschema:"where a person can watch this terminal, read-only, when it is the agent shell"`
	Refusal   *refusals.Detail `json:"refusal,omitempty" jsonschema:"why the call was refused, as data, on a tool error and only then"`
}

// Origin is what origin_add and origin_remove answer: the machine, and the
// origin added or removed, as a session.
type Origin struct {
	Machine v1types.Machine  `json:"machine"`
	Session v1types.Session  `json:"session"`
	Refusal *refusals.Detail `json:"refusal,omitempty" jsonschema:"why the call was refused, as data, on a tool error and only then"`
}

// Shared is what share, shared and unshare answer: the machine, and the
// origins shared, listed or unshared, as sessions.
type Shared struct {
	Machine  v1types.Machine   `json:"machine"`
	Sessions []v1types.Session `json:"sessions"`
	Refusal  *refusals.Detail  `json:"refusal,omitempty" jsonschema:"why the call was refused, as data, on a tool error and only then"`
}

// Attributes is what a share, shared or unshare span says of s: how many,
// and their ids, never a program's arguments.
func (s Shared) Attributes() []attribute.KeyValue {
	ids := make([]string, len(s.Sessions))
	for i, session := range s.Sessions {
		ids[i] = session.ID
	}
	return append([]attribute.KeyValue{
		attribute.Int("tunneld.shared.count", len(s.Sessions)),
		attribute.StringSlice("tunneld.shared.id", ids),
	}, refusal(s.Refusal)...)
}

// Sessions is what terminal_sessions answers.
type Sessions struct {
	Machine  v1types.Machine   `json:"machine"`
	Sessions []v1types.Session `json:"sessions"`
	Refusal  *refusals.Detail  `json:"refusal,omitempty" jsonschema:"why the call was refused, as data, on a tool error and only then"`
}

// Origins is what origin_list answers: the machine, and every origin of the
// run as a session.
type Origins struct {
	Machine v1types.Machine   `json:"machine"`
	Origins []v1types.Session `json:"origins"`
	Refusal *refusals.Detail  `json:"refusal,omitempty" jsonschema:"why the call was refused, as data, on a tool error and only then"`
}

// Attributes is what a terminal_exec or terminal_wait span says of r: the
// output's size, how the wait ended, and how the command, the program and a
// refusal stood. Never the text.
func (r Reply) Attributes() []attribute.KeyValue {
	kv := []attribute.KeyValue{
		attribute.Int("tunneld.output.bytes", len(r.Text)),
		attribute.Bool("tunneld.output.dropped", r.Dropped),
		attribute.Bool("tunneld.output.truncated", r.Truncated),
		attribute.Bool("tunneld.wait.matched", r.Matched),
		attribute.Bool("tunneld.wait.timed_out", r.TimedOut),
	}
	return append(append(append(kv, command(r.Command)...), program(r.Program)...), refusal(r.Refusal)...)
}

// Attributes is what a terminal_read span says of r.
func (r Read) Attributes() []attribute.KeyValue {
	kv := []attribute.KeyValue{
		attribute.Int("tunneld.output.bytes", len(r.Text)),
		attribute.Bool("tunneld.output.dropped", r.Dropped),
		attribute.Bool("tunneld.output.truncated", r.Truncated),
	}
	return append(append(append(kv, command(r.Command)...), program(r.Program)...), refusal(r.Refusal)...)
}

// Attributes is what a terminal_screen span says of s: its size and whether
// a full-screen program is up. Never its rows or title.
func (s Screen) Attributes() []attribute.KeyValue {
	return append([]attribute.KeyValue{
		attribute.Int("tunneld.screen.width", s.Width),
		attribute.Int("tunneld.screen.height", s.Height),
		attribute.Bool("tunneld.screen.alt", s.AltScreen),
	}, refusal(s.Refusal)...)
}

// Attributes is what a terminal_sessions span says of s: how many.
func (s Sessions) Attributes() []attribute.KeyValue {
	return append([]attribute.KeyValue{attribute.Int("tunneld.sessions.count", len(s.Sessions))}, refusal(s.Refusal)...)
}

// Attributes is what an origin_list span says of o: how many.
func (o Origins) Attributes() []attribute.KeyValue {
	return append([]attribute.KeyValue{attribute.Int("tunneld.origins.count", len(o.Origins))}, refusal(o.Refusal)...)
}

// Attributes is what an origin_add or origin_remove span says of o: the
// origin's id, scheme and ref, a program's path and never its arguments.
func (o Origin) Attributes() []attribute.KeyValue {
	if o.Refusal != nil {
		return refusal(o.Refusal)
	}
	return []attribute.KeyValue{
		attribute.String("tunneld.origin.id", o.Session.ID),
		attribute.String("tunneld.origin.scheme", string(o.Session.Scheme)),
		attribute.String("tunneld.origin.ref", o.Session.Ref),
	}
}

// command is how a command line stood, when there was one.
func command(c *attach.Command) []attribute.KeyValue {
	if c == nil || c.Running == nil {
		return nil
	}
	kv := []attribute.KeyValue{attribute.Bool("tunneld.command.running", *c.Running)}
	if c.ExitCode != nil {
		kv = append(kv, attribute.Int("tunneld.command.exit_code", *c.ExitCode))
	}
	return kv
}

// program is how the terminal's program stood, for one that runs one.
func program(p *attach.Program) []attribute.KeyValue {
	if p == nil {
		return nil
	}
	kv := []attribute.KeyValue{attribute.Bool("tunneld.program.exited", p.Exited)}
	if p.ExitCode != nil {
		kv = append(kv, attribute.Int("tunneld.program.exit_code", *p.ExitCode))
	}
	return kv
}

// refusal is why a call was refused, when it was: its code alone.
func refusal(r *refusals.Detail) []attribute.KeyValue {
	if r == nil {
		return nil
	}
	return []attribute.KeyValue{attribute.String("tunneld.refusal.code", r.Code)}
}
