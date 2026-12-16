// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package tool

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// tick is how often a call's progress is sent; words is what it says, in
// turn from a random one.
var (
	tick  = 5 * time.Second
	words = []string{"Digging...", "Shoveling...", "Tunneling...", "Burrowing...", "Excavating..."}
)

// progress is one call's notifications/progress, for a client that asked
// with a progress token: one each tick, whatever happened, saying the next
// word, and carrying in _meta the tool's name, every span of the call that
// ended since the last and every record logged with its context, each as
// OTLP/JSON. The last goes out once the call's span has ended, before its
// answer, with whatever is left. progress counts
// up from 1 with no total; a send that fails is dropped, never the call.
type progress struct {
	session *sdk.ServerSession
	ctx     context.Context
	token   any
	tool    string
	first   int
	stop    chan struct{}
	done    chan struct{}

	mu      sync.Mutex
	n       float64
	spans   []sdktrace.ReadOnlySpan
	records []record
	closed  bool
}

// startProgress is the progress of the call req makes to tool, whose span is
// span; nil when the client asked for none.
func startProgress(ctx context.Context, req *sdk.CallToolRequest, tool string, span trace.Span) *progress {
	if req == nil || req.Session == nil || req.Params == nil || req.Params.GetProgressToken() == nil {
		return nil
	}
	p := &progress{
		session: req.Session, ctx: ctx, token: req.Params.GetProgressToken(), tool: tool,
		first: rand.IntN(len(words)), stop: make(chan struct{}), done: make(chan struct{}),
	}
	collected.watch(span, p)
	go func() {
		defer close(p.done)
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				p.send()
			case <-p.stop:
				return
			}
		}
	}()
	return p
}

// ended keeps span for the next send.
func (p *progress) ended(span sdktrace.ReadOnlySpan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.spans = append(p.spans, span)
}

// logged keeps r for the next send.
func (p *progress) logged(r record) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records = append(p.records, r)
}

// send sends the next word and what was kept since the last, one at a time
// and none once the call has answered.
func (p *progress) send() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	meta := sdk.Meta{"tunneld.it/tool": p.tool}
	if len(p.spans) > 0 {
		meta["otlp.tunneld.it/traces"] = traces(p.spans)
		p.spans = nil
	}
	if len(p.records) > 0 {
		meta["otlp.tunneld.it/logs"] = logRecords(p.records)
		p.records = nil
	}
	p.n++
	_ = p.session.NotifyProgress(p.ctx, &sdk.ProgressNotificationParams{
		ProgressToken: p.token,
		Progress:      p.n,
		Message:       words[(p.first+int(p.n)-1)%len(words)],
		Meta:          meta,
	})
}

// close stops the ticks, then ends the call's span with end, then sends the
// last, before the call's answer goes out: nothing is sent after. In that
// order, so the span goes on the last and never on a tick that lands as the
// call ends. Without progress, end alone.
func (p *progress) close(end func()) {
	if p == nil {
		end()
		return
	}
	close(p.stop)
	<-p.done
	end()
	p.send()
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}
