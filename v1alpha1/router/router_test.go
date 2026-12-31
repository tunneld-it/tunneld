// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package router

// The routing rules moved here from libtunnel's reverse proxy (#176), and
// their tests came with them: each builds the router directly and speaks
// plain HTTP to its listener — no tunnel, no edge.

import (
	"archive/tar"
	"archive/zip"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"connectrpc.com/connect"
	"github.com/cloudflare/cloudflared/connection"
	"github.com/cloudflare/cloudflared/tunnelrpc"
	"github.com/cloudflare/cloudflared/tunnelrpc/pogs"
	"github.com/google/uuid"
	gorillaws "github.com/gorilla/websocket"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
	"github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/hooks"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
	"github.com/tunneld-it/tunneld/v1alpha1/tunnel"
	"github.com/tunneld-it/tunneld/v1alpha1/util/signutil"
	"golang.org/x/net/http2"
	"golang.org/x/net/websocket"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"
)

// The contract this implements is asserted in v1alpha1, which imports this
// package; naming it here would be the cycle.

// echo is an origin that answers with its name and the query it was
// forwarded, which is everything routing can change about a request.

// loopbackTLS dials addr over TLS offering protos, skipping the certificate
// check on a loopback address and nowhere else: the router's listener is TLS
// under a self-signed certificate.
func loopbackTLS(ctx context.Context, network, addr string, protos ...string) (net.Conn, error) {
	host, _, _ := net.SplitHostPort(addr)
	ip := net.ParseIP(host)
	return (&tls.Dialer{Config: &tls.Config{ServerName: host, NextProtos: protos, InsecureSkipVerify: ip != nil && ip.IsLoopback()}}).DialContext(ctx, network, addr)
}

// loopback is what a test asks the router through, over HTTP/1.1.
var loopback = &http.Client{Transport: &http.Transport{
	DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return loopbackTLS(ctx, network, addr)
	},
}}

func echo(t *testing.T, name string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s|%s", name, r.URL.RawQuery)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// listOf is the servers as an origin list, the way the attacher hands one over.
func listOf(t *testing.T, srvs ...*httptest.Server) v1.Origins {
	t.Helper()
	listed := make([]v1.Origin, len(srvs))
	for i, srv := range srvs {
		u, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		listed[i] = origins.NewOrigin(u)
	}
	return origins.New(origins.WithOrigins(listed...))
}

// route stands the router up over list for the life of the test and returns
// the base URL a client dials.
func route(t *testing.T, list v1.Origins, log *slog.Logger) string {
	t.Helper()
	r := New()
	u, err := r.Route(t.Context(), WithOrigins(list), WithLog(log))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	return strings.TrimSuffix(u.String(), "/")
}

// ids is s with each {i} in it the ID of list's origin i, the way an address
// names it.
func ids(list v1.Origins, s string) string {
	for i, o := range list.All() {
		s = strings.ReplaceAll(s, "{"+strconv.Itoa(i)+"}", o.ID())
	}
	return s
}

// get sends one request with the headers a case names and returns the body.
func get(t *testing.T, client *http.Client, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// TestRouteALoneOriginIsRouted pins that one origin with nothing in front of
// it is routed like any other run, so tunneld's control path answers on every
// tunnel — and that its own ?<id>, which every address names, is consumed as
// with several, while a bare parameter naming no origin is the application's
// own and reaches it untouched.
func TestRouteALoneOriginIsRouted(t *testing.T) {
	list := listOf(t, echo(t, "solo"))
	r := New()
	got, err := r.Route(t.Context(), WithOrigins(list))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	if got.Host == list.At(0).URL().Host {
		t.Fatalf("Route() = %v, the origin itself; want the router in front of it", got)
	}
	base := strings.TrimSuffix(got.String(), "/")
	id := list.At(0).ID()
	for path, want := range map[string]string{"/?1&x": "solo|1&x", "/?" + id: "solo|", "/?" + id + "&x=y": "solo|x=y", "/_tunneld/ping": "pong"} {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		if _, body := get(t, loopback, req); body != want {
			t.Errorf("GET %s = %q, want %q", path, body, want)
		}
	}
}

// TestRouteNothingStillServes pins that an empty list, and no list at all,
// are served: the control path answers, and anything else is a 404 until
// there is an origin to reach.
func TestRouteNothingStillServes(t *testing.T) {
	for name, opts := range map[string][]Option{
		"empty list": {WithOrigins(origins.New())},
		"no list":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := New().Route(t.Context(), opts...)
			if err != nil {
				t.Fatalf("Route() = %v, want the router up with no origins", err)
			}
			base := strings.TrimSuffix(got.String(), "/")
			req, _ := http.NewRequest(http.MethodGet, base+"/_tunneld/ping", nil)
			if _, body := get(t, loopback, req); body != "pong" {
				t.Errorf("GET /_tunneld/ping = %q, want pong", body)
			}
			res, err := loopback.Get(base + "/")
			if err != nil {
				t.Fatalf("GET /: %v", err)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get(emptyHeader) != "0" {
				t.Errorf("GET / = %d, %s %q; want 503, marked 0", res.StatusCode, emptyHeader, res.Header.Get(emptyHeader))
			}
		})
	}
}

// TestOptions pins where a route's facts come from: New's defaults, then what
// New was given, then what Route is given for that route alone — on a copy,
// so the next route starts from the router's own again.
func TestOptions(t *testing.T) {
	if r := New(); r.Origins() != nil || r.mux == nil || r.log != discard {
		t.Errorf("New() = origins %v, mux made %v, discarding %v; want none, true, true",
			r.Origins(), r.mux != nil, r.log == discard)
	}
	if r := New(WithLog(nil)); r.log != discard {
		t.Error("WithLog(nil) replaced the logger, want the one it had kept")
	}

	// Which origin a route reaches is what answers through it.
	reaches := func(t *testing.T, r *RouterImpl, opts ...Option) string {
		t.Helper()
		u, err := r.Route(t.Context(), opts...)
		if err != nil {
			t.Fatalf("Route: %v", err)
		}
		req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
		_, body := get(t, loopback, req)
		return body
	}
	a, b := listOf(t, echo(t, "A")), listOf(t, echo(t, "B"))
	r := New(WithOrigins(a))
	t.Cleanup(r.Cancel)
	if got := reaches(t, r); got != "A|" {
		t.Errorf("Route() with New's origins reaches %q, want A", got)
	}
	if got := reaches(t, r, WithOrigins(b)); got != "B|" {
		t.Errorf("Route(WithOrigins(b)) reaches %q, want B", got)
	}
	if r.Origins() != a {
		t.Error("a route's options changed the router's own, want them applied to that route alone")
	}
	if got := reaches(t, r); got != "A|" {
		t.Errorf("the route after one with its own origins reaches %q, want New's (A)", got)
	}
}

// TestControlPath pins the prefix tunneld keeps for itself: under it the
// router's own mux answers, and what it has no pattern for is a 404 rather
// than an origin's page; everywhere else — paths a mux would clean included —
// the request reaches an origin exactly as it was sent. A lone origin has the
// ControlPath too.
func TestControlPath(t *testing.T) {
	// pathOf answers with its name and the path it was sent, unclean or not.
	pathOf := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "%s|%s", name, r.URL.EscapedPath())
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	r := New()
	u, err := r.Route(t.Context(), WithOrigins(listOf(t, pathOf("A"), pathOf("B"))))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	base := strings.TrimSuffix(u.String(), "/")
	// A redirect answered is the result, not something to follow.
	noFollow := &http.Client{Transport: loopback.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	for name, tc := range map[string]struct {
		method     string
		path       string
		wantStatus int
		wantBody   string
	}{
		"ping":                     {"GET", "/_tunneld/ping", 200, "pong"},
		"ping answers HEAD as GET": {"HEAD", "/_tunneld/ping", 200, ""},
		"ping by another method needs the secret":  {"POST", "/_tunneld/ping", 401, ""},
		"an unregistered one is not the origin's":  {"GET", "/_tunneld/nope", 401, ""},
		"the root needs the secret":                {"GET", "/_tunneld/", 401, ""},
		"the prefix without its slash is the root": {"GET", "/_tunneld", 401, ""},
		"a lookalike prefix is the origin's":       {"GET", "/_tunneldx", 200, "A|/_tunneldx"},
		"a doubled slash reaches the origin":       {"GET", "/a//b", 200, "A|/a//b"},
		"a dot segment reaches the origin":         {"GET", "/a/../b", 200, "A|/a/../b"},
	} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, base+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, body := get(t, noFollow, req)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s %s = %d %q, want %d", tc.method, tc.path, resp.StatusCode, body, tc.wantStatus)
			}
			if tc.wantBody != "" && body != tc.wantBody {
				t.Errorf("%s %s = %q, want %q", tc.method, tc.path, body, tc.wantBody)
			}
			if tc.wantStatus >= 400 && strings.Contains(body, "|") {
				t.Errorf("%s %s reached an origin (%q), want the prefix kept from them", tc.method, tc.path, body)
			}
			if tc.path == "/_tunneld/ping" && tc.wantStatus == 200 {
				if got := resp.Header.Get("Cache-Control"); got != "no-store" {
					t.Errorf("ping Cache-Control = %q, want no-store: every ping is asked of this process", got)
				}
			}
		})
	}
	u, err = r.Route(t.Context(), WithOrigins(listOf(t, pathOf("solo"))))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, strings.TrimSuffix(u.String(), "/")+"/_tunneld/ping", nil)
	if _, body := get(t, loopback, req); body != "pong" {
		t.Errorf("a lone origin's ping = %q, want pong", body)
	}
}

// TestControlStatus pins the ControlPath's own answers, to the secret alone,
// at the prefix with or without its slash: GET is the run as JSON — its
// version, the provider, the machine from the run's .env, and every origin by
// its ID at its address, never an origin's arguments or URI — and DELETE ends
// the run.
func TestControlStatus(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	list := origins.New(origins.WithOrigins(
		origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:3000"}),
		origins.NewOrigin(&url.URL{Scheme: "exec", Path: "/usr/bin/k9s", RawQuery: "arg=--readonly"}),
	))
	c := cache.New(cache.WithDir(t.TempDir()))
	c.Save(cache.WithOrigins(list), cache.WithToken("token"), cache.WithSecret(secret), cache.WithTracking(map[string]string{
		"TUNNELD_HOSTNAME": "0tabc.tunneld.domain", "TUNNELD_VERSION": "v0.1.126", "HOSTNAME": "box.local", "USERNAME": "christian", "PID": "16653", "PWD": "/work",
	}))
	ended := make(chan struct{}, 4)
	r := New(WithCache(c), WithOrigin(func() string { return "https://tunneld.to" }), WithEnd(func() { ended <- struct{}{} }))
	u, err := r.Route(t.Context(), WithOrigins(list))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	base := strings.TrimSuffix(u.String(), "/")
	want := `{"version":"v0.1.126","provider":"https://tunneld.to",` +
		`"machine":{"tunnel":"0tabc.tunneld.domain","hostname":"box.local","username":"christian","pid":16653,"pwd":"/work"},` +
		`"origins":[{"scheme":"http","ref":"localhost:3000","id":"` + list.At(0).ID() + `","address":"https://0tabc.tunneld.domain/?` + list.At(0).ID() + `"},` +
		`{"scheme":"exec","ref":"/usr/bin/k9s","id":"` + list.At(1).ID() + `","address":"https://0tabc.tunneld.domain/?` + list.At(1).ID() + `"}]}` + "\n"
	for _, path := range []string{"/_tunneld/", "/_tunneld"} {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		if resp, body := get(t, loopback, req); resp.StatusCode != http.StatusUnauthorized || body != "" {
			t.Errorf("GET %s without the secret = %d %q, want a bare 401", path, resp.StatusCode, body)
		}
		req.Header.Set("Authorization", tokenOf(secret))
		resp, body := get(t, loopback, req)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("GET %s = %d %s, want 200 application/json", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		if body != want {
			t.Errorf("GET %s =\n%s\nwant\n%s", path, body, want)
		}
		if strings.Contains(body, "--readonly") || strings.Contains(body, "exec:///") {
			t.Errorf("GET %s = %s, want no arguments and no URI", path, body)
		}
	}
	// DELETE ends the run, to the secret alone, at either spelling.
	for _, path := range []string{"/_tunneld", "/_tunneld/"} {
		req, _ := http.NewRequest(http.MethodDelete, base+path, nil)
		if resp, _ := get(t, loopback, req); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("DELETE %s without the secret = %d, want 401", path, resp.StatusCode)
		}
		req.Header.Set("Authorization", tokenOf(secret))
		if resp, _ := get(t, loopback, req); resp.StatusCode != http.StatusAccepted {
			t.Errorf("DELETE %s = %d, want 202", path, resp.StatusCode)
		}
		// Ended once for each DELETE the secret sends.
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatalf("DELETE %s with the secret did not end the run", path)
		}
	}
	if n := len(ended); n != 0 {
		t.Errorf("ended %d more times, want once per DELETE with the secret and never without", n)
	}
	// A router with nothing to end answers it as any unregistered request.
	plain := New(WithCache(c))
	pu, err := plain.Route(t.Context(), WithOrigins(list))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(plain.Cancel)
	req, _ := http.NewRequest(http.MethodDelete, strings.TrimSuffix(pu.String(), "/")+"/_tunneld/", nil)
	req.Header.Set("Authorization", tokenOf(secret))
	if resp, _ := get(t, loopback, req); resp.StatusCode != http.StatusNotFound {
		t.Errorf("DELETE with nothing to end = %d, want 404", resp.StatusCode)
	}
}

// cacheOf stands in for a run's cache: its one endpoint, GET path+".env", answers
// with the file it saved, and a cache with no file has no endpoints at all;
// Secret is the secret it saved with. What the real cache's endpoints say is
// the cache package's to pin; here it is only which cache is answering.
type cacheOf struct {
	file   string
	secret []byte
	key    string
}

