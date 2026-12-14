// The tests for cache.go. `package cache_test` is the outside-the-package
// view: Load and Save are the whole surface, and the file they
// exchange is the contract worth pinning rather than anything unexported.
package cache_test

import (
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/auth"
	"github.com/tunnel-pizza/tunneld/v1alpha1/cache"
	"github.com/tunnel-pizza/tunneld/v1alpha1/origins"
	"github.com/tunnel-pizza/tunneld/v1alpha1/tunnel"
)

// envelope is the shape a real spec has: a tagged JSON envelope, so it carries
// double quotes, braces, commas, a slash and base64 padding. Every one of
// those is a way a naively written file could fail to survive the round trip.
const envelope = `{"backend":"cloudflare","spec":{"AccountTag":"a/b+c","TunnelSecret":"c2VjcmV0Cg==","TunnelID":"1c9c","hostname":"brave-otter.tunneld.domain"}}`

// ext is what the package names its files, spelled out here rather than
// imported: it is part of the contract with whoever opens the directory, so a
// test that read it from the package could not notice it changing.
const ext = ".env"

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// mustParse parses a URL a test wrote, where a failure is the test's own bug.
func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	return u
}

// run is the origins of a run, with a directory fixed so its key does not
// depend on where the test process happens to be.
func run(t *testing.T, raw ...string) v1.Origins {
	t.Helper()
	opts := []origins.Option{origins.WithDir("/work/project")}
	for _, r := range raw {
		opts = append(opts, origins.WithOrigins(origins.NewOrigin(mustParse(t, r))))
	}
	return origins.New(opts...)
}

// fixed is a cache in a directory only this case can see, a run to file under
// it, and the path the two of them imply.
func fixed(t *testing.T, raw ...string) (*cache.CacheImpl, v1.Origins, string) {
	t.Helper()
	dir := t.TempDir()
	o := run(t, raw...)
	return cache.New(cache.WithDir(dir)), o, filepath.Join(dir, o.Key()+ext)
}

// write puts a cache file where the given run's would go.
func write(t *testing.T, dir string, o v1.Origins, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, o.Key()+ext), []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// TestOptions pins that Load and Save apply their options to the cache
// itself: what New was given is the start, and what a call sets stays — so a
// later call naming no origins, the router's serving the run's spec, reads
// the file of the run the last call named.
func TestOptions(t *testing.T) {
	if c := cache.New(); c.Origins() != nil || len(c.Spec()) != 0 || c.Tracking() != nil {
		t.Errorf("New() = origins %v, %d specs waiting, tracking %v; want none of them", c.Origins(), len(c.Spec()), c.Tracking())
	}
	// Spec hands on each spec set, the latest in place of one not yet read.
	c := cache.New(cache.WithSpec("first"))
	if got := <-c.Spec(); got != "first" {
		t.Errorf("<-Spec() after New(WithSpec) = %q, want first", got)
	}
	cache.WithSpec("second")(c)
	cache.WithSpec("third")(c)
	if got := <-c.Spec(); got != "third" || len(c.Spec()) != 0 {
		t.Errorf("<-Spec() after two unread = %q, %d more waiting; want third alone", got, len(c.Spec()))
	}

	// WithSavedSpec is the file's alone: a spec waiting on Spec stays.
	c = cache.New(cache.WithSpec("patched"))
	cache.WithSavedSpec(envelope)(c)
	if got := <-c.Spec(); got != "patched" || len(c.Spec()) != 0 {
		t.Errorf("<-Spec() after WithSavedSpec = %q, %d more; want the waiting one alone", got, len(c.Spec()))
	}
	if !strings.Contains(c.String(), envelope) {
		t.Errorf("String() after WithSavedSpec = %q, want the saved spec in the file", c.String())
	}

	dir := t.TempDir()
	o, other := run(t, "http://localhost:3000"), run(t, "http://localhost:4000")
	c = cache.New(cache.WithDir(dir), cache.WithOrigins(o), cache.WithLog(discard()))

	c.Save(cache.WithSpec(envelope))
	if got := <-c.Spec(); got != envelope {
		t.Errorf("<-Spec() after Save(WithSpec) = %q, want the spec saved", got)
	}
	if got := c.Load(); got != envelope {
		t.Errorf("Load() with New's origins = %q, want what Save wrote under them", got)
	}
	c.Save(cache.WithOrigins(other), cache.WithSpec("other-spec"))
	if c.Origins() != other {
		t.Errorf("Origins() after a save under other origins = %v, want those kept", c.Origins())
	}
	if got := c.Load(); got != "other-spec" {
		t.Errorf("Load() after a save under other origins = %q, want that run's spec", got)
	}
	if got := c.Load(cache.WithOrigins(o)); got != envelope {
		t.Errorf("Load(WithOrigins(o)) = %q, want o's spec", got)
	}
	if got := c.Load(); got != envelope {
		t.Errorf("Load() after one naming o = %q, want o's spec kept", got)
	}
}

// TestString pins that String is the file: what Save writes to disk is what
// String renders for the same spec and tracking, byte for byte, so anything
// showing a run's cache shows the same thing — and that no spec is no file.
func TestString(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")
	tracking := map[string]string{"TUNNELD_LOG": "debug", "PWD": "/work", "TUNNELD_EMPTY": ""}
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithTracking(tracking), cache.WithLog(discard()))

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := cache.New(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithTracking(tracking)).String(); got != string(body) {
		t.Errorf("String() =\n%s\nwant what Save wrote:\n%s", got, body)
	}
	if got := cache.New(cache.WithTracking(tracking)).String(); got != "" {
		t.Errorf("String() with no spec = %q, want nothing", got)
	}
}

