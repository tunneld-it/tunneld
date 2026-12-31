// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package router is what puts several origins behind one tunnel hostname: a
// loopback server in front of them that decides, per request, which one it
// reaches — and what a visitor is told when the one it reaches is not listening.
//
// Every rule here is tunneld's convention and no tunnel's concern — the bare
// ?<id> parameter the panel's tiles and the reported addresses carry, and the
// first origin for a request that names none. The tunnel is handed this
// server's address, one URL, and forwards a hostname to it without knowing
// there is more than one thing behind it.
package router

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	v1 "github.com/tunneld-it/tunneld/v1"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/hooks"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
	"github.com/tunneld-it/tunneld/v1alpha1/util/netutil"
	"github.com/tunneld-it/tunneld/v1alpha1/util/signutil"
)

// ControlPath is the prefix tunneld keeps for itself on the tunnel hostname:
// a request under it is answered by the router's mux and never reaches an
// origin — one it has no pattern for is a 404, not an origin's page. Every
// other path is the origins', passed through exactly as it was sent.
//
// A prefix rather than patterns registered at the root, because a ServeMux
// cleans the paths it serves, answering "/a//b" or "/a/../b" with a redirect
// to the clean form; in front of the origins that would rewrite what they are
// sent. Under this prefix only tunneld's own paths are cleaned.
//
// Declared in v1, so auth, which the router imports, can name it too.
const ControlPath = v1.ControlPath

// unreachableHeader marks tunneld's own answer for an origin nothing is
// listening on, its value that origin's host. The page the answer carries
// asks again until the origin answers, and needs to tell the two apart: a 503
// on its own could be the origin's, and an app that is up and says it is
// unavailable is answering — waiting on it would hide it.
const unreachableHeader = "X-Tunneld-Unreachable"

// emptyHeader marks tunneld's own answer for a tunnel with no origins, "0":
// a 503 on its own could be an origin's, or the unreachable one above.
const emptyHeader = "X-Tunneld-Origins"

// retryAfter is the Retry-After, in seconds, on that answer, and how soon its
// page first asks again. About as long as a dev server takes to bind once it
// is started, so somebody who starts it after the link went out is not left
// waiting on a timer; long enough that a page left open is not a busy loop
// across the edge, and the page backs off from here. A client that honours
// the header, curl --retry among them, waits the same.
const retryAfter = 2

// dialTimeout bounds each dial Unanswered makes. A refused dial on this
// machine answers at once; the bound is for an origin on another host that
// drops the attempt instead, which would otherwise hold the run's report for
// as long as a dial takes to give up — thirty seconds, in the transport's.
const dialTimeout = time.Second

// unreachableHTML is the page a browser gets for an origin nothing is
// listening on. Embedded, like the panel, so a tunnel serves it with nothing
// installed and no outbound request.
//
//go:embed unreachable.html
var unreachableHTML string

// unreachableTmpl is parsed once at init: a page that fails to parse is a
// mistake in a file that ships inside the binary, not a visitor's problem.
var unreachableTmpl = template.Must(template.New("unreachable").Parse(unreachableHTML))

// Router puts several origins behind the one address a tunnel forwards to.
// The rule that picks an origin for a request — its bare ?<id> parameter, else
// the first — is tunneld's convention, so it is served here on a loopback
// listener rather
// than asked of the tunnel engine, which is handed one URL and knows nothing
// of origins (#176).
//
// Route answers with that URL, the router's own — a lone origin's run
// included, so tunneld's /_tunneld/ control path answers on every tunnel.
// What it routes is the run's,
// handed over in the options it takes, as Display's Open is: the origins,
// which say where each is dialed, and the run's logger.
//
// Unanswered dials each http and https origin once and says which indexes
// nothing answered on, so the run can report that the address is up and the
// thing behind it is not. It is the router's because the router is what dials
// origins: a failed dial is what it answers visitors with a page for.
//
// Cancel takes the router down. Not ctx: the router outlives the run for as
// long as the tunnel drains, so the caller cancels it once the tunnel is done.
type Router interface {
	Route(ctx context.Context, opts ...Option) (*url.URL, error)
	Unanswered(ctx context.Context, origins v1.Origins) []int
	Cancel()
}

// Option configures a RouterImpl, at construction or for one Route.
type Option = v1.Option[*RouterImpl]

// discard is where a router with no logger writes: nowhere.
var discard = slog.New(slog.DiscardHandler)

// RouterImpl is the default Router. What it routes is one run's, so every
// field is set by an option — given to New as a default, or to Route for that
// route alone.
type RouterImpl struct {
	// origins is what a request can reach, in the order the operator gave
	// them: index n is origin n, dialed at its Dialable address.
	origins v1.Origins
	// requests is the request log, nil for none: see WithRequestLog.
	requests *requests
	log      v1.Logger
	// mux answers the ControlPath: the router's own endpoints, registered on
	// the mux New makes. Shared by every route, since no route registers on
	// it.
	mux *http.ServeMux

	// live is what Cancel stops: every route this router has serving. A
	// pointer, so the copy each Route configures still reaches it.
	live *routes
	// env is what the cache's endpoints under ControlPath answer from, once
	// WithCache has put them on the mux, and the auth in front of the
	// visitor side. A pointer for the same reason as live.
	env *env
	// origin is the provider's origin, read on every request: the one
	// browser origin CORS answers on .env, and the one the unreachable page
	// credits.
	origin func() string
	// end ends the run, as a signal would: DELETE of the ControlPath calls
	// it. Nil answers that DELETE as any unregistered request.
	end func()
}

// CacheKeyHeader is what every response under the ControlPath carries, a
// refusal included: the run's cache key, the name of the file its token is
// saved in, so a caller knows which run answered. Absent only when the cache
// does not know its run yet.
const CacheKeyHeader = "X-Cache-Key"

// env is the cache endpoints' state: the cache they serve from, the agent
// server, and the patterns already on the mux — a ServeMux panics on a
// pattern registered twice, and WithCache and WithMcp can be applied more
// than once.
type env struct {
	mu         sync.Mutex
	cache      cache.Cache
	auth       auth.Auth
	mcp        mcp.Mcp
	hooks      hooks.Hooks
	agentShell *attach.AgentShell
	registered map[string]bool
}

// routes is a router's serving routes, by the function that stops each.
type routes struct {
	mu    sync.Mutex
	stops []func()
}