func (c cacheOf) Handlers(path string) map[string]func(http.ResponseWriter, *http.Request) {
	if c.file == "" {
		return nil
	}
	return map[string]func(http.ResponseWriter, *http.Request){
		"GET " + path + ".env": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, c.file) },
	}
}
func (c cacheOf) Secret() []byte { return c.secret }

// The rest of cache.Cache, which the router never asks of it.
func (cacheOf) Load(...cache.Option) string   { return "" }
func (cacheOf) Save(...cache.Option)          {}
func (cacheOf) String() string                { return "" }
func (cacheOf) Token() <-chan string          { return nil }
func (cacheOf) Mutable(string) (string, bool) { return "", false }
func (cacheOf) SetMutable(string, string)     {}
func (c cacheOf) Key() string                 { return c.key }
func (cacheOf) Path(v1.Origins) string        { return "" }

// runKey is the key cacheOf names its run by in these tests.
const runKey = "0123456789abcdef"

// tokenOf is the Authorization header that secret authorizes.
func tokenOf(secret []byte) string {
	return "token " + base64.StdEncoding.EncodeToString(secret)
}

// controlOf routes r over one origin and returns the ControlPath URL of
// path under it.
func controlOf(t *testing.T, r *RouterImpl, path string, opts ...Option) string {
	t.Helper()
	u, err := r.Route(t.Context(), append([]Option{WithOrigins(listOf(t, echo(t, "A")))}, opts...)...)
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	return strings.TrimSuffix(u.String(), "/") + ControlPath + path
}

// ask sends method to url with auth as its Authorization header, if any.
func ask(t *testing.T, method, url, auth string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	return get(t, loopback, req)
}

// TestAgentShell pins watching the agent shell from the ControlPath, behind
// the secret, the shell a real attacher serves: GET ControlPath asking for
// text/html is its page, alive its /alive, and attach a socket that reaches
// it read-only, so a watcher's keystroke never reaches the program. The page
// asks for those under its own address, whichever that is. Without
// the secret, refused; without asking for HTML, the JSON; with no agent
// shell, the JSON and a 404.
func TestAgentShell(t *testing.T) {
	secret := []byte("s3cr3t")
	program := stillTarget{typed: make(chan string, 8)}
	attached, err := attach.New(attach.WithTargets(stillTargets{program})).Attach(t.Context(), origins.New(), discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = attached.Close() })
	shell, err := attached.AgentShell(origins.NewOrigin(&url.URL{Scheme: "exec", Path: "/bin/sh"}))
	if err != nil {
		t.Fatal(err)
	}
	attached.Start()
	status := controlOf(t, New(), "", WithCache(cacheOf{"x\n", secret, runKey}), WithAgentShell(shell))
	base := strings.TrimSuffix(status, "/")
	html := func(path, auth string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", path, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		return get(t, loopback, req)
	}
	for _, path := range []string{base, status, status + "?w=1"} {
		if resp, body := html(path, tokenOf(secret)); resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || !strings.Contains(body, "true  ? location.pathname") {
			t.Errorf("GET %s = %d %s, want the agent shell's page, as a watch page", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	if resp, _ := ask(t, "GET", status+"alive", tokenOf(secret)); resp.StatusCode != 200 {
		t.Errorf("GET %salive = %d, want 200", status, resp.StatusCode)
	}
	if resp, _ := html(status, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the page without the secret = %d, want 401", resp.StatusCode)
	}
	if resp, body := ask(t, "GET", status, tokenOf(secret)); !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || !strings.Contains(body, `"origins"`) {
		t.Errorf("GET %s asking for no HTML = %s %q, want the JSON", status, resp.Header.Get("Content-Type"), body)
	}

	dialer := gorillaws.Dialer{
		Subprotocols: []string{"v4.channel.k8s.io"},
		NetDialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return loopbackTLS(ctx, network, addr, "http/1.1")
		},
	}
	header := http.Header{"Authorization": {tokenOf(secret)}}
	watcher, resp, err := dialer.Dial("wss"+strings.TrimPrefix(status, "https")+"attach", header)
	if err != nil {
		t.Fatalf("a socket at %sattach: %v", status, err)
	}
	_ = resp.Body.Close()
	t.Cleanup(func() { _ = watcher.Close() })
	if err := watcher.WriteMessage(gorillaws.BinaryMessage, []byte("\x00w")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-program.typed:
		t.Errorf("a watcher's key reached the program as %q, want nothing", got)
	case <-time.After(300 * time.Millisecond):
	}

	none := controlOf(t, New(), "", WithCache(cacheOf{"x\n", secret, runKey}))
	if resp, _ := html(none, tokenOf(secret)); !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("the page with no agent shell = %s, want the JSON", resp.Header.Get("Content-Type"))
	}
	if resp, _ := ask(t, "GET", none+"attach", tokenOf(secret)); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a socket with no agent shell = %d, want 404", resp.StatusCode)
	}
}

// stillTarget is a program that holds its terminal open and says nothing,
// the agent shell as TestAgentShell watches it; typed is what reaches its
// stdin.
type stillTarget struct{ typed chan string }

func (stillTarget) Name() string   { return "sh" }
func (stillTarget) Origin() string { return "exec:///bin/sh" }
func (stillTarget) TTY() bool      { return true }
func (stillTarget) Stdin() bool    { return true }
func (stillTarget) Close() error   { return nil }
func (s stillTarget) AttachContainer(_ context.Context, _, _, _ string, in io.Reader, _, _ io.WriteCloser, _ bool, _ <-chan remotecommand.TerminalSize) error {
	buf := make([]byte, 256)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			s.typed <- string(buf[:n])
		}
		if err != nil {
			return nil
		}
	}
}

// stillTargets answers exec:// on this machine with its one program.
type stillTargets struct{ program stillTarget }

func (stillTargets) Scheme() v1.Scheme     { return v1.ExecScheme }
func (stillTargets) Provider() v1.Provider { return "" }
func (s stillTargets) Open(context.Context, v1.Origin, *slog.Logger) (attach.Target, error) {
	return s.program, nil
}

// TestAuthorize pins what guards the ControlPath: everything under it but
// ping (by GET or HEAD) needs "Authorization: token <base64 secret>", the
// secret the cache holds; anything else is a bare 401 before the mux is
// asked, so an unregistered path is no different from a registered one, and
// a method ping does not take is no different from a path. With no secret,
// nothing but ping answers — not even to a token of nothing.
func TestAuthorize(t *testing.T) {
	secret := []byte("s3cr3t")
	env := controlOf(t, New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", secret, runKey})), ".env")
	nope := strings.TrimSuffix(env, ".env") + "nope"
	ping := strings.TrimSuffix(env, ".env") + "ping"
	login := strings.TrimSuffix(env, ".env") + "login"
	logout := strings.TrimSuffix(env, ".env") + "logout"
	// The microVM's hooks are served on a listener of their own, never here,
	// where the tunnel reaches.
	hooks := strings.TrimSuffix(env, ".env") + "tunneld.hooks.v1.HooksService/Exec"
	for name, tc := range map[string]struct {
		method, url, auth string
		wantStatus        int
	}{
		"no header":                      {"GET", env, "", 401},
		"another scheme":                 {"GET", env, "Bearer " + base64.StdEncoding.EncodeToString(secret), 401},
		"a wrong token":                  {"GET", env, tokenOf([]byte("guess")), 401},
		"the secret unencoded":           {"GET", env, "token " + string(secret), 401},
		"the right token":                {"GET", env, tokenOf(secret), 200},
		"an unregistered path, no auth":  {"GET", nope, "", 401},
		"an unregistered path, auth":     {"GET", nope, tokenOf(secret), 404},
		"the hooks are not the router's": {"POST", hooks, tokenOf(secret), 404},
		"ping needs nothing":             {"GET", ping, "", 200},
		"ping by HEAD needs nothing":     {"HEAD", ping, "", 200},
		"ping by POST, no auth":          {"POST", ping, "", 401},
		"ping by POST, auth":             {"POST", ping, tokenOf(secret), 405},
		// No auth here, so nothing is on the mux at login and logout: a 404
		// is the mux asked, a 401 the guard refusing.
		"login by GET reaches the mux":   {"GET", login, "", 404},
		"login by HEAD reaches the mux":  {"HEAD", login, "", 404},
		"login by POST reaches the mux":  {"POST", login, "", 404},
		"logout by POST reaches the mux": {"POST", logout, "", 404},
		"login by PUT, no auth":          {"PUT", login, "", 401},
	} {
		t.Run(name, func(t *testing.T) {
			resp, body := ask(t, tc.method, tc.url, tc.auth)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s %s = %d %q, want %d", tc.method, tc.url, resp.StatusCode, body, tc.wantStatus)
			}
			if tc.wantStatus == 401 && body != "" {
				t.Errorf("a refusal said %q, want a bare 401", body)
			}
			// With no auth handed over, a refusal is still RFC 9728's.
			want := `Bearer resource_metadata="https://` + resp.Request.URL.Host + `/.well-known/oauth-protected-resource"`
			if strings.HasPrefix(tc.auth, "Bearer ") {
				want += `, error="invalid_token"`
			}
			if got := resp.Header.Get("WWW-Authenticate"); tc.wantStatus == 401 && got != want {
				t.Errorf("WWW-Authenticate = %q, want %q", got, want)
			}
		})
	}

	// Over the wire a header's trailing space is trimmed, so "token " never
	// arrives as itself; asked of the guard directly it does, and a secret of
	// nothing still authorizes nothing.
	t.Run("a token of nothing, asked directly", func(t *testing.T) {
		guard := New(WithCache(cacheOf{"x\n", nil, runKey})).authorize(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("the guard let a token of nothing through")
		}))
		req := httptest.NewRequest(http.MethodGet, ControlPath+".env", nil)
		req.Header.Set("Authorization", "token ")
		rec := httptest.NewRecorder()
		guard.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Errorf("a token of nothing = %d, want 401", rec.Code)
		}
	})

	t.Run("no secret, nothing but ping", func(t *testing.T) {
		for _, c := range []Option{WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", nil, runKey}), WithLog(nil)} {
			url := controlOf(t, New(c), ".env")
			for _, auth := range []string{"", "token ", tokenOf(nil)} {
				if resp, _ := ask(t, "GET", url, auth); resp.StatusCode != 401 {
					t.Errorf("GET .env with no secret and %q = %d, want 401", auth, resp.StatusCode)
				}
			}
			if resp, _ := ask(t, "GET", strings.TrimSuffix(url, ".env")+"ping", ""); resp.StatusCode != 200 {
				t.Errorf("ping with no secret = %d, want 200", resp.StatusCode)
			}
		}
	})
}

// TestCacheKeyHeader pins X-Cache-Key: every answer under the ControlPath
// names the run by its cache key — ping, a served endpoint, the mux's own 404,
// and a refusal too — and only a cache that does not know its run yet names
// nothing.
func TestCacheKeyHeader(t *testing.T) {
	secret := []byte("s3cr3t")
	base := strings.TrimSuffix(controlOf(t, New(WithCache(cacheOf{"x\n", secret, runKey})), ""), "/")
	for name, tc := range map[string]struct {
		path, auth string
		want       string
	}{
		"ping":                         {"/ping", "", runKey},
		"a served endpoint":            {"/.env", tokenOf(secret), runKey},
		"the mux's 404":                {"/nope", tokenOf(secret), runKey},
		"a refusal":                    {"/.env", "", runKey},
		"a refusal of an unknown path": {"/nope", "", runKey},
	} {
		t.Run(name, func(t *testing.T) {
			resp, _ := ask(t, "GET", base+tc.path, tc.auth)
			if got := resp.Header.Get(CacheKeyHeader); got != tc.want {
				t.Errorf("GET %s (%d): %s = %q, want %q", tc.path, resp.StatusCode, CacheKeyHeader, got, tc.want)
			}
		})
	}
	t.Run("a cache that does not know its run", func(t *testing.T) {
		url := strings.TrimSuffix(controlOf(t, New(WithCache(cacheOf{"x\n", secret, ""})), ""), "/") + "/ping"
		if resp, _ := ask(t, "GET", url, ""); resp.Header.Values(CacheKeyHeader) != nil {
			t.Errorf("ping named a run the cache does not know: %q", resp.Header.Values(CacheKeyHeader))
		}
	})
}

