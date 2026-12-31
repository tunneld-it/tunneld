// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
)

// traced adds a traceparent to every request, as tunneld.it's relay does.
type traced struct{ parent string }

func (t traced) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("traceparent", t.parent)
	return http.DefaultTransport.RoundTrip(r)
}

// TestProgress pins a call's progress over the stateless streamable HTTP
// the tunnel serves:
//   - with a token, one notification each tick saying the next word in turn,
//     progress counting up from 1, the tool named in _meta, and a last one
//     before the answer carrying the call's span as OTLP/JSON;
//   - that span is tools/call and the tool, a server span continuing the
//     request's traceparent, with the call's attributes, the tool's own, the
//     events it marked, and an error status for a refusal;
//   - the last carries, too, the records logged with the call's context, the
//     call's line, under its span, and not one logged without it;
//   - a call over within a tick sends that last one alone;
//   - and without a token, nothing.
func TestProgress(t *testing.T) {
	tick = 60 * time.Millisecond
	t.Cleanup(func() { tick = 5 * time.Second })

	type In struct {
		Ms     int  `json:"ms"`
		Refuse bool `json:"refuse,omitempty"`
	}
	slow := New(sdk.Tool{Name: "slow"}, func(c Context, ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, struct{}, error) {
		Event(ctx, "Waiting for the command to end")
		c.Log.Info("logged without the call's context", "secret", "sekrit")
		defer c.Logged(ctx, "slow", "ok", time.Now())
		time.Sleep(time.Duration(in.Ms) * time.Millisecond)
		if in.Refuse {
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "no"}}}, struct{}{}, nil
		}
		return nil, struct{}{}, nil
	}, Attributes[In, struct{}]{
		Args:   func(in In) []attribute.KeyValue { return []attribute.KeyValue{attribute.Int("test.ms", in.Ms)} },
		Result: func(struct{}) []attribute.KeyValue { return []attribute.KeyValue{attribute.Bool("test.done", true)} },
	})
	server := sdk.NewServer(&sdk.Implementation{Name: "t"}, nil)
	slow.Add(server, Context{Log: slog.New(slog.DiscardHandler)})
	h := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(h.Close)

	const traceID, parentID = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	var mu sync.Mutex
	var got []*sdk.ProgressNotificationParams
	client := sdk.NewClient(&sdk.Implementation{Name: "c"}, &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *sdk.ProgressNotificationClientRequest) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, r.Params)
		},
	})
	transport := &sdk.StreamableClientTransport{Endpoint: h.URL, HTTPClient: &http.Client{Transport: traced{"00-" + traceID + "-" + parentID + "-01"}}}
	cs, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	call := func(in map[string]any, token any) []*sdk.ProgressNotificationParams {
		t.Helper()
		mu.Lock()
		got = nil
		mu.Unlock()
		params := &sdk.CallToolParams{Name: "slow", Arguments: in}
		if token != nil {
			params.SetProgressToken(token)
		}
		if _, err := cs.CallTool(t.Context(), params); err != nil {
			t.Fatalf("slow: %v", err)
		}
		// The client handles notifications on a queue of their own and the
		// answer off it, so the answer can arrive before the last notification
		// is handled. That last one carries the call's span.
		ended := func() bool {
			mu.Lock()
			defer mu.Unlock()
			return slices.ContainsFunc(got, func(p *sdk.ProgressNotificationParams) bool {
				_, ok := p.Meta["otlp.tunneld.it/traces"]
				return ok
			})
		}
		for deadline := time.Now().Add(10 * time.Second); token != nil && !ended() && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(3 * tick)
		mu.Lock()
		defer mu.Unlock()
		return got
	}
	type span struct {
		TraceID      string `json:"traceId"`
		ParentSpanID string `json:"parentSpanId"`
		Name         string `json:"name"`
		Kind         int    `json:"kind"`
		Attributes   []struct {
			Key   string         `json:"key"`
			Value map[string]any `json:"value"`
		} `json:"attributes"`
		Events []struct {
			Name string `json:"name"`
		} `json:"events"`
		Status struct {
			Code int `json:"code"`
		} `json:"status"`
	}
	spans := func(p *sdk.ProgressNotificationParams) []span {
		t.Helper()
		raw, _ := p.Meta["otlp.tunneld.it/traces"].(string)
		var traces struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []span `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal([]byte(raw), &traces); err != nil {
			t.Fatalf("otlp.tunneld.it/traces %q: %v", raw, err)
		}
		var out []span
		for _, r := range traces.ResourceSpans {
			for _, s := range r.ScopeSpans {
				out = append(out, s.Spans...)
			}
		}
		return out
	}
	attr := func(s span, key string) any {
		for _, a := range s.Attributes {
			if a.Key == key {
				for _, v := range a.Value {
					return v
				}
			}
		}
		return nil
	}

	sent := call(map[string]any{"ms": 200}, "t1")
	if len(sent) < 3 {
		t.Fatalf("%d notifications over a 200ms call, want one each 60ms tick and a last", len(sent))
	}
	first := slices.Index(words, sent[0].Message)
	for i, p := range sent {
		if want := words[(first+i)%len(words)]; first < 0 || p.Message != want || p.Progress != float64(i+1) || p.Total != 0 || p.Meta["tunneld.it/tool"] != "slow" {
			t.Errorf("notification %d = %q, progress %v, _meta %v; want %q, %d, the tool", i, p.Message, p.Progress, p.Meta, want, i+1)
		}
	}
	last := sent[len(sent)-1]
	ss := spans(last)
	if len(ss) != 1 {
		t.Fatalf("the last notification's spans = %+v, want the call's", ss)
	}
	s := ss[0]
	if s.Name != "tools/call slow" || s.Kind != 2 || s.TraceID != traceID || s.ParentSpanID != parentID {
		t.Errorf("span = %s, kind %d, trace %s under %s; want tools/call slow, server, continuing %s under %s", s.Name, s.Kind, s.TraceID, s.ParentSpanID, traceID, parentID)
	}
	if attr(s, "gen_ai.tool.name") != "slow" || attr(s, "mcp.method.name") != "tools/call" || attr(s, "tunneld.auth.by") != "secret" || attr(s, "test.ms") != "200" || attr(s, "test.done") != true {
		t.Errorf("span attributes = %+v, want the call's and the tool's", s.Attributes)
	}
	if len(s.Events) != 1 || s.Events[0].Name != "Waiting for the command to end" || s.Status.Code != 0 {
		t.Errorf("span events %+v, status %d; want the one it marked, unset", s.Events, s.Status.Code)
	}
	for _, p := range sent[:len(sent)-1] {
		if _, ok := p.Meta["otlp.tunneld.it/traces"]; ok {
			t.Errorf("notification %v carries spans before any ended", p.Progress)
		}
	}
	// A record goes on the first notification after it: a tick, when one lands
	// between the call's line and its end.
	var raw string
	for _, p := range sent {
		if records, ok := p.Meta["otlp.tunneld.it/logs"].(string); ok {
			raw += records
		}
	}
	var logged struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []struct {
					SeverityNumber  int               `json:"severityNumber"`
					Body            map[string]string `json:"body"`
					TraceID, SpanID string
					Attributes      []struct {
						Key   string         `json:"key"`
						Value map[string]any `json:"value"`
					} `json:"attributes"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal([]byte(raw), &logged); err != nil || len(logged.ResourceLogs) != 1 || len(logged.ResourceLogs[0].ScopeLogs[0].LogRecords) != 1 {
		t.Fatalf("otlp.tunneld.it/logs = %s, %v; want the call's line alone", raw, err)
	}
	lr := logged.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if lr.Body["stringValue"] != "mcp: call" || lr.SeverityNumber != 9 || lr.TraceID != traceID || lr.SpanID == "" || lr.SpanID == parentID {
		t.Errorf("log record = %+v, want the call's line at INFO under the call's span", lr)
	}
	if strings.Contains(raw, "sekrit") {
		t.Errorf("a record logged without the call's context was sent: %s", raw)
	}

	if sent := call(map[string]any{"ms": 0, "refuse": true}, "t2"); len(sent) != 1 || len(spans(sent[0])) != 1 || spans(sent[0])[0].Status.Code != 2 {
		t.Errorf("progress for a refusal within a tick = %+v, want the last alone, its span an error", sent)
	}
	if sent := call(map[string]any{"ms": 200}, nil); len(sent) != 0 {
		t.Errorf("progress without a token = %d notifications, want none", len(sent))
	}

	// The call's span is on the last notification even when a tick lands as
	// the call ends: the ticks stop before the span ends.
	tick = time.Millisecond
	for i := range 40 {
		sent := call(map[string]any{"ms": 3}, fmt.Sprint("tick ", i))
		if len(sent) == 0 {
			t.Fatalf("call %d: no notifications, want a last one", i)
		}
		if _, ok := sent[len(sent)-1].Meta["otlp.tunneld.it/traces"]; !ok {
			t.Fatalf("call %d: the last of %d notifications carries no span, want the call's", i, len(sent))
		}
	}
}