// New returns a RouterImpl configured by opts: no origins, nothing in front,
// a logger that discards, and the mux that answers the ControlPath with the
// router's own endpoints:
//
//	GET ControlPath          200 the run's status, as JSON (see status), or
//	                         with Accept: text/html the agent shell's page
//	                         (see WithAgentShell)
//	DELETE ControlPath       202 the run ends, as a signal would (see WithEnd)
//	GET ControlPath+"ping"   200 "pong": this tunnel reaches this tunneld
//	GET ControlPath+"files/<folder>/<name>"
//	                         200 a file a machine tool keeps in its cache
//	                         folder, or a directory one names, as a tarball
//	                         or a zip (see serveFile), to the secret or a URL
//	                         signed for it (see signutil)
//	PUT ControlPath+"files/upload/<name>"
//	                         201 or 200 the file sent, written to the path
//	                         upload kept for it (see receiveFile), to the
//	                         secret or a URL signed for it
//
// and, once WithCache has been applied, whatever the cache's Handlers answer —
// the default cache's being:
//
//	GET ControlPath+".env"   200 the run's cached token, as the cache file's
//	                         TUNNELD_TOKEN line; 404 when nothing is cached
func New(opts ...Option) *RouterImpl {
	mux := http.NewServeMux()
	// Answered here, by tunneld, and never by an origin: a 200 says the edge,
	// the tunnel and the router are all up, whatever state the origins are in.
	// Not stored anywhere on the way, so every ping is asked of this process.
	mux.HandleFunc("GET "+ControlPath+"ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "pong")
	})
	mux.HandleFunc("GET "+ControlPath+"files/{folder}/{name}", serveFile)
	mux.HandleFunc("PUT "+uploadPath+"{name}", receiveFile)
	return v1.Apply(&RouterImpl{
		log: discard, mux: mux, live: &routes{}, env: &env{auth: fallback, cache: cache.None{}},
		origin: func() string { return ProviderOrigin("") },
	}, opts...)
}

// WithOrigins sets the origins to route between, in the operator's order.
func WithOrigins(origins v1.Origins) Option {
	return func(r *RouterImpl) { r.origins = origins }
}

// WithMcp puts m's Handler at ControlPath+"mcp" on the router's mux, behind
// the secret like everything else under ControlPath (see authorize). Which
// server answers is asked on every request, so applied again, it replaces
// the server rather than registering the endpoint twice; once nil, the path
// is a 404.
func WithMcp(m mcp.Mcp) Option {
	return func(r *RouterImpl) {
		e := r.env
		e.mu.Lock()
		defer e.mu.Unlock()
		e.mcp = m
		pattern := ControlPath + "mcp"
		if m == nil || e.registered[pattern] {
			return
		}
		if e.registered == nil {
			e.registered = map[string]bool{}
		}
		e.registered[pattern] = true
		r.mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
			e.mu.Lock()
			m := e.mcp
			e.mu.Unlock()
			if m == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			m.Handler().ServeHTTP(w, req)
		})
	}
}

// WithAgentShell watches the run's agent shell, served where its At answers,
// from the ControlPath, behind the secret like the rest of it (see authorize): GET
// ControlPath asking for text/html is its terminal page, and its socket,
// ControlPath+"attach" (and "attach/embedded", from a framed page), reaches
// it read-only, at its /attach/watch; ControlPath+"alive" is its /alive.
// Applied again, it replaces the shell rather than registering the paths
// twice; with none (nil), they are a 404 and GET ControlPath is JSON alone.
// An agent shell that cannot be served is a 503.
func WithAgentShell(agentShell *attach.AgentShell) Option {
	return func(r *RouterImpl) {
		e := r.env
		e.mu.Lock()
		defer e.mu.Unlock()
		e.agentShell = agentShell
		if agentShell == nil || e.registered[ControlPath+"attach"] {
			return
		}
		if e.registered == nil {
			e.registered = map[string]bool{}
		}
		for name, path := range map[string]string{"attach": "/attach/watch", "attach/embedded": "/attach/watch/embedded", "alive": "/alive"} {
			e.registered[ControlPath+name] = true
			r.mux.HandleFunc("GET "+ControlPath+name, func(w http.ResponseWriter, req *http.Request) {
				e.mu.Lock()
				agentShell := e.agentShell
				e.mu.Unlock()
				if agentShell == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				at, err := agentShell.At()
				if err != nil {
					http.Error(w, err.Error(), http.StatusServiceUnavailable)
					return
				}
				toAgentShell(at, path).ServeHTTP(w, req)
			})
		}
	}
}

// toAgentShell is the agent shell's server at at answering path: the query
// and the tunnel's secret dropped, the inbound Host kept, which is what its
// socket's Origin check compares against. A socket's upgrade passes through.
func toAgentShell(at *url.URL, path string) http.Handler {
	return &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(at)
		p.Out.URL.Path, p.Out.URL.RawPath, p.Out.URL.RawQuery = path, "", ""
		p.Out.Host = p.In.Host
		p.Out.Header.Del("Authorization")
	}}
}

// WithHooks puts h's HooksService (Hooks.Handler) at hooks.ServicePath on
// the router's mux, behind the secret alone (see authorize): the provider
// holding the token calls it over the tunnel. The tunnel sends this path over HTTP/2 without TLS, so Exec's
// two-way stream crosses it; over HTTP/1.1 Connect refuses one with a 505,
// and Run is how a caller that can't stream its request runs a command.
// Which hooks answer is asked on every request, so applied
// again, it replaces them rather than registering the endpoint twice; once
// nil, the path is a 404.
func WithHooks(h hooks.Hooks) Option {
	return func(r *RouterImpl) {
		e := r.env
		e.mu.Lock()
		defer e.mu.Unlock()
		e.hooks = h
		pattern := hooks.ServicePath
		if h == nil || e.registered[pattern] {
			return
		}
		if e.registered == nil {
			e.registered = map[string]bool{}
		}
		e.registered[pattern] = true
		r.mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
			e.mu.Lock()
			h := e.hooks
			e.mu.Unlock()
			if h == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			h.Handler().ServeHTTP(w, req)
		})
	}
}

// WithCache puts c's Handlers under ControlPath on the router's mux —
// the default cache's .env being a remote copy of the file the run last
// saved. Which cache answers is asked on every request, so applied again, it
// replaces the cache rather than registering an endpoint twice; a pattern the
// cache answering does not have is a 404.
//
// c is also what the ControlPath is authorized against: its secret is the
// token every request under it but ping has to carry (see authorize). The
// file holds the credential for the tunnel's public hostname, so it is
// served only to whoever already has the secret it contains. Nil is
// cache.None: no secret, so nothing but what publicMethods has answers.
func WithCache(c cache.Cache) Option {
	return func(r *RouterImpl) {
		e := r.env
		e.mu.Lock()
		defer e.mu.Unlock()
		if c == nil {
			e.cache = cache.None{}
			return
		}
		e.cache = c
		for pattern := range c.Handlers(ControlPath) {
			if e.registered[pattern] {
				continue
			}
			if e.registered == nil {
				e.registered = map[string]bool{}
			}
			e.registered[pattern] = true
			r.mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
				e.mu.Lock()
				c := e.cache
				e.mu.Unlock()
				h := c.Handlers(ControlPath)[pattern]
				if h == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				h(w, req)
			})
		}
	}
}