// TestEnv pins the cache's endpoints under the ControlPath, asked with the
// right token: absent until WithCache puts them on the mux, then answered by
// the cache, under the method it registered them for — a real cache's .env
// is the file it last saved, asked for fresh on every request. WithCache
// applied twice — at New and again for a route — replaces the cache rather
// than registering the pattern twice, which a ServeMux would panic on, and an
// endpoint the replacing cache does not have is a bare 404.
func TestEnv(t *testing.T) {
	secret := []byte("s3cr3t")
	auth := tokenOf(secret)

	t.Run("absent without WithCache", func(t *testing.T) {
		// No cache is no secret, so the refusal comes first.
		if resp, body := ask(t, "GET", controlOf(t, New(), ".env"), auth); resp.StatusCode != 401 || strings.Contains(body, "|") {
			t.Errorf("GET .env = %d %q, want a 401 from the router", resp.StatusCode, body)
		}
	})

	t.Run("the cache answers, under its method", func(t *testing.T) {
		const saved = "TUNNELD_TOKEN='{\"v\":1}'\nTUNNELD_LOG='debug'\n"
		c := cacheOf{saved, secret, runKey}
		if resp, body := ask(t, "GET", controlOf(t, New(WithCache(c)), ".env"), auth); resp.StatusCode != 200 || body != saved {
			t.Errorf("GET .env = %d %q, want the cache's answer", resp.StatusCode, body)
		}
		if resp, _ := ask(t, "POST", controlOf(t, New(WithCache(c)), ".env"), auth); resp.StatusCode != 405 {
			t.Errorf("POST .env = %d, want 405", resp.StatusCode)
		}
	})

	t.Run("a real cache serves the file it wrote", func(t *testing.T) {
		dir := t.TempDir()
		shown := listOf(t, echo(t, "shown"))
		c := cache.New(cache.WithDir(dir))
		url := controlOf(t, New(WithCache(c)), ".env")
		if resp, _ := ask(t, "GET", url, auth); resp.StatusCode != 401 {
			t.Errorf("GET .env before any save = %d, want 401: no secret yet", resp.StatusCode)
		}
		for _, token := range []string{"saved-token", "resaved-token"} {
			c.Save(cache.WithOrigins(shown), cache.WithToken(token), cache.WithSecret(secret),
				cache.WithTracking(map[string]string{"TUNNELD_LOG": "debug"}))
			onDisk, err := os.ReadFile(filepath.Join(dir, shown.Key()+".env"))
			if err != nil {
				t.Fatal(err)
			}
			if _, body := ask(t, "GET", url, auth); body != string(onDisk) {
				t.Errorf("GET .env = %q, want the file on disk:\n%s", body, onDisk)
			}
		}
	})

	t.Run("a real cache's grant PATCHes once, through the router", func(t *testing.T) {
		shown := listOf(t, echo(t, "shown"))
		var applied []string
		c := cache.New(cache.WithDir(t.TempDir()), cache.WithMutable(v1.WWWAuthenticateEnv,
			func(string) error { return nil }, func(v string) { applied = append(applied, v) }))
		c.Save(cache.WithOrigins(shown), cache.WithToken("token"), cache.WithSecret(secret))
		url := controlOf(t, New(WithCache(c)), ".env")
		resp, _ := ask(t, "GET", url, auth)
		grant := resp.Header.Get(v1.GrantHeader)
		if grant == "" {
			t.Fatal("GET .env with the secret issued no grant")
		}
		patch := func() int {
			req, err := http.NewRequest("PATCH", url, strings.NewReader(v1.WWWAuthenticateEnv+"="))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+grant)
			resp, _ := get(t, loopback, req)
			return resp.StatusCode
		}
		if code := patch(); code != 204 || len(applied) != 1 {
			t.Errorf("grant PATCH = %d, applied %q; want 204, once", code, applied)
		}
		if code := patch(); code != 401 || len(applied) != 1 {
			t.Errorf("the grant again = %d, applied %q; want 401, nothing more", code, applied)
		}
	})

	t.Run("applied again, it replaces rather than registers twice", func(t *testing.T) {
		r := New(WithCache(cacheOf{"first\n", secret, runKey}))
		if _, body := ask(t, "GET", controlOf(t, r, ".env", WithCache(cacheOf{"second\n", secret, runKey})), auth); body != "second\n" {
			t.Errorf("GET .env = %q, want the later cache's file", body)
		}
	})

	t.Run("replaced by a cache without it, it is a bare 404", func(t *testing.T) {
		r := New(WithCache(cacheOf{"first\n", secret, runKey}))
		resp, body := ask(t, "GET", controlOf(t, r, ".env", WithCache(cacheOf{"", secret, runKey})), auth)
		if resp.StatusCode != 404 || body != "" {
			t.Errorf("GET .env = %d %q, want a bare 404", resp.StatusCode, body)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})
}

// TestForwardingHeaders pins what an origin is told about where a request
// came from: the forwarding headers the proxy in front sent, passed on as they
// arrived — the stdlib strips them once Rewrite is set, and an origin that
// builds its URLs from X-Forwarded-Proto then says http to an https visitor
// (#201). With one origin and with several, and none invented when none came.
func TestForwardingHeaders(t *testing.T) {
	// told answers with the forwarding headers it was sent, one per line.
	told := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, h := range forwarding {
				fmt.Fprintf(w, "%s=%q\n", h, r.Header.Values(h))
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	sent := map[string]string{
		"Forwarded":         "for=203.0.113.7;proto=https;host=app.tunneld.domain",
		"X-Forwarded-For":   "203.0.113.7",
		"X-Forwarded-Host":  "app.tunneld.domain",
		"X-Forwarded-Proto": "https",
	}
	for name, list := range map[string]v1.Origins{
		"one origin":      listOf(t, told("A")),
		"several origins": listOf(t, told("A"), told("B")),
	} {
		t.Run(name, func(t *testing.T) {
			base := route(t, list, discard)

			req, _ := http.NewRequest(http.MethodGet, base+"/", nil)
			for h, v := range sent {
				req.Header.Set(h, v)
			}
			_, body := get(t, loopback, req)
			for h, v := range sent {
				if want := fmt.Sprintf("%s=%q\n", h, []string{v}); !strings.Contains(body, want) {
					t.Errorf("the origin was not told %s: %q, got:\n%s", h, v, body)
				}
			}

			req, _ = http.NewRequest(http.MethodGet, base+"/", nil)
			_, body = get(t, loopback, req)
			for _, h := range forwarding {
				if want := fmt.Sprintf("%s=%q\n", h, []string(nil)); !strings.Contains(body, want) {
					t.Errorf("with nothing forwarded the origin was told %s anyway:\n%s", h, body)
				}
			}
		})
	}
}

// TestRouteOutlivesItsContextUntilCancelled pins the router's lifetime: it
// keeps serving after the context it was routed under ends — the tunnel
// forwarding here drains past the run — and stops accepting once Cancel is
// called. Watched on the listener itself, polled to a deadline, since the
// close runs on a goroutine of its own and a busy runner may take a while to
// schedule it.
func TestRouteOutlivesItsContextUntilCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r := New()
	u, err := r.Route(ctx, WithOrigins(listOf(t, echo(t, "A"), echo(t, "B"))))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)

	cancel()
	time.Sleep(50 * time.Millisecond) // long enough for a close tied to ctx to have run
	resp, err := loopback.Get(u.String())
	if err != nil {
		t.Fatalf("GET after the context ended: %v, want the router still serving", err)
	}
	resp.Body.Close()

	r.Cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", u.Host, time.Second)
		if err != nil {
			return
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("the router still accepts connections after Cancel")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRouteAnswersForAnOriginNothingListensOn pins what a visitor gets when
// nothing answers the dial: a 503 that says so — a page for a browser loading
// one, a line of text for everything else — rather than the bodiless 502 the
// edge painted its own "Host Error" page over. tunneld :3999 with nothing
// listening, and the person who opened the link could not tell whether the
// tunnel, the edge or the app was down.
//
// Every answer carries Retry-After, is never stored, and is marked as
// tunneld's own so the page can tell it from an origin's own 503. The origin
// is named from the list, never from the request, and the request's path stays
// out of the answer and the warning alike.
func TestRouteAnswersForAnOriginNothingListensOn(t *testing.T) {
	down := echo(t, "B")
	list := listOf(t, echo(t, "A"), down)
	down.Close()
	host := list.At(1).URL().Host
	// A loopback origin is named by its port, the way a person starting a
	// server on it says it.
	_, port, _ := net.SplitHostPort(host)
	where := "port " + port

	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	base := route(t, list, logger)

	// What a browser sends for a page, and what it sends for a frame.
	const browser = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	ask := func(t *testing.T, method, accept, dest string, upgrade bool) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(method, base+ids(list, "/secret-path?{1}&q=%3Cb%3Einjected%3C%2Fb%3E"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "visitor.example"
		req.Header.Set("Referer", "https://referrer.example/")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if dest != "" {
			req.Header.Set("Sec-Fetch-Dest", dest)
		}
		if upgrade {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		return get(t, loopback, req)
	}

	for name, tc := range map[string]struct {
		method, accept, dest string
		upgrade              bool
		page                 bool // the page, rather than the line of text
	}{
		"a browser loading a page":       {method: "GET", accept: browser, dest: "document", page: true},
		"a panel's tile":                 {method: "GET", accept: browser, dest: "iframe", page: true},
		"a HEAD of a page":               {method: "HEAD", accept: browser, dest: "document", page: true},
		"a client from before Sec-Fetch": {method: "GET", accept: "text/html", page: true},
		"curl":                           {method: "GET", accept: "*/*"},
		"nothing accepted in particular": {method: "GET"},
		"a fetch that takes HTML":        {method: "GET", accept: browser, dest: "empty"},
		"an image":                       {method: "GET", accept: "image/avif,image/webp,*/*", dest: "image"},
		"a form's POST":                  {method: "POST", accept: browser, dest: "document"},
		"a WebSocket handshake":          {method: "GET", accept: browser, upgrade: true},
		"a WebSocket handshake, a HEAD":  {method: "HEAD", accept: browser, upgrade: true},
		"a HEAD that does not take HTML": {method: "HEAD", accept: "*/*"},
	} {
		t.Run(name, func(t *testing.T) {
			resp, body := ask(t, tc.method, tc.accept, tc.dest, tc.upgrade)
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", resp.StatusCode)
			}
			for key, want := range map[string]string{
				"Retry-After":     strconv.Itoa(retryAfter),
				"Cache-Control":   "no-store",
				unreachableHeader: host,
			} {
				if got := resp.Header.Get(key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
			kind := "text/plain"
			if tc.page {
				kind = "text/html"
			}
			if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, kind) {
				t.Errorf("Content-Type = %q, want %s", got, kind)
			}
			switch {
			case tc.method == "HEAD":
				if body != "" {
					t.Errorf("a HEAD carried a body: %q", body)
				}
			case tc.page:
				for _, want := range []string{"<title>Nothing is running on " + where + " yet…</title>", "Start a process on " + where + ". This page will automatically refresh.", "Ask whoever shared it to start something on " + where, `data-mark="` + unreachableHeader + `"`} {
					if !strings.Contains(body, want) {
						t.Errorf("page does not say %q:\n%s", want, body)
					}
				}
			default:
				if want := "nothing is running on " + where + " yet: start a process on it, or ask whoever shared this address to\n"; body != want {
					t.Errorf("body = %q, want %q", body, want)
				}
			}
			for _, sent := range []string{"secret-path", "injected", "visitor.example", "referrer.example"} {
				if strings.Contains(body, sent) {
					t.Errorf("the answer carried %q, which the visitor sent", sent)
				}
			}
		})
	}

	got := logs.String()
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, host) {
		t.Errorf("log = %q, want a warning naming %s", got, host)
	}
	if strings.Contains(got, "secret-path") {
		t.Errorf("log = %q, want the request path left out", got)
	}

	// The page asks nothing of any other host: no stylesheet, font, script
	// or image to fetch, only the credit's link, which sends no Referer and
	// hands the page nothing back. And it is kept out of search results.
	t.Run("the page is self-contained", func(t *testing.T) {
		_, page := ask(t, "GET", browser, "document", false)
		for _, want := range []string{
			`<meta name="robots" content="noindex, nofollow">`,
			`<meta name="referrer" content="no-referrer">`,
			`<a href="https://tunneld.to/?utm_source=tunneld&amp;utm_medium=unreachable" target="_blank" rel="noopener noreferrer">`,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("page does not carry %s", want)
			}
		}
		for _, fetches := range []string{"<link", " src=", "@import", "url("} {
			if strings.Contains(page, fetches) {
				t.Errorf("page fetches something (%q)", fetches)
			}
		}
		if n := strings.Count(page, "https://"); n != 1 {
			t.Errorf("page names %d addresses, want only the credit's", n)
		}
	})

	// Something listening that hangs up before it answers is not "nothing
	// listening": it stays the bare 502 it was, and a page claiming the
	// origin is not up would send somebody looking in the wrong place.
	t.Run("an origin that hangs up is still a bare 502", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				conn.Close()
			}
		}()
		rude := &url.URL{Scheme: "http", Host: l.Addr().String()}
		base := route(t, origins.New(origins.WithOrigins(origins.NewOrigin(rude))), discard)
		req, _ := http.NewRequest("GET", base+"/", nil)
		req.Header.Set("Accept", browser)
		resp, body := get(t, loopback, req)
		if resp.StatusCode != http.StatusBadGateway || body != "" || resp.Header.Get(unreachableHeader) != "" {
			t.Errorf("= %d %q, marked %q; want a bare, unmarked 502", resp.StatusCode, body, resp.Header.Get(unreachableHeader))
		}
	})
}

