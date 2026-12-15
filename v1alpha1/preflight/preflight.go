// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package preflight checks every network path a tunnel depends on, all at
// once, and reports whether a run gets through and the first thing in its
// way. It creates nothing and opens no tunnel: every check is a lookup, or a
// request the provider refuses or answers without changing anything.
package preflight

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/tunneld-it/tunneld/v1alpha1/util/trustutil"
	"golang.org/x/net/http/httpproxy"
)

// Route is how a run would reach the edge.
type Route string

const (
	RouteRelay Route = "relay"
	RouteNone  Route = "none"
)

// Check is one line of the report. Hint is what to ask of whoever controls
// the network when it fails. Encoded as --preflight -s prints it.
type Check struct {
	// Category is the heading the check is printed under: Network, DNS,
	// Edge or Install.
	Category string `json:"category"`
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	// Warn is a check that passed with something worth knowing, its Hint.
	Warn   bool   `json:"warn"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
	// Direct is set by the check made without the proxy when it got through.
	Direct bool `json:"-"`
	// Decides is set on the checks the route and the assessment are settled
	// from. Every other check is informational.
	Decides bool `json:"decides"`
}

// Report is every check in the order run, the route they add up to, and
// one sentence saying whether tunneld will work here and how. Encoded as
// --preflight -s prints it.
type Report struct {
	Provider   string  `json:"provider"`
	Route      Route   `json:"route"`
	Assessment string  `json:"assessment"`
	Checks     []Check `json:"checks"`
}

// createSteps are the checks a run's create stands on, in the order it takes
// them: the first of them failing is what is in its way.
var createSteps = []string{"GET", "POST", "sign-in"}

// Failed names what stops a run when the route is RouteNone, or is empty
// when it works: the create request's first step in the way, otherwise the
// relay.
func (r Report) Failed() []string {
	if r.Route != RouteNone {
		return nil
	}
	for _, step := range createSteps {
		for _, c := range r.Checks {
			if c.Name == step && !c.OK {
				return []string{phrase(c)}
			}
		}
	}
	var routes []string
	for _, c := range r.Checks {
		if !c.OK && c.Name == "relay" {
			routes = append(routes, phrase(c))
		}
	}
	return routes
}

// Preflight is the checks for one provider. Every network call is a field, so
// a test can point it at local servers.
type Preflight struct {
	provider string
	rootCAs  *x509.CertPool

	lookupHost   func(ctx context.Context, host string) ([]string, error)
	proxy        func(scheme, target string) *url.URL
	getenv       func(string) string
	portalProbes []portalProbe
	// private is whether an address is one no public name resolves to.
	private func(string) bool

	timeout time.Duration

	// Where tunneld itself is downloaded from: a release asset, and the npm
	// registry's platform package.
	version     string
	releases    string
	npmRegistry string
	asset       string
	npmPackage  string
}

// New is the checks a run against provider depends on, with the trust set a
// run uses. version names the release the download checks ask for: one that
// is not a release tag asks for the latest.
func New(provider, version string) *Preflight {
	return &Preflight{
		provider: provider,
		rootCAs:  trustutil.Pool(),
		lookupHost: func(ctx context.Context, host string) ([]string, error) {
			return net.DefaultResolver.LookupHost(ctx, host)
		},
		proxy:        proxyFor,
		getenv:       os.Getenv,
		private:      bogon,
		portalProbes: portalProbes,
		// Each check's whole budget, waiting on another included. Every check
		// runs at once, so the report takes about this long however many
		// paths time out.
		timeout:     5 * time.Second,
		version:     version,
		releases:    "https://github.com/tunneld-it/tunneld/releases",
		npmRegistry: cmp.Or(strings.TrimSuffix(os.Getenv("npm_config_registry"), "/"), "https://registry.npmjs.org"),
		asset:       asset(runtime.GOOS, runtime.GOARCH),
		npmPackage:  npmPackage(runtime.GOOS, runtime.GOARCH),
	}
}

// platform is the os and cpu as npm and the release assets spell them, or
// empty where tunneld ships no binary.
func platform(goos, goarch string) string {
	system := map[string]string{"darwin": "darwin", "linux": "linux", "windows": "win32"}[goos]
	cpu := map[string]string{"amd64": "x64", "arm64": "arm64"}[goarch]
	if system == "" || cpu == "" {
		return ""
	}
	return system + "-" + cpu
}

func asset(goos, goarch string) string {
	name := platform(goos, goarch)
	if name == "" {
		return ""
	}
	if goos == "windows" {
		return "tunneld-" + name + ".exe"
	}
	return "tunneld-" + name
}

func npmPackage(goos, goarch string) string {
	if name := platform(goos, goarch); name != "" {
		return "@tunneld-it/tunneld-" + name
	}
	return ""
}

// releaseTag matches a version that names a release.
var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// proxyFor is the proxy the environment names for target, read afresh as a
// run reads it: http.ProxyFromEnvironment caches the environment on first use.
func proxyFor(scheme, target string) *url.URL {
	proxy, err := httpproxy.FromEnvironment().ProxyFunc()(&url.URL{Scheme: scheme, Host: target})
	if err != nil {
		return nil
	}
	return proxy
}

// Run starts every check at once, each in its own goroutine within its
// budget, and settles the route from the ones that decide it. When w is not
// nil it prints the report as it resolves, in a fixed order: each line once
// it and every line above it have resolved.
func (p *Preflight) Run(ctx context.Context, w io.Writer) Report {
	r := Report{Provider: p.provider}
	host := hostOf(p.provider)
	proxy := p.proxy("https", net.JoinHostPort(host, portOf(p.provider, "443")))
	only := func(check func(context.Context) Check) func(context.Context) (Check, struct{}) {
		return func(ctx context.Context) (Check, struct{}) { return check(ctx), struct{}{} }
	}

	proxyEnv := spawn(ctx, p.timeout, only(func(context.Context) Check { return p.proxyEnv() }))
	var direct *task[struct{}]
	if proxy != nil {
		direct = spawn(ctx, p.timeout, only(p.withoutProxy))
	}
	portal := spawn(ctx, p.timeout, only(p.captivePortal))
	resolved := spawn(ctx, p.timeout, func(ctx context.Context) (Check, []string) { return p.dnsProvider(ctx, host) })
	intercepted := spawn(ctx, p.timeout, only(func(ctx context.Context) Check {
		if !resolved.await(ctx) {
			return Check{Detail: "nothing to check: the system resolver's answer did not come in time"}
		}
		return p.interception(ctx, host, resolved.value, proxy != nil)
	}))
	madeUp := spawn(ctx, p.timeout, only(p.madeUpName))
	get := spawn(ctx, p.timeout, func(ctx context.Context) (Check, int) { return p.pingGET(ctx, host) })
	post := spawn(ctx, p.timeout, only(func(ctx context.Context) Check { return p.pingPOST(ctx, host, get) }))
	signIn := spawn(ctx, p.timeout, only(p.signIn))
	relay := spawn(ctx, p.timeout, only(p.relay))
	release := spawn(ctx, p.timeout, only(p.downloadRelease))
	npm := spawn(ctx, p.timeout, only(p.downloadNPM))

	got := map[string]Check{}
	// getLine is the GET with the hint the lines above it point to.
	getLine := func() Check {
		c := get.result()
		switch {
		case c.OK:
		case proxy != nil && direct.result().Direct:
			c.Hint = "the proxy refuses " + host + " where a direct connection gets through: fix the proxy, or set NO_PROXY=" + host + " to go around it"
		case !intercepted.result().OK:
			c.Hint = "the system resolver's answer for " + host + " is not " + host + " (see interception): " + intercepted.result().Hint
		}
		return c
	}
	lines := []struct {
		category, name string
		decides        bool
		resolve        func() Check
	}{
		{"Network", "proxy", false, proxyEnv.result},
		{"Network", "without proxy", false, func() Check { return direct.result() }},
		{"Network", "captive portal", false, portal.result},
		{"DNS", host, false, resolved.result},
		{"DNS", "interception", false, intercepted.result},
		{"DNS", "made-up name", false, madeUp.result},
		{"Edge", "GET", true, getLine},
		{"Edge", "POST", true, post.result},
		{"Edge", "sign-in", true, signIn.result},
		{"Edge", "relay", true, relay.result},
		{"Install", "release", false, release.result},
		{"Install", "npm", false, npm.result},
	}

	out := newPrinter(w, p.provider)
	out.title()
	for _, line := range lines {
		if line.name == "without proxy" && direct == nil {
			continue
		}
		out.start(line.category, line.name)
		c := line.resolve()
		c.Category, c.Name, c.Decides = line.category, line.name, line.decides
		got[line.name] = c
		r.Checks = append(r.Checks, c)
		out.end(c)
	}

	r.Route = RouteNone
	if got["GET"].OK && got["POST"].OK && got["sign-in"].OK && got["relay"].OK {
		r.Route = RouteRelay
	}
	r.Assessment = p.assess(r, proxy)
	return r
}

// task is one check running in its own goroutine. It resolves once done is
// closed: with what the check answered, or with an error once its budget ran
// out first.
type task[T any] struct {
	done  chan struct{}
	check Check
	value T
}

// spawn runs check in its own goroutine within timeout. The task resolves
// when check returns or the budget ends, whichever comes first: a check
// whose callee ignores its context is left to finish on its own, and the
// report goes on without it.
func spawn[T any](ctx context.Context, timeout time.Duration, check func(context.Context) (Check, T)) *task[T] {
	t := &task[T]{done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	type answer struct {
		check Check
		value T
	}
	answered := make(chan answer, 1)
	go func() {
		c, v := check(ctx)
		answered <- answer{c, v}
	}()
	go func() {
		defer cancel()
		defer close(t.done)
		select {
		case a := <-answered:
			t.check, t.value = a.check, a.value
			return
		case <-ctx.Done():
		}
		select {
		case a := <-answered:
			t.check, t.value = a.check, a.value
		default:
			t.check = Check{Detail: "no answer within " + timeout.String()}
		}
	}()
	return t
}

// result is the task's check, once it resolves. A nil task is a check that
// was never started.
func (t *task[T]) result() Check {
	if t == nil {
		return Check{}
	}
	<-t.done
	return t.check
}

// await waits for the task on behalf of another check, and reports whether
// it resolved before ctx, that check's budget, ended.
func (t *task[T]) await(ctx context.Context) bool {
	select {
	case <-t.done:
		return true
	case <-ctx.Done():
		return false
	}
}

// Close prints the route and the assessment after a report Run printed as it
// went, and returns an error naming what failed when no route works.
func (r Report) Close(w io.Writer) error {
	return newPrinter(w, r.Provider).close(r)
}

// assess is the report's last line: whether tunneld will work here, and
// how, in the order a run goes.
func (p *Preflight) assess(r Report, proxy *url.URL) string {
	if r.Route == RouteNone {
		failed := r.Failed()
		for _, c := range r.Checks {
			if len(failed) == 1 && c.Decides && phrase(c) == failed[0] {
				return "tunneld will not work here: " + phrase(c) + " failed (" + c.Detail + "). " + capitalize(c.Hint) + "."
			}
		}
		return "tunneld will not work here."
	}
	create := "a direct HTTPS create request to " + p.provider
	if proxy != nil {
		create = "an HTTPS create request through the proxy at " + proxy.Host
	}
	return "tunneld will work here using " + create + ", over the relay (a WebSocket on HTTPS 443)."
}

func capitalize(s string) string {
	if s == "" {
		return "Nothing more is known"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (p *Preflight) dnsProvider(ctx context.Context, host string) (Check, []string) {
	c := Check{Name: host}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	addrs, err := p.lookupHost(ctx, host)
	if err != nil {
		c.Detail = err.Error()
		c.Hint = "the system resolver cannot find " + host
		return c, nil
	}
	c.OK = true
	c.Detail = strings.Join(addrs, ", ")
	return c, addrs
}

// pingClient asks the provider through the proxy a run would use, with the
// trust set a run uses, and follows no redirect.
func (p *Preflight) pingClient() *http.Client {
	return &http.Client{
		Timeout: p.timeout,
		Transport: &http.Transport{
			Proxy: func(r *http.Request) (*url.URL, error) {
				return p.proxy(r.URL.Scheme, canonicalHost(r.URL)), nil
			},
			TLSClientConfig: &tls.Config{RootCAs: p.rootCAs},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// askPing sends method to the provider's ping and reads what little of the
// answer it needs. Neither method creates: the create request is POST
// /cloudflared.
func (p *Preflight) askPing(ctx context.Context, method string) (*http.Response, error) {
	client := p.pingClient()
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, method, p.origin()+pingPath, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	return resp, nil
}

// pingGET asks the provider's ping with a GET. Its value is the status, for
// the POST to weigh its own against; zero when the GET got no answer.
func (p *Preflight) pingGET(ctx context.Context, host string) (Check, int) {
	c := Check{Name: "GET"}
	g, err := p.askPing(ctx, http.MethodGet)
	if err != nil {
		c.Detail = err.Error()
		c.Hint = "allow HTTPS to " + host
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &unknown) {
			c.Hint = "something on this network is answering TLS for " + host +
				" with a certificate issued by " + issuer(unknown.Cert) +
				"; put that CA in the system store or SSL_CERT_FILE"
		}
		return c, 0
	}
	c.OK = true
	c.Detail = g.Status
	if g.TLS != nil && len(g.TLS.PeerCertificates) > 0 {
		c.Detail += ", certificate issued by " + issuer(g.TLS.PeerCertificates[0])
	}
	return c, g.StatusCode
}

// pingPOST asks the provider's ping with a POST, the create request's method, at the
// same time as get asks with a GET, then weighs its answer against the GET's:
// a POST turned away where the GET got through is a method limit.
func (p *Preflight) pingPOST(ctx context.Context, host string, get *task[int]) Check {
	c := Check{Name: "POST"}
	ps, err := p.askPing(ctx, http.MethodPost)
	if !get.await(ctx) {
		c.Detail = "the GET did not answer in time"
		return c
	}
	if !get.check.OK {
		c.Detail = "the GET did not get through"
		c.Hint = get.check.Hint
		return c
	}
	if err != nil {
		c.Detail = err.Error()
		c.Hint = "allow POST to " + host + "; the create request is a POST"
		return c
	}
	c.Detail = ps.Status
	if refused(get.value, ps) {
		if reason := ps.Header.Get("X-Proxy-Error"); reason != "" {
			c.Detail += ", x-proxy-error: " + reason
		}
		c.Hint = "allow POST to " + host + "; the create request is a POST"
		return c
	}
	c.OK = true
	return c
}

// pingPath is what the GET and POST ask: the create request's own path,
// which the provider answers without a token at its edge, ahead of its
// origin, so a cold origin cannot time them out.
const pingPath = "/cloudflared"

// refused is whether a POST was turned away where the GET, answering
// getStatus, got through: a method limit, or a proxy saying why.
func refused(getStatus int, post *http.Response) bool {
	if post.Header.Get("X-Proxy-Error") != "" {
		return true
	}
	switch post.StatusCode {
	case http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusProxyAuthRequired:
		return getStatus < 400
	}
	return false
}

// signIn follows the provider's sign-in as a run does, short of the token: a
// POST to /cloudflared without one is answered with a challenge naming the
// resource's metadata (RFC 6750), which names the authorization server (RFC
// 9728), whose metadata names its token endpoint (RFC 8414).
func (p *Preflight) signIn(ctx context.Context) Check {
	c := Check{Name: "sign-in"}
	client := p.pingClient()
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.origin()+"/cloudflared", strings.NewReader("{}"))
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	resp, err := client.Do(req)
	if err != nil {
		c.Detail = err.Error()
		c.Hint = "allow HTTPS to " + hostOf(p.provider)
		return c
	}
	resp.Body.Close()
	challenge := regexp.MustCompile(`resource_metadata="([^"]*)"`).FindStringSubmatch(resp.Header.Get("WWW-Authenticate"))
	if resp.StatusCode != http.StatusUnauthorized || challenge == nil {
		c.Detail = "POST /cloudflared without a token answered " + resp.Status + ", not a WWW-Authenticate challenge"
		c.Hint = "something between here and " + hostOf(p.provider) + " answers in its place"
		return c
	}
	var resource struct {
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if err := p.getJSON(ctx, client, challenge[1], &resource); err != nil {
		c.Detail = err.Error()
		return c
	}
	if len(resource.AuthorizationServers) == 0 {
		c.Detail = challenge[1] + " names no authorization server"
		return c
	}
	var server struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	metadata := strings.TrimSuffix(resource.AuthorizationServers[0], "/") + "/.well-known/oauth-authorization-server"
	if err := p.getJSON(ctx, client, metadata, &server); err != nil {
		c.Detail = err.Error()
		return c
	}
	if server.TokenEndpoint == "" {
		c.Detail = metadata + " names no token endpoint"
		return c
	}
	c.OK = true
	c.Detail = "challenged, token endpoint " + server.TokenEndpoint
	return c
}