// WithAuth puts a in front of everything a visitor reaches and its pages
// (login, logout, the sign-in's) under ControlPath, which need no secret.
// Which auth answers is asked on every request, so applied again it replaces
// the auth rather than registering a page twice. Nil is fallback, with no
// pages of its own.
func WithAuth(a auth.Auth) Option {
	return func(r *RouterImpl) {
		e := r.env
		e.mu.Lock()
		defer e.mu.Unlock()
		if a == nil {
			e.auth = fallback
			return
		}
		e.auth = a
		for pattern := range a.Handlers(ControlPath) {
			if e.registered[pattern] {
				continue
			}
			if e.registered == nil {
				e.registered = map[string]bool{}
			}
			e.registered[pattern] = true
			r.mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
				e.mu.Lock()
				a := e.auth
				e.mu.Unlock()
				h := a.Handlers(ControlPath)[pattern]
				if h == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				h(w, req)
			})
		}
	}
}

// WithEnd sets what DELETE of the ControlPath calls to end the run: the
// run's own cancel, which leaves the router serving until the tunnel has
// drained, so the answer reaches the caller.
func WithEnd(end func()) Option {
	return func(r *RouterImpl) { r.end = end }
}

// WithOrigin is where the provider's origin is read from, on every request,
// so the one --provider settles is the one used: the one origin CORS answers
// on .env (the provider created the tunnel and holds its secret, so the
// owner's browser there can PATCH the password with a grant), and the one
// the unreachable page credits. Nil keeps the default provider's.
func WithOrigin(origin func() string) Option {
	return func(r *RouterImpl) {
		if origin != nil {
			r.origin = origin
		}
	}
}

// ProviderOrigin is the browser origin of provider, a host as --provider
// takes one: https://<host>, or the scheme and host of a value that carries a
// scheme already (a dev server, a mock). Empty is v1.DefaultProvider.
func ProviderOrigin(provider string) string {
	if provider == "" {
		provider = v1.DefaultProvider
	}
	if strings.Contains(provider, "://") {
		if u, err := url.Parse(provider); err == nil {
			return u.Scheme + "://" + u.Host
		}
	}
	return "https://" + provider
}

// WithLog sets where the router says what it did. Nil keeps the one it has.
func WithLog(log v1.Logger) Option {
	return func(r *RouterImpl) {
		if log != nil {
			r.log = log
		}
	}
}

// Origins reads back what WithOrigins set, for a caller standing in for a
// router that wants to see what it was handed without standing one up.
func (r *RouterImpl) Origins() v1.Origins { return r.origins }

// Unanswered dials each http and https origin in origins once and answers
// with the index of every one nothing answered on — nothing listening, no
// route, or no answer within dialTimeout — in order. An origin tunneld serves
// itself is not an address, and is not dialed. A context that ends first
// answers nothing: what failed then was the asking.
//
// A dial and not a request: whether anything listens is the question, and a
// request would reach an app that does with a visit nobody made. All at once,
// so a report waits on one slow dial at most.
func (r *RouterImpl) Unanswered(ctx context.Context, origins v1.Origins) []int {
	all := origins.All()
	down := make([]bool, len(all))
	var wg sync.WaitGroup
	for i, origin := range all {
		u := origin.URL()
		port := u.Port()
		switch {
		case u.Scheme != "http" && u.Scheme != "https":
			continue
		case port == "" && u.Scheme == "http":
			port = "80"
		case port == "":
			port = "443"
		}
		wg.Go(func() {
			d := net.Dialer{Timeout: dialTimeout}
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
			if err != nil {
				down[i] = true
				return
			}
			_ = conn.Close()
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	var unanswered []int
	for i, d := range down {
		if d {
			unanswered = append(unanswered, i)
		}
	}
	return unanswered
}

// Route stands a loopback server up in front of the origins and returns the
// one address the tunnel should forward to.
//
// opts are this route's, applied over the router's own on a copy: what New
// was given stays the default for every route, and one route's origins never
// leak into the next.
//
// Every route is served, a lone origin's with nothing in front of it
// included, so the ControlPath answers on every tunnel. A lone origin gets
// none of the routing — a bare parameter is then the application's own —
// only the pass-through and the control path.
//
// The server is down when Cancel is called, not when ctx ends. A tunnel told
// to stop keeps answering what the edge already sent it for a grace period,
// and every one of those requests comes through here; a router closed with
// ctx would turn them into refused dials in a program that embeds tunneld and
// outlives the run. So ctx lends the requests its values and nothing else, and
// the caller cancels the router once the tunnel forwarding here is done — or
// at once, when there never was one. Upgraded connections — a WebSocket
// through the proxy — are not ended by closing the server, so the requests
// are based on the router's lifetime as well, and the proxy drops the origin
// side of a socket when that ends.
func (r *RouterImpl) Route(ctx context.Context, opts ...Option) (*url.URL, error) {
	route := *r
	v1.Apply(&route, opts...)
	origins, log := route.origins, route.log
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("router: listen: %w", err)
	}
	// The visitor side: the origins, the panel in front of them, and auth in
	// front of both. The control path sits beside it rather than under it:
	// it has its own guard (authorize), and the panel answers nothing there.
	//
	// With no origins the tunnel still comes up and the control path still
	// answers; every other request is a 503 until one is added. 503 and not
	// 404: the address is right and will serve, and the edge caches a 404.
	var site http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(emptyHeader, "0")
		http.Error(w, "tunneld: nothing is exposed here yet", http.StatusServiceUnavailable)
	})
	if origins != nil {
		site = logged(route.requests, route.proxy(site))
	}
	route.env.mu.Lock()
	gate := route.env.auth
	route.env.mu.Unlock()
	site = gate.Handler(metadata(site, gate))
	control := route.cors(route.authorize(route.status(route.mux)))
	routing, stop := context.WithCancel(context.WithoutCancel(ctx))
	// TLS, under a self-signed certificate the tunnel does not check, so
	// HTTP/2 is offered beside HTTP/1.1: the tunnel sends HooksService over
	// it (see WithHooks), and everything else over HTTP/1.1. It never leaves
	// loopback.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		_ = l.Close()
		stop()
		return nil, fmt.Errorf("router: key: %w", err)
	}
	certificate := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
	if err != nil {
		_ = l.Close()
		stop()
		return nil, fmt.Errorf("router: certificate: %w", err)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	srv := &http.Server{
		Protocols: protocols,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w = &unstored{ResponseWriter: w}
			// The prefix without its slash is tunneld's too, and answers as
			// the prefix does: an origin never serves a path that names it.
			if r.URL.Path == strings.TrimSuffix(ControlPath, "/") {
				r = r.Clone(r.Context())
				r.URL.Path, r.URL.RawPath = ControlPath, ""
			}
			if strings.HasPrefix(r.URL.Path, ControlPath) {
				control.ServeHTTP(w, r)
				return
			}
			site.ServeHTTP(w, r)
		}),
		BaseContext: func(net.Listener) context.Context { return routing },
		ErrorLog:    slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	context.AfterFunc(routing, func() { _ = srv.Close() })
	route.live.mu.Lock()
	route.live.stops = append(route.live.stops, stop)
	route.live.mu.Unlock()
	go func() { _ = srv.ServeTLS(l, "", "") }()

	local := &url.URL{Scheme: "https", Host: l.Addr().String()}
	n := 0
	if origins != nil {
		n = origins.Len()
	}
	log.Info("routing origins", "listen", local.Host, "origins", n)
	return local, nil
}

