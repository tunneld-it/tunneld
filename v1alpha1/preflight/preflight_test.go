// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package preflight

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// local is a Preflight whose every path ends on this machine: the provider
// is server, and DNS answers 127.0.0.1.
func local(t *testing.T, server *httptest.Server) *Preflight {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	return &Preflight{
		provider: strings.TrimPrefix(server.URL, "https://"),
		rootCAs:  pool,
		lookupHost: func(context.Context, string) ([]string, error) {
			return []string{"127.0.0.1"}, nil
		},
		proxy:        func(string, string) *url.URL { return nil },
		getenv:       func(string) string { return "" },
		private:      bogon,
		portalProbes: noPortal(t),
		timeout:      time.Second,
	}
}

// provider answers at / the way handler says, and as tunneld.it does at
// /cloudflared: a POST without a token is challenged, the challenge's
// metadata names the token endpoint, and an upgrade without a token is
// refused.
func provider(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", handler)
	var server *httptest.Server
	mux.HandleFunc("/cloudflared", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+server.URL+`/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"resource":%q,"authorization_servers":[%q]}`, server.URL+"/", server.URL+"/")
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"token_endpoint":%q}`, server.URL+"/token")
	})
	server = httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	return server
}

func ok(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func TestHTTPS(t *testing.T) {
	cases := []struct {
		name     string
		handler  http.HandlerFunc
		postOK   bool
		inDetail string
	}{
		{"both answer", ok, true, "200 OK"},
		{"POST refused where GET answers", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		}, false, "405"},
		{"a proxy says why", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.Header().Set("X-Proxy-Error", "blocked-by-method-policy")
				w.WriteHeader(http.StatusForbidden)
			}
		}, false, "blocked-by-method-policy"},
		{"a POST the provider itself turns away is still a POST that got there", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusNotFound)
			}
		}, true, "404"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(tc.handler)
			t.Cleanup(server.Close)
			p := local(t, server)
			get, post := pings(p)
			if !get.OK {
				t.Fatalf("GET failed: %s", get.Detail)
			}
			if post.OK != tc.postOK {
				t.Errorf("POST ok = %v, want %v (%s)", post.OK, tc.postOK, post.Detail)
			}
			if !strings.Contains(post.Detail, tc.inDetail) {
				t.Errorf("POST detail %q does not mention %q", post.Detail, tc.inDetail)
			}
			if !tc.postOK && !strings.Contains(post.Hint, "the create request is a POST") {
				t.Errorf("POST hint %q does not say the create request is a POST", post.Hint)
			}
		})
	}
}

// TestHTTPSNamesAnInterceptingIssuer pins that a certificate the trust set
// does not know is reported by its issuer, with where to put its CA.
// pings asks as a run's GET and POST checks do: both at once, the POST
// handed the GET's answer.
func pings(p *Preflight) (get, post Check) {
	got := spawn(context.Background(), p.timeout, func(ctx context.Context) (Check, int) { return p.pingGET(ctx, "127.0.0.1") })
	post = p.pingPOST(context.Background(), "127.0.0.1", got)
	return got.result(), post
}

// TestHTTPSAsksTogether pins that the POST does not wait for the GET to be
// sent: the provider answers neither until both have arrived.
func TestHTTPSAsksTogether(t *testing.T) {
	var both sync.WaitGroup
	both.Add(2)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cloudflared" {
			t.Errorf("%s %s, want /cloudflared: the edge answers it, never the origin", r.Method, r.URL.Path)
		}
		both.Done()
		both.Wait()
	}))
	t.Cleanup(server.Close)
	p := local(t, server)
	if get, post := pings(p); !get.OK || !post.OK {
		t.Errorf("GET %v %q, POST %v %q: want both answered", get.OK, get.Detail, post.OK, post.Detail)
	}
}

func TestHTTPSNamesAnInterceptingIssuer(t *testing.T) {
	server := provider(t, ok)
	p := local(t, server)
	p.rootCAs = x509.NewCertPool()
	get, post := pings(p)
	if get.OK || post.OK {
		t.Fatalf("GET ok = %v, POST ok = %v, want both failed", get.OK, post.OK)
	}
	if !strings.Contains(get.Hint, "SSL_CERT_FILE") {
		t.Errorf("hint %q does not say where the CA goes", get.Hint)
	}
}

// TestSignIn pins the sign-in as a run starts it: challenged at
// /cloudflared, the metadata followed to a token endpoint; anything else
// answering the POST is something in the way.
func TestSignIn(t *testing.T) {
	p := local(t, provider(t, ok))
	if c := p.signIn(context.Background()); !c.OK || !strings.Contains(c.Detail, "/token") {
		t.Errorf("sign-in = ok %v %q, want the token endpoint named", c.OK, c.Detail)
	}

	// A proxy that answers for the provider: no challenge.
	in := httptest.NewTLSServer(http.HandlerFunc(ok))
	t.Cleanup(in.Close)
	p = local(t, in)
	c := p.signIn(context.Background())
	if c.OK || !strings.Contains(c.Detail, "not a WWW-Authenticate challenge") || !strings.Contains(c.Hint, "answers in its place") {
		t.Errorf("sign-in = ok %v %q / %q, want no challenge named", c.OK, c.Detail, c.Hint)
	}
}

// TestRelay pins the relay as a run asks for it: an upgrade the provider
// itself refuses got there; one a proxy turns away, or a certificate outside
// the trust set, did not, the latter named by its issuer.
func TestRelay(t *testing.T) {
	server := provider(t, ok)
	p := local(t, server)
	if c := p.relay(context.Background()); !c.OK || !strings.Contains(c.Detail, "the provider answered the upgrade") {
		t.Fatalf("relay = ok %v %q, want the provider's refusal taken as through", c.OK, c.Detail)
	}

	blocked := provider(t, ok)
	blocked.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Proxy-Error", "blocked-by-websocket-policy")
		w.WriteHeader(http.StatusForbidden)
	})
	if c := local(t, blocked).relay(context.Background()); c.OK || !strings.Contains(c.Detail, "blocked-by-websocket-policy") {
		t.Errorf("relay = ok %v %q, want the proxy's refusal", c.OK, c.Detail)
	}

	p.rootCAs = x509.NewCertPool()
	c := p.relay(context.Background())
	if c.OK || !strings.Contains(c.Hint, "SSL_CERT_FILE") {
		t.Errorf("relay = ok %v, hint %q; want failed, saying where the CA goes", c.OK, c.Hint)
	}
}

// TestALocalProviderIsPlainHTTP pins the rule the create request has: a
// provider on localhost, any port, is asked over http and its relay over ws.
func TestALocalProviderIsPlainHTTP(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cloudflared":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+server.URL+`/.well-known/oauth-protected-resource"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource":
			fmt.Fprintf(w, `{"authorization_servers":[%q]}`, server.URL+"/")
		case "/.well-known/oauth-authorization-server":
			fmt.Fprintf(w, `{"token_endpoint":%q}`, server.URL+"/token")
		}
	}))
	t.Cleanup(server.Close)
	p := local(t, httptest.NewTLSServer(http.HandlerFunc(ok)))
	p.provider = "localhost:" + server.URL[strings.LastIndex(server.URL, ":")+1:]
	if c := p.signIn(context.Background()); !c.OK {
		t.Errorf("sign-in at a local provider = %q, want it over http", c.Detail)
	}
	if c := p.relay(context.Background()); !c.OK || !strings.HasPrefix(c.Detail, "ws://localhost:") {
		t.Errorf("relay at a local provider = ok %v %q, want ws://", c.OK, c.Detail)
	}
}

