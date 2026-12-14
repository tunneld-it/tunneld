package attach

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"
	"github.com/tunnel-pizza/tunneld/v1alpha1/motd"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"
)

// size is the shorthand a table row reads better with.
func size(w, h uint16) remotecommand.TerminalSize {
	return remotecommand.TerminalSize{Width: w, Height: h}
}

// TestPaneLinesReproduceTheScreen is the whole of why the session keeps an
// emulator, pinned without a network, a container or a browser.
//
// A viewer that arrives late used to be handed the bytes the target had
// written and left to replay them into an empty terminal. That reproduces the
// characters, and it can even look right, but it does not reproduce the state
// the app is drawing against — above all where the cursor is. The app's next
// redraw is measured from where it believes the cursor to be, so it lands at
// the wrong origin and paints over what is already there.
//
// A frame draws the emulator instead of replaying it, so the property worth
// pinning is that what it draws is the screen: a terminal fed only paneLines
// is indistinguishable, cell for cell, from the one that watched the whole
// stream, and paneCursor says where the app believes it is. A render that
// drops an attribute or loses the cursor fails here rather than in somebody's
// tab.
func TestPaneLinesReproduceTheScreen(t *testing.T) {
	const cols, rows = 40, 10

	for _, tc := range []struct {
		name   string
		stream string
	}{
		{"plain text", "hello\r\nworld"},
		{"styled text", "\x1b[1;31mred bold\x1b[0m and plain"},
		{"the cursor left somewhere else", "abc\r\ndef\x1b[H"},
		{"a screen cleared and redrawn", "junk everywhere\x1b[2J\x1b[Hfresh"},
		{"more lines than fit", strings.Repeat("a line of output\r\n", rows*3)},
		{"an app on the alternate screen", "\x1b[?1049h\x1b[Hfull screen app\x1b[5;5H"},
		{"colours and attributes together", "\x1b[4;32mgreen underline\x1b[0m\r\n\x1b[7mreverse\x1b[0m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The terminal that watched it happen.
			live := vt.NewSafeEmulator(cols, rows)
			if _, err := live.WriteString(tc.stream); err != nil {
				t.Fatalf("write to the live emulator: %v", err)
			}

			// A terminal that saw only what a frame draws, the way a viewer
			// joining late does. The alternate screen is entered first
			// because the frame is on one and the cells are compared
			// against the buffer the app is actually using.
			restored := vt.NewSafeEmulator(cols, rows)
			if _, err := restored.WriteString("\x1b[?1049h\x1b[H"); err != nil {
				t.Fatalf("enter the alternate screen: %v", err)
			}
			// Joined rather than terminated: a newline after the last line
			// scrolls the screen a row, which is the whole screen wrong by
			// one and exactly what a frame must not do.
			s := &session{em: live}
			drawn := strings.Join(s.paneLines(rows), "\x1b[0m\r\n")
			if _, err := restored.WriteString(drawn); err != nil {
				t.Fatalf("write the pane: %v", err)
			}

			for y := range rows {
				for x := range cols {
					want, got := live.CellAt(x, y), restored.CellAt(x, y)
					if want == nil || got == nil {
						if want != got {
							t.Fatalf("cell (%d,%d): live %v, restored %v", x, y, want, got)
						}
						continue
					}
					if !want.Equal(got) {
						t.Fatalf("cell (%d,%d) = %q %v, want %q %v",
							x, y, got.Content, got.Style, want.Content, want.Style)
					}
				}
			}
			// The cursor is placed by the frame rather than by the bytes, so
			// what is pinned here is that the session still knows where it
			// belongs: a frame reads this and hands it to the renderer.
			if want, got := live.CursorPosition(), s.paneCursor(); want != got {
				t.Errorf("paneCursor at %v, want %v — the next redraw would land at the wrong origin", got, want)
			}
		})
	}
}

