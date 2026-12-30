// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package attach

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/logs"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// framed renders one multiplexed chunk the way a provider without a terminal
// sends it: an 8-byte header carrying the stream id in the first byte and the
// payload length in the last four, big-endian, then the payload. Written out
// here rather than borrowed so the test pins the format itself, which is the
// thing every provider has to agree on.
func framed(stream byte, payload string) []byte {
	header := make([]byte, 8)
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))
	return append(header, payload...)
}

// errReader ends a stream with a chosen error, which is the only way to reach
// CopyOutput's judgement about what counts as a failure.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// TestCopyOutput pins the wire format between a provider and this package —
// the agreement that lets docker and shell hand their streams to the same
// reader — and pins that the stream ending is not a failure, whichever way the
// transport underneath spells it.
func TestCopyOutput(t *testing.T) {
	t.Run("a terminal is one raw stream", func(t *testing.T) {
		var out, errw bytes.Buffer
		if err := CopyOutput(&out, &errw, strings.NewReader("hello"), true); err != nil {
			t.Fatalf("CopyOutput() = %v", err)
		}
		if got := out.String(); got != "hello" {
			t.Errorf("stdout = %q, want the bytes unchanged", got)
		}
		// ServeAttach does not even open the stderr channel for a TTY session,
		// so writing to it would be writing to nothing.
		if got := errw.String(); got != "" {
			t.Errorf("stderr = %q, want nothing — a terminal merged them at the source", got)
		}
	})

	t.Run("without a terminal the two are split", func(t *testing.T) {
		var out, errw bytes.Buffer
		stream := bytes.NewReader(slices.Concat(
			framed(1, "to stdout"),
			framed(2, "to stderr"),
			framed(1, ", and more"),
		))
		if err := CopyOutput(&out, &errw, stream, false); err != nil {
			t.Fatalf("CopyOutput() = %v", err)
		}
		if got, want := out.String(), "to stdout, and more"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
		if got, want := errw.String(), "to stderr"; got != want {
			t.Errorf("stderr = %q, want %q", got, want)
		}
	})

	// Every transport spells the end of an attach differently, and none of
	// them is worth reporting: the process exited, the visitor left, or the
	// tunnel came down.
	for _, tc := range []struct {
		name string
		err  error
		want bool // want the error back
	}{
		{"a socket that was closed", net.ErrClosed, false},
		{"a file that was closed", os.ErrClosed, false},
		{"a pseudo-terminal whose last writer went away", syscall.EIO, false},
		{"a context that was canceled", context.Canceled, false},
		{"something that actually failed", errors.New("disk on fire"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CopyOutput(io.Discard, io.Discard, errReader{tc.err}, true)
			if got := err != nil; got != tc.want {
				t.Errorf("CopyOutput() = %v, want an error: %v", err, tc.want)
			}
		})
	}
}

// testLogs is a stand-in for tunneld's own recent lines. One line, so a frame
// showing them draws something a test can find.
type testLogs struct {
	logs.Log // the rest, which a frame never asks of it
}

func (testLogs) Lines() []string { return []string{"a line tunneld wrote"} }

// fakeTarget stands in for a container. Every failure mode this package has to
// handle — no TTY, no stdin, a stream that ends — is a field here rather than a
// container somebody has to arrange, which is what makes them testable at all.
type fakeTarget struct {
	name string
	// origin is this target's origin spelled whole, "" meaning the container
	// spelling built from name — what most cases here are about.
	origin string
	// repeat is whether this target can be started again, which is what
	// decides whether the frame stands in front of Ctrl-C and Ctrl-D. False
	// is the container's answer and the default here.
	repeat bool
	tty    bool
	stdin  bool
	out    string      // written to stdout as soon as the attach begins
	seenIn chan string // what arrived on stdin
	seenSz chan remotecommand.TerminalSize
	done   chan struct{} // closed when AttachContainer returns
}

func newFakeTarget(name string, tty, stdin bool) *fakeTarget {
	return &fakeTarget{
		name:   name,
		tty:    tty,
		stdin:  stdin,
		seenIn: make(chan string, 4),
		seenSz: make(chan remotecommand.TerminalSize, 4),
		done:   make(chan struct{}),
	}
}

func (f *fakeTarget) Name() string { return f.name }

// End implements Ender as a no-op: the fake's run is whatever its test made
// it, and this is here so a repeatable fake is restartable the way a program
// is — the frame offers r on exactly that.
func (f *fakeTarget) End(context.Context) error { return nil }
func (f *fakeTarget) Origin() string {
	return cmp.Or(f.origin, string(v1.AttachScheme)+"://"+string(v1.DockerProvider)+"/"+f.name)
}
func (f *fakeTarget) Repeatable() bool { return f.repeat }
func (f *fakeTarget) TTY() bool        { return f.tty }
func (f *fakeTarget) Stdin() bool      { return f.stdin }
func (f *fakeTarget) Close() error     { return nil }

func (f *fakeTarget) AttachContainer(ctx context.Context, _, _, _ string, in io.Reader, out, _ io.WriteCloser, _ bool, resize <-chan remotecommand.TerminalSize) error {
	defer close(f.done)
	if f.out != "" {
		_, _ = io.WriteString(out, f.out)
	}
	go func() {
		for size := range resize {
			f.seenSz <- size
		}
	}()
	// Stdin on a goroutine rather than inline, because that is the shape a
	// real provider has: it copies both directions at once and ends on its
	// context, not on stdin running dry. Reading it inline would make this
	// fake pass the shutdown tests below for a reason no real Target shares.
	if in != nil {
		go func() {
			buf := make([]byte, 64)
			for {
				n, err := in.Read(buf)
				if n > 0 {
					f.seenIn <- string(buf[:n])
				}
				if err != nil {
					return
				}
			}
		}()
	}
	<-ctx.Done()
	return nil
}

// serveFake starts a Server on a fake target and tears it down with the test.
// testBanner is the build line a served terminal carries. A fixture rather
// than the real one, which changes with every build.
const testBanner = "tunneld test (libtunnel test, built test)"

func serveFake(t *testing.T, target Target) *Server {
	t.Helper()
	return serveFakeOn(t, t.Context(), target)
}

// serveFakeOn is serveFake on a context the caller holds the cancel for, which
// is how a test shuts the tunnel down rather than the test ending.
func serveFakeOn(t *testing.T, ctx context.Context, target Target) *Server {
	t.Helper()
	s, err := Serve(ctx, target, testBanner, testLogs{}, nil, newAsk(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// recorder is a Sink that keeps what it was told, so a test can assert on the
// order sequences arrived in.
type recorder struct {
	mu   sync.Mutex
	seqs []Sequence
}

func (r *recorder) Said(seq Sequence) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := Sequence{Kind: seq.Kind, Cmd: seq.Cmd, Set: seq.Set}
	cp.Raw = append([]byte(nil), seq.Raw...)
	cp.Data = append([]byte(nil), seq.Data...)
	r.seqs = append(r.seqs, cp)
}

func (r *recorder) commands() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]int, len(r.seqs))
	for i, s := range r.seqs {
		out[i] = s.Cmd
	}
	return out
}