// TestRunSettlesTheRoute pins the verdict: the relay when the create
// request, the sign-in and the relay all get through, and none otherwise,
// naming what failed.
func TestRunSettlesTheRoute(t *testing.T) {
	server := provider(t, ok)
	p := local(t, server)
	r := p.Run(context.Background(), nil)
	if r.Route != RouteRelay {
		t.Errorf("route = %s, want %s", r.Route, RouteRelay)
	}
	var out bytes.Buffer
	if err := r.Write(&out); err != nil {
		t.Errorf("Write = %v on a working route", err)
	}
	if !strings.Contains(out.String(), "\nroute: relay\ntunneld will work here using ") {
		t.Errorf("report does not end with the route and the assessment:\n%s", out.String())
	}

	inner := server.Config.Handler
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		inner.ServeHTTP(w, r)
	})
	r = p.Run(context.Background(), nil)
	if r.Route != RouteNone {
		t.Fatalf("route = %s, want %s", r.Route, RouteNone)
	}
	err := r.Write(&bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "relay") {
		t.Errorf("Write = %v, want an error naming the relay", err)
	}
}

// TestRunChecksAtOnce pins that every check runs in its own goroutine: the
// sign-in and the relay each wait at the provider for the other to arrive,
// which one after the other neither would within its budget.
func TestRunChecksAtOnce(t *testing.T) {
	var both sync.WaitGroup
	both.Add(2)
	server := provider(t, ok)
	inner := server.Config.Handler
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The sign-in's POST, the one with a body, and the relay's upgrade.
		if r.URL.Path == "/cloudflared" && (r.ContentLength > 0 || r.Header.Get("Upgrade") != "") {
			both.Done()
			both.Wait()
		}
		inner.ServeHTTP(w, r)
	})
	r := local(t, server).Run(context.Background(), nil)
	for _, c := range r.Checks {
		if (c.Name == "sign-in" || c.Name == "relay") && !c.OK {
			t.Errorf("%s = %q: the two never ran at the same time", c.Name, c.Detail)
		}
	}
}