// getJSON decodes what a GET of target answers into v, or says why not.
func (p *Preflight) getJSON(ctx context.Context, client *http.Client, target string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", target, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(v); err != nil {
		return fmt.Errorf("GET %s: %w", target, err)
	}
	return nil
}

// relay asks for the provider's relay as a run does, a WebSocket upgrade of
// GET /cloudflared through the proxy a run uses, for no tunnel and without a
// token. The provider refusing it is the answer wanted: the upgrade got
// there. An answer that is not the provider's is something in the way.
func (p *Preflight) relay(ctx context.Context) Check {
	c := Check{Name: "relay"}
	target := strings.Replace(p.origin(), "http", "ws", 1) + "/cloudflared"
	client := p.pingClient()
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.origin()+"/cloudflared?tunnel=preflight", nil)
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(key))
	resp, err := client.Do(req)
	if err != nil {
		c.Detail = target + ": " + err.Error()
		c.Hint = "allow WebSocket upgrades to " + target
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &unknown) {
			c.Hint = "something on this network is answering TLS for the relay with a certificate issued by " +
				issuer(unknown.Cert) + "; put that CA in the system store or SSL_CERT_FILE"
		}
		return c
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	// The provider's own refusal: a challenge, or RFC 6749's error shape.
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &refusal)
	switch {
	case resp.StatusCode == http.StatusSwitchingProtocols:
		c.OK = true
		c.Detail = target + ": upgraded"
	case resp.Header.Get("X-Proxy-Error") != "":
		c.Detail = target + ": " + resp.Status + ", x-proxy-error: " + resp.Header.Get("X-Proxy-Error")
		c.Hint = "allow WebSocket upgrades to " + target
	case resp.Header.Get("WWW-Authenticate") != "" || refusal.Error != "":
		c.OK = true
		c.Detail = target + ": the provider answered the upgrade (" + resp.Status + ")"
	default:
		c.Detail = target + ": " + resp.Status + ", not the provider's answer"
		c.Hint = "allow WebSocket upgrades to " + target
	}
	return c
}