// TestWithSinksStoresAndServeAccepts pins the plumbing this task adds, without
// asserting dispatch: a Sink installed with WithSinks is carried by the
// attacher, and Serve's new sinks parameter is accepted and passed through to a
// session that starts cleanly. What a sink is actually told is Task 3's to
// pin, once session.said exists to tell it.
func TestWithSinksStoresAndServeAccepts(t *testing.T) {
	b := New(WithSinks(&recorder{}, &recorder{}))
	if got := len(b.sinks); got != 2 {
		t.Fatalf("attacher carries %d sinks, want 2", got)
	}

	s, err := Serve(t.Context(), newFakeTarget("api", true, true), testBanner, testLogs{}, []Sink{&recorder{}}, newAsk(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
}

// TestWithSinksSeesWhatAnAppSays pins that a Sink installed with WithSinks is
// told every owned and observed sequence, in the order the target wrote them.
func TestWithSinksSeesWhatAnAppSays(t *testing.T) {
	rec := &recorder{}
	target := newFakeTarget("api", true, true)
	// A title, a mode, and a clipboard write — one of each shape.
	target.out = "\x1b]0;hi\a\x1b[?25l\x1b]52;c;aGk=\a"

	s, err := Serve(t.Context(), target, testBanner, testLogs{}, []Sink{rec}, newAsk(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := rec.commands(); len(got) >= 3 {
			want := []int{0, 25, 52}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("commands = %v, want %v", got, want)
				}
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("commands = %v, want [0 25 52]", rec.commands())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPage pins that the tunnel's own address answers with the terminal page
// and that nothing else on the origin answers at all. The origin exists to
// serve exactly two paths; anything else reaching it is a bug upstream, and a
// 404 says so instead of quietly returning the terminal page again.
func TestPage(t *testing.T) {
	s := serveFake(t, newFakeTarget("api", true, true))

	cases := []struct {
		name   string
		path   string
		status int
		want   string
	}{
		{"the root serves the terminal", "/", http.StatusOK, "@xterm/xterm@"},
		// The page is named by the terminal, not by the template: the frame
		// sets its window title once one is attached and the page raises it
		// to document.title. Until then there is nothing to say but this.
		{"the page is named until the terminal names it", "/", http.StatusOK, "<title>tunneld · attach</title>"},
		{"the page listens for the name", "/", http.StatusOK, "onTitleChange"},
		// A dead socket is reported over the terminal, not into it.
		{"the page can say the socket is gone", "/", http.StatusOK, `id="gone"`},
		{"and offers a way back", "/", http.StatusOK, "location.reload()"},
		{"after asking whether there is one", "/", http.StatusOK, "/alive"},
		// A page framing this one, such as tunneld.it's card, cannot see in.
		{"and tells the page framing it once there is none", "/", http.StatusOK, `window.parent.postMessage({ type: 'tunneld.ended' }, '*')`},
		// The hostname is the tunnel's only credential, and a Referer would
		// carry it to whatever a link names: tunneld.to, from the frame's
		// own build line, or anywhere a program's output points.
		{"the page sends no Referer", "/", http.StatusOK, `<meta name="referrer" content="no-referrer">`},
		{"and opens a link with no Referer and no opener", "/", http.StatusOK, `'noopener,noreferrer'`},
		// xterm sends Shift+Enter as a bare CR, the same as Enter; the page
		// sends ESC CR, which a program reads as a newline, not a submit.
		{"and sends Shift+Enter as a newline", "/", http.StatusOK, `send(STDIN, encoder.encode('\x1b\r'));`},
		// The tunnel's own address opens on Cmd or Ctrl+click only: a plain
		// click is the frame's, and a double one copies it. A panel's tile
		// links to the same host with its ↗ chip, which opens on any click.
		{"and opens its own address only on Cmd or Ctrl+click", "/", http.StatusOK, `if (!embedded && sameHost(uri) && !event.metaKey && !event.ctrlKey) return;`},
		{"anything else is not found", "/favicon.ico", http.StatusNotFound, ""},
		{"a nested path is not found", "/app/index.html", http.StatusNotFound, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Get(s.URL().String() + tc.path)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("GET %s = %d, want %d", tc.path, resp.StatusCode, tc.status)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if tc.want != "" && !strings.Contains(string(body), tc.want) {
				t.Errorf("GET %s body does not contain %q", tc.path, tc.want)
			}
		})
	}
}

// TestNothingIsWrittenIntoTheTerminal pins where the page is allowed to put
// its own words.
//
// The only thing the page may write to the terminal is what the container
// said. A framed terminal is on the alternate screen and the frame owns every
// cell of it, so a line the page writes lands on top of whatever the container
// had drawn and stays there — which is what "detached" used to do, straight
// through the middle of the frame. Anything the page has to say now goes over
// the top instead.
func TestNothingIsWrittenIntoTheTerminal(t *testing.T) {
	s := serveFake(t, newFakeTarget("api", true, true))

	resp, err := http.Get(s.URL().String() + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	// term.write(body) is the container's own output and is the one write
	// there should be; a literal argument is the page speaking.
	for _, literal := range []string{`term.write('`, `term.write("`, "term.write(`"} {
		if strings.Contains(string(body), literal) {
			t.Errorf("the page writes its own text into the terminal (%s)", literal)
		}
	}
}

// TestURLIsLoopback pins that the origin never leaves the machine. The page it
// serves is unauthenticated by design; the only thing keeping it off the local
// network is the address it binds.
func TestURLIsLoopback(t *testing.T) {
	s := serveFake(t, newFakeTarget("api", true, true))
	u := s.URL()
	if u.Scheme != "http" {
		t.Errorf("scheme = %q, want http", u.Scheme)
	}
	if !strings.HasPrefix(u.Host, "127.0.0.1:") {
		t.Errorf("host = %q, want a 127.0.0.1 port", u.Host)
	}
}

// dial opens a v4.channel.k8s.io socket to a Server and closes it with the
// test. The subprotocol is what selects binary channel framing; without it the
// server negotiates the base64 variant and every assertion below shifts.
func dial(t *testing.T, s *Server) *websocket.Conn {
	t.Helper()
	return dialPath(t, s, "/attach")
}

// dialPath is dial to a path of the caller's choosing: /attach/embedded is
// the same socket, dialed by a page a panel has framed.
func dialPath(t *testing.T, s *Server, path string) *websocket.Conn {
	t.Helper()
	d := websocket.Dialer{Subprotocols: []string{"v4.channel.k8s.io"}}
	c, resp, err := d.Dial("ws://"+s.URL().Host+path, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	if resp != nil {
		_ = resp.Body.Close()
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestCrossOriginHandshake pins the gate that keeps the socket from being the
// hole the loopback bind is assumed to have closed.
//
// A websocket handshake is not covered by the same-origin policy and the
// wsstream handshake never reads Origin, so without this any page in the
// operator's browser could dial ws://127.0.0.1:<port>/attach and hold the
// container's stdin. Dialed with the real handshake rather than a bare GET,
// since the whole question is what the upgrade does with the header.
//
// The absent-Origin row is as load-bearing as the refusal: no Origin means a
// non-browser client, and breaking curl buys nothing.
//
// The rows carrying a Host are the shape a request arrives in through the
// tunnel, where the page was served from the public hostname and cloudflared
// forwards the inbound Host rather than rewriting it to the origin's. It is
// also a panel's shape: a tile's document is served from that same
// hostname, so its socket's Origin is the same string again.
//
// The rows on /attach/embedded are the panel's tiles dialing their own path:
// the same socket, so the same gate.
func TestCrossOriginHandshake(t *testing.T) {
	cases := []struct {
		name string
		// path is what is dialed; "" is /attach.
		path string
		// host overrides the Host header; "" leaves the dialed 127.0.0.1:port.
		host string
		// origin is given the effective Host. "" sends no Origin at all.
		origin func(host string) string
		want   bool // whether the handshake should succeed
	}{
		{"a foreign origin is refused", "", "", func(string) string { return "https://evil.example" }, false},
		{"a foreign origin on loopback is refused", "", "", func(string) string { return "http://127.0.0.1:1" }, false},
		{"an unparsable origin is refused", "", "", func(string) string { return "://" }, false},
		{"the page's own origin is accepted", "", "", func(host string) string { return "http://" + host }, true},
		{"no origin at all is accepted", "", "", func(string) string { return "" }, true},
		{"the tunnel's public hostname is accepted", "", "demo.tunneld.to",
			func(host string) string { return "https://" + host }, true},
		{"a foreign origin through the tunnel is refused", "", "demo.tunneld.to",
			func(string) string { return "https://evil.example" }, false},
		{"a foreign origin on the embedded path is refused", "/attach/embedded", "",
			func(string) string { return "https://evil.example" }, false},
		{"the page's own origin on the embedded path is accepted", "/attach/embedded", "",
			func(host string) string { return "http://" + host }, true},
		{"the tunnel's public hostname on the embedded path is accepted", "/attach/embedded", "demo.tunneld.to",
			func(host string) string { return "https://" + host }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A Server per case, not one shared across the table: an accepted
			// handshake attaches, and a fake target that has been attached
			// twice is a fake with two goroutines closing one done channel.
			s := serveFake(t, newFakeTarget("api", true, true))

			header := http.Header{}
			host := s.URL().Host
			if tc.host != "" {
				header.Set("Host", tc.host)
				host = tc.host
			}
			if o := tc.origin(host); o != "" {
				header.Set("Origin", o)
			}
			path := tc.path
			if path == "" {
				path = "/attach"
			}
			d := websocket.Dialer{Subprotocols: []string{"v4.channel.k8s.io"}}
			c, resp, err := d.Dial("ws://"+s.URL().Host+path, header)
			if resp != nil {
				defer resp.Body.Close()
			}
			if c != nil {
				defer func() { _ = c.Close() }()
			}

			if tc.want {
				if err != nil {
					t.Fatalf("handshake = %v, want it to succeed", err)
				}
				return
			}
			if err == nil {
				t.Fatal("handshake succeeded, want it refused")
			}
			if resp == nil {
				t.Fatalf("handshake failed without a response: %v", err)
			}
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusForbidden)
			}
		})
	}
}

// readFrame reads one binary frame and splits it into channel and payload.
func readFrame(t *testing.T, c *websocket.Conn) (byte, []byte) {
	t.Helper()
	kind, data, err := c.ReadMessage()
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if kind != websocket.BinaryMessage {
		t.Fatalf("frame type = %d, want binary", kind)
	}
	if len(data) == 0 {
		t.Fatal("frame is empty, want at least a channel byte")
	}
	return data[0], data[1:]
}

// writeFrame sends one channel-prefixed binary frame.
// stdoutUntil reads stdout frames until what they have carried between them
// contains want.
//
// No single frame is the answer any more. A viewer's socket carries a frame
// drawn around the screen rather than the container's own bytes, so it opens
// with the renderer asking the terminal what it supports and then arrives in
// as many pieces as the renderer chose to write.
func stdoutUntil(t *testing.T, c *websocket.Conn, want string) {
	t.Helper()

	// Bounded here rather than left to the test binary's own timeout. What
	// this waits for is a frame that may never be written — a renderer that
	// has stopped drawing, or one stripping the escapes being looked for —
	// and an unbounded read turns either into a hung package and a stack
	// dump instead of a sentence saying what arrived.
	deadline := time.Now().Add(10 * time.Second)
	var seen strings.Builder
	for !strings.Contains(seen.String(), want) {
		if err := c.SetReadDeadline(deadline); err != nil {
			t.Fatalf("set a read deadline: %v", err)
		}
		kind, data, err := c.ReadMessage()
		if err != nil {
			t.Fatalf("never saw %q on stdout; got %q (%v)", want, seen.String(), err)
		}
		if kind == websocket.BinaryMessage && len(data) > 0 && data[0] == 1 {
			seen.Write(data[1:])
		}
	}
}

func writeFrame(t *testing.T, c *websocket.Conn, channel byte, payload string) {
	t.Helper()
	if err := c.WriteMessage(websocket.BinaryMessage, append([]byte{channel}, payload...)); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

// TestForwardsReachTheViewer pins that an OSC the emulator has no use for — a
// clipboard write — reaches a connected viewer's terminal on its stdout,
// unchanged, and that an OSC the session owns does not arrive raw.
func TestForwardsReachTheViewer(t *testing.T) {
	target := newFakeTarget("api", true, true)
	s := serveFake(t, target)
	c := dial(t, s)

	// Wait until the viewer is registered before the target speaks. The
	// library writes the established frame before ServeAttach calls join, so
	// draining that frame does not prove a viewer exists yet — and forward
	// correctly drops a sequence with no viewer to send it to.
	deadline := time.Now().Add(5 * time.Second)
	for s.session.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no viewer registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The target speaks after a viewer is attached: an owned title, then a
	// clipboard write to forward.
	go func() {
		w := &sink{s: s.session}
		_, _ = w.Write([]byte("\x1b]0;owned\a\x1b]52;c;aGk=\a"))
	}()

	// The clipboard sequence arrives on stdout, whole.
	stdoutUntil(t, c, "\x1b]52;c;aGk=\a")

	// And the owned title never appears raw on the wire.
	if seenRaw(t, c, "\x1b]0;owned\a") {
		t.Error("an owned OSC reached the viewer raw, want it withheld")
	}
}

// seenRaw drains whatever is immediately readable and reports whether want
// appeared. It sets a short deadline: nothing more is expected, so a timeout is
// the answer "no", not a failure.
func seenRaw(t *testing.T, c *websocket.Conn, want string) bool {
	t.Helper()
	deadline := time.Now().Add(500 * time.Millisecond)
	var seen strings.Builder
	for {
		if err := c.SetReadDeadline(deadline); err != nil {
			t.Fatalf("set a read deadline: %v", err)
		}
		kind, data, err := c.ReadMessage()
		if err != nil {
			return strings.Contains(seen.String(), want)
		}
		if kind == websocket.BinaryMessage && len(data) > 0 && data[0] == 1 {
			seen.Write(data[1:])
		}
		if strings.Contains(seen.String(), want) {
			return true
		}
	}
}

// TestEstablishedFrame pins the one-byte frame the server sends on connect.
// The page keys "the terminal is live" on it — it is the only signal that the
// attach actually began, since a healthy container may say nothing for hours.
func TestEstablishedFrame(t *testing.T) {
	s := serveFake(t, newFakeTarget("api", true, true))
	channel, payload := readFrame(t, dial(t, s))
	if channel != 1 {
		t.Errorf("established frame channel = %d, want 1 (stdout)", channel)
	}
	if len(payload) != 0 {
		t.Errorf("established frame payload = %q, want empty", payload)
	}
}

// TestStdout pins that what the target writes reaches the browser on the
// stdout channel, unaltered.
func TestStdout(t *testing.T) {
	target := newFakeTarget("api", true, true)
	target.out = "hello from pid 1\r\n"
	c := dial(t, serveFake(t, target))

	readFrame(t, c) // the established frame

	// What a viewer receives is the screen, not the bytes that produced it:
	// the session attached before this connection existed, so what the target
	// wrote is already on the screen and arrives drawn into a frame. It is
	// read across frames because the first of them are the renderer asking
	// the terminal what it supports, and a frame is written in pieces.
	stdoutUntil(t, c, "hello from pid 1")
}

// TestColourSurvivesTheFrame pins that the frame does not flatten the screen
// it is drawing.
//
// Everything a viewer sees is now re-rendered rather than passed through, and
// the renderer applies a colour profile on the way out. It has nothing to
// detect that profile from — the output is a websocket, not a terminal — so
// left to itself it answers NoTTY and strips every escape the container wrote:
// colour, bold, and the frame's own status line alike, for a screen that is
// entirely monochrome and looks like nothing worse than a dull app.
//
// Driven through the real socket because that is the only place it goes wrong.
// A frame's View returns the styled string either way; it is the renderer
// underneath that does or does not keep it.
func TestColourSurvivesTheFrame(t *testing.T) {
	target := newFakeTarget("api", true, true)
	target.out = "\x1b[31mred\x1b[0m\r\n"
	c := dial(t, serveFake(t, target))

	readFrame(t, c) // the established frame
	stdoutUntil(t, c, "\x1b[31mred")
}

// TestStdin pins that keystrokes reach the target.
func TestStdin(t *testing.T) {
	target := newFakeTarget("api", true, true)
	c := dial(t, serveFake(t, target))
	readFrame(t, c) // the established frame

	writeFrame(t, c, 0, "echo hi\n")

	// What reaches the target is no longer a copy of what the browser sent: the
	// frame decodes the keystrokes and hands them to the emulator, which
	// encodes what a terminal in the app's current modes would write. For
	// ordinary typing the two are the same bytes, which is the point — a frame
	// standing in the way must not change what the shell reads.
	// It arrives in as many pieces as the emulator's reader happened to hand
	// over — one byte or all of them, and neither is worth pinning — so what
	// is asserted is that the pieces reassemble to exactly what was typed.
	const want = "echo hi\n"
	var read strings.Builder
	for read.String() != want {
		select {
		case got := <-target.seenIn:
			read.WriteString(got)
			if !strings.HasPrefix(want, read.String()) {
				t.Fatalf("target read %q, want it building %q", read.String(), want)
			}
		case <-t.Context().Done():
			t.Fatalf("target saw %q, want %q", read.String(), want)
		}
	}
}

// TestResize pins the resize wire format. It is JSON on a channel of its own,
// read by a streaming decoder, so successive sizes need no framing — which is
// what lets the page use it as a heartbeat.
func TestResize(t *testing.T) {
	target := newFakeTarget("api", true, true)
	c := dial(t, serveFake(t, target))
	readFrame(t, c) // the established frame

	writeFrame(t, c, 4, `{"Width":100,"Height":40}`)
	writeFrame(t, c, 4, `{"Width":120,"Height":50}`)

	// The target is told the pane, not the window: the frame keeps
	// chromeHeight rows and chromeWidth columns for its border, and a
	// container sized to the whole window would draw its last row and column
	// underneath one.
	//
	// The session's settled window reaches the target too, and at no fixed
	// point: a frame has no terminal to measure, so it answers the renderer's
	// empty first report with whatever the session had settled on, and that
	// answer races the page's own first size. Skipped rather than ordered,
	// because which of them lands first is not a property worth pinning.
	settled := remotecommand.TerminalSize{Width: defaultCols - chromeWidth, Height: defaultRows - chromeHeight}
	want := []remotecommand.TerminalSize{
		{Width: 100 - chromeWidth, Height: 40 - chromeHeight},
		{Width: 120 - chromeWidth, Height: 50 - chromeHeight},
	}
	for _, w := range want {
		for {
			select {
			case got := <-target.seenSz:
				if got == settled {
					continue
				}
				if got != w {
					t.Errorf("size = %+v, want %+v", got, w)
				}
			case <-t.Context().Done():
				t.Fatalf("target never saw %+v", w)
			}
			break
		}
	}
}

// TestNoticeOnThePage pins where the notice lives: in the served HTML, as an
// element of its own, and nowhere at all for a container that has nothing
// wrong with it.
//
// The page is the right home because the notice is not something the container
// said. Written into the stream it would scroll away from the reader who needs
// it, and come back on every reconnect for the one who does not; rendered as
// chrome it simply stays true for as long as the tab is open. The absence case
// is as load-bearing as the others — a container started with -it must get no
// element and no gap, because a terminal that gives up a row to say nothing is
// worse than no notice at all.
//
// It is now also the sole pin for the notice text itself, since the switch
// that computes it lives inline in the closure and has no test of its own.
// TestAliveSaysWhatComingBackWouldDo pins the three outcomes, which is one
// more than the page can work out for itself.
//
// Reconnecting to a run still going is not the same as starting a program
// over, and calling both of them the same thing told somebody who had just
// detached from their shell that pressing the button would replace it.
func TestAliveSaysWhatComingBackWouldDo(t *testing.T) {
	ask := func(t *testing.T, s *Server) (int, string) {
		t.Helper()
		resp, err := http.Get(s.URL().String() + "/alive")
		if err != nil {
			t.Fatalf("GET /alive: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		return resp.StatusCode, string(body)
	}

	t.Run("a run still going is reconnected to", func(t *testing.T) {
		target := newRerunTarget(false)
		target.holdFrom = 1
		t.Cleanup(target.release)
		s := serveFake(t, target)
		target.awaitRun(t, 1)

		code, offer := ask(t, s)
		if code != http.StatusOK || offer != "reconnect" {
			t.Errorf("GET /alive = %d %q, want 200 %q — the terminal is still there", code, offer, "reconnect")
		}
	})

	t.Run("a program that ended is started over", func(t *testing.T) {
		target := newRerunTarget(true)
		t.Cleanup(target.release)
		s := serveFake(t, target)
		target.awaitOver(t, 1)
		awaitEnded(t, s)

		code, offer := ask(t, s)
		if code != http.StatusOK || offer != "restart" {
			t.Errorf("GET /alive = %d %q, want 200 %q — a new program on a clean screen", code, offer, "restart")
		}
	})

	t.Run("a container that ended offers nothing", func(t *testing.T) {
		target := newRerunTarget(false)
		t.Cleanup(target.release)
		s := serveFake(t, target)
		target.awaitOver(t, 1)
		awaitEnded(t, s)

		if code, offer := ask(t, s); code != http.StatusGone {
			t.Errorf("GET /alive = %d %q, want %d — there is nothing to come back to", code, offer, http.StatusGone)
		}
	})
}

// TestThePageNamesTheOrigin pins that a page which has lost its socket still
// says what it was showing. The frame names the origin in its top-left corner
// and the overlay covers that corner, so the name has to be said here too.
func TestThePageNamesTheOrigin(t *testing.T) {
	target := newFakeTarget("api", true, true)
	target.origin = string(v1.ExecScheme) + "://" + "/usr/bin/api"
	s := serveFake(t, target)

	resp, err := http.Get(s.URL().String() + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	if want := "exec:///usr/bin/api"; !strings.Contains(string(raw), want) {
		t.Errorf("page does not name the origin %q", want)
	}
}

func ptr[T any](v T) *T { return &v }

// noticing is a target that says its own notice, as attach.Noticer lets one.
type noticing struct {
	*fakeTarget
	notice string
}

func (n noticing) Notice() string { return n.notice }

func TestNoticeOnThePage(t *testing.T) {
	cases := []struct {
		name  string
		tty   bool
		stdin bool
		// told is a notice the target says for itself, when non-nil.
		told *string
		want string // "" means: no notice element at all
	}{
		{"a full terminal renders no notice", true, true, nil, ""},
		{"no tty", false, true, nil, "no TTY (started without -t) — no line editing, no resize"},
		{"no stdin", true, false, nil, "stdin closed (started without -i) — keystrokes go nowhere"},
		{"neither", false, false, nil, "no TTY and no stdin (started without -it) — output only"},
		// A Noticer's own words replace the docker flags, which it has none of;
		// and saying nothing is saying there is nothing to explain.
		{"a target's own notice", false, true, ptr("no terminal on this machine"), "no terminal on this machine"},
		{"a target with nothing to say", false, true, ptr(""), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var target Target = newFakeTarget("api", tc.tty, tc.stdin)
			if tc.told != nil {
				target = noticing{newFakeTarget("api", tc.tty, tc.stdin), *tc.told}
			}
			s := serveFake(t, target)
			resp, err := http.Get(s.URL().String() + "/")
			if err != nil {
				t.Fatalf("GET /: %v", err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			body := string(raw)

			// The class is what the absence case turns on: asserting the text
			// is missing would also pass if the element rendered empty, which
			// is the failure that costs a row and says nothing.
			if tc.want == "" {
				if strings.Contains(body, `class="degraded"`) {
					t.Errorf("page carries a notice element for a container that earns none")
				}
				return
			}
			if !strings.Contains(body, `class="degraded"`) {
				t.Errorf("page has no notice element")
			}
			if !strings.Contains(body, tc.want) {
				t.Errorf("page does not contain %q", tc.want)
			}
		})
	}
}

// TestSessionOutlivesAVisitor pins the other half of the shared session: a tab
// closing takes the viewer with it and nothing else.
//
// This is what a refresh is made of. The attach the container sees is opened
// once and never restarted, so from inside the container a page reload is not
// an event at all — no second attach, no replayed backlog, and with OpenStdin
// no re-attach for the app to notice. The next visitor is handed the screen
// instead, which is why the assertion is that they can still see what was
// written before they arrived.
//
// The viewer itself must still be reaped, or an abandoned tab costs a
// goroutine and a queue for the life of the run.
func TestSessionOutlivesAVisitor(t *testing.T) {
	ctx, shutdown := context.WithCancel(t.Context())
	defer shutdown()

	target := newFakeTarget("api", true, true)
	target.out = "hello from pid 1\r\n"
	s := serveFakeOn(t, ctx, target)

	first := dial(t, s)
	readFrame(t, first) // the established frame
	readFrame(t, first) // the screen
	_ = first.Close()

	select {
	case <-target.done:
		t.Fatal("closing a tab ended the shared attach, want it to outlive the viewer")
	case <-time.After(500 * time.Millisecond):
	}

	// The viewer is gone even though the session is not.
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.session.mu.Lock()
		n := len(s.session.viewers)
		s.session.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d viewers still registered after the tab closed", n)
		}
		time.Sleep(10 * time.Millisecond)
	}

	second := dial(t, s)
	readFrame(t, second) // the established frame
	stdoutUntil(t, second, "hello from pid 1")
}

// TestSessionEnds pins the two ways the shared attach is over, from the point
// of view of a Target that is only reading output — the state a quiet
// container leaves it in for hours at a time.
//
// Closing a tab is deliberately not one of them; TestSessionOutlivesAVisitor
// covers that. Both routes here are the run itself ending, and neither is
// something a Target can see for itself: the socket is hijacked, so shutting
// the HTTP server down does not touch it, and a Target's own Close only reaps
// what is idle. Asserted on a deadline rather than a bare receive, so a
// regression fails in five seconds instead of hanging the lane.
func TestSessionEnds(t *testing.T) {
	cases := []struct {
		name  string
		stdin bool
		end   func(s *Server, c *websocket.Conn, shutdown context.CancelFunc)
	}{
		{"the tunnel shuts down", true, func(_ *Server, _ *websocket.Conn, shutdown context.CancelFunc) { shutdown() }},
		// Close with nobody having cancelled anything, which is the shape of
		// the tunnel failing on its own: run's defer closes what it attached and
		// the context is still live. Neither close inside reaches a live
		// session — net/http leaves hijacked connections alone by design, and
		// a Target's Close only reaps what is idle — so Close has to end the
		// session itself or mean two different things on two paths.
		{"the server is closed with the context still live", true,
			func(s *Server, _ *websocket.Conn, _ context.CancelFunc) { _ = s.Close() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, shutdown := context.WithCancel(t.Context())
			defer shutdown()

			target := newFakeTarget("api", true, tc.stdin)
			s := serveFakeOn(t, ctx, target)
			c := dial(t, s)
			readFrame(t, c) // the established frame

			tc.end(s, c, shutdown)

			select {
			case <-target.done:
			case <-time.After(5 * time.Second):
				t.Fatal("AttachContainer never returned after the session ended")
			}
		})
	}
}

// stubTarget is a container that never says anything. Attach only needs a
// Target to stand a server on; what the stream does is tested elsewhere in
// this package.
type stubTarget struct {
	name   string
	origin string
	// closed is atomic: a server's Close runs from its context and from a
	// test's cleanup, both.
	closed atomic.Bool
}

func (s *stubTarget) Name() string   { return s.name }
func (s *stubTarget) Origin() string { return s.origin }
func (s *stubTarget) TTY() bool      { return true }
func (s *stubTarget) Stdin() bool    { return true }
func (s *stubTarget) Close() error   { s.closed.Store(true); return nil }
func (s *stubTarget) AttachContainer(ctx context.Context, _, _, _ string, _ io.Reader, _, _ io.WriteCloser, _ bool, _ <-chan remotecommand.TerminalSize) error {
	<-ctx.Done()
	return nil
}

// stubTargets stands in for the daemon: it records every reference it was
// asked for and answers with a stubTarget. failOn, when positive, makes that
// call fail instead — the unwinding case needs one success before one
// failure.
type stubTargets struct {
	// args is what each Open was handed to run its program with.
	args [][]string
	// verb and provider are the pair this stub answers, "" meaning the
	// attach://dockerd pair most cases here are about. provider is meaningful
	// when empty, so it takes a flag rather than a zero value: exec:// answers
	// the empty authority, which is this machine.
	verb     v1.Scheme
	provider v1.Provider
	local    bool
	asked    []string
	failOn   int
	opened   []*stubTarget
}

func (s *stubTargets) Scheme() v1.Scheme { return cmp.Or(s.verb, v1.AttachScheme) }

func (s *stubTargets) Provider() v1.Provider {
	if s.local {
		return ""
	}
	return cmp.Or(s.provider, v1.DockerProvider)
}

func (s *stubTargets) Open(_ context.Context, origin v1.Origin, _ *slog.Logger) (Target, error) {
	ref := origin.Ref
	s.asked = append(s.asked, ref)
	s.args = append(s.args, origin.Args)
	if s.failOn > 0 && len(s.asked) == s.failOn {
		return nil, errors.New("no such container")
	}
	target := &stubTarget{name: ref, origin: string(s.Scheme()) + "://" + string(s.Provider()) + "/" + ref}
	s.opened = append(s.opened, target)
	return target, nil
}

// exitTargets answers exec:// on this machine with programs that end, each
// with the status codes names for its reference, once the case closes its
// channel in end.
type exitTargets struct {
	codes map[string]int
	end   map[string]chan struct{}
}

func (e *exitTargets) Scheme() v1.Scheme     { return v1.ExecScheme }
func (e *exitTargets) Provider() v1.Provider { return "" }
func (e *exitTargets) Open(_ context.Context, origin v1.Origin, _ *slog.Logger) (Target, error) {
	ref := origin.Ref
	return &exitTarget{stubTarget: &stubTarget{name: ref}, code: e.codes[ref], end: e.end[ref]}, nil
}

// exitTarget is a program that runs until end closes, then exits with code.
type exitTarget struct {
	*stubTarget
	code int
	end  chan struct{}
}

func (e *exitTarget) Repeatable() bool { return true }
func (e *exitTarget) ExitCode() int    { return e.code }
func (e *exitTarget) AttachContainer(ctx context.Context, _, _, _ string, _ io.Reader, _, _ io.WriteCloser, _ bool, _ <-chan remotecommand.TerminalSize) error {
	select {
	case <-e.end:
	case <-ctx.Done():
	}
	return nil
}

// TestExitedWhenEveryProgramHas pins Attached.Exited: the programs an Attach
// starts are reported, with their statuses in origin order, once every one of
// them has ended, and not before. A container is not a program and is not
// waited for.
func TestExitedWhenEveryProgramHas(t *testing.T) {
	programs := &exitTargets{
		codes: map[string]int{"/bin/ok": 0, "/bin/fails": 3},
		end:   map[string]chan struct{}{"/bin/ok": make(chan struct{}), "/bin/fails": make(chan struct{})},
	}
	display := shown(t, "exec:///bin/ok", "attach://dockerd/db", "exec:///bin/fails")
	closer, err := New(WithTargets(programs, &stubTargets{}), WithHold()).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = closer.Close() }()
	closer.Start()

	close(programs.end["/bin/ok"])
	select {
	case codes := <-closer.Exited():
		t.Fatalf("Exited = %v with a program still running", codes)
	case <-time.After(100 * time.Millisecond):
	}
	close(programs.end["/bin/fails"])
	select {
	case codes := <-closer.Exited():
		if want := []int{0, 3}; !slices.Equal(codes, want) {
			t.Errorf("Exited = %v, want %v", codes, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Exited never reported the programs ending")
	}
}

// oneTarget is a provider that answers exec:// on this machine with target.
type oneTarget struct{ target Target }

func (o oneTarget) Scheme() v1.Scheme     { return v1.ExecScheme }
func (o oneTarget) Provider() v1.Provider { return "" }
func (o oneTarget) Open(context.Context, v1.Origin, *slog.Logger) (Target, error) {
	return o.target, nil
}

// exitingRerun is a rerunTarget whose program exits 0, the way next dev does
// when told to end.
type exitingRerun struct{ *rerunTarget }

func (exitingRerun) ExitCode() int { return 0 }

// TestARestartIsNotAnExit pins that ending a program to run it again is not
// the program ending: a dev server that exits 0 when told to end must not end
// the run on a restart. Its own exit afterwards still is.
func TestARestartIsNotAnExit(t *testing.T) {
	target := newRerunTarget(true)
	target.holdFrom = 1
	t.Cleanup(target.release)
	display := shown(t, "exec:///usr/bin/prog")
	closer, err := New(WithTargets(oneTarget{exitingRerun{target}}), WithHold()).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = closer.Close() }()
	closer.Start()
	<-target.ran

	closer.(sole).origins[0].srv.session.restart()
	<-target.ran
	select {
	case codes := <-closer.Exited():
		t.Fatalf("Exited = %v for a restart", codes)
	case <-time.After(100 * time.Millisecond):
	}

	target.letOneGo()
	select {
	case codes := <-closer.Exited():
		if want := []int{0}; !slices.Equal(codes, want) {
			t.Errorf("Exited = %v, want %v", codes, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Exited never reported the program ending on its own")
	}
}

// TestAttachPicksTheProviderByScheme pins the dispatch: each provider answers
// one verb://provider pair, the attacher chooses on that alone, and an origin no
// pair claims never silently becomes an address the tunnel tries to dial.
//
// The two providers are also asked for their references differently, which is
// the authority doing its work: a named provider is handed the reference
// without the separator that belongs to the URL, and the empty authority — this
// machine — is handed the path whole, because there it is a filesystem path.
func TestAttachPicksTheProviderByScheme(t *testing.T) {
	containers := &stubTargets{}
	programs := &stubTargets{verb: v1.ExecScheme, local: true}
	display := shown(t, "http://localhost:3000", "attach://dockerd/api", "exec:///usr/bin/htop")

	closer, err := New(WithTargets(containers, programs)).
		Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = closer.Close() }()

	if want := []string{"api"}; !slices.Equal(containers.asked, want) {
		t.Errorf("the container provider was asked for %v, want %v", containers.asked, want)
	}
	if want := []string{"/usr/bin/htop"}; !slices.Equal(programs.asked, want) {
		t.Errorf("the program provider was asked for %v, want %v", programs.asked, want)
	}
	// The http origin passes through as itself; the other two were replaced by
	// the loopback servers standing in for them, at their own indexes.
	if got := dialable(display)[0].String(); got != "http://localhost:3000" {
		t.Errorf("origin 0 = %q, want the address untouched", got)
	}
	for _, at := range []int{1, 2} {
		if got := dialable(display)[at].Hostname(); got != "127.0.0.1" {
			t.Errorf("origin %d = %q, want a loopback server", at, dialable(display)[at])
		}
	}
}

// TestAttachRefusesAnUnservedScheme pins that a scheme no provider answers is an
// error rather than an origin: dialing "exec:///usr/bin/htop" as an address would create
// a public hostname in front of nothing at all.
func TestAttachRefusesAnUnservedScheme(t *testing.T) {
	display := shown(t, "exec:///usr/bin/htop")

	_, err := New(WithTargets(&stubTargets{})).
		Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("Attach with no provider for the scheme succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "exec://") {
		t.Errorf("error %q does not name the origin", err)
	}
}

// rerunTarget is a program that exits the moment it has said its piece, which
// is the case a program origin has to survive: `tunneld ls` is over before
// anybody opens the page.
type rerunTarget struct {
	mu     sync.Mutex
	runs   int
	repeat bool
	ran    chan int                        // each run announces its number
	over   chan int                        // and again when it has returned
	sized  chan remotecommand.TerminalSize // and every size it is given
	// holdFrom is the first run that stays open rather than exiting the moment
	// it has said its piece, so a test can ask a live run what it was told.
	// Zero holds none, which is the program-that-exits this fake is mostly
	// here to be.
	//
	// A held run returns when it receives a token, one run per token, so a
	// test can end one and keep the next — which is the sequence a restart
	// actually has. Closing lets every held run go at once.
	holdFrom int
	hold     chan struct{}
	letGo    sync.Once
}

func newRerunTarget(repeat bool) *rerunTarget {
	return &rerunTarget{
		repeat: repeat,
		ran:    make(chan int, 8),
		over:   make(chan int, 8),
		sized:  make(chan remotecommand.TerminalSize, 8),
		hold:   make(chan struct{}),
	}
}

// letOneGo ends the run currently being held, and only that one.
func (r *rerunTarget) letOneGo() { r.hold <- struct{}{} }

// release lets every held run return. Idempotent, because a test releases when
// it is ready and again on the way out.
func (r *rerunTarget) release() { r.letGo.Do(func() { close(r.hold) }) }

func (r *rerunTarget) Name() string     { return "prog" }
func (r *rerunTarget) Origin() string   { return string(v1.ExecScheme) + "://" + "/usr/bin/prog" }
func (r *rerunTarget) TTY() bool        { return true }
func (r *rerunTarget) Stdin() bool      { return true }
func (r *rerunTarget) Close() error     { return nil }
func (r *rerunTarget) Repeatable() bool { return r.repeat }

// End implements Ender: the held run is let go, the way a real program leaves
// when told to. A run that is not being held has already returned, and there
// is nothing to end.
func (r *rerunTarget) End(ctx context.Context) error {
	select {
	case r.hold <- struct{}{}:
	case <-ctx.Done():
	}
	return nil
}

func (r *rerunTarget) AttachContainer(ctx context.Context, _, _, _ string, _ io.Reader, out, _ io.WriteCloser, _ bool, resize <-chan remotecommand.TerminalSize) error {
	r.mu.Lock()
	r.runs++
	n := r.runs
	r.mu.Unlock()
	defer func() { r.over <- n }()

	// Sizes only while attached, which is the contract a provider that shares
	// a channel with the runs after it has to keep.
	attached, done := context.WithCancel(ctx)
	defer done()
	go func() {
		for {
			select {
			case size, ok := <-resize:
				if !ok {
					return
				}
				r.sized <- size
			case <-attached.Done():
				return
			}
		}
	}()

	_, _ = fmt.Fprintf(out, "run %d\r\n", n)
	r.ran <- n

	// Held open only from the run a test wants to interrogate: an earlier one
	// has to end, or there would be nothing for a viewer to restart.
	if r.holdFrom > 0 && n >= r.holdFrom {
		<-r.hold
	}
	return nil
}

// awaitOver waits for a run to have returned. Distinct from awaitRun, which
// fires while the run is still going: a viewer arriving before the previous
// run has actually ended finds a session that is still running and asks for
// nothing, which is a race a test must not depend on losing.
// awaitEnded waits for the session to have noticed that its run is over,
// which is a different moment from the target having returned. The target
// says "over" from a defer as Attach returns; the session closes done from a
// defer of its own, in the goroutine that called Attach, after that. A test
// that asks the session anything about the run's end has to wait for the
// second, or it asks in the goroutine switch between them — a window a fast
// machine never shows and a race-detector build on a shared runner does.
func awaitEnded(t *testing.T, s *Server) {
	t.Helper()
	select {
	case <-s.session.ended():
	case <-time.After(5 * time.Second):
		t.Fatal("the session never noticed the run ending")
	}
}

func (r *rerunTarget) awaitOver(t *testing.T, want int) {
	t.Helper()
	for {
		select {
		case n := <-r.over:
			if n == want {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d never ended", want)
		}
	}
}

// awaitSize waits for a run to be told a particular size, ignoring the ones
// before it — a run is told the session's default the moment it starts, and
// what a test is usually waiting for is the one a viewer settled on.
func (r *rerunTarget) awaitSize(t *testing.T, want remotecommand.TerminalSize) {
	t.Helper()
	var seen []remotecommand.TerminalSize
	for {
		select {
		case size := <-r.sized:
			if size == want {
				return
			}
			seen = append(seen, size)
		case <-time.After(5 * time.Second):
			t.Fatalf("never told %v; was told %v", want, seen)
		}
	}
}

// awaitRun waits for a particular run to have started, so a test asserts on
// something that has happened rather than on a sleep.
func (r *rerunTarget) awaitRun(t *testing.T, want int) {
	t.Helper()
	for {
		select {
		case n := <-r.ran:
			if n == want {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d never started", want)
		}
	}
}

// TestAHeldProgramWaitsForStart pins WithHold: a program an Attach starts does
// not run until Start, so it can start knowing the tunnel's origin, and Start
// runs it once however often it is called.
func TestAHeldProgramWaitsForStart(t *testing.T) {
	target := newRerunTarget(true)
	t.Cleanup(target.release)
	s, err := serve(t.Context(), target, testBanner, testLogs{}, nil, newAsk(), true, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	select {
	case n := <-target.ran:
		t.Fatalf("run %d started before Start", n)
	case <-time.After(100 * time.Millisecond):
	}
	s.Start()
	s.Start()
	select {
	case <-target.ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the program never started")
	}
	select {
	case n := <-target.ran:
		t.Fatalf("run %d started: Start ran the program twice", n)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestAViewerStartsARepeatableTargetAgain pins the answer to a program origin
// outliving its program.
//
// The run ends on its own — the program exited — which drops every viewer
// there was, so the person who opens the page afterwards is the only one left
// to ask for another. What they get is a new run and a clean screen: this is a
// second program, and a screen still carrying the first one's output would
// claim a state the target was never in.
func TestAViewerStartsARepeatableTargetAgain(t *testing.T) {
	target := newRerunTarget(true)
	t.Cleanup(target.release)
	s := serveFake(t, target)
	target.awaitOver(t, 1)
	awaitEnded(t, s)

	dial(t, s)
	target.awaitRun(t, 2)

	// The screen belongs to the run that drew it.
	screen := s.session.em.Render()
	if strings.Contains(screen, "run 1") {
		t.Errorf("screen = %q, want the first run's output gone", screen)
	}
}

// TestAViewerDoesNotStartAnUnrepeatableTargetAgain pins the other half. A
// container that has stopped is gone: attaching again would find nothing, so
// the frozen final screen is the honest thing to serve.
func TestAViewerDoesNotStartAnUnrepeatableTargetAgain(t *testing.T) {
	target := newRerunTarget(false)
	t.Cleanup(target.release)
	s := serveFake(t, target)
	target.awaitRun(t, 1)
	target.awaitOver(t, 1)
	awaitEnded(t, s)

	dial(t, s)

	select {
	case n := <-target.ran:
		t.Fatalf("run %d started; a target that says it is not repeatable must not be", n)
	case <-time.After(time.Second):
	}
}

// TestEveryRunIsToldItsSize pins what a restarted program needs before it can
// draw anything at all.
//
// A run starts at whatever size its target made — for a pty, nothing — and the
// window only speaks when it changes. The viewer who asks for a later run is
// the same size the session already settled on, so nothing would tell that run
// how big it is, and a full-screen program with no room draws an empty screen.
// That is what this looked like from the outside: a program plainly running,
// and a blank page.
func TestEveryRunIsToldItsSize(t *testing.T) {
	target := newRerunTarget(true)
	target.holdFrom = 2 // held while a viewer settles the session on a size
	t.Cleanup(target.release)
	s := serveFake(t, target)
	target.awaitRun(t, 1)
	target.awaitOver(t, 1)
	awaitEnded(t, s)

	// A viewer, whose window settles the session on a size of its own.
	settled := remotecommand.TerminalSize{Width: 100 - chromeWidth, Height: 40 - chromeHeight}
	c := dial(t, s)
	target.awaitRun(t, 2)
	readFrame(t, c) // the established frame, before the socket carries anything else
	writeFrame(t, c, 4, `{"Width":100,"Height":40}`)
	target.awaitSize(t, settled)

	// That run ends, which drops the viewer with it.
	target.letOneGo()
	target.awaitOver(t, 2)
	awaitEnded(t, s)

	// The next viewer never reports a size at all — and even if it did, it
	// would be the one the session is already on, which the window has nothing
	// to say about. The run it starts still has to be told.
	dial(t, s)
	target.awaitRun(t, 3)
	target.awaitSize(t, settled)
}

// TestShowIsOfferedOnlyForOneOrigin pins how a caller finds out whether a run
// can be put on a console: by asking the closer, not by counting origins
// itself.
//
// Carrying Show is the answer. With several origins a console has no way to
// say which it is watching and no room to watch them at once — that is what
// the public hostname, its routing parameter and the panel are for — so the
// method is not there to call. That counts every origin, not only the served
// ones: a shell beside a dev server is one served origin among two, and the
// run's face is the panel with both tiles, so the console gets the report.
func TestShowIsOfferedOnlyForOneOrigin(t *testing.T) {
	for _, tc := range []struct {
		name    string
		display []string
		want    bool
	}{
		{"one container is a console's to show", []string{"attach://dockerd/api"}, true},
		{"two is nobody's", []string{"attach://dockerd/api", "attach://dockerd/db"}, false},
		{"a served origin beside a proxied one is two", []string{"attach://dockerd/api", "http://localhost:3000"}, false},
		{"nothing served is nothing to show", []string{"http://localhost:3000"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targets := &stubTargets{}
			display := shown(t, tc.display...)

			closer, err := New(WithTargets(targets)).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatalf("Attach: %v", err)
			}
			defer func() { _ = closer.Close() }()

			_, got := closer.(interface {
				Show(context.Context, io.Reader, io.Writer) error
			})
			if got != tc.want {
				t.Errorf("closer offers Show = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDoneReachesTheAttacher pins the path from a viewer's keystroke to the
// thing that can act on it. The frame asks its Server, the Server says so on
// Done, and the closer Attach handed back is where the command is listening —
// which is the only reason a key inside a browser tab can end a process.
//
// Synchronously: the channel is closed before endRun returns, not relayed by
// a goroutine that may not have run yet. The console checks Done the moment
// the frame gives the terminal back, and a relay would have it print the
// Ctrl+C line onto a prompt the run is about to leave.
func TestDoneReachesTheAttacher(t *testing.T) {
	targets := &stubTargets{}
	display := shown(t, "http://localhost:3000", "attach://dockerd/api", "attach://dockerd/db")

	closer, err := New(WithTargets(targets)).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = closer.Close() }()

	// No assertion: Attached carries Done, because every attached list can say
	// when a viewer asked the run to end. Only Show is conditional.
	asked := closer.Done()

	select {
	case <-asked:
		t.Fatal("asked to quit before anybody asked")
	default:
	}

	// The second origin's viewer asks. One channel for all of them, because
	// what they are asking for is the process.
	servers := closer.(*attached)
	servers.origins[1].srv.session.endRun()

	select {
	case <-asked:
	default:
		t.Error("a viewer asked and the closer had not said so by the time the ask returned")
	}
}

// shown is what an operator asked for, in the type Attach takes: the origins as
// they were typed, before any of them is stood up behind a loopback address.
func shown(t *testing.T, raw ...string) *origins.OriginsImpl {
	t.Helper()
	return origins.New(origins.WithOrigins(mustOrigins(t, raw...)...))
}

// mustOrigins parses raw as origins, failing the test on the first one that
// is not a URL.
func mustOrigins(t *testing.T, raw ...string) []v1.Origin {
	t.Helper()
	got := make([]v1.Origin, 0, len(raw))
	for _, s := range raw {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", s, err)
		}
		got = append(got, origins.NewOrigin(u))
	}
	return got
}

// TestAttachKeepsOrder pins the invariant the whole feature rests on: the
// addresses dialed are the same length and the same order as what the
// operator typed, so index n still means origin n everywhere downstream — ?<id>
// routing, the reported addresses, the reported map.
func TestAttachKeepsOrder(t *testing.T) {
	targets := &stubTargets{}
	display := shown(t, "http://localhost:3000", "attach://dockerd/api", "http://localhost:4000", "attach://dockerd/db")

	closer, err := New(WithTargets(targets)).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer closer.Close()

	if got := len(dialable(display)); got != display.Len() {
		t.Fatalf("dialable() has %d entries, want %d", got, display.Len())
	}
	if got := dialable(display)[0].String(); got != "http://localhost:3000" {
		t.Errorf("dialable()[0] = %q, want the http origin unchanged", got)
	}
	if got := dialable(display)[2].String(); got != "http://localhost:4000" {
		t.Errorf("dialable()[2] = %q, want the http origin unchanged", got)
	}
	for _, i := range []int{1, 3} {
		if !strings.HasPrefix(dialable(display)[i].Host, "127.0.0.1:") {
			t.Errorf("dialable()[%d] = %q, want a loopback origin", i, dialable(display)[i])
		}
	}
	if want := []string{"api", "db"}; !slices.Equal(targets.asked, want) {
		t.Errorf("opened %q, want %q", targets.asked, want)
	}
}

// TestAttachKeepsWhatEachOriginIs pins that serving an origin changes only
// the address it is dialed at: a token's scope is held against the origin's
// scheme, and a container served on a loopback http address is still
// tunnel:attach, never tunnel:http.
func TestAttachKeepsWhatEachOriginIs(t *testing.T) {
	display := shown(t, "http://localhost:3000", "attach://dockerd/api")
	before := display.All()

	closer, err := New(WithTargets(&stubTargets{})).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer closer.Close()

	for i, want := range before {
		got := display.At(i)
		if got.Index != want.Index || got.Scheme != want.Scheme || got.Provider != want.Provider || got.Ref != want.Ref || got.URL().String() != want.URL().String() {
			t.Errorf("origin %d = %d %s %q %q %q, want %d %s %q %q %q", i,
				got.Index, got.Scheme, got.Provider, got.Ref, got.URL(),
				want.Index, want.Scheme, want.Provider, want.Ref, want.URL())
		}
	}
	if got := dialable(display)[1]; !strings.HasPrefix(got.Host, "127.0.0.1:") {
		t.Errorf("dialable()[1] = %q, want the loopback address it is served at", got)
	}
}

// TestAnnounceReachesTheRightTerminal pins the other half of that invariant.
//
// A container is attached before the tunnel exists, so where it answers from
// outside is not known until later, and the only thing connecting a server to
// its address is the place its origin had in the list. Announce is handed the
// addresses in that order, and hands each server the one at its own index —
// give origin 3's address to origin 1 and every framed terminal names a URL
// that reaches a different container.
func TestAnnounceReachesTheRightTerminal(t *testing.T) {
	targets := &stubTargets{}
	display := shown(t, "http://localhost:3000", "attach://dockerd/api", "http://localhost:4000", "attach://dockerd/db")

	closer, err := New(WithTargets(targets)).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer closer.Close()

	announcer, ok := closer.(interface{ Announce(public []string) })
	if !ok {
		t.Fatalf("Attach returned %T, want something the root can announce to", closer)
	}

	// One address per origin, in the order the operator typed them.
	announcer.Announce([]string{
		"https://example.test/?0",
		"https://example.test/?1",
		"https://example.test/?2",
		"https://example.test/?3",
	})

	servers, ok := closer.(*attached)
	if !ok {
		t.Fatalf("closer is %T, want the attached list", closer)
	}
	if len(servers.origins) != 2 {
		t.Fatalf("attached %d servers, want the two containers", len(servers.origins))
	}
	for _, o := range servers.origins {
		want := fmt.Sprintf("https://example.test/?%d", o.at)
		if got := o.srv.session.announced(); got != want {
			t.Errorf("the server at index %d was told %q, want %q", o.at, got, want)
		}
	}

	// And a caller with fewer addresses than origins leaves them unset rather
	// than reaching for one that is not there.
	short := &attached{origins: []attachedOrigin{{at: 9, srv: servers.origins[0].srv}}}
	short.Announce([]string{"https://example.test/?0"})
	if got := servers.origins[0].srv.session.announced(); got == "https://example.test/?0" {
		t.Error("an index past the addresses given took the first one, want it left alone")
	}
}

// TestAttachedAdd pins a container added while the run lasts: opened by the
// provider its scheme names, served on loopback, and only then in the run's
// origins at the next index with that address; a terminal there, told its
// public address, and closed with the rest. A scheme nobody answers, and a
// target that will not open, add nothing.
func TestAttachedAdd(t *testing.T) {
	targets := &stubTargets{}
	list := shown(t, "http://localhost:3000")
	servers, err := New(WithTargets(targets)).Attach(t.Context(), list, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer servers.Close()

	web := mustOrigins(t, "attach://dockerd/web")[0]
	added, err := servers.Add(web)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if added.Index != 1 || !added.Added || list.Len() != 2 || !slices.Equal(targets.asked, []string{"web"}) {
		t.Fatalf("Add = %+v, origins %d, opened %q; want web at index 1, added, opened once", added, list.Len(), targets.asked)
	}
	if at := dialable(list)[1]; at.Scheme != "http" || !strings.HasPrefix(at.Host, "127.0.0.1:") {
		t.Errorf("origin 1 is dialed at %v, want its loopback server", at)
	}
	if _, ok := servers.Terminal(1); !ok {
		t.Error("no terminal at the added index")
	}
	servers.Announce([]string{"https://example.test/?0", "https://example.test/?1"})
	if got := servers.(*attached).origins[0].srv.session.announced(); got != "https://example.test/?1" {
		t.Errorf("the added server was told %q, want its ?1", got)
	}

	if _, err := servers.Add(mustOrigins(t, "attach://podman/web")[0]); err == nil || list.Len() != 2 {
		t.Errorf("Add with no provider = %v, %d origins; want an error and nothing added", err, list.Len())
	}
	targets.failOn = 2
	if _, err := servers.Add(mustOrigins(t, "attach://dockerd/gone")[0]); err == nil || list.Len() != 2 {
		t.Errorf("Add of a target that will not open = %v, %d origins; want an error and nothing added", err, list.Len())
	}

	// Removed, the added origin's server closes its target, and its terminal
	// is gone; an origin it never served is nothing to remove.
	if err := servers.Remove(added); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if !targets.opened[0].closed.Load() {
		t.Error("Remove left the added target open")
	}
	if _, ok := servers.Terminal(added.Index); ok {
		t.Error("a terminal at the removed origin's index")
	}
	if err := servers.Remove(list.At(0)); err != nil {
		t.Errorf("Remove of an origin it does not serve = %v, want nothing", err)
	}
}

// TestAttachWithoutContainers pins that a command with no attach:// URL starts
// nothing at all — the feature is inert until somebody asks for it.
func TestAttachWithoutContainers(t *testing.T) {
	targets := &stubTargets{}
	display := shown(t, "http://localhost:3000", "http://localhost:4000")

	closer, err := New(WithTargets(targets)).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer closer.Close()

	if len(targets.asked) != 0 {
		t.Errorf("opened %q, want nothing", targets.asked)
	}
	for i, u := range dialable(display) {
		if u.String() != display.At(i).URL().String() {
			t.Errorf("dialable()[%d] = %q, want the original origin", i, u)
		}
	}
}

// TestAttachUnwindsOnFailure pins that a later container failing does not
// leave an earlier one's server listening, or its address on the origins. The
// command is about to return an error and exit; a leaked goroutine holding a
// port would outlive it in an embedding program.
func TestAttachUnwindsOnFailure(t *testing.T) {
	targets := &stubTargets{failOn: 2}
	display := shown(t, "attach://dockerd/api", "attach://dockerd/missing")

	if _, err := New(WithTargets(targets)).Attach(t.Context(), display, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("Attach succeeded, want an error")
	}
	if len(targets.opened) != 1 {
		t.Fatalf("opened %d targets, want 1", len(targets.opened))
	}
	if !targets.opened[0].closed.Load() {
		t.Error("the first container's target was left open")
	}
	if got := dialable(display)[0].String(); got != "attach://dockerd/api" {
		t.Errorf("dialable()[0] = %q after a failed Attach, want the origin, not a closed server", got)
	}
}

// TestAttachHasRoomForASecondVerb pins that the shape leaves room for a second
// way into the same provider without touching the parser or the attacher.
//
// exec://dockerd/api is the future row #101 names: the same daemon as
// attach://dockerd/api, asked for a different thing. Nothing answers it in a
// real build, so what this registers is a stub — and the point is that
// registering one is the whole of the work. If a later change narrows the
// parser to the pairs that exist today, this fails.
func TestAttachHasRoomForASecondVerb(t *testing.T) {
	execInto := &stubTargets{verb: v1.ExecScheme, provider: v1.DockerProvider}
	display := shown(t, "exec://dockerd/api")

	closer, err := New(WithTargets(execInto)).
		Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = closer.Close() }()

	if want := []string{"api"}; !slices.Equal(execInto.asked, want) {
		t.Errorf("the provider was asked for %v, want %v", execInto.asked, want)
	}
	if d := dialable(display); len(d) != 1 || d[0].Scheme != "http" || display.At(0).Scheme != v1.ExecScheme {
		t.Errorf("dialable() = %v, want the loopback server standing in for the exec origin", d)
	}
	if got := execInto.opened[0].Origin(); got != "exec://dockerd/api" {
		t.Errorf("the target's origin = %q, want it spelled back whole", got)
	}
}

// TestAttachWithoutTargets pins that an attach:// origin met with no Targets
// configured fails with a message naming the missing dependency, rather than
// panicking on a nil interface.
func TestAttachWithoutTargets(t *testing.T) {
	display := shown(t, "attach://dockerd/api")

	_, err := New().Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("Attach succeeded, want an error")
	}
	if want := "attach: nothing answers attach://dockerd, only "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestAttachHandsAProgramItsArguments pins the seam the words after a program on
// the command line cross: they ride the origin's query, and the attacher hands
// them to the provider in the order written. A container provider is handed
// none, because nothing after a container's name is its.
func TestAttachHandsAProgramItsArguments(t *testing.T) {
	programs := &stubTargets{verb: v1.ExecScheme, local: true}
	display := shown(t, "exec:///usr/bin/claude?arg=--resume&arg=--model&arg=opus")

	closer, err := New(WithTargets(programs)).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer closer.Close()

	if want := []string{"--resume", "--model", "opus"}; len(programs.args) != 1 || !slices.Equal(programs.args[0], want) {
		t.Errorf("the program was opened with %q, want %q", programs.args, want)
	}
}

// TestRestartRunsTheProgramAgainAndKeepsTheViewers pins ^K q r's contract: the
// running program is ended and started over, and a viewer watching through
// the socket is still there for the second run — where a run ending on its
// own drops every viewer, this end is not theirs. The first run's exit is
// what restart waits for, and the second run's first output is what reaches
// the socket that was never closed.
func TestRestartRunsTheProgramAgainAndKeepsTheViewers(t *testing.T) {
	target := newRerunTarget(true)
	target.holdFrom = 1
	t.Cleanup(target.release)
	s := serveFake(t, target)
	target.awaitRun(t, 1)

	c := dial(t, s)
	stdoutUntil(t, c, "run 1")

	s.session.restart()
	target.awaitOver(t, 1)
	target.awaitRun(t, 2)

	// Same socket, second run: the restart's end of run 1 dropped nobody. The
	// renderer diffs, so the repaint is the one changed digit rather than the
	// words; what is pinned is that the socket still delivers and the session
	// still counts the viewer, where a run ending on its own hangs up on all.
	if _, _, err := c.ReadMessage(); err != nil {
		t.Fatalf("the socket ended across the restart: %v", err)
	}
	if got := s.session.count(); got != 1 {
		t.Errorf("viewers after restart = %d, want 1", got)
	}
	if screen := strings.TrimSpace(s.session.em.String()); !strings.Contains(screen, "run 2") || strings.Contains(screen, "run 1") {
		t.Errorf("screen after restart = %q, want run 2 on a screen cleared of run 1", screen)
	}
}

// TestRestartIsNothingForAContainer pins the negative: a target that cannot
// be started again is not ended either, and a second restart while one is in
// flight is nothing to do.
func TestRestartIsNothingForAContainer(t *testing.T) {
	target := newFakeTarget("api", true, true) // not repeatable
	s := serveFake(t, target)
	if s.session.restartable() {
		t.Fatal("a container reports restartable")
	}
	done := make(chan struct{})
	go func() { s.session.restart(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("restart on a container did not return at once")
	}
	select {
	case <-s.session.ended():
		t.Error("restart ended a container's run")
	default:
	}
}

// dialable is where each of list's origins is dialed, in order.
func dialable(list v1.Origins) []*url.URL {
	all := list.All()
	out := make([]*url.URL, len(all))
	for i, o := range all {
		out[i] = list.Dial(o)
	}
	return out
}

// TestAgentShell pins AgentShell: a program served on loopback outside the
// run's origins, its session never a Terminal(i), served once, the one every
// later AgentShell answers, and started by Start; a nil one answering no
// terminal; and a viewer at
// /attach/watch is read-only: what it types reaches nothing, while what a
// viewer at /attach types, and the agent's own line, reach the program.
func TestAgentShell(t *testing.T) {
	target := newFakeTarget("sh", true, true)
	display := shown(t)
	attached, err := New(WithTargets(oneTarget{target}), WithHold()).Attach(t.Context(), display, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = attached.Close() }()
	shell := mustOrigins(t, "exec:///bin/sh")[0]
	if _, err := attached.AgentShell(mustOrigins(t, "http://localhost:3000")[0]); err == nil {
		t.Error("an address served as the agent shell, want it refused")
	}
	agentShell, err := attached.AgentShell(shell)
	if err != nil {
		t.Fatalf("AgentShell: %v", err)
	}
	term, err := agentShell.Terminal()
	if err != nil {
		t.Fatalf("Terminal: %v", err)
	}
	at, err := agentShell.At()
	if err != nil {
		t.Fatalf("At: %v", err)
	}
	// Served once: a second asks for the same, whatever it names.
	again, err := attached.AgentShell(mustOrigins(t, "exec:///bin/bash")[0])
	if err != nil {
		t.Fatalf("a second AgentShell: %v", err)
	}
	if t2, _ := again.Terminal(); t2 != term {
		t.Error("a second AgentShell answered another terminal, want the one served")
	}
	var none *AgentShell
	if _, err := none.Terminal(); err == nil {
		t.Error("a run without an agent shell answered a terminal, want an error")
	}
	if _, ok := attached.Terminal(0); ok || display.Len() != 0 {
		t.Errorf("the agent shell is origin 0 of %d, want no origin", display.Len())
	}
	attached.Start()

	dialed := func(path string) *websocket.Conn {
		t.Helper()
		d := websocket.Dialer{Subprotocols: []string{"v4.channel.k8s.io"}}
		c, resp, err := d.Dial("ws://"+at.Host+path, nil)
		if err != nil {
			t.Fatalf("dial %s: %v", path, err)
		}
		_ = resp.Body.Close()
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	session := term.(*session)
	viewers := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); session.count() < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d viewers, want %d", session.count(), n)
			}
		}
	}
	reached := func(want string) {
		t.Helper()
		select {
		case got := <-target.seenIn:
			if got != want {
				t.Errorf("the program read %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("the program never read %q", want)
		}
	}

	watcher := dialed("/attach/watch")
	viewers(1)
	writeFrame(t, watcher, 0, "w")
	select {
	case got := <-target.seenIn:
		t.Errorf("a watcher's key reached the program as %q, want nothing", got)
	case <-time.After(300 * time.Millisecond):
	}

	viewer := dialed("/attach")
	viewers(2)
	writeFrame(t, viewer, 0, "v")
	reached("v")

	if _, err := term.Send("agent", Input{Text: "a"}); err != nil {
		t.Fatal(err)
	}
	reached("a")
}

// TestAgentShellPrograms pins which program an agent shell runs, as Program
// names it too: zsh, bash, sh, ksh or dash as named; any other, sh in its place; and with no sh on this
// machine, no agent shell at all.
func TestAgentShellPrograms(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on $PATH")
	}
	for name, tc := range map[string]struct {
		program, path, want string
	}{
		"zsh as named":    {"/bin/zsh", os.Getenv("PATH"), "/bin/zsh"},
		"bash as named":   {"/usr/local/bin/bash", os.Getenv("PATH"), "/usr/local/bin/bash"},
		"fish runs sh":    {"/usr/bin/fish", os.Getenv("PATH"), sh},
		"no sh, no shell": {"/usr/bin/fish", "", ""},
		"dash as named":   {"/bin/dash", os.Getenv("PATH"), "/bin/dash"},
		"mksh runs sh":    {"/bin/mksh", os.Getenv("PATH"), sh},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			programs := &stubTargets{verb: v1.ExecScheme, local: true}
			attached, err := New(WithTargets(programs)).Attach(t.Context(), shown(t), slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = attached.Close() }()
			agentShell, err := attached.AgentShell(mustOrigins(t, "exec://"+tc.program)[0])
			switch {
			case tc.want == "" && err == nil:
				t.Errorf("served %q, want no agent shell", programs.asked)
			case tc.want != "" && (err != nil || len(programs.asked) != 1 || programs.asked[0] != tc.want):
				t.Errorf("served %q, %v; want %s", programs.asked, err, tc.want)
			case tc.want != "":
				// Program names what it runs, sh when sh stands in.
				if program, err := agentShell.Program(); err != nil || program != tc.want {
					t.Errorf("Program() = %q, %v; want %s", program, err, tc.want)
				}
			}
		})
	}
}