// TestUnanswered pins the dial behind the run's startup line: an http origin
// with something listening answers, one without is reported by its index, in
// order, and an origin tunneld serves itself is not an address and is never
// dialed. A context that has ended answers nothing, since dials failing then
// say nothing about the origins.
func TestUnanswered(t *testing.T) {
	up := echo(t, "up")
	gone, alsoGone := echo(t, "gone"), echo(t, "also gone")
	list := listOf(t, up, gone, up, alsoGone)
	gone.Close()
	alsoGone.Close()
	served := &url.URL{Scheme: "attach", Host: "dockerd", Path: "/api"}
	list = origins.New(origins.WithOrigins(append(list.All(), origins.NewOrigin(served))...))

	if got := New().Unanswered(t.Context(), list); !slices.Equal(got, []int{1, 3}) {
		t.Errorf("Unanswered() = %v, want [1 3]: the two with nothing listening", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := New().Unanswered(ctx, list); got != nil {
		t.Errorf("Unanswered() with its context ended = %v, want nothing", got)
	}
}

// TestRoutePreservesTheHost pins that the Host a request arrived with is the
// one the origin sees: an origin may key on it, and the stdlib default would
// rewrite it to the origin's own address.
func TestRoutePreservesTheHost(t *testing.T) {
	host := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "%s|%s", name, r.Host)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	list := listOf(t, host("A"), host("B"))
	base := route(t, list, discard)
	req, _ := http.NewRequest("GET", base+ids(list, "/?{1}"), nil)
	req.Host = "foo.tunneld.domain"
	if _, body := get(t, loopback, req); body != "B|foo.tunneld.domain" {
		t.Errorf("body = %q, want the inbound Host at origin 1", body)
	}
}

// dialTo sends every origin dial to srv for the rest of the test, so an
// origin can be named anything. It answers, for an address dialed, whether
// that dial was to be public only, and whether it was dialed at all.
func dialTo(t *testing.T, srv *httptest.Server) func(addr string) (public, dialed bool) {
	t.Helper()
	was := dial
	var mu sync.Mutex
	asked := map[string]bool{}
	dial = func(ctx context.Context, network, addr string, public bool) (net.Conn, error) {
		mu.Lock()
		asked[addr] = public
		mu.Unlock()
		return was(ctx, network, srv.Listener.Addr().String(), false)
	}
	t.Cleanup(func() { dial = was })
	return func(addr string) (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		public, ok := asked[addr]
		return public, ok
	}
}

// TestRouteTheFirst pins where a request naming no origin goes: the first
// origin, a plain request and a WebSocket handshake alike, and with the first
// removed, the one after it.
func TestRouteTheFirst(t *testing.T) {
	first, next := echo(t, "first"), echo(t, "next")
	at := func(srv *httptest.Server) *url.URL { u, _ := url.Parse(srv.URL); return u }
	list := origins.New()
	shared := list.Append(origins.NewOrigin(at(first)))
	list.Append(origins.NewOrigin(at(next)))
	base := route(t, list, discard)

	ask := func(upgrade bool) string {
		t.Helper()
		req, _ := http.NewRequest("GET", base+"/", nil)
		if upgrade {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		_, body := get(t, loopback, req)
		return strings.SplitN(body, "|", 2)[0]
	}
	if got := ask(false); got != "first" {
		t.Errorf("GET / reached %s, want the first origin", got)
	}
	if got := ask(true); got != "first" {
		t.Errorf("a handshake naming no origin reached %s, want the first origin", got)
	}
	if _, err := list.Remove(shared.ID()); err != nil {
		t.Fatal(err)
	}
	if got := ask(false); got != "next" {
		t.Errorf("GET / after the first is removed reached %s, want the next", got)
	}
}

// TestRouteAnAddedOrigin pins an origin appended while the run lasts: a run
// with none answers 404 until one is added, then reaches it; a second one
// added is reached at its ?<id> with its own headers in place of the visitor's,
// and, on a public name, dialed public only, while the one the run started
// with and one added on a local name are not.
func TestRouteAnAddedOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s|%s", r.Host, r.Header.Values("X-Api-Key"))
	}))
	t.Cleanup(srv.Close)
	dialed := dialTo(t, srv)
	list := origins.New()
	r := New()
	u, err := r.Route(t.Context(), WithOrigins(list), WithLog(discard))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	base := strings.TrimSuffix(u.String(), "/")
	fetch := func(path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+ids(list, path), nil)
		req.Host = "foo.tunneld.domain"
		req.Header.Set("X-Api-Key", "the visitor's")
		resp, body := get(t, loopback, req)
		return resp.StatusCode, body
	}

	if code, _ := fetch("/"); code != http.StatusServiceUnavailable {
		t.Fatalf("GET / with no origins = %d, want 503", code)
	}
	web, _ := url.Parse("http://web:3000")
	list.Add(origins.NewOrigin(web))
	if code, body := fetch("/"); code != http.StatusOK || body != "foo.tunneld.domain|[the visitor's]" {
		t.Fatalf("GET / once an origin is there = %d %q, want the origin, told what the visitor sent", code, body)
	}

	api, _ := url.Parse("http://api.example.com")
	added := origins.NewOrigin(api)
	added.Headers = http.Header{"X-Api-Key": {"the origin's"}}
	if got := list.Append(added); got.Index != 1 || !got.Added {
		t.Fatalf("Append = %+v, want index 1, added", got)
	}
	if code, body := fetch("/?{1}"); code != http.StatusOK || body != "api.example.com|[the origin's]" {
		t.Errorf("GET /?1 = %d %q, want the added origin, its own Host and only its own X-Api-Key", code, body)
	}
	if code, body := fetch("/?{0}"); code != http.StatusOK || body != "foo.tunneld.domain|[the visitor's]" {
		t.Errorf("GET /?0 = %d %q, want the first origin as before", code, body)
	}
	if public, ok := dialed("api.example.com:80"); !ok || !public {
		t.Errorf("the added origin was dialed %v (public only %v), want public only", ok, public)
	}
	if public, ok := dialed("web:3000"); !ok || public {
		t.Errorf("the run's own origin was dialed %v (public only %v), want any address", ok, public)
	}
	db, _ := url.Parse("http://db:5000")
	list.Append(origins.NewOrigin(db))
	if code, _ := fetch("/?{2}"); code != http.StatusOK {
		t.Errorf("GET /?2 = %d, want the origin added on a local name", code)
	}
	if public, ok := dialed("db:5000"); !ok || public {
		t.Errorf("the origin added on a local name was dialed %v (public only %v), want any address", ok, public)
	}

	// Removed, an origin's ID reaches it no more: it is the application's
	// own parameter, and the first origin answers. The others keep theirs.
	gone := list.At(1).ID()
	if _, err := list.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if code, body := fetch("/?" + gone); code != http.StatusOK || body != "foo.tunneld.domain|[the visitor's]" {
		t.Errorf("GET a removed origin's ?<id> = %d %q, want the first origin", code, body)
	}
	if code, _ := fetch("/?{1}"); code != http.StatusOK || list.At(1).Ref != "db:5000" {
		t.Errorf("GET the next origin's ?<id> after a removal = %d, want it still reached", code)
	}
}

// TestPublicOnly pins the guard an added origin is dialed behind: an address
// on this machine or its network is refused, whatever name led there, and a
// public one is not; the dial itself applies it.
func TestPublicOnly(t *testing.T) {
	for addr, refused := range map[string]bool{
		"127.0.0.1:80":       true,
		"[::1]:80":           true,
		"10.0.0.7:443":       true,
		"169.254.169.254:80": true,
		"100.100.100.100:53": true,
		"8.8.8.8:443":        false,
		"[2606:4700::1]:443": false,
	} {
		if err := publicOnly("tcp", addr, nil); (err != nil) != refused {
			t.Errorf("publicOnly(%s) = %v, want refused %v", addr, err, refused)
		}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	if c, err := dial(t.Context(), "tcp", srv.Listener.Addr().String(), true); err == nil {
		c.Close()
		t.Error("dial public only reached a loopback listener")
	}
	c, err := dial(t.Context(), "tcp", srv.Listener.Addr().String(), false)
	if err != nil {
		t.Fatalf("dial to a loopback listener: %v", err)
	}
	c.Close()
}

// TestRouteARemoteOrigin pins what a remote origin is sent: its own Host,
// since it answers that name only, and the tunnel's in X-Forwarded-Host with
// X-Forwarded-Proto https when the edge sent neither, as it does not. A
// forwarding header that did arrive is kept. A local one, a Compose service
// by name, still sees the visitor's Host and is told nothing invented.
func TestRouteARemoteOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s|%s|%s", r.Host, r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Forwarded-Proto"))
	}))
	t.Cleanup(srv.Close)
	dialTo(t, srv)
	for name, tc := range map[string]struct {
		origin string
		sent   map[string]string
		want   string
	}{
		"remote":                 {"http://api.example.com", nil, "api.example.com|foo.tunneld.domain|https"},
		"remote, forwarded host": {"http://api.example.com", map[string]string{"X-Forwarded-Host": "edge.example", "X-Forwarded-Proto": "http"}, "api.example.com|edge.example|http"},
		"a Compose service":      {"http://web:3000", nil, "foo.tunneld.domain||"},
	} {
		t.Run(name, func(t *testing.T) {
			u, _ := url.Parse(tc.origin)
			base := route(t, origins.New(origins.WithOrigins(origins.NewOrigin(u))), discard)
			req, _ := http.NewRequest(http.MethodGet, base+"/", nil)
			req.Host = "foo.tunneld.domain"
			for h, v := range tc.sent {
				req.Header.Set(h, v)
			}
			if _, body := get(t, loopback, req); body != tc.want {
				t.Errorf("origin saw %q, want %q (Host|X-Forwarded-Host|X-Forwarded-Proto)", body, tc.want)
			}
		})
	}
}

// TestRouteVerifiesARemoteCertificate pins TLS to an https origin: a local
// one is reached whatever its certificate says, a remote one only with a
// certificate any client would trust, since what it is sent may be a
// credential.
func TestRouteVerifiesARemoteCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "tls")
	}))
	t.Cleanup(srv.Close)
	dialTo(t, srv)
	for origin, want := range map[string]int{
		"https://web:443":         http.StatusOK,
		"https://example.com:443": http.StatusBadGateway,
	} {
		u, _ := url.Parse(origin)
		base := route(t, origins.New(origins.WithOrigins(origins.NewOrigin(u))), discard)
		req, _ := http.NewRequest(http.MethodGet, base+"/", nil)
		if resp, _ := get(t, loopback, req); resp.StatusCode != want {
			t.Errorf("%s with a self-signed certificate = %d, want %d", origin, resp.StatusCode, want)
		}
	}
}

// TestUnreachableCreditsTheProvider pins the "nothing is listening" page's
// credit: a link to the provider the router was told of, not a fixed one.
func TestUnreachableCreditsTheProvider(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead, _ := url.Parse("http://" + l.Addr().String())
	l.Close()
	r := New()
	u, err := r.Route(t.Context(), WithOrigins(origins.New(origins.WithOrigins(origins.NewOrigin(dead)))), WithOrigin(func() string { return "https://tunneld.it" }), WithLog(discard))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Dest", "document")
	_, body := get(t, loopback, req)
	if !strings.Contains(body, `<a href="https://tunneld.it/?utm_source=tunneld&amp;utm_medium=unreachable"`) || strings.Contains(body, "tunneld.to") {
		t.Errorf("page credits:\n%s\nwant https://tunneld.it/ and no other provider", body)
	}
}

// TestRouteDialsHTTPSUnverified pins that an https origin is reached however
// its certificate reads: an origin on this machine presents whatever its dev
// server made up.
func TestRouteDialsHTTPSUnverified(t *testing.T) {
	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "tls")
	}))
	t.Cleanup(tlsOrigin.Close)
	list := listOf(t, echo(t, "A"), tlsOrigin)
	base := route(t, list, discard)
	req, _ := http.NewRequest("GET", base+ids(list, "/?{1}"), nil)
	if _, body := get(t, loopback, req); body != "tls" {
		t.Errorf("body = %q, want the https origin's answer", body)
	}
}

// TestMultiOriginRouting pins how a request finds its origin among several:
// the first bare query parameter naming an origin's ID picks it and is
// dropped from the forward, and anything else, a WebSocket handshake
// included, goes to the first origin. A cookie, a Referer and Sec-Fetch-Dest
// route nothing, and no answer sets a cookie.
func TestMultiOriginRouting(t *testing.T) {
	list := listOf(t, echo(t, "A"), echo(t, "B"))
	base := route(t, list, discard)

	for name, tc := range map[string]struct {
		path     string
		cookie   string // a Cookie header sent; "" = none
		referer  string // Referer header; a bare path is prefixed with base
		dest     string // Sec-Fetch-Dest header; "" = not sent
		upgrade  bool   // send a WebSocket handshake's Upgrade/Connection pair
		wantBody string // "<origin name>|<forwarded raw query>"
	}{
		"naked":                 {path: "/", wantBody: "A|"},
		"explicitSecond":        {path: "/?{1}", wantBody: "B|"},
		"explicitKeepsOthers":   {path: "/?{1}&x=y", wantBody: "B|x=y"},
		"firstNamedWins":        {path: "/?{1}&{0}", wantBody: "B|"},
		"valuedParamNotRouting": {path: "/?{1}=foo", wantBody: "A|{1}=foo"},
		"unknownBareNotRouting": {path: "/?abc", wantBody: "A|abc"},
		"anIndexIsNoID":         {path: "/?1", wantBody: "A|1"},
		"cookieIgnored":         {path: "/", cookie: "tunneld-origin={1}", wantBody: "A|"},
		"refererIgnored":        {path: "/asset.js", referer: "/?{1}", wantBody: "A|"},
		"iframeExplicit":        {path: "/?{1}", dest: "iframe", wantBody: "B|"},
		"documentExplicit":      {path: "/?{1}", dest: "document", wantBody: "B|"},
		"websocketExplicit":     {path: "/sock?{1}", upgrade: true, wantBody: "B|"},
		"websocketNaked":        {path: "/sock", referer: "/?{1}", upgrade: true, wantBody: "A|"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.path, tc.cookie, tc.referer = ids(list, tc.path), ids(list, tc.cookie), ids(list, tc.referer)
			tc.wantBody = ids(list, tc.wantBody)
			req, err := http.NewRequest("GET", base+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.cookie != "" {
				req.Header.Set("Cookie", tc.cookie)
			}
			if tc.referer != "" {
				req.Header.Set("Referer", base+tc.referer)
			}
			if tc.dest != "" {
				req.Header.Set("Sec-Fetch-Dest", tc.dest)
			}
			if tc.upgrade {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}
			resp, body := get(t, loopback, req)
			if body != tc.wantBody {
				t.Errorf("body = %q, want %q", body, tc.wantBody)
			}
			if set := resp.Header.Values("Set-Cookie"); len(set) > 0 {
				t.Errorf("Set-Cookie = %q, want none", set)
			}
		})
	}
}

// TestProxyMarksUncachedResponses pins #179: a response whose origin said
// nothing about caching goes out "Cache-Control: no-store", which is what it
// gets on localhost, where no cache stands in front; one whose origin did say
// keeps exactly what it said.
func TestProxyMarksUncachedResponses(t *testing.T) {
	for name, tc := range map[string]struct {
		origin string // the origin's Cache-Control, "" for none
		want   string
	}{
		"silent origin":        {"", "no-store"},
		"origin says max-age":  {"max-age=60", "max-age=60"},
		"origin says no-cache": {"no-cache", "no-cache"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.origin != "" {
					w.Header().Set("Cache-Control", tc.origin)
				}
				io.WriteString(w, "body")
			}))
			t.Cleanup(srv.Close)
			base := route(t, listOf(t, srv), slog.New(slog.DiscardHandler))
			req, _ := http.NewRequest(http.MethodGet, base+"/app.css", nil)
			resp, _ := get(t, loopback, req)
			if got := resp.Header.Values("Cache-Control"); len(got) != 1 || got[0] != tc.want {
				t.Errorf("Cache-Control = %q, want exactly %q", got, tc.want)
			}
		})
	}
}

