// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package tool

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Attributes is what a tool's span carries beyond the call's own: Args from
// its input, as the call starts, and Result from its output, as it ends. Each
// names its keys one by one, so nothing reaches a span unless it is listed:
// never a command's arguments, a file's contents, a header's value or a
// program's output.
type Attributes[In, Out any] struct {
	Args   func(In) []attribute.KeyValue
	Result func(Out) []attribute.KeyValue
}

// spans hands each finished span, and each record logged with a call's
// context, to the progress of the call it belongs to: a call's own span, and
// any started under it.
type spans struct {
	mu    sync.Mutex
	calls map[trace.SpanID]*progress
}

// collected is every call's spans; tracer starts them, under resource. Its
// own provider, never the global one, so a program embedding tunneld keeps
// its own.
var (
	collected = &spans{calls: map[trace.SpanID]*progress{}}
	resource  = sdkresource.NewSchemaless(attribute.String("service.name", "tunneld"))
	scope     = "tunneld.it/mcp"
	tracer    = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(collected), sdktrace.WithResource(resource)).Tracer(scope)
)

// watch has the spans of the call whose span is span go to p.
func (s *spans) watch(span trace.Span, p *progress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[span.SpanContext().SpanID()] = p
}

// of is the progress of the call whose span ctx carries, nil for none.
func (s *spans) of(ctx context.Context) *progress {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[sc.SpanID()]
}

// OnStart implements sdktrace.SpanProcessor: a span started under a watched
// one belongs to the same call.
func (s *spans) OnStart(_ context.Context, span sdktrace.ReadWriteSpan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.calls[span.Parent().SpanID()]; ok {
		s.calls[span.SpanContext().SpanID()] = p
	}
}

// OnEnd implements sdktrace.SpanProcessor.
func (s *spans) OnEnd(span sdktrace.ReadOnlySpan) {
	s.mu.Lock()
	p := s.calls[span.SpanContext().SpanID()]
	delete(s.calls, span.SpanContext().SpanID())
	s.mu.Unlock()
	if p != nil {
		p.ended(span)
	}
}

func (*spans) Shutdown(context.Context) error   { return nil }
func (*spans) ForceFlush(context.Context) error { return nil }

// record is a log record kept for a call's progress.
type record struct {
	at    time.Time
	level slog.Level
	msg   string
	attrs []attribute.KeyValue
	span  trace.SpanContext
}

// logs is the run's log for the tools: a record logged with a watched call's
// context, at info or above, is kept for that call's progress as well as
// handed on. A record logged without one, as most of tunneld's are, stays in
// the run's log alone: those may carry an origin's arguments.
type logs struct {
	slog.Handler
	attrs []attribute.KeyValue
}

// Enabled is the run's own answer, and yes at info for a watched call.
func (l logs) Enabled(ctx context.Context, level slog.Level) bool {
	return l.Handler.Enabled(ctx, level) || level >= slog.LevelInfo && collected.of(ctx) != nil
}

// Handle keeps r for the call ctx carries, and hands it on.
func (l logs) Handle(ctx context.Context, r slog.Record) error {
	if p := collected.of(ctx); p != nil && r.Level >= slog.LevelInfo {
		attrs := slices.Clone(l.attrs)
		r.Attrs(func(a slog.Attr) bool {
			attrs = append(attrs, keyValue(a))
			return true
		})
		p.logged(record{at: r.Time, level: r.Level, msg: r.Message, attrs: attrs, span: trace.SpanContextFromContext(ctx)})
	}
	if !l.Handler.Enabled(ctx, r.Level) {
		return nil
	}
	return l.Handler.Handle(ctx, r)
}

func (l logs) WithAttrs(as []slog.Attr) slog.Handler {
	kept := slices.Clone(l.attrs)
	for _, a := range as {
		kept = append(kept, keyValue(a))
	}
	return logs{Handler: l.Handler.WithAttrs(as), attrs: kept}
}

func (l logs) WithGroup(name string) slog.Handler {
	return logs{Handler: l.Handler.WithGroup(name), attrs: l.attrs}
}