// status answers the ControlPath itself, and the prefix without its slash.
// GET and HEAD asking for text/html, with an agent shell (WithAgentShell),
// answer its terminal page. Otherwise GET and HEAD answer the run as JSON: its version, the provider it created
// against, the machine as terminal_sessions gives it, and every origin, as
// origin_list gives them; never an origin's arguments or URI. DELETE answers
// 202 and then ends the run, which exits as a signal would. Behind authorize
// like the rest, so only the secret reaches either.
func (r *RouterImpl) status(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == ControlPath && req.Method == http.MethodDelete && r.end != nil {
			w.WriteHeader(http.StatusAccepted)
			r.log.Info("ending the run", "by", "DELETE "+ControlPath)
			r.end()
			return
		}
		if req.URL.Path != ControlPath || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
			next.ServeHTTP(w, req)
			return
		}
		r.env.mu.Lock()
		c, agentShell := r.env.cache, r.env.agentShell
		r.env.mu.Unlock()
		if agentShell != nil && strings.Contains(req.Header.Get("Accept"), "text/html") {
			at, err := agentShell.At()
			if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			toAgentShell(at, "/watch").ServeHTTP(w, req)
			return
		}
		run := tool.Context{Cache: c}
		out := struct {
			Version  string            `json:"version,omitempty"`
			Provider string            `json:"provider"`
			Machine  v1types.Machine   `json:"machine"`
			Origins  []v1types.Session `json:"origins"`
		}{c.Get("TUNNELD_VERSION"), r.origin(), run.Machine(), []v1types.Session{}}
		if r.origins != nil {
			all := r.origins.All()
			for _, o := range all {
				out.Origins = append(out.Origins, v1types.Session{Origin: o, ID: o.ID(), Address: run.Address(o)})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}

// authorize guards the ControlPath. In order: a path and method
// publicMethods has (ping, login, logout, the sign-in's client document and
// callback) is open; "Authorization: token <secret>", the running tunnel's
// secret as the cache WithCache handed over holds it, base64-encoded (the
// encoding the token's own JSON gives it, so whoever holds the token holds the
// token), opens everything; then whatever authMethods asserts for the path
// and method: a PATCH of .env carrying "Bearer <grant>", and on a tunnel set
// to Single Sign-On a token the auth's Bearer admits for ControlPath+"mcp".
//
// A CORS preflight never reaches it: cors, in front, answers that. A token
// Bearer refuses is a bare 403 (not listed) or 503 (the issuer down);
// anything else is the auth's Unauthorized, a bodyless 401 naming the
// resource metadata, before the mux sees it, registered endpoint or not, so
// nothing under the prefix can be probed without it.
//
// Fails closed: with no cache, or no secret yet, nothing but what
// publicMethods has answers. Compared in constant time, so the time a refusal
// takes says nothing about how much of a guess was right.
func (r *RouterImpl) authorize(next http.Handler) http.Handler {
	e := r.env
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		e.mu.Lock()
		c, a := e.cache, e.auth
		e.mu.Unlock()
		// Every answer under the ControlPath names the run, a refusal too.
		if key := c.Key(); key != "" {
			w.Header().Set(CacheKeyHeader, key)
		}
		// And says the gate, as a 401 from an origin would (gated).
		w = &gated{ResponseWriter: w, gate: a.Header}
		name := strings.TrimPrefix(req.URL.Path, ControlPath)
		if slices.Contains(publicMethods[name], req.Method) {
			next.ServeHTTP(w, req)
			return
		}
		// The secret opens everything, and is asked first.
		secret := c.Secret()
		want := "token " + base64.StdEncoding.EncodeToString(secret)
		if len(secret) > 0 && subtle.ConstantTimeCompare([]byte(req.Header.Get("Authorization")), []byte(want)) == 1 {
			next.ServeHTTP(w, req)
			return
		}
		// A file opens to a URL signed for it, until it expires. The signature
		// says no method, so a PUT is taken only on upload's own path: a link
		// that downloads a file never writes it.
		fetched := strings.HasPrefix(name, "files/") && (req.Method == http.MethodGet || req.Method == http.MethodHead)
		sent := strings.HasPrefix(req.URL.Path, uploadPath) && req.Method == http.MethodPut
		if query := req.URL.Query(); (fetched || sent) &&
			signutil.Valid(secret, req.URL.Path, query.Get("expires"), query.Get("signature"), time.Now()) {
			next.ServeHTTP(w, req)
			return
		}
		for _, m := range authMethods[name] {
			if !slices.Contains(m.methods, req.Method) {
				continue
			}
			switch through, ok, err := m.assert(a, c, req); {
			case ok:
				next.ServeHTTP(w, through)
				return
			case refused(w, err):
				return
			}
		}
		a.Unauthorized(w, req)
	})
}

// refused answers a credential that was sent and turned away for a reason
// other than not being good, bodyless: the issuer down is a 503 to come back
// to, someone not listed a 403. False, answering nothing, for anything else,
// which the caller refuses its own way.
func refused(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, auth.ErrUnavailable):
		w.Header().Set("Retry-After", "30")
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	case errors.Is(err, auth.ErrNotListed):
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusForbidden)
	default:
		return false
	}
	return true
}

// fallback is the auth of a router handed none: with nothing set, its gate
// passes everything but a visitor's own X-Tunneld-Sub, and says no gate; its
// 401 still carries a challenge, and it serves the metadata that challenge
// names.
var fallback auth.Auth = auth.New()

// gated stamps an answer with X-Tunneld-Authenticate, the challenges in
// public: nothing a 401 would not say to anyone, said ahead so a caller (the
// provider's visibility) need not provoke one. Read as the status is
// written, so an answer that changed the gate, a grant's PATCH, says the new
// one; absent when the tunnel is public.
type gated struct {
	http.ResponseWriter
	gate    func() (key, value string)
	written bool
}

