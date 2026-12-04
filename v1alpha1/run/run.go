// Package run is one run's tunnel, from its spec to its end: minted from the
// spec, brought up and put in front of everybody, and waited on until the run
// is over.
//
// Everything a live tunnel does lives here — the addresses on stdout, the map
// on stderr, the attached origins told where they answer from, the provider's
// messages learned, the browser or the console opened, the spec saved, a
// waiting launcher handed back — so what happens to a tunnel over its life
// reads top to bottom in one place. What the run settled before its first
// tunnel (the logger, the origins, what they are attached to, the router's
// address, the credential) the builder hands over with each call, along with
// the collaborators a tunnel is shown through, each behind the interface its
// own package declares.
package run

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cnuss/libtunnel"
	ltv1 "github.com/cnuss/libtunnel/v1"
	ltv1alpha1 "github.com/cnuss/libtunnel/v1alpha1"
	"github.com/spf13/cobra"
	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/attach"
	"github.com/tunnel-pizza/tunneld/v1alpha1/auth"
	"github.com/tunnel-pizza/tunneld/v1alpha1/cache"
	"github.com/tunnel-pizza/tunneld/v1alpha1/console"
	"github.com/tunnel-pizza/tunneld/v1alpha1/display"
	"github.com/tunnel-pizza/tunneld/v1alpha1/hooks"
	"github.com/tunnel-pizza/tunneld/v1alpha1/lifecycle"
	"github.com/tunnel-pizza/tunneld/v1alpha1/logs"
	"github.com/tunnel-pizza/tunneld/v1alpha1/motd"
	"github.com/tunnel-pizza/tunneld/v1alpha1/pid"
	"github.com/tunnel-pizza/tunneld/v1alpha1/router"
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/envutil"
)

// Option configures a RunImpl, at construction or for one call to Run.
type Option = v1.Option[*RunImpl]

// discard is where a run with no logger writes: nowhere.
var discard = slog.New(slog.DiscardHandler)

// RunImpl is the default Run. Its fields are one call's: New seeds the
// defaults, and each call to Run applies its options to a copy.
type RunImpl struct {
	// spec is what the tunnel is minted from; "" mints fresh.
	spec string
	// tunnel is how a spec becomes a tunnel: libtunnel.From, or a fake.
	tunnel func(spec string) libtunnel.TunnelV1
	// token finds the mint's credential, "" for an anonymous mint;
	// userAgent says which tunneld is asking.
	token     func(context.Context) string
	userAgent string
	// local is the one address the tunnel forwards to: the router's.
	local *url.URL
	log   *slog.Logger

	// cmd is the command the run belongs to: its streams, and whether
	// somebody is watching them.
	cmd *cobra.Command
	// origins is where the run's origins arrive, each value the whole set;
	// current is the latest, what the live tunnel was minted and shown with.
	origins  <-chan v1.Origins
	current  v1.Origins
	attached attach.Attached
	cache    cache.Cache
	// tracking is what the run settled on, saved beside the spec with the
	// tunnel's hostname added.
	tracking map[string]string

	display   display.Display
	multiview bool
	console   console.Console
	motd      motd.Motd
	router    router.Router
	pid       pid.Pid
	logs      logs.Log

	// qr prints the address as a code; open is a caller's decision about a
	// tab, nil for none; spinner allows the one shown while the tunnel comes
	// up; piped is somebody watching though no stream is a terminal; hint
	// is what a console with nothing to draw is told.
	qr      bool
	open    *bool
	spinner bool
	piped   bool
	hint    string

	// silent prints only the address on stdout, once for the whole call, and
	// none of the run's own lines on stderr; said is whether it has.
	silent bool
	said   bool

	// screen is the console a frame was drawn on for an earlier tunnel of
	// this call, nil when none was: that frame is still up, showing the same
	// origins, so a later tunnel keeps it rather than drawing another.
	screen console.Screen
	// auth is the tunnel's gate, read at every mint.
	auth auth.Auth
	// readyOnConnect takes a tunnel as up at its first edge connection.
	readyOnConnect bool
	// hooks are a microVM's, driving lifecycle: the first mint waits for
	// its Run.
	hooks     hooks.Hooks
	lifecycle *lifecycle.LifecycleImpl
}

// New returns a RunImpl configured by opts: an anonymous mint, a logger that
// discards, a spinner
// allowed, an auth with nothing set (public), and nothing else — the builder
// hands over the rest with each call.
func New(opts ...Option) *RunImpl {
	return v1.Apply(&RunImpl{token: anonymous, log: discard, spinner: true, auth: auth.New()}, opts...)
}

// WithSpec sets the spec the tunnel is minted from; "" mints fresh.
func WithSpec(spec string) Option { return func(r *RunImpl) { r.spec = spec } }