// keyValue is a as an attribute, kept typed where OTLP has the type.
func keyValue(a slog.Attr) attribute.KeyValue {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindBool:
		return attribute.Bool(a.Key, v.Bool())
	case slog.KindInt64:
		return attribute.Int64(a.Key, v.Int64())
	case slog.KindFloat64:
		return attribute.Float64(a.Key, v.Float64())
	}
	return attribute.String(a.Key, v.String())
}

// parent is ctx carrying the trace the call's HTTP request named in its
// traceparent and tracestate headers; ctx as it is over stdio.
func parent(ctx context.Context, req *sdk.CallToolRequest) context.Context {
	if req == nil || req.Extra == nil || req.Extra.Header == nil {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(req.Extra.Header))
}

// Event marks on the call's span what the tool is doing now.
func Event(ctx context.Context, name string) {
	trace.SpanFromContext(ctx).AddEvent(name)
}

// The OTLP/JSON encoding: ids in hex, times and integers as decimal strings.
type (
	otlpValue struct {
		StringValue *string    `json:"stringValue,omitempty"`
		BoolValue   *bool      `json:"boolValue,omitempty"`
		IntValue    *string    `json:"intValue,omitempty"`
		DoubleValue *float64   `json:"doubleValue,omitempty"`
		ArrayValue  *otlpArray `json:"arrayValue,omitempty"`
	}
	otlpArray struct {
		Values []otlpValue `json:"values"`
	}
	otlpKeyValue struct {
		Key   string    `json:"key"`
		Value otlpValue `json:"value"`
	}
	otlpResource struct {
		Attributes []otlpKeyValue `json:"attributes"`
	}
	otlpScope struct {
		Name    string `json:"name"`
		Version string `json:"version,omitempty"`
	}
)

// encode is v in OTLP/JSON.
func encode(v attribute.Value) otlpValue {
	var out otlpValue
	switch v.Type() {
	case attribute.BOOL:
		b := v.AsBool()
		out.BoolValue = &b
	case attribute.INT64:
		i := strconv.FormatInt(v.AsInt64(), 10)
		out.IntValue = &i
	case attribute.FLOAT64:
		f := v.AsFloat64()
		out.DoubleValue = &f
	case attribute.BOOLSLICE, attribute.INT64SLICE, attribute.FLOAT64SLICE, attribute.STRINGSLICE:
		out.ArrayValue = &otlpArray{Values: []otlpValue{}}
		add := func(e attribute.Value) { out.ArrayValue.Values = append(out.ArrayValue.Values, encode(e)) }
		for _, e := range v.AsBoolSlice() {
			add(attribute.BoolValue(e))
		}
		for _, e := range v.AsInt64Slice() {
			add(attribute.Int64Value(e))
		}
		for _, e := range v.AsFloat64Slice() {
			add(attribute.Float64Value(e))
		}
		for _, e := range v.AsStringSlice() {
			add(attribute.StringValue(e))
		}
	default:
		s := v.AsString()
		out.StringValue = &s
	}
	return out
}

// encodeAll is kvs in OTLP/JSON.
func encodeAll(kvs []attribute.KeyValue) []otlpKeyValue {
	out := make([]otlpKeyValue, 0, len(kvs))
	for _, kv := range kvs {
		out = append(out, otlpKeyValue{Key: string(kv.Key), Value: encode(kv.Value)})
	}
	return out
}