// TestNegotiateTakesTheSmallestWindow pins the rule the pty is sized by.
//
// One pty, any number of windows. Anything wider or taller than the smallest
// of them is drawn wrapped or clipped in that window, which looks exactly like
// the corruption this package exists to avoid; a window larger than the pty
// merely has unused margin. So the smallest wins, and it is recomputed when a
// viewer leaves, because the one that left may have been the smallest.
//
// What comes back is the pane and not the window: the frame keeps chromeHeight
// rows and chromeWidth columns for its border, and a container told it had the
// whole window would draw its last row and column underneath one.
func TestNegotiateTakesTheSmallestWindow(t *testing.T) {
	s := &session{
		em:      vt.NewSafeEmulator(defaultCols, defaultRows),
		out:     newOutput(1 << 10),
		viewers: map[*viewer]struct{}{},
		size:    size(defaultCols, defaultRows),
	}

	wide := &viewer{wake: make(chan struct{}, 1), size: size(200, 60)}
	narrow := &viewer{wake: make(chan struct{}, 1), size: size(80, 24)}

	s.viewers[wide] = struct{}{}
	if got, want := s.negotiate(), size(200-chromeWidth, 60-chromeHeight); got != want {
		t.Errorf("one viewer settled on %v, want its own window less the chrome %v", got, want)
	}

	s.viewers[narrow] = struct{}{}
	if got, want := s.negotiate(), size(80-chromeWidth, 24-chromeHeight); got != want {
		t.Errorf("two viewers settled on %v, want the smaller %v", got, want)
	}
	if w, h := s.em.Width(), s.em.Height(); w != 80-chromeWidth || h != 24-chromeHeight {
		t.Errorf("emulator is %dx%d, want it resized with the pty to %dx%d",
			w, h, 80-chromeWidth, 24-chromeHeight)
	}

	delete(s.viewers, narrow)
	if got, want := s.negotiate(), size(200-chromeWidth, 60-chromeHeight); got != want {
		t.Errorf("after the smaller left, settled on %v, want %v", got, want)
	}

	// A viewer that has not said how big it is yet must not drag the pty to
	// nothing; it is ignored until it does.
	silent := &viewer{wake: make(chan struct{}, 1)}
	s.viewers[silent] = struct{}{}
	if got := s.negotiate(); got != (size(0, 0)) {
		t.Errorf("a viewer with no size changed the pty to %v, want no change", got)
	}
}

// TestNegotiateResizesForALateBanner pins the banner that arrives after the
// session sized itself. The messages come with the create request, after the session
// has started, so a viewer of exactly the size the session began at still
// has to shrink the pane by their rows — or the screen is drawn taller than
// the box it sits in.
func TestNegotiateResizesForALateBanner(t *testing.T) {
	s := &session{
		em:      vt.NewSafeEmulator(80-chromeWidth, 24-chromeHeight),
		out:     newOutput(1 << 10),
		viewers: map[*viewer]struct{}{},
		size:    size(80, 24),
	}
	s.motd = testMotd{"WARNING public", "NOTE"}

	s.viewers[&viewer{wake: make(chan struct{}, 1), size: size(80, 24)}] = struct{}{}
	if got, want := s.negotiate(), size(80-chromeWidth, 24-chromeHeight-2); got != want {
		t.Errorf("an unchanged window under a new banner settled on %v, want %v", got, want)
	}
	if w, h := s.em.Width(), s.em.Height(); w != 80-chromeWidth || h != 24-chromeHeight-2 {
		t.Errorf("emulator is %dx%d, want %dx%d", w, h, 80-chromeWidth, 24-chromeHeight-2)
	}
}

// TestPaneOfLeavesRoomForTheBanner pins the chrome a banner adds: one row per
// message off the pane, the one-row floor kept when the window has no room.
func TestPaneOfLeavesRoomForTheBanner(t *testing.T) {
	for _, tc := range []struct {
		window       remotecommand.TerminalSize
		banner       int
		wantW, wantH uint16
	}{
		{remotecommand.TerminalSize{Width: 80, Height: 24}, 0, 78, 22},
		{remotecommand.TerminalSize{Width: 80, Height: 24}, 2, 78, 20},
		{remotecommand.TerminalSize{Width: 80, Height: 3}, 2, 78, 1},
		{remotecommand.TerminalSize{Width: 2, Height: 24}, 1, 1, 21},
	} {
		got := paneOf(tc.window, tc.banner)
		if got.Width != tc.wantW || got.Height != tc.wantH {
			t.Errorf("paneOf(%v, %d) = %dx%d, want %dx%d", tc.window, tc.banner, got.Width, got.Height, tc.wantW, tc.wantH)
		}
	}
}