func (g *gated) WriteHeader(code int) {
	if !g.written {
		g.written = true
		if key, v := g.gate(); v != "" {
			g.ResponseWriter.Header().Set(key, v)
		}
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gated) Write(b []byte) (int, error) {
	if !g.written {
		g.WriteHeader(http.StatusOK)
	}
	return g.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController: the MCP server flushes through it.
func (g *gated) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// Flush is for a handler that asks for an http.Flusher outright, as a
// Connect stream does, rather than through http.ResponseController.
func (g *gated) Flush() { _ = http.NewResponseController(g.ResponseWriter).Flush() }

// unstored writes "Cache-Control: no-store" on any answer the router serves
// that says nothing about caching, as its status is written: tunneld is
// meant to feel like localhost, where nothing caches. Cloudflare's edge
// caches a cacheable extension an answer said nothing about for its default
// TTL, which served a dev server's stale CSS for four hours (#179), and a
// page of tunneld's own (the panel, a terminal, login, the control path) is
// a live view nobody should be handed a copy of. An answer that does say
// keeps what it said: an origin's, or .env's no-transform.
type unstored struct {
	http.ResponseWriter
	written bool
}

func (u *unstored) WriteHeader(code int) {
	if !u.written {
		u.written = true
		if u.ResponseWriter.Header().Get("Cache-Control") == "" {
			u.ResponseWriter.Header().Set("Cache-Control", "no-store")
		}
	}
	u.ResponseWriter.WriteHeader(code)
}

func (u *unstored) Write(b []byte) (int, error) {
	if !u.written {
		u.WriteHeader(http.StatusOK)
	}
	return u.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController: the proxy flushes and upgrades
// through it.
func (u *unstored) Unwrap() http.ResponseWriter { return u.ResponseWriter }

// publicMethods is every path under the ControlPath anyone reaches, with no
// credential at all, by its name there and the methods it may use: ping,
// and the pages a visitor without the secret needs to sign in and out.
var publicMethods = map[string][]string{
	"ping":        {http.MethodGet, http.MethodHead},
	"login":       {http.MethodGet, http.MethodHead, http.MethodPost},
	"logout":      {http.MethodGet, http.MethodHead, http.MethodPost},
	"client.json": {http.MethodGet, http.MethodHead},
	"callback":    {http.MethodGet},
}

// authMethods is every path under the ControlPath a credential other than
// the secret opens, by its name there; any other name opens to the secret
// alone. For each set of methods, assert says whether the request carries
// that credential, given the auth and the cache as handed over, and the
// request to go on with. A request none admits is the auth's Unauthorized;
// an error one returns is answered by refused.
var authMethods = map[string][]struct {
	methods []string
	assert  func(auth.Auth, cache.Cache, *http.Request) (*http.Request, bool, error)
}{
	// The tunnel's credential: a provider token never opens it, only the
	// secret or, from the owner's browser, a live grant the cache issued to
	// the secret's holder.
	".env": {
		{[]string{http.MethodPatch}, func(_ auth.Auth, c cache.Cache, r *http.Request) (*http.Request, bool, error) {
			_, ok, err := c.Bearer(r)
			return r, ok, err
		}},
	},
	// On a tunnel set to Single Sign-On, a listed person's token issued for
	// the MCP server. The token's access goes on with the request, for the
	// tools to check their scopes against.
	"mcp": {
		{[]string{
			http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
			http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace,
		}, func(a auth.Auth, _ cache.Cache, r *http.Request) (*http.Request, bool, error) {
			access, ok, err := a.Bearer(r, "https://"+r.Host+ControlPath+"mcp")
			if ok {
				r = r.WithContext(auth.WithAccess(r.Context(), access))
			}
			return r, ok, err
		}},
	},
}

// corsMethods is every path under the ControlPath a browser calls across
// origins, by its name there and the methods its preflight allows: .env,
// which the provider's page PATCHes with a grant.
var corsMethods = map[string][]string{
	".env": {http.MethodPatch},
}

// cors stands in front of the ControlPath's guard for a browser calling
// across origins. On a path corsMethods has, every answer names the
// provider's origin, and no other, a refusal included, so the browser can
// read why; and a preflight, which carries no credentials by design, is
// answered here, before the guard would refuse it. Every other path, and an
// OPTIONS that is no preflight, goes on to next untouched.
func (r *RouterImpl) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		methods, ok := corsMethods[strings.TrimPrefix(req.URL.Path, ControlPath)]
		if !ok {
			next.ServeHTTP(w, req)
			return
		}
		w.Header().Add("Vary", "Origin")
		provider := false
		if o := req.Header.Get("Origin"); o != "" && o == r.origin() {
			provider = true
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Access-Control-Expose-Headers", v1.AuthenticateHeader+", Retry-After")
		}
		if req.Method == http.MethodOptions && req.Header.Get("Access-Control-Request-Method") != "" {
			if provider {
				w.Header().Set("Access-Control-Allow-Methods", strings.Join(methods, ", "))
				w.Header().Set("Access-Control-Allow-Headers", "authorization, content-type")
				w.Header().Set("Access-Control-Max-Age", "600")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, req)
	})
}

// metadataPaths is every RFC 9728 metadata document tunneld answers outside
// the ControlPath, by path: for each set of methods, serve answers it, with
// next the origins. A method not listed is the origin's, whatever it
// answers.
var metadataPaths = map[string][]struct {
	methods []string
	serve   func(a auth.Auth, next http.Handler, w http.ResponseWriter, r *http.Request)
}{
	// The origins' path: theirs first, and a's only when they have none
	// there, a 404 or nothing listening. Anything else the origin says, a 401
	// from protection of its own included, is the origin's, so tunneld never
	// stands in front of an origin that guards itself.
	auth.MetadataPath: {
		{[]string{http.MethodGet, http.MethodHead}, func(a auth.Auth, next http.Handler, w http.ResponseWriter, r *http.Request) {
			h := &held{ResponseWriter: w, header: http.Header{}}
			next.ServeHTTP(h, r)
			if h.missing {
				a.ResourceMetadata(w, r)
			}
		}},
	},
	// The MCP server's own: tunneld's alone, the origin never asked.
	auth.MCPMetadataPath: {
		{[]string{http.MethodGet, http.MethodHead}, func(a auth.Auth, _ http.Handler, w http.ResponseWriter, r *http.Request) {
			a.ResourceMetadata(w, r)
		}},
	},
}

// metadata answers what metadataPaths has, with a's RFC 9728 metadata, in
// front of next; everything else goes on to next untouched.
func metadata(next http.Handler, a auth.Auth) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, m := range metadataPaths[r.URL.Path] {
			if slices.Contains(m.methods, r.Method) {
				m.serve(a, next, w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// held keeps an answer's headers back until its status says whether there
// was one: a 404, or tunneld's own answer for an origin nothing listens on,
// is missing and dropped whole; anything else goes out as it came.
// Informational answers are dropped: what follows them decides.
type held struct {
	http.ResponseWriter
	header           http.Header
	written, missing bool
}

func (h *held) Header() http.Header { return h.header }

func (h *held) WriteHeader(code int) {
	if h.written || code < http.StatusOK {
		return
	}
	h.written = true
	if code == http.StatusNotFound || h.header.Get(unreachableHeader) != "" {
		h.missing = true
		return
	}
	maps.Copy(h.ResponseWriter.Header(), h.header)
	h.ResponseWriter.WriteHeader(code)
}

func (h *held) Write(b []byte) (int, error) {
	if !h.written {
		h.WriteHeader(http.StatusOK)
	}
	if h.missing {
		return len(b), nil
	}
	return h.ResponseWriter.Write(b)
}

// FlushError is for http.ResponseController: the proxy flushes through it,
// and nothing goes out of an answer that is missing.
func (h *held) FlushError() error {
	if !h.written || h.missing {
		return nil
	}
	return http.NewResponseController(h.ResponseWriter).Flush()
}

// Cancel takes down every route this router has serving: their listeners
// close and their requests, upgraded ones included, end. A router that never
// routed has nothing to stop.
//
// Every route, so a router routing twice at once — an embedding program
// starting a run while the last one's tunnel still drains — is cancelled as
// one; each run that should outlive another wants a router of its own.
func (r *RouterImpl) Cancel() {
	if r.live == nil {
		return
	}
	r.live.mu.Lock()
	stops := r.live.stops
	r.live.stops = nil
	r.live.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

// proxy relays each request to one of origins, at its Dialable address,
// relaying the response verbatim
// — status, headers, body untouched — and dialing https origins without
// verifying them, the way the tunnel engine dials an origin it is handed.
//
// A request goes to the origin its bare query parameter names by ID
// (?3f9a01c2, empty value, dropped from the forwarded query, a lone origin's
// too), and anything else, a WebSocket handshake included, to the first.
// Nothing else is followed: no Referer, no cookie, no memory of a page, so
// an address that names no origin always reaches the same one. A bare
// parameter naming no origin is the application's own.
//
// The inbound Host is kept: an origin may key on it, and the stdlib default
// would rewrite it to the origin's own host.
//
// A request a token let in (auth.AccessOf) reaches its origin only holding
// the scope of the origin's own scheme, auth.Scope, whatever address it is
// dialed at; anything else is
// auth.InsufficientScope naming it.
func (r *RouterImpl) proxy(empty http.Handler) http.Handler {
	// Bound here: below, r is a request.
	origins, log, provider := r.origins, r.log, r.origin
	// The origins as they stand when a request arrives, each beside where it
	// is dialed: one can be added or removed while the run lasts, so a
	// request is routed against the list as it is then, and carries the
	// origin it was routed to from there.
	current := func() ([]*url.URL, []v1.Origin) {
		all := origins.All()
		dialed := make([]*url.URL, len(all))
		for i, o := range all {
			dialed[i] = origins.Dial(o)
		}
		return dialed, all
	}
	// index is the origin a request was routed to, found in the list by the
	// host it was sent to rather than read off the request; -1 for none.
	index := func(host string) int {
		dialed, _ := current()
		for i, o := range dialed {
			if o.Host == host {
				return i
			}
		}
		return -1
	}
	// pick is the origin a request goes to, by the rules above, and the
	// query to forward with the routing segments dropped.
	pick := func(in *http.Request) (routed, bool) {
		dialed, all := current()
		if len(all) == 0 {
			return routed{}, false
		}
		// A segment naming an origin's ID is the routing directive: valued
		// ones ("x=1") carry '=' and name none. The first wins; every
		// routing segment is dropped from the forward, a lone origin's too,
		// since every address names its origin.
		ix, picked := 0, false
		kept := make([]string, 0, 4)
		for seg := range strings.SplitSeq(in.URL.RawQuery, "&") {
			if n, ok := named(all, seg); ok {
				if !picked {
					ix, picked = n, true
				}
				continue
			}
			if seg != "" {
				kept = append(kept, seg)
			}
		}
		return routed{origin: all[ix], dial: dialed[ix], several: len(all) > 1, query: strings.Join(kept, "&")}, true
	}
	rp := &httputil.ReverseProxy{
		Transport: transport(),
		Rewrite: func(r *httputil.ProxyRequest) {
			to, _ := r.In.Context().Value(routedKey{}).(routed)
			origin := to.dial
			r.Out.URL.RawQuery = to.query
			if to.several {
				log.Debug("routing to origin", "origin", to.origin.ID(), "url", r.In.URL.String())
			}
			// Scheme and host only: an origin typed with a path is reached at
			// its root, the way the tunnel engine reached it.
			r.SetURL(&url.URL{Scheme: origin.Scheme, Host: origin.Host})
			// A local origin sees the Host the request arrived with: it may
			// key on it. A remote one, on a public name, answers that name
			// only, so it gets it, and is told the tunnel's in
			// X-Forwarded-Host below.
			local := netutil.Local(origin.Hostname())
			if local {
				r.Out.Host = r.In.Host
			}
			// The forwarding headers, as they arrived. With Rewrite set the
			// stdlib strips them from the outbound request, and an origin that
			// builds absolute URLs from X-Forwarded-Proto then falls back to
			// its own scheme — plain http on a dev server — and an OAuth
			// redirect_uri comes out http:// against an https:// callback
			// (#201). They come from cloudflared, the one hop in front of
			// this, so they are passed on untouched. Not SetXForwarded: that
			// derives the scheme from this server's own inbound connection,
			// which is plain http from cloudflared, and would say http again.
			for _, h := range forwarding {
				if v, ok := r.In.Header[h]; ok {
					r.Out.Header[h] = v
				}
			}
			// The edge sends no X-Forwarded-Host, and a remote origin was
			// sent its own Host, so it would have no other way to learn the
			// tunnel's. Every tunnel address is https.
			if !local {
				if r.Out.Header.Get("X-Forwarded-Host") == "" {
					r.Out.Header.Set("X-Forwarded-Host", r.In.Host)
				}
				if r.Out.Header.Get("X-Forwarded-Proto") == "" {
					r.Out.Header.Set("X-Forwarded-Proto", "https")
				}
			}
			// The origin's own headers, in place of any the visitor sent
			// under those names: a visitor cannot choose what it is sent.
			for name, values := range to.origin.Headers {
				r.Out.Header[name] = slices.Clone(values)
			}
			// An origin added on a public name while the run lasts is dialed
			// only at a public address: a name that resolves onto this
			// machine or its network would reach what nobody added.
			if to.origin.Added && !local {
				r.Out = r.Out.WithContext(context.WithValue(r.Out.Context(), publicKey{}, true))
			}
		},
		// An origin that cannot be reached is the one failure here an
		// operator can act on, so it is said at warn, naming the origin. A
		// visitor who went away first is not a failure of anything.
		//
		// Nothing the visitor sent reaches the line, or the answer below. The
		// origin is named from the list, found by the host the request was
		// routed to rather than read off it, and the error is the dial's, not
		// the url.Error around it that carries the request's path and query,
		// with any line break taken out besides.
		//
		// When nothing answered the dial at all — refused, no route, nothing
		// within the dial's timeout — the visitor gets a page saying so. The
		// router says nothing on the console: the warn line is its report,
		// and what the operator sees is the builder's to show. Before,
		// tunneld :3999 with nothing listening answered a bodiless 502, and
		// the edge painted its own "Bad gateway · Host Error" page over it.
		//
		// A 503 rather than a 502, because the edge replaces an origin's 502
		// with its own page and is expected to pass a 503 through with its
		// body — to be confirmed live. It is also the truer status: the
		// service behind the address is unavailable, and Retry-After says how
		// soon to ask again. Any other failure — an origin that took the
		// connection and hung up, a malformed answer — stays a bare 502:
		// something is listening there, and a page saying nothing is would be
		// wrong.
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			dialed, _ := current()
			ix := index(r.URL.Host)
			origin := "unknown"
			if ix >= 0 {
				origin = dialed[ix].Redacted()
			}
			if errors.Is(err, context.Canceled) {
				log.Debug("request ended before the origin answered", "origin", origin)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			var dial *net.OpError
			unanswered := ix >= 0 && errors.As(err, &dial) && dial.Op == "dial"
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			reason := strings.ReplaceAll(strings.ReplaceAll(err.Error(), "\n", " "), "\r", " ")
			log.Warn("origin did not answer", "origin", origin, "err", reason)
			if !unanswered {
				w.WriteHeader(http.StatusBadGateway)
				return
			}

			// The page is for a browser loading one: a GET or HEAD that takes
			// HTML, for a document or a frame rather than a fetch or an asset
			// (no Sec-Fetch-Dest is a client from before the header, and
			// counts), and never a WebSocket handshake. Anything else gets the
			// same news in a line of text. Either way it is never stored, so a
			// visit after the origin is up gets the origin.
			host := dialed[ix].Host
			// What the page and the line tell someone to start something
			// on: "port 3999" for an origin on this machine, which is how a
			// person says it and what a dev server is started on, and the
			// host whole for one elsewhere. Both are a call to act, not a
			// diagnosis: whoever shared the link starts it, and whoever was
			// sent it asks them to.
			where := host
			if name, port, err := net.SplitHostPort(host); err == nil {
				if ip := net.ParseIP(name); name == "localhost" || ip != nil && ip.IsLoopback() {
					where = "port " + port
				}
			}
			h := w.Header()
			h.Set("Retry-After", strconv.Itoa(retryAfter))
			h.Set(unreachableHeader, host)
			dest := r.Header.Get("Sec-Fetch-Dest")
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
				r.Header.Get("Upgrade") == "" &&
				strings.Contains(strings.Join(r.Header.Values("Accept"), ","), "text/html") &&
				(dest == "" || dest == "document" || dest == "iframe" || dest == "frame") {
				var page bytes.Buffer
				err := unreachableTmpl.Execute(&page, struct {
					Where, Mark, Provider string
					RetryAfter            int
				}{where, unreachableHeader, provider(), retryAfter})
				if err == nil {
					h.Set("Content-Type", "text/html; charset=utf-8")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write(page.Bytes())
					return
				}
				log.Error("unreachable page render failed", "error", err)
			}
			h.Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintf(w, "nothing is running on %s yet: start a process on it, or ask whoever shared this address to\n", where)
		},
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		to, ok := pick(r)
		if !ok {
			empty.ServeHTTP(w, r)
			return
		}
		if picked, ok := r.Context().Value(pickedKey{}).(*int); ok {
			*picked = to.origin.Index
		}
		if access, ok := auth.AccessOf(r.Context()); ok {
			if scope := auth.Scope(to.origin.Scheme); !access.Has(scope) {
				auth.InsufficientScope(w, r, scope)
				return
			}
		}
		rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routedKey{}, to)))
	})
}

// routed is where proxy sends a request: the origin and where it is dialed,
// whether the run had several to pick between, and the query forwarded.
type routed struct {
	origin  v1.Origin
	dial    *url.URL
	several bool
	query   string
}

type routedKey struct{}

// publicKey marks an outbound request whose origin may be dialed only at a
// public address.
type publicKey struct{}

// named is the place in all of the origin whose ID is seg.
func named(all []v1.Origin, seg string) (int, bool) {
	for i, o := range all {
		if seg == o.ID() {
			return i, true
		}
	}
	return 0, false
}

// forwarding is the headers a proxy in front of the origins says where a
// request came from and how, which Rewrite passes on as they arrived.
var forwarding = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}