// TestHandlers pins what the cache answers under the path it is given:
// path+".env" is String, the file as the run last saved it, byte for byte and
// asked for fresh on every GET; a bare 404 before anything is saved; for
// PATCH, a 400 naming the line for a body that does not parse, a 413 for one
// too big, a 200 for one that does, the file GET answered included, handing
// its LIBTUNNEL_SPEC on to Spec, and a 429
// with Retry-After for a second while the first is still being applied; a 405 naming GET for
// any other method; and never stored on the way, any of them.
func TestHandlers(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")
	askOf := func(c *cache.CacheImpl, method, body string) *httptest.ResponseRecorder {
		t.Helper()
		h := c.Handlers("/under/")["/under/.env"]
		if h == nil {
			t.Fatalf("Handlers(%q) = %v, want /under/.env among them", "/under/", c.Handlers("/under/"))
		}
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(method, "/under/.env", strings.NewReader(body)))
		if got := w.Header().Get("Cache-Control"); got != "no-store, no-transform" {
			t.Errorf("%s: Cache-Control = %q, want no-store, no-transform", method, got)
		}
		return w
	}
	ask := func(method, body string) *httptest.ResponseRecorder { t.Helper(); return askOf(c, method, body) }
	get := func() *httptest.ResponseRecorder { t.Helper(); return ask(http.MethodGet, "") }
	// patch asks a cache of its own, so no row finds another's patch waiting.
	patch := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return askOf(cache.New(), http.MethodPatch, body)
	}

	for _, method := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
		if w := ask(method, ""); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodGet {
			t.Errorf("%s .env = %d, Allow %q; want 405, Allow GET", method, w.Code, w.Header().Get("Allow"))
		}
	}
	for _, tc := range []struct {
		name, body string
		want       int
		says       string // what a refusal's body names
	}{
		{"empty", "", http.StatusOK, ""},
		{"a variable", "TUNNELD_LOG=debug\n", http.StatusOK, ""},
		{"quoted, blank lines, comments, CRLF", "# a comment\r\n\r\nA='single'\r\nB=\"double\"\r\nC=\r\n_d9=x", http.StatusOK, ""},
		{"no =", "TUNNELD_LOG\n", http.StatusBadRequest, "line 1: no '='"},
		{"a name a shell cannot export", "OK=1\n9LIVES=x\n", http.StatusBadRequest, "line 2: \"9LIVES\""},
		{"a space before the =", "NAME =x\n", http.StatusBadRequest, "line 1: \"NAME \""},
		{"an empty name", "=x\n", http.StatusBadRequest, "line 1: \"\""},
		{"a name twice", "A=1\nA=2\n", http.StatusBadRequest, "line 2: A is set twice"},
		{"a control character", "A=x\x1by\n", http.StatusBadRequest, "line 1: A holds a control character"},
		{"a tab", "A=x\ty\n", http.StatusBadRequest, "line 1: A holds a control character"},
		{"not UTF-8", "A=\xff\n", http.StatusBadRequest, "line 1: A is not UTF-8"},
		{"too big", "A=" + strings.Repeat("x", 64<<10) + "\n", http.StatusRequestEntityTooLarge, ""},
	} {
		w := patch(tc.body)
		if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.says) {
			t.Errorf("PATCH .env, %s = %d %q; want %d naming %q", tc.name, w.Code, w.Body, tc.want, tc.says)
		}
	}
	// What a PATCH hands on is its LIBTUNNEL_SPEC alone, quotes off; a PATCH
	// without one hands on nothing.
	var logged strings.Builder
	sent := cache.New(cache.WithLog(slog.New(slog.NewTextHandler(&logged, nil))))
	if w := askOf(sent, http.MethodPatch, "TUNNELD_LOG=debug\nLIBTUNNEL_SPEC='{\"v\":1}'\n"); w.Code != http.StatusOK {
		t.Errorf("PATCH .env with a spec = %d %q, want 200", w.Code, w.Body)
	}
	// Said on the log, with what was ignored — and never the spec itself,
	// which is the hostname's credential.
	if got := logged.String(); !strings.Contains(got, "handing it to the run") || !strings.Contains(got, "TUNNELD_LOG") || strings.Contains(got, `"v":1`) || strings.Contains(got, `v\":1`) {
		t.Errorf("log after a PATCH = %q, want it said and what was ignored named, the spec nowhere", got)
	}
	select {
	case got := <-sent.Spec():
		if got != `{"v":1}` {
			t.Errorf("<-Spec() after a PATCH = %q, want the spec with its quotes off", got)
		}
	default:
		t.Errorf("<-Spec() after a PATCH: nothing waiting, want the spec")
	}
	if w := askOf(sent, http.MethodPatch, "TUNNELD_LOG=debug\n"); w.Code != http.StatusOK || len(sent.Spec()) != 0 {
		t.Errorf("PATCH .env without a spec = %d, %d specs waiting; want 200 and none", w.Code, len(sent.Spec()))
	}
	waiting := cache.New()
	if w := askOf(waiting, http.MethodPatch, "LIBTUNNEL_SPEC=first\n"); w.Code != http.StatusOK {
		t.Errorf("first PATCH .env = %d %q, want 200", w.Code, w.Body)
	}
	if w := askOf(waiting, http.MethodPatch, "LIBTUNNEL_SPEC=second\n"); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Errorf("second PATCH .env, the first unapplied = %d %q, Retry-After %q; want 429, Retry-After 1", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	if w := get(); w.Code != http.StatusNotFound || w.Body.Len() != 0 {
		t.Errorf("GET .env before a save = %d %q, want a bare 404", w.Code, w.Body)
	}
	for _, spec := range []string{envelope, "resaved"} {
		c.Save(cache.WithOrigins(o), cache.WithSpec(spec), cache.WithTracking(map[string]string{"TUNNELD_LOG": "debug"}), cache.WithLog(discard()))
		onDisk, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if w := get(); w.Code != http.StatusOK || w.Body.String() != string(onDisk) {
			t.Errorf("GET .env = %d %q, want the file on disk:\n%s", w.Code, w.Body, onDisk)
		}
		if w := patch(string(onDisk)); w.Code != http.StatusOK {
			t.Errorf("PATCH .env with what GET answered = %d %q, want 200", w.Code, w.Body)
		}
	}
}