// WithTunnel sets how a spec becomes a tunnel: libtunnel.From, or a fake.
func WithTunnel(from func(spec string) libtunnel.TunnelV1) Option {
	return func(r *RunImpl) { r.tunnel = from }
}

// WithReadyOnConnect takes a tunnel as up once an edge connection registers,
// rather than once its public address answers from here.
func WithReadyOnConnect(on bool) Option { return func(r *RunImpl) { r.readyOnConnect = on } }

// WithToken sets how the mint finds its credential, asked at each mint; ""
// mints anonymously. Nil leaves it as it was.
func WithToken(token func(context.Context) string) Option {
	return func(r *RunImpl) {
		if token != nil {
			r.token = token
		}
	}
}

// anonymous is the credential of a mint that carries none.
func anonymous(context.Context) string { return "" }

// WithHooks hands the run a microVM's hooks, which drive its Lifecycle: the
// first mint waits for their Run, at once for hooks never served, the
// provider's run hook for hooks that are. Everything else the run stands
// up, the router and MCP behind it, is serving while it waits. Nil mints at
// once.
func WithHooks(h hooks.Hooks) Option {
	return func(r *RunImpl) {
		if h != nil {
			r.hooks = h
		}
	}
}

// WithUserAgent sets the User-Agent the mint says which tunneld is asking with.
func WithUserAgent(ua string) Option { return func(r *RunImpl) { r.userAgent = ua } }

// WithLocalURL sets the one address the tunnel forwards to: the router's.
func WithLocalURL(local *url.URL) Option { return func(r *RunImpl) { r.local = local } }

// WithLog sets where the run says what it did. Nil keeps the one it has.
func WithLog(log *slog.Logger) Option {
	return func(r *RunImpl) {
		if log != nil {
			r.log = log
		}
	}
}

// WithCommand sets the command the run belongs to: the streams it reports on.
func WithCommand(cmd *cobra.Command) Option { return func(r *RunImpl) { r.cmd = cmd } }

// WithOrigins sets where the origins the run exposes arrive: the first value
// before the first mint, and each later one, the whole set, a new tunnel from
// the spec the run saved. An empty set is thrown away. Closed, the run keeps
// the set it has.
func WithOrigins(origins <-chan v1.Origins) Option { return func(r *RunImpl) { r.origins = origins } }

// WithAttached sets what the origins are attached to: told the addresses they
// answer on, and how a viewer asks the run to end.
func WithAttached(attached attach.Attached) Option { return func(r *RunImpl) { r.attached = attached } }

// WithCache sets where a tunnel that came up is saved.
func WithCache(c cache.Cache) Option { return func(r *RunImpl) { r.cache = c } }

// WithTracking sets what the run settled on, saved beside the spec.
func WithTracking(tracking map[string]string) Option {
	return func(r *RunImpl) { r.tracking = tracking }
}

// WithDisplay sets how the tunnel is shown, and WithMultiview whether there is
// a panel in front of the origins.
func WithDisplay(d display.Display) Option { return func(r *RunImpl) { r.display = d } }
func WithMultiview(on bool) Option         { return func(r *RunImpl) { r.multiview = on } }

// WithConsole sets the screen the run was started on.
func WithConsole(c console.Console) Option { return func(r *RunImpl) { r.console = c } }

// WithMotd sets where what the provider said is learned.
func WithMotd(m motd.Motd) Option { return func(r *RunImpl) { r.motd = m } }

// WithRouter sets what the tunnel forwards to.
func WithRouter(router router.Router) Option { return func(r *RunImpl) { r.router = router } }

// WithPid sets what hands a detached run back to a launcher; nil for a run
// that was not registered.
func WithPid(p pid.Pid) Option { return func(r *RunImpl) { r.pid = p } }

// WithLogs sets the run's log file.
func WithLogs(l logs.Log) Option { return func(r *RunImpl) { r.logs = l } }

// WithQR prints the address as a code for a phone.
func WithQR(on bool) Option { return func(r *RunImpl) { r.qr = on } }

// WithOpen is a caller's decision about a tab; nil is none.
func WithOpen(open *bool) Option { return func(r *RunImpl) { r.open = open } }

// WithSpinner allows the spinner shown while the tunnel comes up; a run with
// its logger on gets the lines instead.
func WithSpinner(on bool) Option { return func(r *RunImpl) { r.spinner = on } }

// streamSettle is how long a piped run waits when it turns from one of
// its streams to the other, for the relay to deliver what it wrote before.
const streamSettle = 100 * time.Millisecond

// WithPiped says somebody is watching though none of the command's streams
// is a terminal: a client relaying them onto one, as kubectl debug -i does.
func WithPiped(on bool) Option { return func(r *RunImpl) { r.piped = on } }