// transport dials the origins, with TLS for an https one: without
// verification for one on this machine, which presents whatever certificate
// its dev server made up, and verified as any client would for a remote one.
// The TLS config only engages on https dials, so http origins share it.
//
// A clone of the default rather than a bare Transport, which would have no
// dial or handshake timeout and never reap an idle connection: one https dev
// server that hangs on accept would then hold requests to every origin behind
// this router.
func transport() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		public, _ := ctx.Value(publicKey{}).(bool)
		return dial(ctx, network, addr, public)
	}
	t.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: true,
		// What the tunnel sends a remote origin may be a credential.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if netutil.Local(cs.ServerName) {
				return nil
			}
			opts := x509.VerifyOptions{DNSName: cs.ServerName, Intermediates: x509.NewCertPool()}
			for _, c := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(c)
			}
			_, err := cs.PeerCertificates[0].Verify(opts)
			return err
		},
	}
	return t
}

// dial is how transport reaches an origin's address: only at a public one,
// when public is set, whatever the name resolved to.
var dial = func(ctx context.Context, network, addr string, public bool) (net.Conn, error) {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if public {
		d.Control = publicOnly
	}
	return d.DialContext(ctx, network, addr)
}

// publicOnly refuses a connection to an address on this machine or its
// network, as dial's Control: what a name resolved to, not the name.
func publicOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if netutil.Local(host) {
		return fmt.Errorf("%s is on this machine or its network, not a public address", host)
	}
	return nil
}