// TestSecret pins the tunnel secret's place: the cache keeps what Save was
// given, in memory only — the file it writes, and String, the remote copy the
// router serves, never carry it.
func TestSecret(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")
	if c.Secret() != nil {
		t.Errorf("Secret() before a save = %q, want nil", c.Secret())
	}
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithSecret([]byte("s3cr3t")), cache.WithLog(discard()))
	if got := string(c.Secret()); got != "s3cr3t" {
		t.Errorf("Secret() after a save = %q, want the one Save was given", got)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for name, text := range map[string]string{"the file": string(body), "String()": c.String()} {
		if strings.Contains(text, "s3cr3t") || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte("s3cr3t"))) {
			t.Errorf("%s carries the secret:\n%s", name, text)
		}
	}
}

// TestOwner pins the tunnel's owner: what the latest save was given, which
// the run takes from the create request's answer. The file says it as TUNNELD_OWNER,
// for whoever opens it, and drops the line when a save names nobody: the
// owner is whatever the provider last said, nothing kept from before.
func TestOwner(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")
	if c.Owner() != "" {
		t.Errorf("Owner() before a save = %q, want none", c.Owner())
	}
	line := v1.OwnerEnv + "='github:7'"
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithOwner("github:7"), cache.WithLog(discard()))
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if c.Owner() != "github:7" || !strings.Contains(string(body), line+"\n") || !strings.Contains(c.String(), line+"\n") {
		t.Errorf("Owner() = %q, file:\n%s\nwant github:7 and %s", c.Owner(), body, line)
	}
	c.Save(cache.WithOwner(""))
	body, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if c.Owner() != "" || strings.Contains(string(body), v1.OwnerEnv) {
		t.Errorf("after a save naming nobody, Owner() = %q, file:\n%s\nwant none, and no %s line", c.Owner(), body, v1.OwnerEnv)
	}
}

// TestKey pins that Key is the key of the run the cache is for: nothing
// before it has been given origins, then theirs, following the last call
// that named some.
func TestKey(t *testing.T) {
	c, o, _ := fixed(t, "http://localhost:3000")
	if got := c.Key(); got != "" {
		t.Errorf("Key() before any origins = %q, want nothing", got)
	}
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))
	if got := c.Key(); got != o.Key() {
		t.Errorf("Key() after a save = %q, want the origins' (%q)", got, o.Key())
	}
	other := run(t, "http://localhost:4000")
	c.Load(cache.WithOrigins(other))
	if got := c.Key(); got != other.Key() {
		t.Errorf("Key() after a load naming other origins = %q, want theirs (%q)", got, other.Key())
	}
}

// TestRoundTrip is the case the whole package exists for: what Save writes,
// Load reads back byte for byte. The spec is a JSON envelope, so this is
// what pins the quoting — a value mangled here is a tunnel that cannot be
// resumed, and it would fail on the second run rather than the first.
func TestRoundTrip(t *testing.T) {

	c, o, _ := fixed(t, "http://localhost:3000")
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))

	if got := c.Load(cache.WithOrigins(o), cache.WithLog(discard())); got != envelope {
		t.Errorf("Load() = %q, want %q", got, envelope)
	}
}

// TestTheFileIsNamedForTheRun pins #115: a run reads back its own spec and
// never another run's. Before this, one directory held one TUNNEL.env, so a
// second run in a project replayed the first one's hostname while serving
// something else entirely.
func TestTheFileIsNamedForTheRun(t *testing.T) {

	c, three, path := fixed(t, "http://localhost:3000")
	c.Save(cache.WithOrigins(three), cache.WithSpec(envelope), cache.WithLog(discard()))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("after Save, %s: %v", path, err)
	}

	// The same project serving something else is a different tunnel, so there
	// is nothing here for it to resume.
	if got := c.Load(cache.WithOrigins(run(t, "http://localhost:4000")), cache.WithLog(discard())); got != "" {
		t.Errorf("Load(other origins) = %q, want nothing — that is another run's tunnel", got)
	}

	// The order they were typed is not what makes a tunnel, so the same two
	// origins either way round find the same file.
	c2, both, _ := fixed(t, "http://localhost:3000", "attach://dockerd/api")
	c2.Save(cache.WithOrigins(both), cache.WithSpec(envelope), cache.WithLog(discard()))
	reversed := run(t, "attach://dockerd/api", "http://localhost:3000")
	if got := c2.Load(cache.WithOrigins(reversed), cache.WithLog(discard())); got != envelope {
		t.Errorf("Load(the same origins reversed) = %q, want the spec it saved", got)
	}

	// And the run that saved it finds its own.
	if got := c.Load(cache.WithOrigins(three), cache.WithLog(discard())); got != envelope {
		t.Errorf("Load(same origins) = %q, want the spec it saved", got)
	}
}

// TestTheDefaultDirectoryIsUnderTheUsersCache pins where a spec lands when
// nothing says otherwise: never the working directory, which is usually a
// checkout, and a spec is credentials.
func TestTheDefaultDirectoryIsUnderTheUsersCache(t *testing.T) {
	base := t.TempDir()
	// The three variables os.UserCacheDir reads, one per platform: XDG on
	// Linux, HOME on macOS (<HOME>/Library/Caches), LocalAppData on Windows.
	t.Setenv("XDG_CACHE_HOME", base)
	t.Setenv("HOME", base)
	t.Setenv("LocalAppData", base)
	t.Setenv(v1.CacheDirEnv, "")

	want, err := os.UserCacheDir()
	if err != nil {
		t.Skipf("no user cache directory: %v", err)
	}

	o := run(t, "http://localhost:3000")
	cache.New().Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))

	path := filepath.Join(want, "tunneld", o.Key()+ext)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("want the spec at %s: %v", path, err)
	}
}

// TestTheDirectoryFromTheEnvironment pins TUNNELD_CACHE_DIR: a spec lands
// directly in the directory it names, and WithDir still beats it.
func TestTheDirectoryFromTheEnvironment(t *testing.T) {
	moved := filepath.Join(t.TempDir(), "volume")
	t.Setenv(v1.CacheDirEnv, moved)
	o := run(t, "http://localhost:3000")
	cache.New().Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))
	if _, err := os.Stat(filepath.Join(moved, o.Key()+ext)); err != nil {
		t.Fatalf("want the spec in %s: %v", moved, err)
	}

	given := t.TempDir()
	cache.New(cache.WithDir(given)).Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))
	if _, err := os.Stat(filepath.Join(given, o.Key()+ext)); err != nil {
		t.Fatalf("want WithDir's directory to beat the variable: %v", err)
	}
}