// WithSilent prints only the address on stdout, once for the whole call: the
// one Open would be handed, when the first tunnel is up. No map, no hint, and
// no frame or tab.
func WithSilent(on bool) Option { return func(r *RunImpl) { r.silent = on } }

// WithHint sets what a console with nothing left to draw is told.
func WithHint(hint string) Option { return func(r *RunImpl) { r.hint = hint } }

// WithAuth sets the tunnel's gate, read at every mint: the provider leaves
// "publicly accessible" out of the messages for a tunnel that is not. Nil
// keeps the one it has.
func WithAuth(a auth.Auth) Option {
	return func(r *RunImpl) {
		if a != nil {
			r.auth = a
		}
	}
}

// Run is one run's tunnel, from its spec to its end: mint, up, wait — and
// again from the top whenever a new spec or a new set of origins arrives
// while it waits, the tunnel it has stopped and drained before the next is
// minted. It returns nil for a run told to stop — a signal, or a viewer
// asking — and the tunnel's error when one fails to come up or ends on its
// own.
func (r *RunImpl) Run(ctx context.Context, opts ...Option) error {
	run := *r
	v1.Apply(&run, opts...)

	// The router outlives the run while its tunnel drains — a request still
	// in flight through the tunnel is still being answered by it — so it
	// comes down once the run is over and whichever tunnel is live then has
	// drained.
	var mu sync.Mutex
	var live libtunnel.TunnelV1
	go func() {
		<-ctx.Done()
		mu.Lock()
		tun := live
		mu.Unlock()
		if tun != nil {
			<-tun.Done()
		}
		run.router.Cancel()
	}()

	// The hooks have the run's Lifecycle before anything waits, so a run hook
	// is never kept waiting on the origins.
	if run.hooks != nil {
		run.lifecycle = lifecycle.New(lifecycle.WithCheck(checkEnv))
		run.hooks.Handle(ctx, run.lifecycle)
	}

	// The first set with an origin in it, before the first mint; an empty one
	// is thrown away. One already sent is taken even when ctx is done, so a
	// run stopped early still mints with its origins.
	for run.origins != nil && run.current == nil {
		var first v1.Origins
		ok := true
		select {
		case first, ok = <-run.origins:
		default:
			select {
			case first, ok = <-run.origins:
			case <-ctx.Done():
				return nil
			}
		}
		switch {
		case !ok:
			run.origins = nil
		case !empty(first):
			run.current = first
		}
	}

	// A microVM's run mints nothing before its hooks call Run. A start
	// already given is taken even when ctx is done, as the origins are.
	if run.lifecycle != nil {
		select {
		case <-run.lifecycle.Started():
		default:
			select {
			case <-run.lifecycle.Started():
			case <-ctx.Done():
				return nil
			}
		}
		// What the provider handed this microVM, applied before the mint.
		run.setEnv(run.lifecycle.Env())
	}

	spec := run.spec
	for {
		tun, connected, stop := run.mint(ctx, spec)
		mu.Lock()
		live = tun
		mu.Unlock()
		saved, err := run.up(ctx, tun, connected)
		if err != nil {
			stop()
			return err
		}
		next, respec, err := run.wait(ctx, tun, saved)
		if !respec {
			stop()
			return err
		}

		// A new spec or set of origins is a new tunnel: this one ends, and
		// drains, before the next is minted — one tunnel at a time, and never
		// two holding the same hostname.
		run.log.Info("replacing the tunnel")
		stop()
		<-tun.Done()
		if ctx.Err() != nil {
			return nil
		}
		spec = next
	}
}

// mint makes spec into the run's tunnel — the stop that ends it and nothing
// else alongside — and hands it back before it is up: up is what waits for
// that. connected closes once an edge connection has registered.
func (r *RunImpl) mint(ctx context.Context, spec string) (libtunnel.TunnelV1, <-chan struct{}, context.CancelFunc) {
	log, token, local := r.log, r.token, r.local

	// Events: the tunnel's lifecycle, logged. Nothing is decided here any
	// more. A tunnel the edge has disowned is ended by libtunnel itself — its
	// edge watcher asks while the tunnel is short of connections, and the
	// edge's refusal cancels the tunnel with the reason — so Done fires, Err
	// carries it, and wait returns it. There used to
	// be a counter here folding gone verdicts into that decision, from when
	// libtunnel only reported and never acted.
	connected := make(chan struct{})
	var once sync.Once
	listen := func(e libtunnel.Event) {
		log.Debug("received event", "e", e)
		// libtunnel's name for its first edge connection; it checks no name.
		if e.Kind == ltv1.EventHostnameReady {
			once.Do(func() { close(connected) })
		}
	}

	// What the cache has is what the mint is hinted with, and nothing when it
	// has nothing: From("") mints fresh, so there is one call and no branch.
	// No second attempt on failure either — From asks the edge about a hint
	// before minting, so a dead cached spec is already a fresh mint by the
	// time it could fail, and the one failure left is a provider that could
	// not be reached, which a remint could not reach either.
	//
	// The tunnel gets a context of its own under the run's: ending it ends
	// this tunnel and nothing else.
	tctx, stop := context.WithCancel(ctx)
	tun := r.tunnel(spec).
		WithToken(token(ctx)).
		// Which tunneld is asking, ahead of the libtunnel comment the mint
		// adds after it. Always tunneld's, under whatever name an embedding
		// program mounts the command as: it is this code minting.
		WithHeader(v1.UserAgentHeader, r.userAgent).
		// What the gate says, so the mint's messages match it: a protected
		// tunnel is not "publicly accessible". The client's own word,
		// deciding only a banner the client itself shows. Sent on every
		// mint, empty when public.
		WithHeader(r.auth.Header()).
		// What the tunnel serves, so the provider can say so to the
		// tunnel's owner without asking the tunnel. Sent on every mint.
		WithHeader(originsHeader(r.current)).
		WithHeader(hostHeader()).
		WithHeader(agentHeader()).
		WithLogger(log).
		WithContext(tctx).
		WithEventListener(listen).
		// One address, whatever the run exposes: which origin a request
		// reaches is decided in front of them, by the router.
		WithLocalURL(local)
	return tun, connected, stop
}

