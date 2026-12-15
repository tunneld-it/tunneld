// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package hooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
	"github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunneld-it/tunneld/v1"
)

// lockedBuffer is a bytes.Buffer safe to write from several goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// served is a HooksImpl serving on loopback for the test, its records in a
// directory of its own and the stream it logs them to kept, with a client over HTTP/2
// without TLS and one over HTTP/1.1, and the stand-in run it drives.
type served struct {
	run    *fakeStart
	h      *HooksImpl
	dir    string
	logged *lockedBuffer
	base   string
	h2     hooksv1connect.HooksServiceClient
	h1     hooksv1connect.HooksServiceClient
}

func serve(t *testing.T, opts ...Option) served {
	t.Helper()
	s := serveBare(t, opts...)
	s.h.Handle(t.Context(), s.run.Run)
	return s
}

// serveBare is serve with no Lifecycle handed over: a run hook waits for
// one.
func serveBare(t *testing.T, opts ...Option) served {
	t.Helper()
	s := served{dir: t.TempDir(), logged: &lockedBuffer{}, run: &fakeStart{}}
	s.h = New(append([]Option{WithDir(s.dir), WithRecordsTo(s.logged), WithListener(listen(t))}, opts...)...)
	addr, err := s.h.Serve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.base = "http://" + addr.String() + "/_tunneld"
	h2 := new(http.Protocols)
	h2.SetUnencryptedHTTP2(true)
	s.h2 = hooksv1connect.NewHooksServiceClient(&http.Client{Transport: &http.Transport{Protocols: h2}}, s.base)
	s.h1 = hooksv1connect.NewHooksServiceClient(http.DefaultClient, s.base)
	return s
}

// TestServeAnswersWhatItIsAnswering pins the end of the hooks' server: a
// run hook still being answered when its context ends, or Close is called,
// is answered, not dropped (here with the run's failure), and then nothing
// more is.
func TestServeAnswersWhatItIsAnswering(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("lifecycle hooks are not run on Windows")
	}
	for _, end := range []string{"context", "Close"} {
		t.Run(end, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := New(WithDir(t.TempDir()), WithRecordsTo(io.Discard), WithHooksDir(t.TempDir()), WithListener(listen(t)))
			addr, err := h.Serve(ctx)
			if err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			h.Handle(ctx, func(context.Context, map[string]string) error {
				<-release
				return errors.New("create refused")
			})
			answered := make(chan string, 1)
			go func() {
				code, body := post(t, served{base: "http://" + addr.String() + "/_tunneld"}, "run", "{}")
				answered <- fmt.Sprint(code, " ", body)
			}()
			time.Sleep(100 * time.Millisecond)
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				if end == "context" {
					cancel()
				} else {
					_ = h.Close()
				}
			}()
			time.Sleep(100 * time.Millisecond)
			close(release)
			select {
			case got := <-answered:
				if !strings.HasPrefix(got, "500 ") || !strings.Contains(got, "create refused") {
					t.Errorf("run = %q, want a 500 saying why", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("run never answered")
			}
			<-closed
			if res, err := http.Get("http://" + addr.String() + "/"); err == nil {
				res.Body.Close()
				t.Errorf("the hooks still answer once %s ended them", end)
			}
		})
	}
}

// TestServe pins where the hooks answer: HooksService under the control
// path, over HTTP/2 without TLS and over HTTP/1.1 for a unary call; anything
// else on the listener a 404.
func TestServe(t *testing.T) {
	s := serve(t)
	for _, client := range []hooksv1connect.HooksServiceClient{s.h1, s.h2} {
		_, err := client.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: strings.Repeat("ab", 16)}))
		if connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("Output of no command = %v, want NotFound: the service answered", err)
		}
	}
	for _, path := range []string{"/", "/tunneld.hooks.v1.HooksService/Output", "/_tunneld/mcp", "/_tunneld/ping"} {
		res, err := http.Get(strings.TrimSuffix(s.base, "/_tunneld") + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, res.StatusCode)
		}
	}
}