// TestSave pins what the file holds, and that a spec is written as a
// credential rather than as ordinary data.
func TestSave(t *testing.T) {
	// The cache directory does not exist until the first save, so creating it
	// is part of saving rather than something the caller was asked to arrange.
	t.Run("a directory that does not exist yet is created", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "nested", "cache")
		c, o := cache.New(cache.WithDir(dir)), run(t, "http://localhost:3000")

		c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))

		if got := c.Load(cache.WithOrigins(o), cache.WithLog(discard())); got != envelope {
			t.Errorf("Load() = %q, want the spec written into a new directory", got)
		}
	})

	t.Run("an unwritable directory is not fatal", func(t *testing.T) {
		// Windows has no mode bit that stops a directory being written to —
		// os.Chmod there only toggles a file's read-only flag — so the
		// condition this pins cannot be staged.
		if runtime.GOOS == "windows" {
			t.Skip("directory permissions are not enforceable on Windows")
		}
		// Root is not stopped by a mode bit either: it writes into a 0500
		// directory as readily as any other, so the condition cannot be staged
		// there — a container running the suite as root failed this on every
		// run while the cache behaved exactly as it should.
		if os.Geteuid() == 0 {
			t.Skip("directory permissions do not bind root")
		}
		unwritable := t.TempDir()
		if err := os.Chmod(unwritable, 0o500); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(unwritable, 0o700) })
		c, o := cache.New(cache.WithDir(unwritable)), run(t, "http://localhost:3000")

		c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))

		if _, err := os.Stat(filepath.Join(unwritable, o.Key()+ext)); err == nil {
			t.Error("wrote into a directory it could not write to")
		}
	})

	t.Run("a spec is written as a credential", func(t *testing.T) {
		// Windows reports a fixed 0666 for every file it can write, so the
		// mode says nothing about what was asked for.
		if runtime.GOOS == "windows" {
			t.Skip("file modes are not meaningful on Windows")
		}
		c, o, path := fixed(t, "http://localhost:3000")

		c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))

		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("mode = %v, want %v", got, os.FileMode(0o600))
		}
	})

	// Nothing to resume is not a file worth leaving behind — an empty one
	// would read as a cache on the next run and explain nothing.
	t.Run("no spec writes no file", func(t *testing.T) {
		c, o, path := fixed(t, "http://localhost:3000")

		c.Save(cache.WithOrigins(o), cache.WithSpec(""), cache.WithLog(discard()))

		if _, err := os.Stat(path); err == nil {
			t.Error("wrote a file with nothing to put in it")
		}
	})

	// An operator's own configuration is not a cache. Capturing it would pin a
	// choice made once into every run afterwards.
	t.Run("only the spec and its hostname are saved", func(t *testing.T) {
		t.Setenv("LIBTUNNEL_LOG", "debug")
		c, o, path := fixed(t, "http://localhost:3000")

		c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithLog(discard()))

		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if strings.Contains(string(body), "LIBTUNNEL_LOG") {
			t.Errorf("file carries %s, want only the spec and hostname:\n%s", "LIBTUNNEL_LOG", body)
		}
	})
}

// TestLoad pins what a broken or absent file costs.
func TestLoad(t *testing.T) {
	// A cache that cannot be read costs continuity, never the tunnel.
	t.Run("a malformed file is survivable", func(t *testing.T) {
		dir := t.TempDir()
		o := run(t, "http://localhost:3000")
		write(t, dir, o, "this is not\x00 an env file at all")

		if got := cache.New(cache.WithDir(dir)).Load(cache.WithOrigins(o), cache.WithLog(discard())); got != "" {
			t.Errorf("Load() = %q, want nothing from a broken file", got)
		}
	})

	// A file naming no spec is not a cache, whatever else is in it.
	t.Run("a file with no spec is nothing", func(t *testing.T) {
		dir := t.TempDir()
		o := run(t, "http://localhost:3000")
		write(t, dir, o, tunnel.HostnameEnv+"='brave-otter.tunneld.domain'\n")

		if got := cache.New(cache.WithDir(dir)).Load(cache.WithOrigins(o), cache.WithLog(discard())); got != "" {
			t.Errorf("Load() = %q, want nothing", got)
		}
	})

	t.Run("no directory and no file are both fine", func(t *testing.T) {
		o := run(t, "http://localhost:3000")
		if got := cache.New(cache.WithDir("")).Load(cache.WithOrigins(o), cache.WithLog(discard())); got != "" {
			t.Errorf("Load() with no directory = %q, want nothing", got)
		}
		if got := cache.New(cache.WithDir(t.TempDir())).Load(cache.WithOrigins(o), cache.WithLog(discard())); got != "" {
			t.Errorf("Load() = %q, want nothing", got)
		}
	})
}