// up waits for tun to come up and puts it in front of everybody: the addresses
// on stdout, the map on stderr, the attached origins told where they answer from,
// the provider's messages learned, the browser or the console opened, the spec
// saved, a waiting launcher handed back, the stop hint. It answers with the
// spec it saved; a tunnel that never comes up is the error.
func (r *RunImpl) up(ctx context.Context, tun libtunnel.TunnelV1, connected <-chan struct{}) (string, error) {
	cmd, log, origins, attached, spec := r.cmd, r.log, r.current, r.attached, r.cache
	stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()

	// Taken as up at the first connection, the wait ends there, or with the
	// tunnel.
	var settled chan struct{}
	if r.readyOnConnect {
		settled = make(chan struct{})
		go func() {
			defer close(settled)
			select {
			case <-connected:
			case <-tun.Done():
			case <-ctx.Done():
			}
		}()
	}

	// Something turning, because the wait below is the long one: minting,
	// dialing the edge, and the public URL answering from here, which is
	// seconds of a program that has printed its version and gone quiet.
	//
	// On stderr with the banner it follows, never stdout: that stream is one
	// public address per origin and nothing else, and a spinner in it is a
	// carriage return where a script expected a URL.
	//
	// Only when somebody is watching, and only when nothing else is writing
	// there. A log line lands on top of a spinner, so a run with its logger
	// on gets the lines instead — they say more than a spinner does, and they
	// are what the operator asked for.
	//
	// On Ready rather than URL, because URL is the value and a spinner wants
	// the channel: Ready hands out one per call, delivering once and closing,
	// so this waiter and the URL below both see the tunnel come up — or both
	// see it fail, since Ready closes when a tunnel ends as surely as it
	// delivers when one comes up.
	//
	// Not while a frame an earlier tunnel drew is up: the console is the
	// frame's, and a spinner there animates over it.
	if (display.IsInteractive(cmd) || r.piped) && r.spinner && !r.silent && r.screen == nil {
		if settled != nil {
			console.Loading(stderr, settled, "Creating tunnel...")
		} else {
			console.Loading(stderr, tun.Ready(), "Creating tunnel...")
		}
	}

	// URL blocks until the public URL is verified to work from here — the
	// edge's route registered and answering, which is the moment an address
	// is worth handing to anybody — and is nil if the tunnel, or the context
	// this run gave it, ends first. Err is why.
	var public *url.URL
	if settled == nil {
		public = tun.URL()
	} else if <-settled; tun.Err() == nil && ctx.Err() == nil {
		// What URL answers, without its wait.
		public = &url.URL{Scheme: "https", Host: tun.Hostname(), Path: "/"}
	}
	if public == nil {
		return "", cmp.Or(tun.Err(), ctx.Err(), v1.ErrNotReady)
	}

	// The lifecycle hears the tunnel is up the moment its address answers,
	// before anything below is shown or saved.
	if r.lifecycle != nil {
		r.lifecycle.TunnelUp()
	}

	// An attached container is served before the tunnel exists —
	// the binding is what the tunnel is handed to proxy to — so
	// this is the first moment anything down there can be told
	// where it answers from outside. Each origin gets its own
	// address rather than the bare one, because with several of
	// them it is the routing parameter that reaches this one.
	addresses := make([]string, origins.Len())
	for i := range addresses {
		addresses[i] = publicURL(public, i, origins.Len())
	}
	attached.Announce(addresses)

	// The panel's address when there is a panel, "" when there is
	// not: the browser answers the question, and everything below
	// reads the answer.
	view := r.display.URL(r.multiview, public, origins)

	// The report: write the human-readable map to stderr, a line
	// per public address with the origins it reaches indented
	// beneath it. With a panel that is one address and every
	// origin; without, one address per origin.
	//
	// Nothing goes to stdout. It used to carry one bare URL per
	// origin as a machine interface, which meant every address
	// printed twice wherever the two streams landed together — a
	// terminal, a container's logs — and the de-duplication that
	// hid it could only see the case where one file descriptor was
	// literally the other. Under Docker they are two pipes that
	// merge downstream, so it never fired where it was needed most.
	// The banner is already on stderr by the time this runs: it was
	// printed by the builder, before minting, so it survives a mint that
	// fails.
	//
	// Nothing waits here for the address to answer. Ready delivered
	// on the public URL verified from this machine, so every line
	// below names an address a script can read and use in the same
	// breath.
	// Every public address gets a line, with what it reaches
	// indented beneath. A panel is the case where one address
	// reaches them all; otherwise each origin has an address of its
	// own. One shape either way, and no column to keep aligned as
	// hostnames change length.
	//
	// Not while a frame an earlier tunnel drew is up. A frame is drawn only
	// on a console that is both streams, so no script is reading these; the
	// lines would land on the frame, and the frame has the new addresses
	// already — Announce told it, above.
	//
	// A run something relays without a terminal (kubectl debug -i) has its
	// two streams carried independently, so a write to one can overtake an
	// earlier write to the other: the address lands on the spinner's line
	// before its erase, or the origins above their address. It pauses for
	// streamSettle wherever it turns from one stream to the other.
	onStdout := false
	say := func(toStdout bool, line string) {
		if r.piped && toStdout != onStdout {
			time.Sleep(streamSettle)
		}
		onStdout = toStdout
		w := stderr
		if toStdout {
			w = stdout
		}
		fmt.Fprintln(w, line)
	}
	addr := cmp.Or(view, publicURL(public, 0, origins.Len()))
	if !r.silent && r.screen == nil {
		if view != "" {
			say(true, view)
			for _, origin := range origins.All() {
				say(false, "  -> "+origin.Label())
			}
		} else {
			for i, origin := range origins.All() {
				say(true, publicURL(public, i, origins.Len()))
				say(false, "  -> "+origin.Label())
			}
		}
	}

	// An origin nothing is listening on is the one thing here the person who
	// ran this can fix; a visitor already gets a page saying so. Logged for
	// now, after the addresses so a slow dial holds back nothing a script is
	// waiting for.
	//
	// TODO(#209): show it to the operator beneath the map, from the builder,
	// once there is one place that prints the run's human lines.
	for _, i := range r.router.Unanswered(ctx, origins) {
		log.Warn("nothing is listening on an origin yet", "origin", origins.At(i).URL().Redacted())
	}

	// What the provider said with the spec, learned here because Messages
	// resolves the spec, which URL returning has already done. Every run,
	// cached or fresh — the messages ride the envelope with the spec they
	// came with. Nothing is printed for it: stderr is the map and the logs,
	// and the frame and the panel are where the provider's word is read.
	r.motd.Learn(tun.Messages(), log)

	// Putting the tunnel in front of a person is the browser package's, both
	// ways it can be done: a tab, or the console this was started from. What
	// is reported here is only what it cannot see for itself.
	//
	// Whether there is a console at all is the console package's answer, not
	// this function's: it is handed the attached origins and this command's own
	// streams and says nil when there is nothing to draw or nowhere to draw
	// it. One page, never a fan of tabs — the panel when there is one, since
	// it reaches every origin, and otherwise the default origin itself.
	//
	// Reported after the addresses, so what a person came for is on the
	// screen before a frame takes it, and left behind when that frame ends: a
	// detach gives the console back and the tunnel goes on without it.
	// OPEN=false is the hammer, and it is spelled as the two facts Open
	// already takes rather than as a gate around the call: there is no console
	// to draw on, and the caller has decided against a tab. How a run is shown
	// stays one switch in display, and the hint below still fires — from here
	// this is a run with no screen, which is exactly what it is.
	//
	// A frame an earlier tunnel drew is still up and showing the same origins,
	// so it is kept: nothing is opened again, and no hint is printed under it.
	showing := r.screen != nil
	screen, open := r.screen, r.open
	if !showing {
		screen = r.console.For(attached, cmd)
	}
	if os.Getenv(openEnv) == "false" || r.silent {
		shown := false
		screen, open = nil, &shown
	}

	// The address as a code for a phone, when asked for: the one address Open
	// is handed below, so one code however many origins there are. On stderr
	// with the map it follows, since stdout is the addresses and nothing else,
	// and before a detached run's streams move to its log, so the caller a
	// launcher is holding the prompt for gets it. Not when a frame is about to
	// take the console: Ctrl+K q is the code there, sized to the pane, and one
	// printed now would only sit behind it. The code itself is the display's,
	// which draws it; printing it is the run's, which knows when.
	//
	// And no tab: a run that asked for a code is being opened on a phone, and
	// a tab on this machine would be a second copy nobody asked for. A caller
	// who decided with WithOpen still wins.
	if r.qr && screen == nil {
		if lines, err := r.display.QR(addr); err != nil {
			log.Warn("the address could not be drawn as a QR code", "error", err)
		} else {
			fmt.Fprintln(stderr, strings.Join(lines, "\n"))
		}
	}
	if r.qr && open == nil {
		shown := false
		open = &shown
	}

	if !showing {
		r.display.Open(ctx, log,
			display.WithAddr(addr),
			display.WithForced(open),
			display.WithStderr(stderr),
			display.WithInteractive(display.IsInteractive(cmd)),
			display.WithScreen(screen),
		)
	}
	r.screen = screen
	// After the URL is live, so what gets cached is a tunnel that
	// came up rather than one that was merely asked for.
	// The hostname beside the rest of what the run settled on: never read
	// back, but the one line somebody opening the file wants first.
	tracking := maps.Clone(r.tracking)
	if tracking == nil {
		tracking = map[string]string{}
	}
	tracking[ltv1.HostnameEnv] = public.Hostname()
	saved := tun.Serialize()
	spec.Save(
		cache.WithOrigins(origins),
		cache.WithSpec(saved),
		cache.WithTracking(tracking),
		cache.WithSecret(tun.Secret()),
		// Whatever the mint answered, nobody included: nothing kept from
		// before.
		cache.WithOwner(tun.Headers().Get(v1.OwnerHeader)),
		cache.WithLog(log),
	)

	// The programs the run starts, which waited for this: a cached run
	// started them already, with the hostname its file named, and one that
	// came up elsewhere leaves them holding the old origin until restarted.
	// After the save, so the file TUNNELD_ENV names is there when they start.
	origin := public.Scheme + "://" + public.Host
	if was := os.Getenv(v1.HTTPOriginEnv); was != origin {
		if was != "" {
			log.Warn("the tunnel's origin changed; programs already running keep the old "+v1.HTTPOriginEnv+" until restarted",
				"was", was, "now", origin)
		}
		_ = os.Setenv(v1.HTTPOriginEnv, origin)
	}
	attached.Start()

	// A launcher waiting to hand the console back gets it now, after the
	// save, so the file it reads to say what is running is there. Ctrl-C
	// there will not reach this run, so it gets no hint saying so.
	// Its stdout and stderr go to the run's log file, so what bypasses the
	// logger — a panic's trace — is still somewhere; the logger itself stops
	// showing lines there, since the file already keeps them.
	// A silent run's one line goes where the stop hint would: once the spec
	// is saved and the programs started, and before a detach takes stdout.
	if r.silent && !r.said {
		say(true, addr)
		r.said = true
	}

	detached := r.pid != nil && r.pid.Detach(r.logs.File(), log)
	if detached {
		r.logs.Detach()
	}
	if screen == nil && !detached && !r.silent && r.hint != "" {
		// Nothing is going to be drawn here. The addresses are up, the run
		// blocks from now on, and the signal is the only thing left on this
		// side of it. No hint, none: a run handed off from a command, whose
		// Ctrl+C is the command's.
		fmt.Fprintln(stderr, r.hint)
	}

	return saved, nil
}