// fileFolders are the cache folders a file is served from, the machine
// tools' own: never the cache's root, which holds every run's token.
var fileFolders = []string{"read", "shell", "write", "edit", "download"}

// shownTypes are the files a browser is let show, not only download: none
// that can run script on the tunnel's hostname, so neither HTML nor SVG, and
// text only as plain text.
var shownTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf", "text/plain"}

// serveFile answers ControlPath+"files/{folder}/{name}": name in one of the
// fileFolders of the cache, by its own name and no path, nothing a browser
// can run. A type in shownTypes is shown in the browser unless download is
// asked for; any other is a download. A name there is no file of, whose .file
// beside it names one, is that file as it is now, always a download, by its
// own name. Its cache lasts no longer than the signature it came with.
func serveFile(w http.ResponseWriter, req *http.Request) {
	folder, name := req.PathValue("folder"), req.PathValue("name")
	cacheDir := cacheutil.Dir()
	if !slices.Contains(fileFolders, folder) || name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") || cacheDir == "" {
		http.NotFound(w, req)
		return
	}
	// A .tar.gz or .zip there is none of, but a .dir beside it names a
	// directory, is that directory as a tarball or a zip as it is now.
	for suffix, serve := range map[string]func(http.ResponseWriter, *http.Request, string){".tar.gz": serveTarball, ".zip": serveZip} {
		archived, ok := strings.CutSuffix(name, suffix)
		if !ok {
			continue
		}
		if target, err := os.ReadFile(filepath.Join(cacheDir, folder, archived+".dir")); err == nil {
			if _, err := os.Stat(filepath.Join(cacheDir, folder, name)); os.IsNotExist(err) {
				serve(w, req, string(target))
				return
			}
		}
	}
	path, named := filepath.Join(cacheDir, folder, name), false
	if target, err := os.ReadFile(path + ".file"); err == nil {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			path, named = string(target), true
		}
	}
	file, err := os.Open(path)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, req)
		return
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(file, head)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	contentType := http.DetectContentType(head[:n])
	disposition := "attachment"
	if base, _, _ := strings.Cut(contentType, ";"); slices.Contains(shownTypes, base) && !named && req.URL.Query().Get("download") == "" {
		disposition = "inline"
	}
	cacheControl := "private, no-store"
	if expires, err := strconv.ParseInt(req.URL.Query().Get("expires"), 10, 64); err == nil {
		cacheControl = "private, max-age=" + strconv.FormatInt(max(0, expires-time.Now().Unix()), 10)
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": filepath.Base(path)}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Cache-Control", cacheControl)
	http.ServeContent(w, req, name, info.ModTime(), file)
}