// TestSaveRecordsWhatTheRunWas pins the tracking half of the file: everything
// the caller hands over is written beside the spec, so somebody opening a file
// whose name is a hash can tell which run wrote it.
//
// Written, never read — TestLoad's cases prove Load takes the spec and nothing
// else, and this is what makes that safe to say: a cache that fed an
// operator's configuration back into the next run would pin a choice made once
// into every run afterwards.
func TestSaveRecordsWhatTheRunWas(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")

	// The hostname arrives the way every other tracking line does now — the
	// run reads it off the tunnel and hands it in — so it sorts among them
	// rather than leading with the spec.
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithTracking(map[string]string{
		tunnel.HostnameEnv:           "brave-otter.tunneld.domain",
		"PWD":                        "/work/project",
		"TUNNELD_LOG":                "debug",
		"TUNNELD_PROVIDER":           "tunneld.to",
		"TUNNELD_MULTIVIEW":          "true",
		"TUNNELD_IDENTITY_PROVIDERS": "github",
		"TUNNELD_EMPTY":              "",
	}), cache.WithLog(discard()))

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	got := string(body)

	for _, want := range []string{
		tunnel.SpecEnv + "='" + envelope + "'",
		tunnel.HostnameEnv + "='brave-otter.tunneld.domain'",
		"PWD='/work/project'",
		"TUNNELD_ORIGINS='http://localhost:3000'",
		"TUNNELD_LOG='debug'",
		"TUNNELD_PROVIDER='tunneld.to'",
		"TUNNELD_MULTIVIEW='true'",
		"TUNNELD_IDENTITY_PROVIDERS='github'",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("cache file does not carry %q:\n%s", want, got)
		}
	}
	// A knob nobody set says nothing about the run, and a file of empty
	// variables is a file nobody reads twice.
	if strings.Contains(got, "TUNNELD_EMPTY") {
		t.Errorf("cache file carries an unset knob:\n%s", got)
	}

	// The spec leads, because it is the only line that does anything. The rest
	// is sorted, so two files of the same run diff as the same file.
	if !strings.HasPrefix(got, tunnel.SpecEnv+"=") {
		t.Errorf("cache file does not open with the spec:\n%s", got)
	}
	tracking := strings.Split(strings.TrimSpace(got), "\n")[1:]
	if !slices.IsSorted(tracking) {
		t.Errorf("the tracking lines are not sorted:\n%s", strings.Join(tracking, "\n"))
	}

	// And none of it is load-bearing: the next run takes the spec and leaves
	// everything else on the disk.
	if got := c.Load(cache.WithOrigins(o), cache.WithLog(discard())); got != envelope {
		t.Errorf("Load() = %q, want the spec and nothing else read back", got)
	}
}

// TestSaveRecordsAddedOrigins pins the origins lines: the run's origins as
// they are at each save, those it was started with, then those origin_add
// added, in index order, in the same file, since an added origin leaves the
// key as it was.
func TestSaveRecordsAddedOrigins(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithTracking(map[string]string{v1.OriginsEnv: "not what the run serves"}), cache.WithLog(discard()))
	o.Append(run(t, "http://localhost:8000").All()[0])
	c.Save()

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, want := range []string{"TUNNELD_ORIGINS='http://localhost:3000'\n", "TUNNELD_ADDED_ORIGINS='http://localhost:8000'\n"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("cache file does not carry %q:\n%s", want, body)
		}
	}
}

// TestSaveSurvivesAQuoteInAValue pins that a tracking line cannot cost the
// spec. Every line is NAME='value', CMD carries whatever somebody typed, and
// an argument may hold a single quote — which, unescaped, ends the value early
// and leaves the rest of the line as garbage. viper fails the whole file on
// that, so a malformed tracking line would take the one line that matters with
// it and the next run would create instead of resuming.
func TestSaveSurvivesAQuoteInAValue(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")

	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithTracking(map[string]string{
		"CMD": `tunneld http://localhost:3000/?q='x' --log-level debug`,
	}), cache.WithLog(discard()))

	if got := c.Load(cache.WithOrigins(o), cache.WithLog(discard())); got != envelope {
		body, _ := os.ReadFile(path)
		t.Errorf("Load() = %q, want the spec — a quoted tracking value broke the file:\n%s", got, body)
	}
}

const authValue = `Basic pw="$pbkdf2-sha256$i=600000$dHVubmVsLnBpenphL3YwMQ$UFtjhDQ2L2Fb/DQXWXQx19Nx2YTuaTLDIhGHp3Vdn24"`

// mutableCache is a cache with a spec saved and the variable registered:
// validate refuses "bad", apply records what it was given.
func mutableCache(t *testing.T) (*cache.CacheImpl, *[]string) {
	t.Helper()
	c, o, _ := fixed(t, "http://localhost:3000")
	var applied []string
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithSecret([]byte("s")),
		cache.WithMutable(v1.WWWAuthenticateEnv,
			func(v string) error {
				if v == "bad" {
					return errors.New("not a challenge")
				}
				return nil
			},
			func(v string) { applied = append(applied, v) }))
	<-c.Spec() // the save's own spec, as the run would take it
	return c, &applied
}

func call(c *cache.CacheImpl, method, auth, body string) *httptest.ResponseRecorder {
	h := c.Handlers("/_tunneld/")["/_tunneld/.env"]
	req := httptest.NewRequest(method, "/_tunneld/.env", strings.NewReader(body))
	req.Host = "h.tunneld.domain"
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// granted is c's Bearer of a request carrying auth as its Authorization. A
// grant names nobody, so sub is always "".
func granted(c *cache.CacheImpl, auth string) bool {
	req := httptest.NewRequest("PATCH", "/_tunneld/.env", nil)
	req.Header.Set("Authorization", auth)
	sub, ok, err := c.Bearer(req)
	return ok && err == nil && sub == ""
}

// TestMutables pins the variable a PATCH may change beside the spec: checked
// before anything is applied, kept apart from tracking so a respec's save
// cannot drop it, and written as a bare line when cleared.
func TestMutables(t *testing.T) {
	c, applied := mutableCache(t)
	line := v1.WWWAuthenticateEnv + "='" + authValue + "'"

	served := v1.WWWAuthenticateEnv + `='Basic pw="$pbkdf2-sha256$i=600000$…$…"'`
	if rec := call(c, "PATCH", "", line); rec.Code != 200 || !strings.Contains(rec.Body.String(), served) {
		t.Fatalf("PATCH with the secret's path = %d %q, want 200 and the file, the password redacted", rec.Code, rec.Body)
	}
	if len(*applied) != 1 || (*applied)[0] != authValue {
		t.Errorf("applied %q", *applied)
	}
	if v, set := c.Mutable(v1.WWWAuthenticateEnv); !set || v != authValue {
		t.Errorf("Mutable = %q, %v", v, set)
	}
	// A respec's save replaces tracking wholesale; the password stays.
	c.Save(cache.WithTracking(map[string]string{"TUNNELD_VERSION": "x"}))
	if !strings.Contains(c.String(), line) {
		t.Errorf("a respec's save dropped the password:\n%s", c.String())
	}
	if rec := call(c, "PATCH", "", v1.WWWAuthenticateEnv+"=bad"); rec.Code != 400 || len(*applied) != 1 {
		t.Errorf("bad value = %d, applied %q; want 400 and nothing applied", rec.Code, *applied)
	}
	if rec := call(c, "PATCH", "", v1.WWWAuthenticateEnv+"="); rec.Code != 200 {
		t.Fatalf("clear = %d", rec.Code)
	}
	if !strings.Contains(c.String(), "\n"+v1.WWWAuthenticateEnv+"=\n") {
		t.Errorf("clearing left no bare line:\n%s", c.String())
	}
	if v, set := c.Mutable(v1.WWWAuthenticateEnv); !set || v != "" {
		t.Errorf("after clear Mutable = %q, %v; want set and empty", v, set)
	}
	// A spec plus the variable while the spec slot is full: 429, nothing applied.
	c.Save(cache.WithSpec(envelope)) // fills the slot again
	before := len(*applied)
	if rec := call(c, "PATCH", "", "LIBTUNNEL_SPEC='"+envelope+"'\n"+line); rec.Code != 429 || len(*applied) != before {
		t.Errorf("busy = %d, applied %d; want 429, none", rec.Code, len(*applied)-before)
	}
}

func TestMutableUnregisteredIsRefused(t *testing.T) {
	c, o, _ := fixed(t, "http://localhost:3000")
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithSecret([]byte("s")))
	if rec := call(c, "PATCH", "", v1.WWWAuthenticateEnv+"='"+authValue+"'"); rec.Code != 400 {
		t.Errorf("a variable nobody applies = %d, want 400 rather than a claim of protection", rec.Code)
	}
}