// TestRunBoundsEveryCheck pins the budget: a check that has not resolved
// within it, here one whose lookup ignores its context, resolves as an
// error, the rest of the report settles without it, and the whole run takes
// about one budget, not one per check.
func TestRunBoundsEveryCheck(t *testing.T) {
	p := local(t, provider(t, ok))
	p.timeout = 300 * time.Millisecond
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	p.lookupHost = func(context.Context, string) ([]string, error) {
		<-hang
		return nil, errors.New("too late")
	}
	start := time.Now()
	r := p.Run(context.Background(), nil)
	if took := time.Since(start); took > 4*p.timeout {
		t.Errorf("run took %s with a %s budget per check", took, p.timeout)
	}
	host := hostOf(p.provider)
	for _, c := range r.Checks {
		if c.Name == host && (c.OK || !strings.Contains(c.Detail, "no answer within 300ms")) {
			t.Errorf("%s = ok %v %q, want no answer within the budget", host, c.OK, c.Detail)
		}
	}
	if r.Route != RouteRelay {
		t.Errorf("route = %s, want %s: the system resolver is informational", r.Route, RouteRelay)
	}
}

// TestRunGroupsTheReport pins where each line sits: the create request's GET
// and POST, the sign-in and the relay under Edge.
func TestRunGroupsTheReport(t *testing.T) {
	p := local(t, provider(t, ok))
	var lines []string
	for _, c := range p.Run(context.Background(), nil).Checks {
		lines = append(lines, c.Category+"/"+c.Name)
	}
	host := hostOf(p.provider)
	want := []string{
		"Network/proxy", "Network/captive portal",
		"DNS/" + host, "DNS/interception", "DNS/made-up name",
		"Edge/GET", "Edge/POST", "Edge/sign-in", "Edge/relay",
		"Install/release", "Install/npm",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// TestRunDecidesFromTheRouteChecks pins which checks settle the verdict: the
// create request's GET and POST, the sign-in and the relay. Every other one
// is informational, and failing changes nothing.
func TestRunDecidesFromTheRouteChecks(t *testing.T) {
	p := local(t, provider(t, ok))
	p.portalProbes = []portalProbe{{"Windows", "http://127.0.0.1:1/connecttest.txt", http.StatusOK, "Microsoft Connect Test"}}
	p.lookupHost = func(_ context.Context, host string) ([]string, error) {
		return nil, &net.DNSError{Err: "server misbehaving", Name: host}
	}
	r := p.Run(context.Background(), nil)
	decides := map[string]bool{"GET": true, "POST": true, "sign-in": true, "relay": true}
	for _, c := range r.Checks {
		if c.Decides != decides[c.Name] {
			t.Errorf("%s %s: decides = %v, want %v", c.Category, c.Name, c.Decides, decides[c.Name])
		}
	}
	if r.Route != RouteRelay || len(r.Failed()) != 0 {
		t.Errorf("route %s, failed %q: informational failures changed the verdict", r.Route, r.Failed())
	}
}

// TestAssessment pins the report's last line: how a run gets through, or
// the first thing in its way.
func TestAssessment(t *testing.T) {
	server := provider(t, ok)

	t.Run("direct", func(t *testing.T) {
		p := local(t, server)
		r := p.Run(context.Background(), nil)
		want := "tunneld will work here using a direct HTTPS create request to " + p.provider + ", over the relay (a WebSocket on HTTPS 443)."
		if r.Assessment != want {
			t.Errorf("assessment\n got %q\nwant %q", r.Assessment, want)
		}
	})

	t.Run("through a proxy", func(t *testing.T) {
		p := local(t, server)
		proxy, _ := url.Parse("http://user:secret@proxy.internal:3128")
		got := p.assess(Report{Route: RouteRelay}, proxy)
		want := "tunneld will work here using an HTTPS create request through the proxy at proxy.internal:3128, over the relay (a WebSocket on HTTPS 443)."
		if got != want {
			t.Errorf("assessment\n got %q\nwant %q", got, want)
		}
		if strings.Contains(got, "secret") {
			t.Error("the proxy's password is in the assessment")
		}
	})

	t.Run("the sign-in in the way", func(t *testing.T) {
		in := httptest.NewTLSServer(http.HandlerFunc(ok))
		t.Cleanup(in.Close)
		r := local(t, in).Run(context.Background(), nil)
		if !strings.HasPrefix(r.Assessment, "tunneld will not work here: the sign-in failed") {
			t.Errorf("assessment %q does not name the sign-in", r.Assessment)
		}
	})
}

func TestPlatformNames(t *testing.T) {
	cases := []struct{ goos, goarch, asset, npm string }{
		{"darwin", "arm64", "tunneld-darwin-arm64", "@tunneld-it/tunneld-darwin-arm64"},
		{"linux", "amd64", "tunneld-linux-x64", "@tunneld-it/tunneld-linux-x64"},
		{"windows", "amd64", "tunneld-win32-x64.exe", "@tunneld-it/tunneld-win32-x64"},
		{"linux", "386", "", ""},
		{"freebsd", "amd64", "", ""},
	}
	for _, tc := range cases {
		if got := asset(tc.goos, tc.goarch); got != tc.asset {
			t.Errorf("asset(%s, %s) = %q, want %q", tc.goos, tc.goarch, got, tc.asset)
		}
		if got := npmPackage(tc.goos, tc.goarch); got != tc.npm {
			t.Errorf("npmPackage(%s, %s) = %q, want %q", tc.goos, tc.goarch, got, tc.npm)
		}
	}
}

// downloads is a release host that redirects as github.com does, and a
// registry that answers as registry.npmjs.org does, on one server. Each
// file answers a one-byte range only, so a check that downloads the whole
// file is caught.
func downloads(t *testing.T) *httptest.Server {
	t.Helper()
	var server *httptest.Server
	mux := http.NewServeMux()
	// Every hop of a download is a HEAD: what is asked is whether the file is
	// served, never the file.
	head := func(r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("%s %s, want HEAD", r.Method, r.URL.Path)
		}
	}
	file := func(w http.ResponseWriter, r *http.Request) {
		head(r)
		w.Header().Set("Server", "Windows-Azure-Blob/1.0")
		w.Header().Set("Content-Length", "8388608")
		w.WriteHeader(http.StatusOK)
	}
	mux.HandleFunc("/releases/latest/download/tunneld-test", func(w http.ResponseWriter, r *http.Request) {
		head(r)
		http.Redirect(w, r, "/releases/download/v1.2.3/tunneld-test", http.StatusFound)
	})
	mux.HandleFunc("/releases/download/v1.2.3/tunneld-test", func(w http.ResponseWriter, r *http.Request) {
		head(r)
		http.Redirect(w, r, "/blob/tunneld-test?sig=x", http.StatusFound)
	})
	mux.HandleFunc("/blob/tunneld-test", file)
	mux.HandleFunc("/npm/@tunneld-it/tunneld-test", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"dist-tags":{"latest":"1.2.3"},"versions":{"1.2.3":{"dist":{"tarball":"%s/npm/-/tunneld-test-1.2.3.tgz"}}}}`, server.URL)
	})
	mux.HandleFunc("/npm/-/tunneld-test-1.2.3.tgz", file)
	server = httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestDownloads(t *testing.T) {
	server := downloads(t)
	p := local(t, server)
	p.releases = server.URL + "/releases"
	p.npmRegistry = server.URL + "/npm"
	p.asset, p.npmPackage = "tunneld-test", "@tunneld-it/tunneld-test"
	host := strings.TrimPrefix(server.URL, "https://")

	p.version = "v1.2.3"
	c := p.downloadRelease(context.Background())
	want := host + " 302 → " + host + " 200 (Azure Blob storage)"
	if !c.OK || c.Detail != want {
		t.Errorf("release at a tag: ok=%v %q, want %q", c.OK, c.Detail, want)
	}

	p.version = "(devel)"
	c = p.downloadRelease(context.Background())
	if !c.OK || strings.Count(c.Detail, "302") != 2 {
		t.Errorf("release with no tag: ok=%v %q, want latest's extra redirect", c.OK, c.Detail)
	}

	c = p.downloadNPM(context.Background())
	if !c.OK || !strings.HasPrefix(c.Detail, host+" 200 → "+host+" 200") {
		t.Errorf("npm: ok=%v %q", c.OK, c.Detail)
	}

	p.asset = "tunneld-missing"
	c = p.downloadRelease(context.Background())
	if c.OK || !strings.Contains(c.Hint, "404") {
		t.Errorf("a missing asset: ok=%v %q hint %q", c.OK, c.Detail, c.Hint)
	}

	// Unknown is a failure: a platform with nothing to download.
	p.asset, p.npmPackage = "", ""
	if c := p.downloadRelease(context.Background()); c.OK {
		t.Errorf("release for a platform without a binary: ok=%v %q", c.OK, c.Detail)
	}
	if c := p.downloadNPM(context.Background()); c.OK {
		t.Errorf("npm for a platform without a package: ok=%v %q", c.OK, c.Detail)
	}
}

// noPortal is a portal probe on a network with no captive portal: it
// answers 204, as asked.
func noPortal(t *testing.T) []portalProbe {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return []portalProbe{{"Android", server.URL + "/generate_204", http.StatusNoContent, ""}}
}

// TestReportJSON pins the shape --preflight -s prints: provider, route,
// assessment, then each check's category, name, ok, warn, detail, hint
// (left out when none) and decides; never Direct, which is the report's own
// working.
func TestReportJSON(t *testing.T) {
	r := Report{Provider: "tunneld.to", Route: RouteRelay, Assessment: "tunneld will work here using …", Checks: []Check{
		{Category: "Edge", Name: "relay", Detail: "dial tcp: i/o timeout", Hint: "allow WebSocket upgrades", Decides: true, Direct: true},
		{Category: "DNS", Name: "tunneld.to", OK: true, Detail: "104.21.0.1"},
	}}
	got, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"provider":"tunneld.to","route":"relay","assessment":"tunneld will work here using …","checks":[` +
		`{"category":"Edge","name":"relay","ok":false,"warn":false,"detail":"dial tcp: i/o timeout","hint":"allow WebSocket upgrades","decides":true},` +
		`{"category":"DNS","name":"tunneld.to","ok":true,"warn":false,"detail":"104.21.0.1","decides":false}]}`
	if string(got) != want {
		t.Errorf("Report as JSON =\n%s\nwant\n%s", got, want)
	}
}