// TestEveryAnswerIsUnstored pins the rule the router keeps for everything it
// serves, not only what it proxies: an answer that says nothing about
// caching goes out "Cache-Control: no-store" — the MCP server, a control
// endpoint — and
// one that does say keeps exactly what it said, once.
func TestEveryAnswerIsUnstored(t *testing.T) {
	secret := []byte("s3cr3t")
	silent := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "page") })
	says := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		io.WriteString(w, "page")
	})
	for name, tc := range map[string]struct {
		mcp        http.Handler // the MCP server
		path, auth string
		want       string
	}{
		"the MCP server":       {silent, ControlPath + "mcp", tokenOf(secret), "no-store"},
		"the MCP server, says": {says, ControlPath + "mcp", tokenOf(secret), "max-age=60"},
	} {
		t.Run(name, func(t *testing.T) {
			opts := []Option{WithOrigins(listOf(t, echo(t, "A"))), WithCache(cacheOf{"x\n", secret, runKey})}
			opts = append(opts, WithMcp(&mcpOf{tc.mcp}))
			r := New()
			u, err := r.Route(t.Context(), opts...)
			if err != nil {
				t.Fatalf("Route: %v", err)
			}
			t.Cleanup(r.Cancel)
			method := "POST"
			resp, _ := ask(t, method, strings.TrimSuffix(u.String(), "/")+tc.path, tc.auth)
			if got := resp.Header.Values("Cache-Control"); len(got) != 1 || got[0] != tc.want {
				t.Errorf("%s %s = %d, Cache-Control %q; want exactly %q", method, tc.path, resp.StatusCode, got, tc.want)
			}
		})
	}
}

// cacheOf's Bearer: one fixed grant, "g00d", is live.
func (c cacheOf) Owner() string { return "" }

func (c cacheOf) Get(string) string { return "" }

func (c cacheOf) Bearer(r *http.Request) (string, bool, error) {
	return "", r.Header.Get("Authorization") == "Bearer g00d", nil
}

// authOf stands in for auth: it refuses every visitor unless pass is set,
// answers login and logout, and says its challenge in public.
type authOf struct {
	auth.Auth // the rest, which the router never asks of it
	pass      bool
}

func (a authOf) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.pass {
			w.WriteHeader(401)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (authOf) Handlers(path string) map[string]func(http.ResponseWriter, *http.Request) {
	return map[string]func(http.ResponseWriter, *http.Request){
		path + "login":  func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "login") },
		path + "logout": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "logout") },
	}
}
func (authOf) Header() (string, string) { return v1.AuthenticateHeader, `Basic realm="x"` }
func (authOf) Unauthorized(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("WWW-Authenticate", "Fake")
	w.WriteHeader(401)
}
func (authOf) Bearer(*http.Request, string) (auth.Access, bool, error) {
	return auth.Access{}, false, nil
}

// bearerOf is an auth whose Bearer says what it is told, and records what
// resource it was asked about.
type bearerOf struct {
	authOf
	sub  string
	ok   bool
	err  error
	mu   *sync.Mutex
	seen *[]string
}

func (b bearerOf) Bearer(_ *http.Request, resource string) (auth.Access, bool, error) {
	b.mu.Lock()
	*b.seen = append(*b.seen, resource)
	b.mu.Unlock()
	return auth.Access{Sub: b.sub, Scopes: []string{"tunnel:attach"}}, b.ok, b.err
}

// TestAuthorizeTakesABearer pins the control path on a tunnel set to Single
// Sign-On: after the secret, a token goes to the auth's Bearer, with the MCP
// server as the resource for /_tunneld/mcp and the hostname for any other
// control route but .env; a listed one is through, an unlisted one a bare
// 403, the issuer down a bare 503 to come back to, anything else the auth's
// 401.
func TestAuthorizeTakesABearer(t *testing.T) {
	secret := []byte("s3cr3t")
	hello := &mcpOf{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hello") })}
	for name, tc := range map[string]struct {
		ok        bool
		err       error
		wantMcp   int // POST /_tunneld/mcp
		wantOther int // GET of any other control route: the secret's alone
		retry     string
	}{
		"listed":     {true, nil, 200, 401, ""},
		"not listed": {false, auth.ErrNotListed, 403, 401, ""},
		"down":       {false, auth.ErrUnavailable, 503, 401, "30"},
		"invalid":    {false, auth.ErrInvalidToken, 401, 401, ""},
		"no token":   {false, nil, 401, 401, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			a := bearerOf{sub: "github:1", ok: tc.ok, err: tc.err, mu: &mu, seen: &seen}
			r := New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", secret, runKey}), WithAuth(a), WithMcp(hello))
			base := strings.TrimSuffix(controlOf(t, r, ".env"), ".env")
			for _, c := range []struct {
				method, path string
				want         int
			}{{"POST", "mcp", tc.wantMcp}, {"GET", "nope", tc.wantOther}} {
				resp, body := ask(t, c.method, base+c.path, "Bearer t0ken")
				retry := tc.retry
				if c.path != "mcp" {
					retry = ""
				}
				if resp.StatusCode != c.want || resp.Header.Get("Retry-After") != retry {
					t.Errorf("%s %s = %d, Retry-After %q; want %d, %q", c.method, c.path, resp.StatusCode, resp.Header.Get("Retry-After"), c.want, retry)
				}
				if c.want >= 401 && body != "" {
					t.Errorf("%s %s said %q, want no body", c.method, c.path, body)
				}
				if c.want == 401 && resp.Header.Get("WWW-Authenticate") != "Fake" {
					t.Errorf("a 401 not the auth's: %q", resp.Header.Get("WWW-Authenticate"))
				}
			}
			host := "https://" + strings.TrimPrefix(strings.TrimSuffix(base, "/_tunneld/"), "https://")
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 1 || seen[0] != host+"/_tunneld/mcp" {
				t.Errorf("Bearer asked about %q, want the MCP server alone", seen)
			}
		})
	}
	t.Run("the MCP server learns whose token let the call in", func(t *testing.T) {
		var mu sync.Mutex
		var seen []string
		var got auth.Access
		var had bool
		who := &mcpOf{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got, had = auth.AccessOf(r.Context()) })}
		r := New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", secret, runKey}), WithAuth(bearerOf{sub: "github:1", ok: true, mu: &mu, seen: &seen}), WithMcp(who))
		base := strings.TrimSuffix(controlOf(t, r, ".env"), ".env")
		if resp, _ := ask(t, "POST", base+"mcp", "Bearer t0ken"); resp.StatusCode != 200 {
			t.Fatalf("POST mcp = %d", resp.StatusCode)
		}
		if !had || got.Sub != "github:1" || !got.Has("tunnel:attach") {
			t.Errorf("AccessOf = %+v, %v; want github:1 with tunnel:attach", got, had)
		}
		if resp, _ := ask(t, "POST", base+"mcp", tokenOf(secret)); resp.StatusCode != 200 {
			t.Fatalf("POST mcp with the secret = %d", resp.StatusCode)
		}
		if had {
			t.Errorf("the secret's call carried %+v, want no access", got)
		}
	})
	t.Run("the secret is asked first", func(t *testing.T) {
		var mu sync.Mutex
		var seen []string
		r := New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", secret, runKey}), WithAuth(bearerOf{mu: &mu, seen: &seen}))
		if resp, _ := ask(t, "GET", controlOf(t, r, ".env"), tokenOf(secret)); resp.StatusCode != 200 {
			t.Errorf("GET .env with the secret = %d", resp.StatusCode)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(seen) != 0 {
			t.Errorf("Bearer was asked %q with the secret right", seen)
		}
	})
}

// TestAListedTokenNeverOpensDotenv pins .env on a tunnel set to Single
// Sign-On: exactly as on any other, the secret or, for PATCH, a live grant.
// A provider token, listed or not, is never asked about there and meets the
// secret path's refusal, by any method.
func TestAListedTokenNeverOpensDotenv(t *testing.T) {
	secret := []byte("s3cr3t")
	var mu sync.Mutex
	var seen []string
	listed := bearerOf{sub: "github:1", ok: true, mu: &mu, seen: &seen}
	r := New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", secret, runKey}), WithAuth(listed))
	env := controlOf(t, r, ".env")
	for _, method := range []string{"GET", "HEAD", "PATCH", "POST", "DELETE"} {
		resp, body := ask(t, method, env, "Bearer a-listed-jwt")
		if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != "Fake" || body != "" {
			t.Errorf("%s .env with a listed token = %d %q, WWW-Authenticate %q; want the auth's bare 401",
				method, resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
		}
	}
	mu.Lock()
	asked := len(seen)
	mu.Unlock()
	if asked != 0 {
		t.Errorf("Bearer was asked %d times about .env, want never", asked)
	}
	// What opened .env before still does.
	if resp, _ := ask(t, "GET", env, tokenOf(secret)); resp.StatusCode != 200 {
		t.Errorf("GET .env with the secret = %d, want 200", resp.StatusCode)
	}
	if resp, _ := ask(t, "PATCH", env, "Bearer g00d"); resp.StatusCode == 401 {
		t.Errorf("PATCH .env with a live grant = 401, want through the guard")
	}
}

// TestTheSignInNeedsNoSecret pins the sign-in's two routes under the
// control path: the client document by GET and HEAD, the callback by GET,
// nothing else.
func TestTheSignInNeedsNoSecret(t *testing.T) {
	r := New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", []byte("s3cr3t"), runKey}))
	base := strings.TrimSuffix(controlOf(t, r, ".env"), ".env")
	for name, tc := range map[string]struct {
		method, path string
		want         int
	}{
		"client by GET":  {"GET", "client.json", 404},
		"client by HEAD": {"HEAD", "client.json", 404},
		"callback":       {"GET", "callback", 404},
		"client by POST": {"POST", "client.json", 401},
		"callback POST":  {"POST", "callback", 401},
	} {
		// No auth handed over, so nothing is on the mux there: a 404 is the
		// mux asked, a 401 the guard refusing.
		if resp, _ := ask(t, tc.method, base+tc.path, ""); resp.StatusCode != tc.want {
			t.Errorf("%s: %s %s = %d, want %d", name, tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}
}

// TestAForgedSubWithNoAuth pins X-Tunneld-Sub as tunneld's alone on a
// router handed no auth too: a visitor's own never reaches the origin.
func TestAForgedSubWithNoAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sub", r.Header.Get(auth.SubHeader))
	}))
	t.Cleanup(srv.Close)
	r := New()
	u, err := r.Route(t.Context(), WithOrigins(listOf(t, srv)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Cancel)
	req, err := http.NewRequestWithContext(t.Context(), "GET", u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(auth.SubHeader, "github:1")
	resp, err := loopback.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("X-Sub"); got != "" {
		t.Errorf("the origin saw a forged sub %q", got)
	}
}

// TestMCPResourceMetadata pins the MCP server's own metadata at the root
// (RFC 9728 §3.1): tunneld's alone, whatever the origin would say there. On a
// tunnel set to Single Sign-On it names the MCP server as the resource and
// the MCP server's 401 points at it; anywhere else it is a bare 404 and the
// 401 is the rest of the ControlPath's, since a token could not open it.
func TestMCPResourceMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Origin", "1")
		io.WriteString(w, `{"resource":"mine"}`)
	}))
	t.Cleanup(srv.Close)
	sso := auth.New()
	if err := sso.Set(`Bearer realm="h.example", sub="github:1"`); err != nil {
		t.Fatal(err)
	}
	pw := auth.New()
	if err := pw.Set(`Basic pw="$pbkdf2-sha256$i=100000$dHVubmVsLnBpenphL3YwMg$SwD1pS+RqRBIgMZ4nJP7ZDAi5GjNdYnIu59/gU6LefI"`); err != nil {
		t.Fatal(err)
	}
	// A token opens the MCP server on Single Sign-On, and on a tunnel with
	// no owner and no protection; a password with no owner keeps it shut.
	for name, tc := range map[string]struct {
		a   auth.Auth
		sso bool
	}{"single sign-on": {sso, true}, "unowned and public": {auth.New(), true}, "none handed over": {nil, true}, "a password": {pw, false}} {
		a := tc.a
		t.Run(name, func(t *testing.T) {
			r := New(WithMcp(&mcpOf{http.NotFoundHandler()}))
			opts := []Option{WithOrigins(listOf(t, srv))}
			if a != nil {
				opts = append(opts, WithAuth(a))
			}
			u, err := r.Route(t.Context(), opts...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(r.Cancel)
			base := strings.TrimSuffix(u.String(), "/")
			resp, body := ask(t, "GET", base+auth.MCPMetadataPath, "")
			if resp.Header.Get("X-Origin") != "" {
				t.Errorf("the origin answered the MCP metadata: %q", body)
			}
			var got map[string]any
			if tc.sso && (json.Unmarshal([]byte(body), &got) != nil || got["resource"] != "https://"+resp.Request.URL.Host+"/_tunneld/mcp") {
				t.Errorf("%d %q; want the MCP server as the resource", resp.StatusCode, body)
			}
			if !tc.sso && (resp.StatusCode != 404 || body != "") {
				t.Errorf("%d %q; want a bare 404 where no token opens it", resp.StatusCode, body)
			}
			resp, _ = ask(t, "POST", base+ControlPath+"mcp", "")
			meta := auth.MetadataPath
			if tc.sso {
				meta = auth.MCPMetadataPath
			}
			want := `Bearer resource_metadata="https://` + resp.Request.URL.Host + meta + `"`
			if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != want {
				t.Errorf("POST mcp = %d, WWW-Authenticate %q; want 401, %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), want)
			}
		})
	}
}

// gateOf is an Auth whose public challenge is whatever gate holds, so a
// handler can change it mid-request the way a grant's PATCH does.
type gateOf struct {
	authOf
	gate *atomic.Value
}

func (g gateOf) Header() (string, string) {
	v, _ := g.gate.Load().(string)
	return v1.AuthenticateHeader, v
}

// TestAuthenticateHeader pins X-Tunneld-Authenticate: the router stamps every
// answer under the ControlPath with the gate as a 401 would say it — ping,
// a served endpoint, a refusal — and none when the tunnel is public. Read as
// the status is written, so an answer that changed the gate says the new one.
func TestAuthenticateHeader(t *testing.T) {
	secret := []byte("s3cr3t")
	gate := &atomic.Value{}
	gate.Store(`Basic realm="old"`)
	reopen := &mcpOf{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gate.Store(`Basic realm="new"`)
		w.WriteHeader(http.StatusNoContent)
	})}
	written := &mcpOf{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })}
	for name, tc := range map[string]struct {
		mcp                mcp.Mcp
		method, path, auth string
		gate, want         string
	}{
		"ping":                         {nil, "GET", "ping", "", `Basic realm="old"`, `Basic realm="old"`},
		"a refusal":                    {nil, "GET", "nope", "", `Basic realm="old"`, `Basic realm="old"`},
		"an answer that only writes":   {written, "POST", "mcp", tokenOf(secret), `Basic realm="old"`, `Basic realm="old"`},
		"an answer that changed it":    {reopen, "POST", "mcp", tokenOf(secret), `Basic realm="old"`, `Basic realm="new"`},
		"a public tunnel says nothing": {nil, "GET", "ping", "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			gate.Store(tc.gate)
			r := New(WithCache(cacheOf{"x\n", secret, runKey}), WithAuth(gateOf{gate: gate}), WithMcp(tc.mcp))
			u := strings.TrimSuffix(controlOf(t, r, ""), "/") + "/" + tc.path
			resp, _ := ask(t, tc.method, u, tc.auth)
			if got := resp.Header.Values(v1.AuthenticateHeader); (tc.want == "" && got != nil) || (tc.want != "" && (len(got) != 1 || got[0] != tc.want)) {
				t.Errorf("%s = %d, %s %q; want %q", tc.path, resp.StatusCode, v1.AuthenticateHeader, got, tc.want)
			}
		})
	}
}