func TestLoadReadsMutables(t *testing.T) {
	for name, tc := range map[string]struct {
		line    string
		want    string
		wantSet bool
	}{
		"value":      {v1.WWWAuthenticateEnv + "='" + authValue + "'\n", authValue, true},
		"bare empty": {v1.WWWAuthenticateEnv + "=\n", "", true},
		"no line":    {"", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			o := run(t, "http://localhost:3000")
			write(t, dir, o, "LIBTUNNEL_SPEC='"+envelope+"'\n"+tc.line)
			c := cache.New(cache.WithDir(dir))
			c.Load(cache.WithOrigins(o))
			if v, set := c.Mutable(v1.WWWAuthenticateEnv); v != tc.want || set != tc.wantSet {
				t.Errorf("Mutable = %q, %v; want %q, %v", v, set, tc.want, tc.wantSet)
			}
		})
	}
}

// TestGrants pins the single-use grants a GET issues for the owner's browser:
// looked up without being used, used up by an applied PATCH, never for the
// spec, forgotten oldest-first past 32 and all at once on a new secret.
func TestGrants(t *testing.T) {
	c, _ := mutableCache(t)
	line := v1.WWWAuthenticateEnv + "='" + authValue + "'"
	get := call(c, "GET", "", "")
	grant := get.Header().Get(v1.GrantHeader)
	if grant == "" || !strings.Contains(get.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("GET .env issued no grant (%q) or is cacheable", grant)
	}
	if !granted(c, "Bearer "+grant) || !granted(c, "Bearer "+grant) {
		t.Fatal("Grant consumed on lookup, or does not know its own grant")
	}
	// The scheme is case-insensitive (RFC 9110 §11.1), and only Bearer's.
	if !granted(c, "bearer "+grant) || granted(c, "token "+grant) || granted(c, "Bearer") {
		t.Error("the grant read under another spelling of the scheme")
	}
	if rec := call(c, "PATCH", "Bearer "+grant, "LIBTUNNEL_SPEC='x'"); rec.Code != 403 {
		t.Errorf("a grant naming LIBTUNNEL_SPEC = %d, want 403", rec.Code)
	}
	if rec := call(c, "PATCH", "Bearer "+grant, v1.WWWAuthenticateEnv+"=bad"); rec.Code != 400 || !granted(c, "Bearer "+grant) {
		t.Errorf("a refused value = %d, grant live %v; want 400 and the grant kept", rec.Code, granted(c, "Bearer "+grant))
	}
	rec := call(c, "PATCH", "Bearer "+grant, line)
	// The gate's header is the router's to stamp, not the cache's.
	if rec.Code != 204 || rec.Body.Len() != 0 || rec.Header().Values(v1.AuthenticateHeader) != nil {
		t.Errorf("grant PATCH = %d, body %q, header %q", rec.Code, rec.Body, rec.Header().Values(v1.AuthenticateHeader))
	}
	if granted(c, "Bearer "+grant) {
		t.Error("a used grant is still live")
	}
	if rec := call(c, "PATCH", "Bearer "+grant, line); rec.Code != 401 || rec.Body.Len() != 0 {
		t.Errorf("a used grant = %d, want a bodyless 401", rec.Code)
	}
	lower := call(c, "GET", "", "").Header().Get(v1.GrantHeader)
	if rec := call(c, "PATCH", "bearer "+lower, line); rec.Code != 204 || granted(c, "Bearer "+lower) {
		t.Errorf("a grant PATCH with a lowercase scheme = %d, grant still live %v; want 204, used", rec.Code, granted(c, "Bearer "+lower))
	}
	first := call(c, "GET", "", "").Header().Get(v1.GrantHeader)
	for range 32 {
		call(c, "GET", "", "")
	}
	if granted(c, "Bearer "+first) {
		t.Error("the 33rd grant did not forget the first")
	}
	g := call(c, "GET", "", "").Header().Get(v1.GrantHeader)
	c.Save(cache.WithSecret([]byte("new")))
	if granted(c, "Bearer "+g) {
		t.Error("a grant survived a new secret")
	}
}

