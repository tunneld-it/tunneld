package hooks

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunnel-pizza/tunneld/gen/tunneld/hooks/v1"
	"github.com/tunnel-pizza/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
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
	run    *fakeLifecycle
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
	s.h.Handle(t.Context(), s.run)
	return s
}

// serveBare is serve with no Lifecycle handed over: a run hook waits for
// one.
func serveBare(t *testing.T, opts ...Option) served {
	t.Helper()
	s := served{dir: t.TempDir(), logged: &lockedBuffer{}, run: &fakeLifecycle{}}
	s.h = New(append([]Option{WithDir(s.dir), WithRecordsTo(s.logged)}, opts...)...)
	addr, err := s.h.Serve(t.Context(), "127.0.0.1:0")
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

// fakeLifecycle stands in for the run: it counts its Runs, keeps the env
// the last was handed, says each on log when one is named, and answers err.
type fakeLifecycle struct {
	mu   sync.Mutex
	runs int
	env  map[string]string
	log  string
	err  error
}

func (f *fakeLifecycle) Run(_ context.Context, env map[string]string) error {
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

func (f *fakeLifecycle) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

// TestHandle pins where the run's Lifecycle goes: hooks never served start
// it at once, and so do hooks served where scripts aren't run; hooks served
// keep it for the provider's run hook, starting nothing.
func TestHandle(t *testing.T) {
	l := &fakeLifecycle{}
	New().Handle(t.Context(), l)
	if l.count() != 1 {
		t.Errorf("hooks never served ran it %d times, want once, at once", l.count())
	}
	l = &fakeLifecycle{}
	serveBare(t).h.Handle(t.Context(), l)
	want := 0
	if runtime.GOOS == "windows" {
		want = 1
	}
	if l.count() != want {
		t.Errorf("hooks served ran it %d times, want %d", l.count(), want)
	}
}