// wait blocks until the run is over or a new spec or set of origins arrives
// for it. A new spec is next, with respec true, unless it differs from the
// tunnel's only in its messages (messagesOnly): those are learned and saved in
// place, and the run keeps waiting. A new set of origins becomes the run's,
// and next is the spec saved for tun, with respec true. Otherwise it says how
// the run ended: nil for a signal or a viewer asking it to end, and the
// tunnel's own verdict when it ends first.
//
// saved is the spec up saved for tun. The cache hands on every spec it takes,
// that one included, and it is this tunnel already: it is passed over. The
// save lands it once, ahead of anything a caller sends, so the first is the
// save's own and passes quietly; one sent again is somebody asking for the
// tunnel the run already has, and the log says it was kept.
func (r *RunImpl) wait(ctx context.Context, tun libtunnel.TunnelV1, saved string) (next string, respec bool, err error) {
	attached, log := r.attached, r.log
	var specs <-chan string
	if r.cache != nil {
		specs = r.cache.Spec()
	}

	// A viewer asking to end the run is the third way this stops, beside a
	// signal and the tunnel failing. Nothing is wrong when it happens, so it
	// reads as a clean exit — the builder's deferred teardown takes the origins,
	// the programs they started and the tunnel with it.
	own := true
	for waiting := true; waiting; {
		select {
		case spec := <-specs:
			if sameSpec(spec, saved) {
				if !own {
					log.Info("the spec sent is the one this tunnel already has; keeping the tunnel")
					// A PATCH sent it: settled, so the cache takes the next.
					r.cache.Save(cache.WithSavedSpec(saved))
				}
				own = false
				continue
			}
			if messages, ok := messagesOnly(spec, saved); ok {
				// The provider rewording what it says about this tunnel (the
				// "publicly accessible" warning following a password): learned
				// live, saved, and the tunnel kept. A respec would reconnect
				// every visitor, and replay the spec through the mint.
				// Saved without an echo: a spec PATCHed meanwhile is still
				// waiting on the channel, and is the next one read.
				r.motd.Learn(messages, log)
				r.cache.Save(cache.WithSavedSpec(spec))
				saved, own = spec, false
				log.Info("the provider's messages changed", "count", len(messages))
				continue
			}
			log.Info("a new spec arrived for the run")
			return spec, true, nil
		case changed, ok := <-r.origins:
			if !ok {
				r.origins = nil
				continue
			}
			if empty(changed) {
				log.Debug("an empty set of origins arrived for the run; keeping the tunnel")
				continue
			}
			log.Info("a new set of origins arrived for the run", "count", changed.Len())
			r.current = changed
			return saved, true, nil
		case <-ctx.Done():
			waiting = false
		case <-tun.Done():
			waiting = false
		case <-attached.Done():
			log.Info("a viewer asked this run to end; stopping")
			return "", false, nil
		case codes := <-attached.Exited():
			// Every program the run started has exited. All of them
			// succeeding ends the run cleanly. A failure ends it with that
			// program's status, unless somebody is at a terminal to restart
			// the program, in which case the run waits for them.
			code := 0
			for _, c := range codes {
				if c != 0 {
					code = c
					break
				}
			}
			if code == 0 {
				log.Info("every program the run started has exited; stopping")
				return "", false, nil
			}
			if display.IsInteractive(r.cmd) || r.piped {
				log.Warn("a program the run started has exited; staying up so it can be restarted", "status", code)
				continue
			}
			log.Info("every program the run started has exited; stopping", "status", code)
			return "", false, v1.ExitError{Code: code}
		}
	}

	// A signal cancels ctx, and cancelling ctx ends the tunnel too, so both
	// arms above are ready at once and the race would otherwise decide what
	// an operator is shown. The signal is checked first: a tunnel that came
	// up and was then told to stop is a clean exit, whatever the teardown
	// has to say for itself. Anything else is the tunnel's own verdict —
	// the edge disowning it arrives here as Cancel's cause.
	if ctx.Err() != nil {
		return "", false, nil
	}
	return "", false, tun.Err()
}