// TestAuth pins how the router carries auth: outermost on the visitor side,
// the control path outside it; login and logout need no secret; ping says the
// challenge; a grant opens PATCH .env and nothing else; CORS on .env for the
// provider's origin alone, on every answer.
func TestAuth(t *testing.T) {
	secret := []byte("s3cr3t")
	r := New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", secret, runKey}))
	env := controlOf(t, r, ".env", WithAuth(authOf{}), WithOrigin(func() string { return "https://tunneld.to" }))
	base := strings.TrimSuffix(env, "/_tunneld/.env")

	if resp, _ := ask(t, "GET", base+"/app", ""); resp.StatusCode != 401 {
		t.Errorf("a visitor = %d, want auth's 401", resp.StatusCode)
	}
	for _, p := range []string{"login", "logout"} {
		if resp, body := ask(t, "GET", base+"/_tunneld/"+p, ""); resp.StatusCode != 200 || body != p {
			t.Errorf("%s = %d %q, want auth's page without the secret", p, resp.StatusCode, body)
		}
	}
	resp, _ := ask(t, "GET", base+"/_tunneld/ping", "")
	if resp.Header.Get(v1.AuthenticateHeader) == "" {
		t.Error("ping said no challenge")
	}
	if resp, _ := ask(t, "GET", env, tokenOf(secret)); resp.StatusCode != 200 {
		t.Errorf("the secret still opens .env: %d", resp.StatusCode)
	}
	for name, tc := range map[string]struct {
		method, url, auth string
		want              int
	}{
		"grant on PATCH .env": {"PATCH", env, "Bearer g00d", 405}, // cacheOf answers only GET; 405 means authorize let it through
		"grant on GET .env":   {"GET", env, "Bearer g00d", 401},
		"grant on PUT .env":   {"PUT", env, "Bearer g00d", 401},
		"grant on POST .env":  {"POST", env, "Bearer g00d", 401},
		"unknown grant":       {"PATCH", env, "Bearer nope", 401},
		"grant elsewhere":     {"PATCH", base + "/_tunneld/nope", "Bearer g00d", 401},
	} {
		t.Run(name, func(t *testing.T) {
			resp, body := ask(t, tc.method, tc.url, tc.auth)
			if resp.StatusCode != tc.want {
				t.Errorf("= %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == 401 && (body != "" || resp.Header.Get("Cache-Control") != "no-store") {
				t.Errorf("a 401 with body %q, Cache-Control %q; want bodyless, no-store", body, resp.Header.Get("Cache-Control"))
			}
		})
	}

	preflight := func(origin, path string) *http.Response {
		req, _ := http.NewRequest("OPTIONS", base+path, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "PATCH")
		req.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
		resp, _ := get(t, loopback, req)
		return resp
	}
	ok := preflight("https://tunneld.to", "/_tunneld/.env")
	if ok.StatusCode != 204 || ok.Header.Get("Access-Control-Allow-Origin") != "https://tunneld.to" ||
		!strings.Contains(ok.Header.Get("Access-Control-Allow-Methods"), "PATCH") ||
		!strings.Contains(ok.Header.Get("Access-Control-Allow-Headers"), "authorization") ||
		ok.Header.Get("Access-Control-Allow-Credentials") != "" || ok.Header.Get("Vary") != "Origin" {
		t.Errorf("preflight from the provider: %d %v", ok.StatusCode, ok.Header)
	}
	if other := preflight("https://evil.example", "/_tunneld/.env"); other.StatusCode != 204 || other.Header.Get("Access-Control-Allow-Origin") != "" ||
		other.Header.Get("Access-Control-Allow-Methods") != "" {
		t.Errorf("preflight from elsewhere: %d ACAO %q, methods %q", other.StatusCode, other.Header.Get("Access-Control-Allow-Origin"), other.Header.Get("Access-Control-Allow-Methods"))
	}
	// An OPTIONS that asks for no method is no preflight: it carries no
	// credentials, so the guard refuses it like any other request.
	if bare, _ := ask(t, "OPTIONS", env, ""); bare.StatusCode != 401 {
		t.Errorf("OPTIONS with no Access-Control-Request-Method = %d, want 401", bare.StatusCode)
	}
	if ping := preflight("https://tunneld.to", "/_tunneld/ping"); ping.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS answered on a path other than .env")
	}
	if tok := preflight("https://tunneld.to", "/_tunneld/token"); tok.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS answered for /_tunneld/token, which nothing serves")
	}
	if resp, _ := ask(t, "POST", base+"/_tunneld/token", ""); resp.StatusCode != 401 {
		t.Errorf("POST /_tunneld/token = %d, want the guard's 401: it is not a public path", resp.StatusCode)
	}
	// Every answer to a PATCH from the provider's origin, a 401 included.
	req, _ := http.NewRequest("PATCH", env, nil)
	req.Header.Set("Origin", "https://tunneld.to")
	req.Header.Set("Authorization", "Bearer nope")
	resp, _ = get(t, loopback, req)
	if resp.StatusCode != 401 || resp.Header.Get("Access-Control-Allow-Origin") != "https://tunneld.to" ||
		!strings.Contains(resp.Header.Get("Access-Control-Expose-Headers"), "Retry-After") ||
		!strings.Contains(resp.Header.Get("Access-Control-Expose-Headers"), v1.AuthenticateHeader) {
		t.Errorf("401 to the provider's PATCH: %v", resp.Header)
	}
}

// TestProviderOrigin pins a provider as a browser origin: https:// and the
// host, the scheme and host of one that names a scheme, the default for none.
func TestProviderOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"":                                  "https://" + v1.DefaultProvider,
		"tunneld.to":                        "https://tunneld.to",
		"localhost:3000":                    "https://localhost:3000",
		"http://localhost:3000/tunnel":      "http://localhost:3000",
		"https://staging.tunneld.to/tunnel": "https://staging.tunneld.to",
	} {
		if got := ProviderOrigin(in); got != want {
			t.Errorf("ProviderOrigin(%q) = %q, want %q", in, got, want)
		}
	}
}

// mcpOf is a mcp.Mcp answering with h.
type mcpOf struct{ h http.Handler }

func (m mcpOf) Handler() http.Handler { return m.h }
func (mcpOf) Close() error            { return nil }

// TestWithMcp pins the MCP server's place: ControlPath+"mcp" on the mux,
// behind authorize — a bare 401 without the secret, the server's own answer
// with it — and, like WithCache, asked for on every request, so a server
// taken away is a 404 rather than a stale answer.
func TestWithMcp(t *testing.T) {
	secret := []byte("s3cr3t")
	hello := &mcpOf{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "hello") })}
	for name, tc := range map[string]struct {
		opts       []Option
		auth       string
		wantStatus int
		wantBody   string
	}{
		"without the secret":    {[]Option{WithMcp(hello)}, "", 401, ""},
		"with the secret":       {[]Option{WithMcp(hello)}, tokenOf(secret), 200, "hello"},
		"with no server":        {nil, tokenOf(secret), 404, "404 page not found\n"},
		"a server taken away":   {[]Option{WithMcp(hello), WithMcp(nil)}, tokenOf(secret), 404, ""},
		"applied twice answers": {[]Option{WithMcp(hello), WithMcp(hello)}, tokenOf(secret), 200, "hello"},
	} {
		t.Run(name, func(t *testing.T) {
			r := New(append([]Option{WithCache(cacheOf{secret: secret, key: runKey})}, tc.opts...)...)
			u, err := r.Route(t.Context(), WithOrigins(listOf(t, echo(t, "solo"))))
			if err != nil {
				t.Fatalf("Route: %v", err)
			}
			t.Cleanup(r.Cancel)
			req, _ := http.NewRequest("POST", strings.TrimSuffix(u.String(), "/")+ControlPath+"mcp", nil)
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, body := get(t, loopback, req)
			if resp.StatusCode != tc.wantStatus || body != tc.wantBody {
				t.Errorf("POST = %d %q, want %d %q", resp.StatusCode, body, tc.wantStatus, tc.wantBody)
			}
		})
	}
}

// authorized is a transport that sends every request with auth as its
// Authorization: over HTTP/1.1, or with h2c over HTTP/2 without TLS, as the
// tunnel sends HooksService.
type authorized struct {
	auth string
	h2   bool
}

func (a authorized) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if a.auth != "" {
		r.Header.Set("Authorization", a.auth)
	}
	if a.h2 {
		return (&http2.Transport{DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return loopbackTLS(ctx, network, addr, "h2")
		}}).RoundTrip(r)
	}
	return loopback.Transport.RoundTrip(r)
}

// TestWithHooks pins HooksService on the router: behind the secret alone,
// refused as Connect's unauthenticated without it; over HTTP/1.1, Run
// answered with the command's events through its exit, where Exec, a
// two-way stream, is refused outright; and over HTTP/2, as the tunnel sends
// it, Exec both ways at once.
func TestWithHooks(t *testing.T) {
	secret := []byte("s3cr3t")
	r := New(WithCache(cacheOf{secret: secret, key: runKey}), WithHooks(hooks.New(hooks.WithDir(t.TempDir()), hooks.WithRecordsTo(io.Discard))))
	u, err := r.Route(t.Context(), WithOrigins(listOf(t, echo(t, "solo"))))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)
	base := strings.TrimSuffix(u.String(), "/") + strings.TrimSuffix(ControlPath, "/")
	client := func(auth string) hooksv1connect.HooksServiceClient {
		return hooksv1connect.NewHooksServiceClient(&http.Client{Transport: authorized{auth: auth}}, base)
	}

	for name, tc := range map[string]struct {
		auth string
		code connect.Code
	}{
		"without the secret": {"", connect.CodeUnauthenticated},
		"with another":       {tokenOf([]byte("guess")), connect.CodeUnauthenticated},
		"with the secret":    {tokenOf(secret), 0},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "made")
			_, err := client(tc.auth).MkDir(t.Context(), connect.NewRequest(&hooksv1.MkDirRequest{Path: dir}))
			if connect.CodeOf(err) != tc.code && !(tc.code == 0 && err == nil) {
				t.Fatalf("MkDir = %v (%v), want code %v", err, connect.CodeOf(err), tc.code)
			}
			if _, statErr := os.Stat(dir); (statErr == nil) != (tc.code == 0) {
				t.Errorf("made %s: %v, want %v", dir, statErr == nil, tc.code == 0)
			}
		})
	}

	if runtime.GOOS == "windows" {
		return
	}
	spec := &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", "echo hi; sleep 0.2; echo bye"}}
	events := func(t *testing.T, receive func() (*hooksv1.ExecResponse, error)) (out string, code int32, exited bool) {
		t.Helper()
		for {
			ev, err := receive()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("stream: %v", err)
				}
				return
			}
			switch {
			case ev.GetOutput() != nil:
				out += string(ev.GetOutput().GetPayload())
			case ev.GetExited() != nil:
				code, exited = ev.GetExited().GetCode(), true
			}
		}
	}
	t.Run("Run", func(t *testing.T) {
		// The command waits on a file made only once its first line has
		// come back: a stream held until the end would never get there.
		gate := filepath.Join(t.TempDir(), "gate")
		waiting := &hooksv1.ExecSpec{Cmd: "sh", Args: []string{"-c", `echo hi; while [ ! -e "$GATE" ]; do sleep 0.05; done; echo bye`}, Env: map[string]string{"GATE": gate}}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		stream, err := client(tokenOf(secret)).Run(ctx, connect.NewRequest(waiting))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		defer stream.Close()
		out, code, exited := events(t, func() (*hooksv1.ExecResponse, error) {
			if !stream.Receive() {
				return nil, cmp.Or(stream.Err(), io.EOF)
			}
			if stream.Msg().GetOutput() != nil {
				_ = os.WriteFile(gate, nil, 0o600)
			}
			return stream.Msg(), nil
		})
		if out != "hi\nbye\n" || !exited || code != 0 {
			t.Errorf("Run = %q, exited %v %d; want both lines, as they came, and 0", out, exited, code)
		}
	})
	t.Run("Exec over HTTP/2", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		h2 := hooksv1connect.NewHooksServiceClient(&http.Client{Transport: authorized{auth: tokenOf(secret), h2: true}}, base)
		stream := h2.Exec(ctx)
		if err := stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "cat"}}}); err != nil {
			t.Fatalf("send the spec: %v", err)
		}
		if err := stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Stdin{Stdin: []byte("both ways\n")}}); err != nil {
			t.Fatalf("send stdin: %v", err)
		}
		// Its echo comes back while the caller's side is still open.
		var echoed string
		for echoed != "both ways\n" {
			ev, err := stream.Receive()
			if err != nil {
				t.Fatalf("before closing, Receive: %v (echoed %q)", err, echoed)
			}
			echoed += string(ev.GetOutput().GetPayload())
		}
		if err := stream.CloseRequest(); err != nil {
			t.Fatal(err)
		}
		_, code, exited := events(t, stream.Receive)
		_ = stream.CloseResponse()
		if !exited || code != 0 {
			t.Errorf("cat after its stdin closed: exited %v %d, want 0", exited, code)
		}
	})
	t.Run("Exec over HTTP/1.1", func(t *testing.T) {
		stream := client(tokenOf(secret)).Exec(t.Context())
		_ = stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: spec}})
		_ = stream.CloseRequest()
		_, err := stream.Receive()
		_ = stream.CloseResponse()
		if err == nil || !strings.Contains(err.Error(), "505") {
			t.Errorf("Exec over HTTP/1.1 = %v, want refused with 505", err)
		}
	})
}