// TestGrantsExpire pins a grant's minute: live just before, gone just after,
// and a PATCH with an expired one is the bodyless 401 a used one is.
func TestGrantsExpire(t *testing.T) {
	c, _ := mutableCache(t)
	now := time.Now()
	cache.WithClock(func() time.Time { return now })(c)
	grant := call(c, "GET", "", "").Header().Get(v1.GrantHeader)
	now = now.Add(time.Minute)
	if !granted(c, "Bearer "+grant) {
		t.Error("a grant expired at its minute, want live until after it")
	}
	now = now.Add(time.Second)
	if granted(c, "Bearer "+grant) {
		t.Error("a grant outlived its minute")
	}
	line := v1.WWWAuthenticateEnv + "='" + authValue + "'"
	rec := call(c, "PATCH", "Bearer "+grant, line)
	if rec.Code != 401 || rec.Body.Len() != 0 {
		t.Errorf("an expired grant = %d, want a bodyless 401", rec.Code)
	}
	// With no auth handed over, the refusal is still RFC 9728's.
	if got, want := rec.Header().Get("WWW-Authenticate"), `Bearer resource_metadata="https://h.tunneld.domain/.well-known/oauth-protected-resource", error="invalid_token"`; got != want {
		t.Errorf("WWW-Authenticate = %q, want %q", got, want)
	}
	// Handed one, the auth answers it.
	cache.WithAuth(refuser{})(c)
	grant = call(c, "GET", "", "").Header().Get(v1.GrantHeader)
	now = now.Add(2 * time.Minute)
	if rec := call(c, "PATCH", "Bearer "+grant, line); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "Fake" {
		t.Errorf("an expired grant = %d, WWW-Authenticate %q; want the auth's 401", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

// refuser is an auth whose 401 says Fake.
type refuser struct{ auth.Auth }

func (refuser) Unauthorized(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("WWW-Authenticate", "Fake")
	w.WriteHeader(401)
}

// TestConcurrentPatches pins all-or-nothing under contention: two PATCHes
// each carrying a spec and the variable leave one applied and one refused.
func TestConcurrentPatches(t *testing.T) {
	c, applied := mutableCache(t)
	body := "LIBTUNNEL_SPEC='" + envelope + "-2'\n" + v1.WWWAuthenticateEnv + "='" + authValue + "'"
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); codes[i] = call(c, "PATCH", "", body).Code }()
	}
	wg.Wait()
	slices.Sort(codes)
	if codes[0] != 200 || codes[1] != 429 || len(*applied) != 1 {
		t.Errorf("codes %v, applied %d; want one 200, one 429, one apply", codes, len(*applied))
	}
}

// TestASpecBeingAppliedRefusesAnother pins a spec PATCHed while the run is
// still applying the last one: taken off Spec but not yet saved (a respec
// creating it). It is refused with a 429 rather than answered 200 and then
// replaced by the save's echo; the save that settles the spec, WithSpec or
// WithSavedSpec, opens the way again. A PATCH without a spec still lands.
func TestASpecBeingAppliedRefusesAnother(t *testing.T) {
	c, applied := mutableCache(t)
	select {
	case <-c.Spec(): // the save's own echo
	default:
	}
	spec := func(n string) int {
		return call(c, "PATCH", "", "LIBTUNNEL_SPEC='"+envelope+"-"+n+"'").Code
	}
	if code := spec("2"); code != 200 {
		t.Fatalf("first spec PATCH = %d, want 200", code)
	}
	<-c.Spec() // the run takes it and starts a respec
	rec := call(c, "PATCH", "", "LIBTUNNEL_SPEC='"+envelope+"-3'")
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("a spec PATCH mid-respec = %d, Retry-After %q; want 429 with one", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := call(c, "PATCH", "", v1.WWWAuthenticateEnv+"='"+authValue+"'"); rec.Code != 200 || len(*applied) != 1 {
		t.Errorf("a password PATCH mid-respec = %d, applied %d; want 200, one", rec.Code, len(*applied))
	}
	c.Save(cache.WithSpec(envelope + "-2"))
	<-c.Spec() // the echo
	if code := spec("3"); code != 200 {
		t.Errorf("a spec PATCH after the respec saved = %d, want 200", code)
	}
	<-c.Spec() // taken as messages-only
	c.Save(cache.WithSavedSpec(envelope + "-3"))
	if code := spec("4"); code != 200 {
		t.Errorf("a spec PATCH after a messages-only save = %d, want 200", code)
	}
}

// TestInMemoryCache pins what --no-cache now runs on: a cache with nowhere
// to write still serves .env and takes a PATCH, for this run only.
func TestInMemoryCache(t *testing.T) {
	c := cache.New(cache.WithDir(""))
	o := run(t, "http://localhost:3000")
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithSecret([]byte("s")),
		cache.WithMutable(v1.WWWAuthenticateEnv, func(string) error { return nil }, func(string) {}))
	if rec := call(c, "PATCH", "", v1.WWWAuthenticateEnv+"='"+authValue+"'"); rec.Code != 200 {
		t.Errorf("in-memory PATCH = %d", rec.Code)
	}
	if v, _ := c.Mutable(v1.WWWAuthenticateEnv); v != authValue {
		t.Errorf("in-memory Mutable = %q, want what the PATCH set", v)
	}
	if rec := call(c, "GET", "", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), v1.WWWAuthenticateEnv+`='Basic pw="$pbkdf2-sha256$i=600000$…$…"'`) {
		t.Errorf("in-memory GET = %d %q, want the password redacted", rec.Code, rec.Body)
	}
}

// TestETag pins the read-then-write guard a provider's sync relies on: GET
// names the file, a PATCH naming another one is a 412 that applies nothing,
// so a sync that lost a race with a respec cannot send the old credential
// back.
func TestETag(t *testing.T) {
	c, applied := mutableCache(t)
	tag := call(c, "GET", "", "").Header().Get("ETag")
	if !strings.HasPrefix(tag, `"`) || !strings.HasSuffix(tag, `"`) || len(tag) < 10 {
		t.Fatalf("ETag = %q, want a quoted hash", tag)
	}
	line := v1.WWWAuthenticateEnv + "='" + authValue + "'"
	patchIf := func(ifMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PATCH", "/_tunneld/.env", strings.NewReader(line))
		req.Header.Set("If-Match", ifMatch)
		rec := httptest.NewRecorder()
		c.Handlers("/_tunneld/")["/_tunneld/.env"](rec, req)
		return rec
	}
	if rec := patchIf(`"not-the-file"`); rec.Code != 412 || len(*applied) != 0 {
		t.Errorf("stale If-Match = %d, applied %q; want 412, nothing", rec.Code, *applied)
	}
	if rec := patchIf(tag); rec.Code != 200 || len(*applied) != 1 {
		t.Errorf("fresh If-Match = %d, applied %d; want 200, one", rec.Code, len(*applied))
	}
	if next := call(c, "GET", "", "").Header().Get("ETag"); next == tag {
		t.Error("the ETag did not change with the file")
	}
	if rec := call(c, "PATCH", "", v1.WWWAuthenticateEnv+"="); rec.Code != 200 {
		t.Errorf("no If-Match = %d, want 200 as before", rec.Code)
	}
}