// phrase names a check in a sentence.
func phrase(c Check) string {
	switch c.Name {
	case "GET", "POST":
		return "the create request's " + c.Name
	}
	return "the " + c.Name
}

func issuer(cert *x509.Certificate) string {
	if cert == nil {
		return "an unknown issuer"
	}
	name := cert.Issuer.CommonName
	if len(cert.Issuer.Organization) > 0 {
		name += " (" + cert.Issuer.Organization[0] + ")"
	}
	return fmt.Sprintf("%q", strings.TrimSpace(name))
}

// origin is the provider as a run asks it, scheme and host: https, but http
// on localhost, any port, as the create request has it.
func (p *Preflight) origin() string {
	if hostOf(p.provider) == "localhost" {
		return "http://" + p.provider
	}
	return "https://" + p.provider
}

func hostOf(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

func portOf(hostport, fallback string) string {
	if _, port, err := net.SplitHostPort(hostport); err == nil {
		return port
	}
	return fallback
}

func canonicalHost(u *url.URL) string {
	return net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), defaultPort(u.Scheme)))
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// downloadRelease follows the release asset for this platform the way a
// download does, one hop at a time: github.com redirects to its asset CDN.
func (p *Preflight) downloadRelease(ctx context.Context) Check {
	c := Check{Name: "release"}
	if p.asset == "" {
		c.Detail = "no release binary for " + runtime.GOOS + "/" + runtime.GOARCH
		return c
	}
	path := "/latest/download/" + p.asset
	if releaseTag.MatchString(p.version) {
		path = "/download/" + p.version + "/" + p.asset
	}
	return p.follow(ctx, "release", p.releases+path, "")
}