// relayRegistrar answers one relay connection's registerConnection, handing
// its HTTP/2 client on once registered.
type relayRegistrar struct {
	cc         *http2.ClientConn
	registered chan<- *http2.ClientConn
}

func (r *relayRegistrar) RegisterConnection(context.Context, pogs.TunnelAuth, uuid.UUID, byte, *pogs.ConnectionOptions) (*pogs.ConnectionDetails, error) {
	r.registered <- r.cc
	return &pogs.ConnectionDetails{UUID: uuid.New(), Location: "relay"}, nil
}

func (r *relayRegistrar) UnregisterConnection(context.Context) {}

func (r *relayRegistrar) UpdateLocalConfiguration(context.Context, []byte) error { return nil }

// relayEdge is a provider serving its tunnels from a relay of its own, as
// tunneld.it does: its /cloudflared, signed in to through the challenge it
// answers a request without a token, creating a tunnel on its relay; and the
// relay, each WebSocket plain HTTP/2 with the edge its client, registering
// on the control stream. It returns each registered connection's client,
// what the edge sends a request through, and the provider's host.
func relayEdge(t *testing.T) (<-chan *http2.ClientConn, string) {
	t.Helper()
	registered := make(chan *http2.ClientConn, 16)
	relay := httptest.NewServer(websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: func(ws *websocket.Conn) {
			defer ws.Close()
			ws.PayloadType = websocket.BinaryFrame
			cc, err := (&http2.Transport{}).NewClientConn(ws)
			if err != nil {
				return
			}
			defer cc.Close()
			body, toConnector := io.Pipe()
			defer toConnector.Close()
			req, _ := http.NewRequestWithContext(ws.Request().Context(), http.MethodGet, "http://edge/", body)
			req.Header.Set(connection.InternalUpgradeHeader, connection.ControlStreamUpgrade)
			resp, err := cc.RoundTrip(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			stream := struct {
				io.Reader
				io.Writer
				io.Closer
			}{resp.Body, toConnector, toConnector}
			_ = tunnelrpc.NewRegistrationServer(&relayRegistrar{cc: cc, registered: registered}).Serve(ws.Request().Context(), stream)
		},
	})
	t.Cleanup(relay.Close)
	id := uuid.New().String()
	relayURL := "ws://" + relay.Listener.Addr().String() + "/cloudflared?tunnel=" + id
	var provider *httptest.Server
	provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := provider.URL
		switch {
		case r.URL.Path == "/cloudflared" && r.Header.Get("Authorization") == "":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/.well-known/oauth-protected-resource":
			fmt.Fprintf(w, `{"resource":%q,"authorization_servers":[%q]}`, base+"/", base+"/")
		case r.URL.Path == "/.well-known/oauth-authorization-server":
			fmt.Fprintf(w, `{"token_endpoint":%q}`, base+"/token")
		case r.URL.Path == "/token":
			fmt.Fprint(w, `{"access_token":"access","token_type":"Bearer","expires_in":3600,"refresh_token":"refresh"}`)
		case r.URL.Path == "/cloudflared" && r.Method == http.MethodPost:
			// The ingress as asked for, as tunneld.it keeps it.
			var asked struct {
				Ingress json.RawMessage `json:"ingress"`
			}
			_ = json.NewDecoder(r.Body).Decode(&asked)
			// The tunnel's own token, as tunneld.it hands it back: what a
			// restart resumes by, and what the relay upgrade carries.
			w.Header().Set("Authorization", "Bearer tunnel-token-"+id)
			fmt.Fprintf(w, `{"supervisor":{"protocol":"http2","hostname":"relay.test",
				"relay":{"url":%q,"pingInterval":30000000000,"pingTimeout":90000000000},
				"client":{"Version":"test","Arch":"linux_arm64"},"tls":{"ServerName":"relay.test","NextProtos":[]},
				"config":{"NamedTunnel":{"Credentials":{"AccountTag":"owner","TunnelSecret":"e30=","TunnelID":%q}},
					"EdgeAddrs":[%q],"HAConnections":1,"GracePeriod":1000000000,"Retries":5,"MaxEdgeAddrRetries":8,
					"NoPrechecks":true,"RPCTimeout":5000000000}},
				"orchestrator":{"version":1,"config":{"ingress":%s,"originRequest":{},"warp-routing":{}},"tags":[],"internalRules":[]}}`,
				relayURL, id, relayURL, asked.Ingress)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(provider.Close)
	return registered, "localhost:" + provider.URL[strings.LastIndex(provider.URL, ":")+1:]
}

// edgeRoundTrip sends requests through an edge's connection, with auth as
// their Authorization, and gives back the origin's response headers, which
// cloudflared packs into one for the edge to unpack.
type edgeRoundTrip struct {
	cc   *http2.ClientConn
	auth string
}

func (e edgeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if e.auth != "" {
		r.Header.Set("Authorization", e.auth)
	}
	resp, err := e.cc.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	packed := resp.Header.Get(connection.CanonicalResponseUserHeaders)
	headers, err := connection.DeserializeHeaders(packed)
	if err != nil {
		resp.Body.Close()
		return nil, err
	}
	resp.Header = http.Header{}
	for _, h := range headers {
		resp.Header.Add(h.Name, h.Value)
	}
	return resp, nil
}

// TestHooksCrossTheTunnel pins Exec end to end over the tunnel: a tunnel to
// the router, its HooksService path sent over HTTP/2 to the router's TLS
// listener as the tunnel's ingress sets it, and from the edge's side of the
// tunnel Exec both ways
// at once, stdin echoed while the caller's side is open, behind the secret.
func TestHooksCrossTheTunnel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exec is not offered on Windows")
	}
	registered, provider := relayEdge(t)
	secret := []byte("s3cr3t")
	r := New(WithCache(cacheOf{secret: secret, key: runKey}), WithHooks(hooks.New(hooks.WithDir(t.TempDir()), hooks.WithRecordsTo(io.Discard))))
	local, err := r.Route(t.Context(), WithOrigins(listOf(t, echo(t, "solo"))))
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	t.Cleanup(r.Cancel)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tun := tunnel.New(ctx, "", tunnel.WithProvider(provider), tunnel.WithLocalURL(local))
	var cc *http2.ClientConn
	select {
	case cc = <-registered:
	case <-ctx.Done():
		t.Fatalf("the tunnel never registered: %v", tun.Err())
	}
	base := "http://relay.test" + strings.TrimSuffix(ControlPath, "/")

	refused := hooksv1connect.NewHooksServiceClient(&http.Client{Transport: edgeRoundTrip{cc: cc}}, base)
	if _, err := refused.MkDir(ctx, connect.NewRequest(&hooksv1.MkDirRequest{Path: filepath.Join(t.TempDir(), "x")})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("over the tunnel without the secret, MkDir = %v, want unauthenticated", err)
	}

	stream := hooksv1connect.NewHooksServiceClient(&http.Client{Transport: edgeRoundTrip{cc: cc, auth: tokenOf(secret)}}, base).Exec(ctx)
	if err := stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Spec{Spec: &hooksv1.ExecSpec{Cmd: "cat"}}}); err != nil {
		t.Fatalf("send the spec: %v", err)
	}
	if err := stream.Send(&hooksv1.ExecRequest{Event: &hooksv1.ExecRequest_Stdin{Stdin: []byte("over the tunnel\n")}}); err != nil {
		t.Fatalf("send stdin: %v", err)
	}
	var echoed string
	for echoed != "over the tunnel\n" {
		ev, err := stream.Receive()
		if err != nil {
			t.Fatalf("before closing, Receive: %v (echoed %q)", err, echoed)
		}
		echoed += string(ev.GetOutput().GetPayload())
	}
	if err := stream.CloseRequest(); err != nil {
		t.Fatal(err)
	}
	var code int32 = -1
	for {
		ev, err := stream.Receive()
		if err != nil {
			break
		}
		if ev.GetExited() != nil {
			code = ev.GetExited().GetCode()
		}
	}
	_ = stream.CloseResponse()
	if code != 0 {
		t.Errorf("cat over the tunnel after its stdin closed exited %d, want 0", code)
	}
}