// TestIfMatchForms pins the If-Match forms a PATCH takes beside the bare tag
// GET answered: "*" (RFC 9110: the file exists), the tag in a list, and the
// tag come back weakened (W/), since a hop that compressed the response
// would weaken it and the tag is still this server's own name for the file.
func TestIfMatchForms(t *testing.T) {
	line := v1.WWWAuthenticateEnv + "='" + authValue + "'"
	for name, form := range map[string]func(tag string) string{
		"any":      func(string) string { return "*" },
		"listed":   func(tag string) string { return `"not-the-file", ` + tag },
		"weakened": func(tag string) string { return "W/" + tag },
	} {
		t.Run(name, func(t *testing.T) {
			c, applied := mutableCache(t)
			tag := call(c, "GET", "", "").Header().Get("ETag")
			req := httptest.NewRequest("PATCH", "/_tunneld/.env", strings.NewReader(line))
			req.Header.Set("If-Match", form(tag))
			if name == "listed" { // the list on two field lines, as RFC 9110 allows
				req.Header.Set("If-Match", `"not-the-file"`)
				req.Header.Add("If-Match", tag)
			}
			rec := httptest.NewRecorder()
			c.Handlers("/_tunneld/")["/_tunneld/.env"](rec, req)
			if rec.Code != 200 || len(*applied) != 1 {
				t.Errorf("If-Match %q = %d, applied %d; want 200, one", form(tag), rec.Code, len(*applied))
			}
		})
	}
}

// TestServedFileHidesThePassword pins what .env hands its reader: the
// password variable redacted, never its salt or hash, in a GET and in a
// PATCH's answer alike, while the file on disk keeps the hash so a restart
// is still protected. The ETag names what is served, so If-Match works on
// what a reader actually read. And no hop may transform it (a compressing
// edge would weaken the ETag).
func TestServedFileHidesThePassword(t *testing.T) {
	c, o, path := fixed(t, "http://localhost:3000")
	c.Save(cache.WithOrigins(o), cache.WithSpec(envelope), cache.WithSecret([]byte("s")),
		cache.WithMutable(v1.WWWAuthenticateEnv, func(string) error { return nil }, func(string) {}))
	<-c.Spec()
	line := v1.WWWAuthenticateEnv + "='" + authValue + "'"
	patch := call(c, "PATCH", "", line)
	if patch.Code != 200 || strings.Contains(patch.Body.String(), "UFtjhDQ2") {
		t.Errorf("PATCH answered %d with the hash: %q", patch.Code, patch.Body)
	}
	get := call(c, "GET", "", "")
	if strings.Contains(get.Body.String(), "UFtjhDQ2") || !strings.Contains(get.Body.String(), v1.WWWAuthenticateEnv+`='Basic pw="$pbkdf2-sha256$i=600000$…$…"'`) {
		t.Errorf("GET .env = %q, want the password redacted", get.Body)
	}
	// A value that does not parse as a challenge says only that it is set.
	if patch := call(c, "PATCH", "", v1.WWWAuthenticateEnv+"='Basic nope'"); patch.Code != 200 ||
		strings.Contains(patch.Body.String(), "nope") || !strings.Contains(patch.Body.String(), "(set)") {
		t.Errorf("PATCH of an unparsable value answered %d %q, want it shown as (set)", patch.Code, patch.Body)
	}
	call(c, "PATCH", "", line) // the password again, for what follows
	get = call(c, "GET", "", "")
	if cc := get.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") || !strings.Contains(cc, "no-transform") {
		t.Errorf("Cache-Control = %q, want no-store and no-transform", cc)
	}
	disk, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(disk), "UFtjhDQ2") {
		t.Errorf("the file on disk lost the hash (%v):\n%s", err, disk)
	}
	req := httptest.NewRequest("PATCH", "/_tunneld/.env", strings.NewReader(line))
	req.Header.Set("If-Match", get.Header().Get("ETag"))
	rec := httptest.NewRecorder()
	c.Handlers("/_tunneld/")["/_tunneld/.env"](rec, req)
	if rec.Code != 200 {
		t.Errorf("If-Match with the ETag of what GET served = %d, want 200", rec.Code)
	}
}

// TestGet pins Get: a line as the run's .env holds it, from the tracking the
// run handed over, never worked out again; "" for a line it does not hold,
// and from a cache that keeps nothing.
func TestGet(t *testing.T) {
	c := cache.New(cache.WithDir(""), cache.WithTracking(map[string]string{"HOSTNAME": "box", "PID": "42"}))
	if got := c.Get("HOSTNAME"); got != "box" {
		t.Errorf("Get(HOSTNAME) = %q, want box", got)
	}
	if got := c.Get("PID"); got != "42" {
		t.Errorf("Get(PID) = %q, want 42", got)
	}
	if got := c.Get("USERNAME"); got != "" {
		t.Errorf("Get(USERNAME) = %q, want none", got)
	}
	c.Save(cache.WithTracking(map[string]string{"HOSTNAME": "other"}))
	if got := c.Get("HOSTNAME"); got != "other" {
		t.Errorf("Get(HOSTNAME) after a save = %q, want what it saved", got)
	}
	if got := (cache.None{}).Get("HOSTNAME"); got != "" {
		t.Errorf("None.Get = %q, want none", got)
	}
}
