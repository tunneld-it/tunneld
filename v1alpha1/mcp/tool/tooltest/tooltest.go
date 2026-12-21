// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package tooltest stands one tool up on a server of its own, served over
// streamable HTTP the way the run serves it, for that tool's tests.
package tooltest

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// Call calls tl with args, a JSON object, reading c: with access on the
// request's context when a token let it in, with none when the secret did.
// It answers the HTTP status and body, as the client would read them. A c
// with no Log logs nowhere.
func Call(t *testing.T, tl tool.Tool, c tool.Context, access *auth.Access, args string) (int, string) {
	t.Helper()
	return CallWithMeta(t, tl, c, access, args, "")
}

// CallWithMeta is Call with meta, a JSON object, as the call's _meta, or
// none when it's "".
func CallWithMeta(t *testing.T, tl tool.Tool, c tool.Context, access *auth.Access, args, meta string) (int, string) {
	t.Helper()
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "tooltest", Version: "0"}, nil)
	tl.Add(s, c)
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{
		Stateless:                  true,
		DisableLocalhostProtection: true,
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if access != nil {
			r = r.WithContext(auth.WithAccess(r.Context(), *access))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	params := `"name":"` + tl.Name + `","arguments":` + args
	if meta != "" {
		params += `,"_meta":` + meta
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{` + params + `}}`
	req, _ := http.NewRequest("POST", srv.URL, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Listed is tl as tools/list shows it, schemas inferred.
func Listed(t *testing.T, tl tool.Tool) *sdk.Tool {
	t.Helper()
	s := sdk.NewServer(&sdk.Implementation{Name: "tooltest", Version: "0"}, nil)
	tl.Add(s, tool.Context{Log: slog.New(slog.DiscardHandler)})
	ct, st := sdk.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(res.Tools) != 1 {
		t.Fatalf("tools/list = %+v, %v; want %s alone", res, err, tl.Name)
	}
	return res.Tools[0]
}

// Origins is raws as a run settles them.
func Origins(t *testing.T, raws ...string) *origins.OriginsImpl {
	t.Helper()
	var opts []origins.Option
	for _, raw := range raws {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		opts = append(opts, origins.WithOrigins(origins.NewOrigin(u)))
	}
	return origins.New(opts...)
}

// Attached is a run's served origins as a test arranges them: its terminals,
// by index.
type Attached struct {
	attach.Attached // the rest, which a tool never asks of it
	Terminals       map[int]attach.Terminal
}

// Terminal is the terminal at index.
func (b Attached) Terminal(index int) (attach.Terminal, bool) {
	t, ok := b.Terminals[index]
	return t, ok
}

// Terminal is a terminal that keeps what it was sent, shows Shows, and has
// printed Prints; each Send prints Reply after it. Its cursors are "@" and
// an offset into Prints; "stale" is one from another log. Err, when set, is
// what Send answers, having kept nothing. Busy, when set, is the command
// Running answers; Commands is what Command and Ended know, by cursor.
// Runs, when set, is the program Program answers, a container's terminal
// when not; Exited is closed once it has exited.
type Terminal struct {
	Shows    attach.Screen
	Prints   string
	Reply    string
	Err      error
	Busy     *attach.Command
	Commands map[string]attach.Command
	Runs     *attach.Program

	mu     sync.Mutex
	sent   []attach.Input
	at     map[string]int
	waited Waited
}

// Waited is what the last Wait was asked: the reader, the cursor, the
// pattern, the quiet, and how long its context had left.
type Waited struct {
	Reader string
	Cursor string
	Until  string
	Idle   time.Duration
	Left   time.Duration
}

// Send keeps input, in order, moves reader to where Prints ends, answers
// that cursor, and prints Reply.
func (t *Terminal) Send(reader string, input ...attach.Input) (string, error) {
	if t.Err != nil {
		return "", t.Err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sent = append(t.sent, input...)
	end := len(t.Prints)
	t.moved(reader, end)
	t.Prints += t.Reply
	return "@" + strconv.Itoa(end), nil
}

// Run is Send, answering the cursor where the line went in, which is the one
// Send answers.
func (t *Terminal) Run(reader string, input ...attach.Input) (string, string, error) {
	from, err := t.Send(reader, input...)
	return from, from, err
}

// Running is Busy.
func (t *Terminal) Running() (attach.Command, bool) {
	if t.Busy == nil {
		return attach.Command{}, false
	}
	return *t.Busy, true
}

// Command is Commands[cursor].
func (t *Terminal) Command(cursor string) (attach.Command, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.Commands[cursor]
	return c, ok
}

// Program is Runs.
func (t *Terminal) Program() (attach.Program, bool) {
	if t.Runs == nil {
		return attach.Program{}, false
	}
	return *t.Runs, true
}

// Exited is closed when Runs has exited, and never otherwise.
func (t *Terminal) Exited() <-chan struct{} {
	if t.Runs == nil || !t.Runs.Exited {
		return nil
	}
	done := make(chan struct{})
	close(done)
	return done
}

// Ended is closed when Commands knows cursor as ended, and never otherwise.
func (t *Terminal) Ended(_ context.Context, cursor string) <-chan struct{} {
	ended := make(chan struct{})
	if c, ok := t.Command(cursor); ok && c.Ended() {
		close(ended)
	}
	return ended
}

// Screen is Shows.
func (t *Terminal) Screen() attach.Screen { return t.Shows }

// Read is Prints from cursor, or reader's position, moving it to the end.
func (t *Terminal) Read(reader, cursor string) (attach.Output, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	from := t.at[reader]
	switch {
	case cursor == "stale":
		return attach.Output{}, attach.ErrStaleCursor
	case cursor != "":
		n, err := strconv.Atoi(strings.TrimPrefix(cursor, "@"))
		if err != nil || !strings.HasPrefix(cursor, "@") {
			return attach.Output{}, attach.ErrBadCursor
		}
		from = n
	}
	from = max(0, min(from, len(t.Prints)))
	t.moved(reader, len(t.Prints))
	return attach.Output{Text: t.Prints[from:], Cursor: "@" + strconv.Itoa(len(t.Prints))}, nil
}

// Wait keeps what it was asked and answers Read at once, matched when
// until matches it.
func (t *Terminal) Wait(ctx context.Context, reader, cursor string, until *regexp.Regexp, idle time.Duration) (attach.Output, bool, error) {
	w := Waited{Reader: reader, Cursor: cursor, Idle: idle}
	if until != nil {
		w.Until = until.String()
	}
	if deadline, ok := ctx.Deadline(); ok {
		w.Left = time.Until(deadline)
	}
	t.mu.Lock()
	t.waited = w
	t.mu.Unlock()
	got, err := t.Read(reader, cursor)
	return got, err == nil && until != nil && until.MatchString(got.Text), err
}

// moved puts reader at offset at. Called with mu held.
func (t *Terminal) moved(reader string, at int) {
	if t.at == nil {
		t.at = map[string]int{}
	}
	t.at[reader] = at
}

// Sent is every step Send was given, in order.
func (t *Terminal) Sent() []attach.Input {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]attach.Input(nil), t.sent...)
}

// LastWait is what the last Wait was asked.
func (t *Terminal) LastWait() Waited {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waited
}