// TestAuthorizeRefusesThroughTheAuth pins who answers a refusal under the
// ControlPath: the auth handed over, through its Unauthorized.
func TestAuthorizeRefusesThroughTheAuth(t *testing.T) {
	url := controlOf(t, New(WithCache(cacheOf{"TUNNELD_TOKEN='x'\n", []byte("s3cr3t"), runKey}), WithAuth(authOf{})), ".env")
	resp, _ := ask(t, "GET", url, "")
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != "Fake" {
		t.Errorf("GET .env = %d, WWW-Authenticate %q; want the auth's 401", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}

// TestResourceMetadataFallback pins the root's RFC 9728 metadata: the
// origin's whenever it says anything there, its own protection's refusal
// included; tunneld's only when the origin has none (a 404) or nothing is
// listening, and only for GET and HEAD.
func TestResourceMetadataFallback(t *testing.T) {
	const path = "/.well-known/oauth-protected-resource"
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	origin := func(status int, body string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Origin", "1")
			w.WriteHeader(status)
			io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	for name, tc := range map[string]struct {
		srv     *httptest.Server
		method  string
		auth    auth.Auth // nil: none handed over
		status  int
		tunneld bool
	}{
		"the origin's own":       {origin(200, `{"resource":"mine"}`), "GET", auth.New(), 200, false},
		"the origin's refusal":   {origin(401, ""), "GET", auth.New(), 401, false},
		"the origin has none":    {origin(404, "nope"), "GET", auth.New(), 200, true},
		"by HEAD":                {origin(404, ""), "HEAD", auth.New(), 200, true},
		"nothing listening":      {down, "GET", auth.New(), 200, true},
		"a POST is the origin's": {origin(404, "nope"), "POST", auth.New(), 404, false},
		"no auth handed over":    {origin(404, "nope"), "GET", nil, 200, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := New()
			opts := []Option{WithOrigins(listOf(t, tc.srv))}
			if tc.auth != nil {
				opts = append(opts, WithAuth(tc.auth))
			}
			u, err := r.Route(t.Context(), opts...)
			if err != nil {
				t.Fatalf("Route: %v", err)
			}
			t.Cleanup(r.Cancel)
			req, err := http.NewRequest(tc.method, strings.TrimSuffix(u.String(), "/")+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := loopback.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.status {
				t.Errorf("%s %s = %d %q, want %d", tc.method, path, resp.StatusCode, body, tc.status)
			}
			tunneld := resp.Header.Get("X-Origin") == "" && resp.Header.Get("Content-Type") == "application/json"
			if tunneld != tc.tunneld {
				t.Errorf("answered by tunneld = %v, want %v (headers %v)", tunneld, tc.tunneld, resp.Header)
			}
			if tc.tunneld && tc.method == "GET" && !strings.Contains(string(body), `"authorization_servers":["https://tunneld.to/"]`) {
				t.Errorf("metadata = %s, want tunneld's", body)
			}
		})
	}
}

// TestProxyHoldsTheScope pins a request a token let in to the scope of the
// scheme of the origin it routes to, refused naming that scope; a request
// with no token's access behind it, a cookie's or the secret's, goes anywhere.
func TestProxyHoldsTheScope(t *testing.T) {
	serve := func(body string) *url.URL {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
		t.Cleanup(s.Close)
		u, _ := url.Parse(s.URL)
		return u
	}
	app, term := serve("app"), serve("term")
	shell, _ := url.Parse("exec:///bin/sh")
	execAt := func(i int) v1.Origin {
		return v1.Origin{Index: i, URI: *shell, Scheme: v1.ExecScheme, Ref: shell.Path}
	}
	listed := origins.New(origins.WithOrigins(origins.NewOrigin(app), execAt(1)))
	listed.Serve(1, term)
	lone := origins.New(origins.WithOrigins(execAt(0)))
	lone.Serve(0, term)
	both := New(WithOrigins(listed), WithLog(discard)).proxy(http.NotFoundHandler())
	alone := New(WithOrigins(lone), WithLog(discard)).proxy(http.NotFoundHandler())
	for _, tc := range []struct {
		h       http.Handler
		target  string
		scopes  []string
		byToken bool
		want    int
		body    string
	}{
		{both, "/?{0}", []string{"tunnel:http"}, true, 200, "app"},
		{both, "/?{1}", []string{"tunnel:http"}, true, 403, "tunnel:exec"},
		{both, "/?{1}", []string{"tunnel:exec"}, true, 200, "term"},
		{both, "/?{0}", []string{"tunnel:exec"}, true, 403, "tunnel:http"},
		{both, "/?{1}", nil, false, 200, "term"},
		{alone, "/", []string{"tunnel:http"}, true, 403, "tunnel:exec"},
		{alone, "/", []string{"tunnel:exec"}, true, 200, "term"},
	} {
		r := httptest.NewRequest("GET", ids(listed, tc.target), nil)
		if tc.byToken {
			r = r.WithContext(auth.WithAccess(r.Context(), auth.Access{Sub: "github:1", Scopes: tc.scopes}))
		}
		rec := httptest.NewRecorder()
		tc.h.ServeHTTP(rec, r)
		if rec.Code != tc.want {
			t.Errorf("%s holding %q: %d, want %d", tc.target, tc.scopes, rec.Code, tc.want)
			continue
		}
		if tc.want == 200 && rec.Body.String() != tc.body {
			t.Errorf("%s holding %q reached %q, want %q", tc.target, tc.scopes, rec.Body, tc.body)
		}
		if tc.want == 403 && !strings.Contains(rec.Header().Get("WWW-Authenticate"), `error="insufficient_scope", scope="`+tc.body+`"`) {
			t.Errorf("%s holding %q: WWW-Authenticate %q, want insufficient_scope for %s", tc.target, tc.scopes, rec.Header().Get("WWW-Authenticate"), tc.body)
		}
	}
}

// TestServeFile pins the machine tools' files: one opens to the secret or a
// URL signed for it, until that expires, never with the signature changed;
// only from their folders, never the cache's root; a browser is let show an
// image, a PDF or plain text, unless download is asked for, and downloads
// any other, HTML included, and any a .file names, by its own name, none
// once it is gone.
func TestServeFile(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	report := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(report, []byte("a report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"read/1.png":  "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR",
		"read/2.html": "<html><script>alert(1)</script></html>",
		"read/3.txt":  "plain text\n",
		"token.env":   "TUNNELD_TOKEN='secret'\n",

		"download/4.file": report,
		"download/5.file": report + ".gone",
	} {
		path := filepath.Join(cacheDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secret := []byte("the tunnel's secret")
	base := controlOf(t, New(), "", WithCache(cacheOf{"x\n", secret, runKey}))
	signed := func(name string, expires time.Time) string {
		path := ControlPath + "files/" + name
		return base + "files/" + name + "?expires=" + strconv.FormatInt(expires.Unix(), 10) + "&signature=" + signutil.Signature(secret, path, expires)
	}
	soon := time.Now().Add(10 * time.Minute)
	for name, tc := range map[string]struct {
		url, auth   string
		status      int
		disposition string
	}{
		"signed image":         {signed("read/1.png", soon), "", 200, "inline; filename=1.png"},
		"signed text":          {signed("read/3.txt", soon), "", 200, "inline; filename=3.txt"},
		"HTML, a download":     {signed("read/2.html", soon), "", 200, "attachment; filename=2.html"},
		"a download asked for": {signed("read/1.png", soon) + "&download=1", "", 200, "attachment; filename=1.png"},
		"a file named":         {signed("download/4", soon), "", 200, "attachment; filename=report.txt"},
		"a file named, gone":   {signed("download/5", soon), "", 404, ""},
		"the secret":           {base + "files/read/1.png", tokenOf(secret), 200, "inline; filename=1.png"},
		"expired":              {signed("read/1.png", time.Now().Add(-time.Second)), "", 401, ""},
		"another file's":       {strings.Replace(signed("read/3.txt", soon), "3.txt", "1.png", 1), "", 401, ""},
		"no signature":         {base + "files/read/1.png", "", 401, ""},
		"not a tool's folder":  {base + "files/x/token.env", tokenOf(secret), 404, ""},
		"the root, by dot dot": {base + "files/read/..%2Ftoken.env", tokenOf(secret), 404, ""},
		"a hidden name":        {base + "files/read/.env", tokenOf(secret), 404, ""},
	} {
		resp, _ := ask(t, "GET", tc.url, tc.auth)
		if resp.StatusCode != tc.status || resp.Header.Get("Content-Disposition") != tc.disposition {
			t.Errorf("%s = %d %q, want %d %q", name, resp.StatusCode, resp.Header.Get("Content-Disposition"), tc.status, tc.disposition)
		}
		if tc.status == 200 && (resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Security-Policy") != "sandbox") {
			t.Errorf("%s answered without nosniff and a sandbox: %v", name, resp.Header)
		}
	}
}

// TestReceiveFile pins what is sent to an upload's link: written to the path
// kept for it, its size and SHA-256 answered; a file there already refused,
// or replaced with its mode kept, as upload was asked; one that breaks off
// writing nothing and leaving what was there; only to a URL signed for it or
// the secret, never to one that downloads a file, and nothing served back.
func TestReceiveFile(t *testing.T) {
	cacheDir, dir := t.TempDir(), t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	for name, content := range map[string]string{
		filepath.Join(cacheDir, "upload/1.create"):    filepath.Join(dir, "new.bin"),
		filepath.Join(cacheDir, "upload/2.create"):    filepath.Join(dir, "taken.txt"),
		filepath.Join(cacheDir, "upload/3.overwrite"): filepath.Join(dir, "taken.txt"),
		filepath.Join(cacheDir, "upload/4.create"):    filepath.Join(dir, "gone", "x"),
		filepath.Join(cacheDir, "upload/5.create"):    filepath.Join(dir, "partial.bin"),
		filepath.Join(cacheDir, "download/6.file"):    filepath.Join(dir, "taken.txt"),
		filepath.Join(dir, "taken.txt"):               "was here",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	secret := []byte("the tunnel's secret")
	base := controlOf(t, New(), "", WithCache(cacheOf{"x\n", secret, runKey}))
	signed := func(name string, expires time.Time) string {
		path := ControlPath + "files/" + name
		return base + "files/" + name + "?expires=" + strconv.FormatInt(expires.Unix(), 10) + "&signature=" + signutil.Signature(secret, path, expires)
	}
	soon := time.Now().Add(10 * time.Minute)
	put := func(url, auth string, body io.Reader) (int, string) {
		t.Helper()
		req, err := http.NewRequest("PUT", url, body)
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, answer := get(t, loopback, req)
		return resp.StatusCode, answer
	}
	for _, tc := range []struct {
		name, url, auth, sent string
		status                int
		file, holds           string
	}{
		{"no signature", base + "files/upload/1", "", "x", 401, "new.bin", ""},
		{"expired", signed("upload/1", time.Now().Add(-time.Second)), "", "x", 401, "new.bin", ""},
		{"another upload's", strings.Replace(signed("upload/2", soon), "upload/2", "upload/1", 1), "", "x", 401, "new.bin", ""},
		{"a download's link", signed("download/6", soon), "", "x", 401, "taken.txt", "was here"},
		{"no such upload", signed("upload/9", soon), "", "x", 404, "", ""},
		{"a new file", signed("upload/1", soon), "", "\x00\xffbytes", 201, "new.bin", "\x00\xffbytes"},
		{"it again, there now", signed("upload/1", soon), "", "x", 409, "new.bin", "\x00\xffbytes"},
		{"one there already", signed("upload/2", soon), "", "x", 409, "taken.txt", "was here"},
		{"one replaced", signed("upload/3", soon), "", "replaced", 200, "taken.txt", "replaced"},
		{"the secret", base + "files/upload/3", tokenOf(secret), "", 200, "taken.txt", ""},
		{"its directory gone", signed("upload/4", soon), "", "x", 500, "", ""},
	} {
		status, answer := put(tc.url, tc.auth, strings.NewReader(tc.sent))
		if status != tc.status {
			t.Errorf("%s = %d %s, want %d", tc.name, status, answer, tc.status)
		}
		if holds, _ := os.ReadFile(filepath.Join(dir, tc.file)); tc.file != "" && string(holds) != tc.holds {
			t.Errorf("%s: %s holds %q, want %q", tc.name, tc.file, holds, tc.holds)
		}
		if status >= 300 {
			continue
		}
		sum := sha256.Sum256([]byte(tc.sent))
		if want := `{"size":` + strconv.Itoa(len(tc.sent)) + `,"sha256":"` + hex.EncodeToString(sum[:]) + `"}`; strings.TrimSpace(answer) != want {
			t.Errorf("%s answered %s, want %s", tc.name, answer, want)
		}
	}
	// Windows has no mode bits to keep.
	if info, err := os.Stat(filepath.Join(dir, "taken.txt")); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Errorf("the file replaced = %v (%v), want its mode kept", info, err)
	}

	// The sender breaks off part way.
	req, err := http.NewRequest("PUT", signed("upload/5", soon), io.MultiReader(strings.NewReader("half"), iotest.ErrReader(errors.New("gone"))))
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Errorf("a transfer that broke off = %d, want none", resp.StatusCode)
	}
	if resp, _ := ask(t, "GET", signed("upload/1", soon), ""); resp.StatusCode != 404 {
		t.Errorf("GET of an upload = %d, want 404: nothing is served from it", resp.StatusCode)
	}
	// Its partial file goes once the server sees it end.
	var names []string
	for range 100 {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		names = nil
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if len(names) == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if want := []string{"new.bin", "taken.txt"}; !slices.Equal(names, want) {
		t.Errorf("the directory holds %v, want %v: nothing of a transfer that broke off", names, want)
	}
}

// TestServeTarball pins a directory's tarball: fetched by a URL signed for
// the .tar.gz a .dir beside it names, the directory as it is then, under its
// own name, everything in it, hidden files too, its modes kept, a symlink as
// the link it is, never followed; a download named after it; none for a
// directory no longer there.
func TestServeTarball(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	project := filepath.Join(t.TempDir(), "project")
	for name, content := range map[string]string{"main.go": "package main\n", ".hidden": "h\n", "sub/inner.txt": "inner\n", "run.sh": "#!/bin/sh\n"} {
		path := filepath.Join(project, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(project, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(project, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cacheDir, "read"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"7.dir": project, "8.dir": filepath.Join(project, "gone")} {
		if err := os.WriteFile(filepath.Join(cacheDir, "read", name), []byte(target), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secret := []byte("the tunnel's secret")
	base := controlOf(t, New(), "", WithCache(cacheOf{"x\n", secret, runKey}))
	signed := func(name string) string {
		expires := time.Now().Add(10 * time.Minute)
		path := ControlPath + "files/" + name
		return base + "files/" + name + "?expires=" + strconv.FormatInt(expires.Unix(), 10) + "&signature=" + signutil.Signature(secret, path, expires)
	}
	resp, body := ask(t, "GET", signed("read/7.tar.gz"), "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/gzip" || resp.Header.Get("Content-Disposition") != "attachment; filename=project.tar.gz" {
		t.Fatalf("the tarball = %d %v, want a download of project.tar.gz", resp.StatusCode, resp.Header)
	}
	decompressed, err := gzip.NewReader(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	tarball := tar.NewReader(decompressed)
	modes, links := map[string]os.FileMode{}, map[string]string{}
	for {
		header, err := tarball.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		modes[header.Name] = header.FileInfo().Mode().Perm()
		if header.Typeflag == tar.TypeSymlink {
			links[header.Name] = header.Linkname
		}
	}
	names := slices.Sorted(maps.Keys(modes))
	if want := []string{"project/", "project/.hidden", "project/main.go", "project/outside", "project/run.sh", "project/sub/", "project/sub/inner.txt"}; !slices.Equal(names, want) {
		t.Errorf("the tarball holds %v, want %v: under the folder's name, the symlink as a link alone", names, want)
	}
	if links["project/outside"] != "/etc" {
		t.Errorf("the tarball's symlinks = %v, want project/outside a link to /etc", links)
	}
	// Windows has no mode bits to keep.
	if runtime.GOOS != "windows" && modes["project/run.sh"] != 0o755 {
		t.Errorf("run.sh's mode in the tarball = %v, want 0755", modes["project/run.sh"])
	}
	if resp, _ := ask(t, "GET", signed("read/8.tar.gz"), ""); resp.StatusCode != 404 {
		t.Errorf("the tarball of a directory gone = %d, want 404", resp.StatusCode)
	}
}

// TestServeZip pins a directory's zip, a Windows run's: fetched by a URL
// signed for the .zip a .dir beside it names, the directory as it is then,
// under its own name, its hidden files and folders in it; no symlink, which a
// zip holds no way every system reads; a download named after it.
func TestServeZip(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv(v1.CacheDirEnv, cacheDir)
	project := filepath.Join(t.TempDir(), "project")
	for name, content := range map[string]string{"main.go": "package main\n", ".hidden": "h\n", "sub/inner.txt": "inner\n"} {
		path := filepath.Join(project, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(project, filepath.Join(project, "loop")); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cacheDir, "read"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "read", "7.dir"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := []byte("the tunnel's secret")
	base := controlOf(t, New(), "", WithCache(cacheOf{"x\n", secret, runKey}))
	expires := time.Now().Add(10 * time.Minute)
	path := ControlPath + "files/read/7.zip"
	resp, body := ask(t, "GET", base+"files/read/7.zip?expires="+strconv.FormatInt(expires.Unix(), 10)+"&signature="+signutil.Signature(secret, path, expires), "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" || resp.Header.Get("Content-Disposition") != "attachment; filename=project.zip" {
		t.Fatalf("the zip = %d %v, want a download of project.zip", resp.StatusCode, resp.Header)
	}
	archive, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range archive.File {
		names = append(names, file.Name)
	}
	slices.Sort(names)
	if want := []string{"project/", "project/.hidden", "project/main.go", "project/sub/", "project/sub/inner.txt"}; !slices.Equal(names, want) {
		t.Errorf("the zip holds %v, want %v: under the folder's name, no symlink", names, want)
	}
}