// uploadPath is what a file is sent to, by its upload's name. No file is
// served from its folder: it is none of fileFolders.
const uploadPath = ControlPath + "files/upload/"

// receiveFile takes the file sent to uploadPath+"{name}" and writes it to the
// path upload kept as name: whole or not at all, by way of a file beside it,
// so a transfer that breaks off leaves what was there. One kept as .create
// makes a file, and is a 409 when there is one by then; as .overwrite it
// replaces one, whose mode it keeps. Answers the size and the SHA-256 of what
// was written, for the sender to check: 201 for a file made, 200 for one
// replaced.
func receiveFile(w http.ResponseWriter, req *http.Request) {
	name, cacheDir := req.PathValue("name"), cacheutil.Dir()
	if name != filepath.Base(name) || strings.HasPrefix(name, ".") || cacheDir == "" {
		http.NotFound(w, req)
		return
	}
	kept := filepath.Join(cacheDir, "upload", name)
	target, err := os.ReadFile(kept + ".create")
	overwrite := err != nil
	if overwrite {
		if target, err = os.ReadFile(kept + ".overwrite"); err != nil {
			http.NotFound(w, req)
			return
		}
	}
	path := string(target)
	fail := func(status int, err error) { http.Error(w, "The file was not written: "+err.Error(), status) }
	// The file a symlink is to, which is what is replaced.
	resolved, err := filepath.EvalSymlinks(path)
	switch {
	case err == nil && !overwrite:
		fail(http.StatusConflict, errors.New("there is one there already"))
		return
	case err == nil:
		path = resolved
	}

	partial, err := os.CreateTemp(filepath.Dir(path), ".tunneld-upload-*")
	if err != nil {
		fail(http.StatusInternalServerError, err)
		return
	}
	defer func() { _ = os.Remove(partial.Name()) }()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(partial, hash), req.Body)
	if err = errors.Join(err, partial.Close()); err != nil {
		fail(http.StatusInternalServerError, err)
		return
	}

	// Made here, empty, for the mode a new file has, and so that one someone
	// else made meanwhile is never replaced unasked.
	made, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	created := err == nil
	switch {
	case created:
		_ = made.Close()
	case !errors.Is(err, fs.ErrExist):
		fail(http.StatusInternalServerError, err)
		return
	case !overwrite:
		fail(http.StatusConflict, errors.New("there is one there already"))
		return
	}
	info, err := os.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("what is there is not a file")
	}
	if err == nil {
		err = os.Chmod(partial.Name(), info.Mode().Perm())
	}
	if err == nil {
		err = os.Rename(partial.Name(), path)
	}
	if err != nil {
		if created {
			_ = os.Remove(path)
		}
		fail(http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if created {
		w.WriteHeader(http.StatusCreated)
	}
	_ = json.NewEncoder(w).Encode(struct {
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}{size, hex.EncodeToString(hash.Sum(nil))})
}

// serveTarball answers with the directory at dir as a gzipped tarball, as
// it is now, streamed as it is read: everything in it, hidden or not, modes
// kept, each under dir's own name so it unpacks into a folder of that name;
// a symlink as the link it is, never followed, and a socket alone left out,
// tar having no way to hold one. A download, named after dir.
func serveTarball(w http.ResponseWriter, req *http.Request, dir string) {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		http.NotFound(w, req)
		return
	}
	cacheControl := "private, no-store"
	if expires, err := strconv.ParseInt(req.URL.Query().Get("expires"), 10, 64); err == nil {
		cacheControl = "private, max-age=" + strconv.FormatInt(max(0, expires-time.Now().Unix()), 10)
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(dir) + ".tar.gz"}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Cache-Control", cacheControl)
	if req.Method == http.MethodHead {
		return
	}
	compressed := gzip.NewWriter(w)
	defer func() { _ = compressed.Close() }()
	tarball := tar.NewWriter(compressed)
	defer func() { _ = tarball.Close() }()
	root := filepath.Base(dir)
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		// A link's target in a tarball is written with /, as tar's are on
		// every system, Windows' \ included.
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(path); err != nil {
				return nil
			}
			link = filepath.ToSlash(link)
		}
		header, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return nil
		}
		header.Name = filepath.ToSlash(filepath.Join(root, rel))
		if entry.IsDir() {
			header.Name += "/"
		}
		if !info.Mode().IsRegular() {
			return tarball.WriteHeader(header)
		}
		file, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer func() { _ = file.Close() }()
		if err := tarball.WriteHeader(header); err != nil {
			return err
		}
		_, err = io.CopyN(tarball, file, header.Size)
		return err
	})
}

// serveZip answers with the directory at dir zipped, as it is now, streamed
// as it is read: its folders and regular files, hidden or not, each under
// dir's own name; a symlink, a socket or a device left out, a zip having no
// way every system reads to hold one. A download, named after dir.
func serveZip(w http.ResponseWriter, req *http.Request, dir string) {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		http.NotFound(w, req)
		return
	}
	cacheControl := "private, no-store"
	if expires, err := strconv.ParseInt(req.URL.Query().Get("expires"), 10, 64); err == nil {
		cacheControl = "private, max-age=" + strconv.FormatInt(max(0, expires-time.Now().Unix()), 10)
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(dir) + ".zip"}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Cache-Control", cacheControl)
	if req.Method == http.MethodHead {
		return
	}
	archive := zip.NewWriter(w)
	defer func() { _ = archive.Close() }()
	root := filepath.Base(dir)
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !(entry.IsDir() || info.Mode().IsRegular()) {
			return nil
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return nil
		}
		header.Name = filepath.ToSlash(filepath.Join(root, rel))
		if entry.IsDir() {
			header.Name += "/"
			_, err = archive.CreateHeader(header)
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer func() { _ = file.Close() }()
		header.Method = zip.Deflate
		written, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		_, err = io.Copy(written, file)
		return err
	})
}