// nanos is t as OTLP/JSON's decimal nanoseconds.
func nanos(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

// traces is spans as an OTLP/JSON ExportTraceServiceRequest.
func traces(spans []sdktrace.ReadOnlySpan) string {
	type event struct {
		TimeUnixNano string         `json:"timeUnixNano"`
		Name         string         `json:"name"`
		Attributes   []otlpKeyValue `json:"attributes,omitempty"`
	}
	type status struct {
		Code    int    `json:"code,omitempty"`
		Message string `json:"message,omitempty"`
	}
	type span struct {
		TraceID           string         `json:"traceId"`
		SpanID            string         `json:"spanId"`
		ParentSpanID      string         `json:"parentSpanId,omitempty"`
		Name              string         `json:"name"`
		Kind              int            `json:"kind"`
		StartTimeUnixNano string         `json:"startTimeUnixNano"`
		EndTimeUnixNano   string         `json:"endTimeUnixNano"`
		Attributes        []otlpKeyValue `json:"attributes,omitempty"`
		Events            []event        `json:"events,omitempty"`
		Status            status         `json:"status"`
	}
	type scopeSpans struct {
		Scope otlpScope `json:"scope"`
		Spans []span    `json:"spans"`
	}
	type resourceSpans struct {
		Resource   otlpResource `json:"resource"`
		ScopeSpans []scopeSpans `json:"scopeSpans"`
	}

	// Grouped by scope, for a span another tracer starts under a call's.
	var groups []scopeSpans
	for _, s := range spans {
		out := span{
			TraceID:           s.SpanContext().TraceID().String(),
			SpanID:            s.SpanContext().SpanID().String(),
			Name:              s.Name(),
			Kind:              int(s.SpanKind()),
			StartTimeUnixNano: nanos(s.StartTime()),
			EndTimeUnixNano:   nanos(s.EndTime()),
			Attributes:        encodeAll(s.Attributes()),
		}
		if s.Parent().SpanID().IsValid() {
			out.ParentSpanID = s.Parent().SpanID().String()
		}
		for _, e := range s.Events() {
			out.Events = append(out.Events, event{TimeUnixNano: nanos(e.Time), Name: e.Name, Attributes: encodeAll(e.Attributes)})
		}
		// OTLP numbers its status codes Unset 0, Ok 1, Error 2; Go's are
		// Unset, Error, Ok.
		switch s.Status().Code {
		case codes.Ok:
			out.Status = status{Code: 1}
		case codes.Error:
			out.Status = status{Code: 2, Message: s.Status().Description}
		}
		sc := otlpScope{Name: s.InstrumentationScope().Name, Version: s.InstrumentationScope().Version}
		if i := slices.IndexFunc(groups, func(g scopeSpans) bool { return g.Scope == sc }); i >= 0 {
			groups[i].Spans = append(groups[i].Spans, out)
		} else {
			groups = append(groups, scopeSpans{Scope: sc, Spans: []span{out}})
		}
	}
	body, _ := json.Marshal(struct {
		ResourceSpans []resourceSpans `json:"resourceSpans"`
	}{[]resourceSpans{{Resource: otlpResource{Attributes: encodeAll(resource.Attributes())}, ScopeSpans: groups}}})
	return string(body)
}

// logRecords is records as an OTLP/JSON ExportLogsServiceRequest: slog's
// levels as OTLP severities, DEBUG 5, INFO 9, WARN 13, ERROR 17.
func logRecords(records []record) string {
	type logRecord struct {
		TimeUnixNano         string         `json:"timeUnixNano"`
		ObservedTimeUnixNano string         `json:"observedTimeUnixNano"`
		SeverityNumber       int            `json:"severityNumber"`
		SeverityText         string         `json:"severityText"`
		Body                 otlpValue      `json:"body"`
		Attributes           []otlpKeyValue `json:"attributes,omitempty"`
		TraceID              string         `json:"traceId,omitempty"`
		SpanID               string         `json:"spanId,omitempty"`
	}
	type scopeLogs struct {
		Scope      otlpScope   `json:"scope"`
		LogRecords []logRecord `json:"logRecords"`
	}
	type resourceLogs struct {
		Resource  otlpResource `json:"resource"`
		ScopeLogs []scopeLogs  `json:"scopeLogs"`
	}
	out := make([]logRecord, 0, len(records))
	for _, r := range records {
		lr := logRecord{
			TimeUnixNano:         nanos(r.at),
			ObservedTimeUnixNano: nanos(r.at),
			SeverityNumber:       min(max(int(r.level)+9, 1), 24),
			SeverityText:         r.level.String(),
			Body:                 encode(attribute.StringValue(r.msg)),
			Attributes:           encodeAll(r.attrs),
		}
		if r.span.IsValid() {
			lr.TraceID, lr.SpanID = r.span.TraceID().String(), r.span.SpanID().String()
		}
		out = append(out, lr)
	}
	body, _ := json.Marshal(struct {
		ResourceLogs []resourceLogs `json:"resourceLogs"`
	}{[]resourceLogs{{Resource: otlpResource{Attributes: encodeAll(resource.Attributes())}, ScopeLogs: []scopeLogs{{Scope: otlpScope{Name: scope}, LogRecords: out}}}}})
	return string(body)
}