// empty reports whether origins has no origin in it.
func empty(origins v1.Origins) bool { return origins == nil || origins.Len() == 0 }

// sameSpec reports whether a and b are one spec: equal as JSON — the same
// envelope, whatever its spacing or the order of its keys, numbers compared
// as written rather than as floats — or, when either is not JSON, equal as
// strings. A spec sent back as it was saved, reformatted on the way, is still
// the tunnel the run already has.
func sameSpec(a, b string) bool {
	x, errA := decodeSpec(a)
	y, errB := decodeSpec(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return reflect.DeepEqual(x, y)
}

// decodeSpec is a spec as JSON, with its numbers kept as they were written. A
// trailing value after the first is not one spec, and is an error.
func decodeSpec(spec string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(spec))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

// messagesOnly reports whether next is saved with only its messages changed:
// the same backend and hostname, the same credential (compared as JSON), and
// every other field beside it equal, metadata today and whatever libtunnel
// adds there later. That is the provider rewording what it says about this tunnel, not
// a new tunnel, so the run learns it without a reconnect. Not JSON, or any
// other difference, is not.
func messagesOnly(next, saved string) ([]string, bool) {
	nb, nspec, naside, err := ltv1alpha1.DecodeSpec(next)
	if err != nil {
		return nil, false
	}
	sb, sspec, saside, err := ltv1alpha1.DecodeSpec(saved)
	if err != nil || nb != sb || !sameSpec(string(nspec), string(sspec)) {
		return nil, false
	}
	// The envelope's own hostname, which DecodeSpec leaves out.
	var nh, sh struct {
		Hostname string `json:"hostname"`
	}
	if json.Unmarshal([]byte(next), &nh) != nil || json.Unmarshal([]byte(saved), &sh) != nil || nh != sh {
		return nil, false
	}
	if slices.Equal(naside.Messages, saside.Messages) {
		return nil, false
	}
	messages := naside.Messages
	naside.Messages, saside.Messages = nil, nil
	if !reflect.DeepEqual(naside, saside) {
		return nil, false
	}
	return messages, true
}

// openEnv is the hammer, and the one thing about how a run is shown that is
// typed rather than derived: OPEN=false shows this run nothing. No frame takes
// the console and no tab is launched, so the log lines keep the stderr they
// would otherwise have been muted for — which is the whole of why it exists,
// since the frame is drawn over exactly the output somebody reaching for it is
// trying to read.
//
// No flag, no TUNNELD_ mirror, and no row in the README. Every other variable
// this reads is one half of a knob an operator is meant to find; this is a way
// out of the console for the case the console is in the way, and a knob that
// turns the product off is not a feature of it. The bare word is the cost of
// being quick to type, and only the exact value "false" swings it: an OPEN
// that some other program left in the environment is overwhelmingly unlikely
// to be spelled that way, and anything this does not recognise leaves the
// derived decision alone.
const openEnv = "OPEN"

// publicURL is the address origin i answers on, out of n origins: the tunnel's
// URL with a bare ?i routing parameter. Bare is load-bearing — a valued
// parameter ("?1=x") is application data the proxy forwards, while the bare
// form is the routing directive it consumes and strips before the request
// reaches the origin.
//
// The default origin is explicit too, as ?0, whenever there is more than one.
// A bare URL routes by the referring page and then by the sticky cookie, so
// once a browser has visited ?1 a plain address no longer reaches origin 0 —
// only an explicit index clears a previous choice. An address that stops
// working after someone clicks around is worse than a longer one.
//
// A lone origin has nothing to route between, so n of 1 gives the plain URL
// and no parameter at all.
func publicURL(public *url.URL, i, n int) string {
	if n <= 1 {
		return public.String()
	}
	routed := *public
	routed.RawQuery = strconv.Itoa(i)
	return routed.String()
}

// originsHeader is X-Tunneld-Origins for these origins: each as scheme,
// host and path, in order. A query, a fragment or credentials can hold a
// secret, so they are dropped rather than sent to the provider.
func originsHeader(origins v1.Origins) (key, value string) {
	if origins == nil {
		return v1.OriginsHeader, ""
	}
	shown := make([]string, 0, origins.Len())
	for _, origin := range origins.All() {
		shown = append(shown, origin.Bare())
	}
	return v1.OriginsHeader, strings.Join(shown, ", ")
}

// hostHeader is X-Tunneld-Host: the machine's hostname, empty when it has
// none to give.
func hostHeader() (key, value string) {
	name, _ := os.Hostname()
	return v1.HostHeader, name
}

// agentHeader is X-Tunneld-Agent: AI_AGENT, empty when the run was not
// started by an agent host that says so.
func agentHeader() (key, value string) {
	return v1.AgentHeader, os.Getenv("AI_AGENT")
}

// setEnv applies what a run payload hands the run, before its first mint:
//
//   - TUNNELD_WWW_AUTHENTICATE to the live gate, as a PATCH changes it, and
//     to the cache file, never to the environment the programs inherit;
//   - TUNNELD_PROVIDER as the provider libtunnel mints against, as at start;
//   - everything else to this process's environment, where the mint reads
//     libtunnel's own. Those named LIBTUNNEL_ or TUNNELD_ are hidden from
//     the programs it starts (envutil.Hide), and any other TUNNELD_ one is
//     said to come too late: tunneld reads it only at start.
//
// A name the environment won't take is skipped, and said.
func (r *RunImpl) setEnv(env map[string]string) {
	for _, name := range slices.Sorted(maps.Keys(env)) {
		value := env[name]
		switch name {
		case v1.WWWAuthenticateEnv:
			if err := r.auth.Set(value); err != nil {
				r.log.Warn("a run payload's password was not applied", "error", err)
				continue
			}
			if r.cache != nil {
				r.cache.SetMutable(name, value)
			}
			continue
		case v1.ProviderEnv:
			_ = os.Setenv(ltv1.CloudflareProviderEnv, value)
		default:
			if strings.HasPrefix(name, "TUNNELD_") {
				r.log.Warn("a run payload set a variable tunneld reads only at start, too late to change this run", "name", name)
			}
		}
		if err := os.Setenv(name, value); err != nil {
			r.log.Warn("a run payload's variable was not set", "name", name, "error", err)
			continue
		}
		if strings.HasPrefix(name, "LIBTUNNEL_") || strings.HasPrefix(name, "TUNNELD_") {
			envutil.Hide(name)
		}
	}
}

// checkEnv refuses a run payload's env that would leave the run other than
// it was asked to be: a password that won't parse, which would leave the
// tunnel public.
func checkEnv(env map[string]string) error {
	if value, ok := env[v1.WWWAuthenticateEnv]; ok {
		if _, err := auth.Parse(value); err != nil {
			return fmt.Errorf("%s: %w", v1.WWWAuthenticateEnv, err)
		}
	}
	return nil
}