// fakeStart stands in for the run's start: it counts its Runs, keeps the env
// the last was handed, says each on log when one is named, and answers err.
type fakeStart struct {
	mu   sync.Mutex
	runs int
	env  map[string]string
	log  string
	err  error
}

func (f *fakeStart) Run(_ context.Context, env map[string]string) error {
	f.mu.Lock()
	f.runs++
	f.env = env
	f.mu.Unlock()
	if f.log != "" {
		file, _ := os.OpenFile(f.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		_, _ = file.WriteString("lifecycle run\n")
		_ = file.Close()
	}
	return f.err
}

func (f *fakeStart) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

// TestHandle pins where the run's start goes: hooks never served start it at
// once, and hooks served where scripts aren't run start it beside the
// caller; hooks served keep it for the provider's run hook, starting
// nothing.
func TestHandle(t *testing.T) {
	l := &fakeStart{}
	New().Handle(t.Context(), l.Run)
	if l.count() != 1 {
		t.Errorf("hooks never served ran it %d times, want once, at once", l.count())
	}
	l = &fakeStart{}
	serveBare(t).h.Handle(t.Context(), l.Run)
	want := 0
	if runtime.GOOS == "windows" {
		want = 1
	}
	for deadline := time.Now().Add(5 * time.Second); l.count() != want && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if l.count() != want {
		t.Errorf("hooks served ran it %d times, want %d", l.count(), want)
	}
}

// TestNetwork pins what an address listens on: IPv4 alone for an IPv4 host,
// the wildcard included; Go's "tcp" for any other, or none.
func TestNetwork(t *testing.T) {
	for addr, want := range map[string]string{
		"0.0.0.0:32768":            "tcp4",
		"127.0.0.1:32768":          "tcp4",
		":32768":                   "tcp",
		"[::]:32768":               "tcp",
		"[::1]:32768":              "tcp",
		"[::ffff:127.0.0.1]:32768": "tcp",
		"localhost:32768":          "tcp",
		"32768":                    "tcp",
	} {
		if got := network(addr); got != want {
			t.Errorf("network(%q) = %q, want %q", addr, got, want)
		}
	}
}

// TestServeLogs pins the listener's own lines at debug: every connection as
// it is accepted, one that never makes a request included, and every request
// as it arrives, before it is answered; and 0.0.0.0 listening on IPv4 alone.
func TestServeLogs(t *testing.T) {
	logged := &lockedBuffer{}
	t.Setenv(v1.HooksAddrEnv, "0.0.0.0:0")
	h := New(WithDir(t.TempDir()), WithLog(slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	addr, err := h.Serve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if ip := addr.(*net.TCPAddr).IP; ip.To4() == nil || !strings.HasPrefix(addr.String(), "0.0.0.0:") {
		t.Errorf("0.0.0.0 listens on %s, want IPv4 alone", addr)
	}
	port := addr.(*net.TCPAddr).Port

	c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	res, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/nowhere", port), "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("/nowhere = %d, want 404", res.StatusCode)
	}

	want := []string{`msg="hooks connection" remote=127.0.0.1:`, `msg="hooks request" method=POST path=/nowhere remote=127.0.0.1:`, "proto=HTTP/1.1"}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got := logged.String(); strings.Count(got, "hooks connection") >= 2 && containsAll(got, want) {
			return
		}
	}
	t.Errorf("logged:\n%s\nwant two connections, the request, each with its remote", logged.String())
}

func containsAll(s string, subs []string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

// TestNewBinds pins the listener New makes: v1.HooksAddrEnv's address bound
// at once, so a ready asked before Serve waits and is answered once it
// serves, rather than refused; Close lets go of it unserved; a bind refused is
// Serve's error, never hooks not served; and none without the variable.
func TestNewBinds(t *testing.T) {
	t.Setenv(v1.HooksAddrEnv, "127.0.0.1:0")
	h := New(WithDir(t.TempDir()), WithHooksDir(t.TempDir()))
	bound := h.listener.Addr().String()
	h.Handle(t.Context(), (&fakeStart{}).Run)
	answered := make(chan int, 1)
	go func() {
		res, err := http.Post("http://"+bound+LifecyclePaths["aws.microvm"]+"ready", "text/plain", nil)
		if err != nil {
			answered <- 0
			return
		}
		_ = res.Body.Close()
		answered <- res.StatusCode
	}()
	select {
	case code := <-answered:
		t.Fatalf("answered %d before Serve, want it waiting", code)
	case <-time.After(200 * time.Millisecond):
	}
	if addr, err := h.Serve(t.Context()); err != nil || addr.String() != bound {
		t.Fatalf("Serve = %v, %v; want the bound %s", addr, err, bound)
	}
	want := http.StatusOK
	if runtime.GOOS == "windows" {
		want = http.StatusNotImplemented
	}
	select {
	case code := <-answered:
		if code != want {
			t.Errorf("ready = %d once served, want %d", code, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ready never answered once served")
	}

	closed := New(WithDir(t.TempDir()))
	was := closed.listener.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if c, err := net.Dial("tcp", was); err == nil {
		_ = c.Close()
		t.Errorf("Close left %s bound", was)
	}
	if addr, err := closed.Serve(t.Context()); addr != nil || err != nil {
		t.Errorf("Serve after Close = %v, %v; want nothing served", addr, err)
	}

	taken := listen(t)
	t.Setenv(v1.HooksAddrEnv, taken.Addr().String())
	if _, err := New(WithDir(t.TempDir())).Serve(t.Context()); err == nil {
		t.Error("Serve with its address taken = nil, want the bind's error")
	}

	t.Setenv(v1.HooksAddrEnv, "")
	if addr, err := New(WithDir(t.TempDir())).Serve(t.Context()); addr != nil || err != nil {
		t.Errorf("Serve with no address = %v, %v; want nothing served", addr, err)
	}
}

// listen is a loopback listener for a test's hooks.
func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// TestHold pins where the hooks' own lines go once held, before Serve: a
// hook's line on the logger handed over, its scripts' output on the writer;
// Exec's records where they were.
func TestHold(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	script(t, dir, "50-say", `echo "said $1"`)
	records, logged, out := &lockedBuffer{}, &lockedBuffer{}, &lockedBuffer{}
	h := New(WithDir(t.TempDir()), WithRecordsTo(records), WithHooksDir(dir), WithListener(listen(t)))
	h.Hold(slog.New(slog.NewTextHandler(logged, nil)), out)
	addr, err := h.Serve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.Handle(t.Context(), (&fakeStart{}).Run)
	res, err := http.Post("http://"+addr.String()+LifecyclePaths["aws.microvm"]+"ready", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("ready = %d", res.StatusCode)
	}
	if !strings.Contains(out.String(), "hooks.d/50-say ready: said ready") || strings.Contains(records.String(), "said ready") {
		t.Errorf("out = %q, records = %q; want the script's line on out alone", out.String(), records.String())
	}
	if !strings.Contains(logged.String(), "msg=hook hook=ready status=200") {
		t.Errorf("logged = %q, want the hook's line", logged.String())
	}

	h2 := hooksv1connect.NewHooksServiceClient(&http.Client{Transport: &http.Transport{Protocols: func() *http.Protocols { p := new(http.Protocols); p.SetUnencryptedHTTP2(true); return p }()}}, "http://"+addr.String()+"/_tunneld")
	stream := h2.Exec(t.Context())
	if err := stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "echo from-exec"}}}}); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseRequest()
	for {
		if _, err := stream.Receive(); err != nil {
			break
		}
	}
	if !strings.Contains(records.String(), "tunneld.exec") || strings.Contains(out.String(), "tunneld.exec") {
		t.Errorf("records = %q, out = %q; want Exec's records where they were, none on out", records.String(), out.String())
	}
}