// downloadNPM asks the registry for this platform's package, as npx does,
// and follows its tarball. www.npmjs.com, the website, is never on that path.
func (p *Preflight) downloadNPM(ctx context.Context) Check {
	c := Check{Name: "npm"}
	if p.npmPackage == "" {
		c.Detail = "no npm package for " + runtime.GOOS + "/" + runtime.GOARCH
		return c
	}
	metadata := p.npmRegistry + "/" + p.npmPackage
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadata, nil)
	if err != nil {
		return Check{Name: "npm", Detail: err.Error()}
	}
	req.Header.Set("Accept", "application/vnd.npm.install-v1+json")
	resp, err := p.downloadClient().Do(req)
	if err != nil {
		return Check{Name: "npm", Detail: err.Error(), Hint: "allow HTTPS to " + hostOfURL(metadata) + ", or set npm_config_registry to a mirror"}
	}
	defer resp.Body.Close()
	var doc struct {
		DistTags map[string]string `json:"dist-tags"`
		Versions map[string]struct {
			Dist struct {
				Tarball string `json:"tarball"`
			} `json:"dist"`
		} `json:"versions"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&doc) != nil {
		return Check{Name: "npm", Detail: metadata + " answered " + resp.Status, Hint: "allow HTTPS to " + hostOfURL(metadata)}
	}
	version := strings.TrimPrefix(p.version, "v")
	if _, ok := doc.Versions[version]; !releaseTag.MatchString(p.version) || !ok {
		version = doc.DistTags["latest"]
	}
	tarball := doc.Versions[version].Dist.Tarball
	if tarball == "" {
		return Check{Name: "npm", Detail: metadata + " names no tarball for " + cmp.Or(version, "latest")}
	}
	return p.follow(ctx, "npm", tarball, hostOfURL(metadata)+" "+resp.Status[:3]+" → ")
}

// downloadClient makes requests the way a download does: through the proxy
// the environment names, with the trust set a run uses, and no redirect
// followed on its own, so each hop is seen.
func (p *Preflight) downloadClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: func(r *http.Request) (*url.URL, error) {
				return p.proxy(r.URL.Scheme, canonicalHost(r.URL)), nil
			},
			TLSClientConfig: &tls.Config{RootCAs: p.rootCAs},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// follow asks for target with a HEAD, and each redirect after it, at most
// five, and reports the chain: each host, its status, and who served the
// last. A HEAD says the file is served without sending it.
func (p *Preflight) follow(ctx context.Context, name, target, prefix string) Check {
	c := Check{Name: name}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	client := p.downloadClient()
	defer client.CloseIdleConnections()
	chain := prefix
	for hop := 0; hop < 6; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
		if err != nil {
			c.Detail = chain + err.Error()
			return c
		}
		resp, err := client.Do(req)
		if err != nil {
			c.Detail = chain + hostOfURL(target) + ": " + err.Error()
			c.Hint = "allow HTTPS to " + hostOfURL(target)
			return c
		}
		resp.Body.Close()
		chain += hostOfURL(target) + " " + resp.Status[:3]
		if location := resp.Header.Get("Location"); resp.StatusCode/100 == 3 && location != "" {
			next, err := resp.Request.URL.Parse(location)
			if err != nil {
				c.Detail = chain + ": " + err.Error()
				return c
			}
			target = next.String()
			chain += " → "
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			c.Detail = chain
			c.Hint = hostOfURL(target) + " answered " + resp.Status + ": allow downloads from it"
			return c
		}
		c.OK = true
		c.Detail = chain + servedBy(resp.Header)
		return c
	}
	c.Detail = chain + ": too many redirects"
	return c
}

// servedBy names the CDN or store behind a response, where its headers say.
func servedBy(h http.Header) string {
	switch server := h.Get("Server"); {
	case h.Get("Cf-Ray") != "":
		return " (Cloudflare)"
	case strings.HasPrefix(server, "Windows-Azure-Blob"):
		return " (Azure Blob storage)"
	case server != "":
		return " (" + server + ")"
	}
	return ""
}

func hostOfURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}