// TestClipboardReplyReachesTheContainerOnlyWhenAsked pins the guard: a reply to
// an outstanding OSC 52 query is written to the container's stdin, and an
// unsolicited one — the danger of forwarding the query at all — is dropped.
func TestClipboardReplyReachesTheContainer(t *testing.T) {
	target := newFakeTarget("api", true, true)
	s := serveFake(t, target)
	sess := s.session

	// No query outstanding: a reply is dropped.
	sess.clipboard('c', "unsolicited")
	select {
	case got := <-target.seenIn:
		t.Fatalf("stdin got %q with no query outstanding, want nothing", got)
	case <-time.After(200 * time.Millisecond):
	}

	// A query marks one outstanding; the reply is written, base64-encoded on
	// the wire.
	sess.said(Sequence{Kind: OSC, Cmd: 52, Data: []byte("c;?"), Raw: []byte("\x1b]52;c;?\a")})
	sess.clipboard('c', "hi")
	select {
	case got := <-target.seenIn:
		if got != "\x1b]52;c;aGk=\a" {
			t.Errorf("stdin = %q, want the base64 reply", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no reply reached stdin after a query")
	}

	// The query is spent: a second reply is dropped.
	sess.clipboard('c', "again")
	select {
	case got := <-target.seenIn:
		t.Fatalf("stdin got %q after the query was answered, want nothing", got)
	case <-time.After(200 * time.Millisecond):
	}

	// A reply after the grace is dropped even with a query outstanding.
	sess.clipboardGrace = time.Nanosecond
	sess.said(Sequence{Kind: OSC, Cmd: 52, Data: []byte("c;?"), Raw: []byte("\x1b]52;c;?\a")})
	time.Sleep(time.Millisecond)
	sess.clipboard('c', "late")
	select {
	case got := <-target.seenIn:
		t.Fatalf("stdin got %q after the grace, want nothing", got)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestTitleFollowsTheShell pins that the frame can say what the container is
// doing, which the container is the only one who knows.
//
// A prompt framework — Oh My Zsh, and most others — sets the terminal's titles
// from preexec and resets them from precmd, so the stream carries the running
// command while one runs and the prompt's own idea of itself when none does.
// It is the same thing a terminal emulator reads to name its tab. It arrives
// as an ordinary escape in the container's output, so the emulator was already
// parsing it and dropping it on the floor.
func TestTitleFollowsTheShell(t *testing.T) {
	target := newFakeTarget("api", true, true)
	// Exactly what a zsh with Oh My Zsh writes when `sleep 2` is run: the
	// window title, then the tab title.
	// Exactly what a zsh with Oh My Zsh writes when `sleep 2` is run: the
	// window title carrying the whole command line, then the tab title
	// carrying its name. Both are sent, and the frame wants the second — so
	// the window title being the wrong one is half of what this pins.
	target.out = "\x1b]2;sleep 2\a\x1b]1;sleep\a"
	s := serveFake(t, target)

	// Both are kept, and they are not the same thing: the title is the whole
	// command line, the subtitle its name.
	deadline := time.Now().Add(5 * time.Second)
	for {
		title, subtitle := s.session.titles()
		if title == "sleep 2" && subtitle == "sleep" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("title = %q, subtitle = %q, want %q and %q", title, subtitle, "sleep 2", "sleep")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestATitleArrivesWhole pins the fix for #93/#66: a title whose bytes include
// 0x9C — ✳ is E2 9C B3 — is delivered whole, and nothing of it lands on the
// screen. The old parser cut it at 0x9C, so the callback saw \xe2 and the rest
// was printed into the container's own screen.
func TestATitleArrivesWhole(t *testing.T) {
	target := newFakeTarget("api", true, true)
	// A drawn row, then the title an app sets over the top of it.
	target.out = "row one\r\n\x1b]0;✳ Claude Code\a"
	s := serveFake(t, target)

	deadline := time.Now().Add(5 * time.Second)
	for {
		title, subtitle := s.session.titles()
		if title == "✳ Claude Code" && subtitle == "✳ Claude Code" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("title = %q, subtitle = %q, want both %q", title, subtitle, "✳ Claude Code")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// #66: the second row is not " Claude Code". The screen carries the drawn
	// row and nothing the title left behind.
	lines := s.session.paneLines(2)
	if len(lines) > 1 && strings.Contains(lines[1], "Claude Code") {
		t.Errorf("row 1 = %q, want the title's residue absent from the screen", lines[1])
	}
}

// TestTitleIsEmptyUntilTheShellSays pins the other half. Most shells set no
// title at all, and a frame must have nothing to show rather than something
// invented.
func TestTitleIsEmptyUntilTheShellSays(t *testing.T) {
	target := newFakeTarget("api", true, true)
	target.out = "a shell that says nothing about itself\r\n"
	s := serveFake(t, target)

	// Long enough for the output above to have been through the emulator.
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(s.session.em.Render(), "says nothing") {
		if time.Now().After(deadline) {
			t.Fatal("the output never reached the screen")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if title, subtitle := s.session.titles(); title != "" || subtitle != "" {
		t.Errorf("titles = %q / %q, want nothing said", title, subtitle)
	}
}

// paneLines is the screen as rows of text, clipped to rows: what a test reads
// back to compare against the emulator's own idea of the screen. Rendered
// rather than replayed, so it asks the emulator every time instead of keeping
// a copy a missed write would make wrong. Test-only since the frame stopped
// reading lines back and started drawing cells.
func (s *session) paneLines(rows int) []string {
	if rows <= 0 {
		return nil
	}
	lines := strings.Split(s.em.Render(), "\n")
	if len(lines) > rows {
		lines = lines[:rows]
	}
	return lines
}

// TestAFrameCopiesTheScreenWhileTheStreamResetsIt pins the lock a frame's
// copy of the screen holds. The emulator's own lock covers a cell lookup and
// releases before the pointer it returned is read; a frame copying cells while
// the stream clears the screen for a second run read freed rows — a data race
// the race lane caught on main (#163). The two run at once here, and the race
// detector is the assertion: without screen held across the copy, this fails
// under -race.
func TestAFrameCopiesTheScreenWhileTheStreamResetsIt(t *testing.T) {
	s := &session{em: vt.NewSafeEmulator(40, 8)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 200 {
			s.screen.Lock()
			_, _ = s.em.Write([]byte("\x1bcrun " + strconv.Itoa(i) + "\r\n"))
			s.em.ClearScrollback()
			s.screen.Unlock()
		}
	}()
	buf := uv.NewScreenBuffer(40, 8)
	for range 200 {
		s.drawPane(buf, buf.Bounds())
		s.drawHistory(buf, buf.Bounds(), 0)
	}
	<-done
}

// TestAFrameCopiesTheScreenWhileTheScannerWrites pins the other writer: plain
// text goes to the emulator through the scanner, not through the session's
// own locked writes, and the race lane caught a frame copying cells while a
// run of text landed. The scanner's screen is the emulator behind the lock,
// so the two cannot overlap; under -race this fails without that.
func TestAFrameCopiesTheScreenWhileTheScannerWrites(t *testing.T) {
	s := &session{em: vt.NewSafeEmulator(40, 8)}
	scan := newScanner(lockedScreen{s}, func(Sequence) {})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 300 {
			_, _ = scan.Write([]byte("line " + strconv.Itoa(i) + " of plain text\r\n"))
		}
	}()
	buf := uv.NewScreenBuffer(40, 8)
	for range 300 {
		s.drawPane(buf, buf.Bounds())
	}
	<-done
}

// TestLeavingRestoresTheConsoleBeforeTheRunEnds pins the order in which a
// console viewer leaves: the terminal first, the run second.
//
// The frame's program runs under the run's context. A frame that ended the
// run from inside Update cancelled its own context and was killed mid-render:
// the process was on its way out before Bubble Tea had left the alt screen or
// turned the mouse off, and the prompt came back drawn inside the frame with
// wheel reports landing on it as text. So the frame only records the ask, and
// the session ends the run once Run has returned — by which point the restore
// sequences are already on the wire. The quit hook here reads the output at
// the moment it is called, and fails if the alt screen is still on.
func TestLeavingRestoresTheConsoleBeforeTheRunEnds(t *testing.T) {
	h := newFrameHarness(t)

	var out lockedBuffer
	asked := make(chan string, 1)
	h.s.quit = func() { asked <- out.String() }

	in, keys := io.Pipe()
	t.Cleanup(func() { _ = keys.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	left := make(chan error, 1)
	go func() { left <- h.s.viewLocally(ctx, in, &out) }()

	// ^K q q: the command key, the quit menu, then the one that ends the
	// run. Bubble Tea reads keys as soon as the program is up, whatever the
	// size negotiation is still waiting on, so nothing has to settle first.
	if _, err := keys.Write([]byte{0x0b, 'q', 'q'}); err != nil {
		t.Fatalf("typing: %v", err)
	}

	select {
	case err := <-left:
		if err != nil {
			t.Fatalf("viewLocally: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the console viewer did not leave on ^K q q")
	}
	select {
	case seen := <-asked:
		if !strings.Contains(seen, "\x1b[?1049l") {
			t.Errorf("the run was asked to end with the alt screen still on; output so far:\n%q", seen)
		}
		if !strings.Contains(seen, "\x1b[?1002l") {
			t.Errorf("the run was asked to end with the mouse still reporting; output so far:\n%q", seen)
		}
	default:
		t.Fatal("^K q q on the console did not ask the run to end")
	}
}

// lockedBuffer is a bytes.Buffer two goroutines may use: the renderer writes
// it, and the quit hook reads it back from another.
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

// changingMotd is a banner that can change under a session, as the real motd
// does when a messages-only spec arrives.
type changingMotd struct {
	motd.Motd // the rest, which a frame never asks of it
	rows      []string
	changed   chan struct{}
}

func (m *changingMotd) Lines(int) []string       { return m.rows }
func (m *changingMotd) Changed() <-chan struct{} { return m.changed }

// TestMotdChangeResizesThePane pins the live banner: a change that alters
// the banner's height renegotiates the pane (shrinking or growing it) and
// wakes every viewer; one that keeps the height only wakes them.
func TestMotdChangeResizesThePane(t *testing.T) {
	m := &changingMotd{rows: []string{"WARNING public"}, changed: make(chan struct{})}
	s := &session{
		em:      vt.NewSafeEmulator(80-chromeWidth, 24-chromeHeight-1),
		out:     newOutput(1 << 10),
		viewers: map[*viewer]struct{}{},
		size:    size(80, 24),
		motd:    m,
		resize:  make(chan remotecommand.TerminalSize, 1),
	}
	v := &viewer{wake: make(chan struct{}, 1), size: size(80, 24)}
	s.viewers[v] = struct{}{}

	m.rows = nil // Public → Password: the warning goes
	s.motdChanged()
	if h := s.em.Height(); h != 24-chromeHeight {
		t.Errorf("pane height = %d after the banner went, want %d", h, 24-chromeHeight)
	}
	select {
	case got := <-s.resize:
		if got != size(80-chromeWidth, 24-chromeHeight) {
			t.Errorf("target resized to %v", got)
		}
	default:
		t.Error("the target was not told the new size")
	}
	select {
	case <-v.wake:
	default:
		t.Error("the viewer was not woken")
	}

	s.motdChanged() // same height again: a wake, no resize
	select {
	case got := <-s.resize:
		t.Errorf("an unchanged banner resized the target to %v", got)
	default:
	}
	select {
	case <-v.wake:
	default:
		t.Error("an unchanged banner did not wake the viewer")
	}
}

// swappingMotd closes and replaces its channel on each change, as the real
// motd does, may be changed from another goroutine, and says when it is read.
type swappingMotd struct {
	motd.Motd // the rest, which a frame never asks of it
	mu        sync.Mutex
	rows      []string
	changed   chan struct{}
	asked     chan struct{} // a Changed call
	read      chan struct{} // a Lines call
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (m *swappingMotd) Lines(int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	signal(m.read)
	return m.rows
}

func (m *swappingMotd) Changed() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	signal(m.asked)
	return m.changed
}

func (m *swappingMotd) learn(rows []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = rows
	close(m.changed)
	m.changed = make(chan struct{})
}

// TestFollowMotdSeesAChangeDuringTheLast pins followMotd against a change
// that lands while the previous one is still being applied: the banner
// changes again after the first change's height was read and before the
// target took it, and the pane must still end at the second change's height.
func TestFollowMotdSeesAChangeDuringTheLast(t *testing.T) {
	m := &swappingMotd{
		rows:    []string{"WARNING public"},
		changed: make(chan struct{}),
		asked:   make(chan struct{}, 1),
		read:    make(chan struct{}, 1),
	}
	s := &session{
		em:      vt.NewSafeEmulator(80-chromeWidth, 24-chromeHeight-1),
		out:     newOutput(1 << 10),
		viewers: map[*viewer]struct{}{},
		size:    size(80, 24),
		motd:    m,
		resize:  make(chan remotecommand.TerminalSize), // unbuffered, as in a run
	}
	s.viewers[&viewer{wake: make(chan struct{}, 1), size: size(80, 24)}] = struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go s.followMotd(ctx, m)
	wait := func(c chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(2 * time.Second):
			t.Fatalf("followMotd never %s", what)
		}
	}
	wait(m.asked, "asked for the change channel")

	m.learn(nil) // Public → Password
	wait(m.read, "read the banner")
	// The first apply now waits on the target; the next change lands meanwhile.
	m.learn([]string{"WARNING public"})

	for i, want := range []uint16{24 - chromeHeight, 24 - chromeHeight - 1} {
		select {
		case got := <-s.resize:
			if got != size(80-chromeWidth, want) {
				t.Fatalf("resize %d = %v, want height %d", i+1, got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("change %d was never applied", i+1)
		}
	}
}

// sizeRecorder is a program that reports every window size it is sent.
type sizeRecorder struct{ got chan tea.WindowSizeMsg }

func (r sizeRecorder) Init() tea.Cmd { return nil }
func (r sizeRecorder) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m, ok := msg.(tea.WindowSizeMsg); ok {
		r.got <- m
	}
	return r, nil
}
func (r sizeRecorder) View() tea.View { return tea.View{} }

// TestARepeatedSizeIsNotARedraw pins follow passing a viewer's size on only
// when it changes. The page sends its size every 30 seconds as a heartbeat,
// and Bubble Tea erases and redraws the whole screen for every size it is
// given, which in xterm drops the link under the pointer.
func TestARepeatedSizeIsNotARedraw(t *testing.T) {
	h := newFrameHarness(t)
	rec := sizeRecorder{got: make(chan tea.WindowSizeMsg, 8)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	v := &viewer{wake: make(chan struct{}, 1), said: make(chan []byte, 8)}
	v.prog = tea.NewProgram(rec, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignals())
	go func() { _, _ = v.prog.Run() }()
	resize := make(chan remotecommand.TerminalSize, 4)
	go h.s.follow(ctx, cancel, v, resize)
	for _, sz := range []remotecommand.TerminalSize{{Width: 80, Height: 24}, {Width: 80, Height: 24}, {Width: 100, Height: 30}} {
		resize <- sz
	}
	var got []string
	timeout := time.After(time.Second)
	for len(got) < 3 {
		select {
		case m := <-rec.got:
			if m.Width > 0 {
				got = append(got, fmt.Sprintf("%dx%d", m.Width, m.Height))
			}
			continue
		case <-timeout:
		}
		break
	}
	if strings.Join(got, " ") != "80x24 100x30" {
		t.Errorf("the program was sent %v, want 80x24 then 100x30", got)
	}
}
