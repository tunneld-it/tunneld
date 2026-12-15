// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package tool

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// TestParent pins where a call's trace comes from: the traceparent of its
// HTTP request; none over stdio, or for a request without one.
func TestParent(t *testing.T) {
	h := http.Header{}
	h.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	got := trace.SpanContextFromContext(parent(context.Background(), &sdk.CallToolRequest{Extra: &sdk.RequestExtra{Header: h}}))
	if got.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" || got.SpanID().String() != "00f067aa0ba902b7" || !got.IsRemote() {
		t.Errorf("parent of a request with a traceparent = %v, want it, remote", got)
	}
	for name, req := range map[string]*sdk.CallToolRequest{"stdio": {}, "no traceparent": {Extra: &sdk.RequestExtra{Header: http.Header{}}}} {
		if got := trace.SpanContextFromContext(parent(context.Background(), req)); got.IsValid() {
			t.Errorf("parent over %s = %v, want none", name, got)
		}
	}
}

// TestOTLP pins the OTLP/JSON a progress notification carries: ids in hex,
// times and integers as decimal strings, OTLP's status codes, each kind of
// attribute value, and events.
func TestOTLP(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tr := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)).Tracer("t")
	_, span := tr.Start(context.Background(), "tools/call x", trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("s", "v"), attribute.Int("i", 7), attribute.Bool("b", true), attribute.Float64("f", 1.5), attribute.StringSlice("ss", []string{"a", "b"}), attribute.IntSlice("is", []int{1}),
	))
	span.AddEvent("Waiting")
	span.RecordError(errors.New("broke"))
	span.SetStatus(codes.Error, "broke")
	span.End()

	raw := traces([]sdktrace.ReadOnlySpan{rec.Ended()[0]})
	var got struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Scope struct{ Name string }
				Spans []struct {
					TraceID, SpanID, Name              string
					Kind                               int
					StartTimeUnixNano, EndTimeUnixNano string
					Attributes                         []struct {
						Key   string
						Value map[string]any
					}
					Events []struct{ Name string }
					Status struct {
						Code    int
						Message string
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("otlp = %s: %v", raw, err)
	}
	s := got.ResourceSpans[0].ScopeSpans[0].Spans[0]
	if s.TraceID != span.SpanContext().TraceID().String() || len(s.SpanID) != 16 || s.Name != "tools/call x" || s.Kind != 2 || got.ResourceSpans[0].ScopeSpans[0].Scope.Name != "t" {
		t.Errorf("span = %+v, want its ids in hex, its name, server", s)
	}
	if strings.Trim(s.StartTimeUnixNano, "0123456789") != "" || s.EndTimeUnixNano < s.StartTimeUnixNano {
		t.Errorf("times %q, %q, want decimal strings", s.StartTimeUnixNano, s.EndTimeUnixNano)
	}
	if s.Status.Code != 2 || s.Status.Message != "broke" {
		t.Errorf("status = %+v, want OTLP's error, 2", s.Status)
	}
	want := map[string]string{"s": `{"stringValue":"v"}`, "i": `{"intValue":"7"}`, "b": `{"boolValue":true}`, "f": `{"doubleValue":1.5}`, "ss": `{"arrayValue":{"values":[{"stringValue":"a"},{"stringValue":"b"}]}}`, "is": `{"arrayValue":{"values":[{"intValue":"1"}]}}`}
	for _, a := range s.Attributes {
		if b, _ := json.Marshal(a.Value); want[a.Key] != string(b) {
			t.Errorf("attribute %s = %s, want %s", a.Key, b, want[a.Key])
		}
		delete(want, a.Key)
	}
	if len(want) > 0 {
		t.Errorf("attributes missing: %v", want)
	}
	if len(s.Events) != 2 || s.Events[0].Name != "Waiting" || s.Events[1].Name != "exception" {
		t.Errorf("events = %+v, want Waiting, then the exception", s.Events)
	}
}

// TestLogs pins the run's log for the tools: a record logged with a watched
// call's context, at info or above, is kept for that call with the logger's
// attributes and its own, even when the run's log discards it; one below
// info, or logged without the context, is not; every record still reaches
// the run's log as it would.
func TestLogs(t *testing.T) {
	var run strings.Builder
	log := slog.New(logs{Handler: slog.NewTextHandler(&run, &slog.HandlerOptions{Level: slog.LevelWarn})}).With("tool", "x")
	_, span := tracer.Start(context.Background(), "tools/call x")
	defer span.End()
	p := &progress{}
	collected.watch(span, p)
	ctx := trace.ContextWithSpan(context.Background(), span)

	log.InfoContext(ctx, "mcp: call", "took", 3, "ok", true)
	log.DebugContext(ctx, "below info")
	log.Info("without the context")
	log.WarnContext(ctx, "warned")

	if len(p.records) != 2 || p.records[0].msg != "mcp: call" || p.records[1].msg != "warned" {
		t.Fatalf("kept %+v, want the info and warn records logged with the call's context", p.records)
	}
	if got := encodeAll(p.records[0].attrs); len(got) != 3 || got[0].Key != "tool" || *got[1].Value.IntValue != "3" || !*got[2].Value.BoolValue {
		t.Errorf("attributes = %+v, want the logger's, then the record's, typed", got)
	}
	if strings.Contains(run.String(), "mcp: call") || !strings.Contains(run.String(), "warned") {
		t.Errorf("run's log = %q, want only what its own level lets through", run.String())
	}

	raw := logRecords(p.records)
	var got struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				Scope      struct{ Name string }
				LogRecords []struct {
					TimeUnixNano    string
					SeverityNumber  int
					SeverityText    string
					Body            map[string]string
					TraceID, SpanID string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("logRecords = %s: %v", raw, err)
	}
	sl := got.ResourceLogs[0].ScopeLogs[0]
	if sl.Scope.Name != "tunneld.it/mcp" || len(sl.LogRecords) != 2 {
		t.Fatalf("logs = %s, want two under tunneld.it/mcp", raw)
	}
	r, w := sl.LogRecords[0], sl.LogRecords[1]
	if r.SeverityNumber != 9 || r.SeverityText != "INFO" || r.Body["stringValue"] != "mcp: call" || r.TraceID != span.SpanContext().TraceID().String() || r.SpanID != span.SpanContext().SpanID().String() || r.TimeUnixNano == "" {
		t.Errorf("info record = %+v, want severity 9, its body, the call's trace and span", r)
	}
	if w.SeverityNumber != 13 || w.SeverityText != "WARN" {
		t.Errorf("warn record = %+v, want severity 13", w)
	}
}
