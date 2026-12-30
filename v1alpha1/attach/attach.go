// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package attach serves a browser terminal for one attachable thing as an
// ordinary HTTP origin.
//
// An attach://dockerd/ value names a container, which is not an HTTP service, so
// tunneld becomes one on its behalf: a Server binds a loopback listener,
// answers "/" with the xterm page and "/attach" with the Kubernetes
// remotecommand stream protocol, and hands back a URL that is registered as an
// origin like any other. Everything downstream — the bare ?<id> routing
// parameter, the reported map — then treats a container
// exactly the way it treats a local web server.
//
// It is an implementation subpackage and knows nothing about Docker except the
// wire format Docker's attach protocol defined, which every provider here
// speaks: the provider arrives as a Targets that opens Target values,
// CopyOutput is the one place a target's stream is read, and this package
// hosts the attacher that resolves an origin through it. index.html travels
// with the code: go:embed cannot reach outside its own package directory.
package attach

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"github.com/moby/moby/api/pkg/stdcopy"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"
	"k8s.io/klog/v2"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/logs"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// pageHTML is the terminal page. Embedded rather than fetched, so a tunnel
// serves it with nothing else installed.
//
//go:embed index.html
var pageHTML string

// page is parsed once at init. A template that fails to parse is a build-time
// mistake in a file that ships inside the binary, so it panics here rather
// than surfacing as a 500 on somebody's first request.
var page = template.Must(template.New("attach").Parse(pageHTML))

// The window a socket may go quiet before it is reaped. The page beats every
// 30 seconds by re-sending its size, so anything approaching this is a page
// that has genuinely gone away — a laptop lid, a closed tab the browser never
// told us about.
const idleTimeout = 2 * time.Minute

// klogRouted guards the process-global redirect Serve performs.
var klogRouted sync.Once

// Target is one attachable thing behind a Server: it streams, it says what it
// can do, and it releases whatever it holds.
//
// Six methods is the whole provider contract — AttachContainer, from the
// embedded remotecommand.Attacher, plus the five below — which is what keeps
// this package free of any particular provider. Another one — podman, say —
// implements them and nothing here changes.
type Target interface {
	// AttachContainer streams between the caller's ends and the target's
	// stdio, returning when the target's stream ends. The name, uid and
	// container arguments are Kubernetes' shape, which ServeAttach fills in
	// from what it is given; a single-target provider ignores them.
	remotecommand.Attacher
	// Name is the reference the operator typed, used to title the page.
	Name() string
	// Origin is this target's origin, spelled whole: the verb, the provider it
	// was opened by, and the reference — attach://dockerd/api,
	// exec:///usr/bin/htop. It is what the frame puts in its corner and what
	// somebody pastes back into a command line.
	//
	// The provider builds it rather than a caller assembling it from parts,
	// because the parts join differently depending on whether there is an
	// authority, and a caller that got that wrong would print an origin that
	// does not parse back.
	Origin() string
	// TTY reports whether the target's stdout is a terminal. It decides
	// whether resize means anything and whether stderr is a stream of its own.
	TTY() bool
	// Stdin reports whether the target will read anything written to it.
	Stdin() bool
	// Close releases the target. A Server closes its own on shutdown.
	//
	// It must tolerate a second call: Server.Close calls it unconditionally
	// from both the context.AfterFunc registered in Serve and a caller's own
	// defer, so an implementation that cannot survive being closed twice will
	// break at shutdown.
	Close() error
}

// Sink is told what a program said about itself, as it said it — every OSC and
// every private-mode CSI the scanner pulls out of the target's output.
//
// Delivery is synchronous, in the order the bytes arrived, on the goroutine
// reading the stream and never under the emulator's lock. A sink may take the
// session's lock; a sink must not block, because the container's output is
// behind it.
//
// The built-in sinks — titles, cursor, the emulator's own share, the viewers,
// the log — come first. WithSinks appends more, for a caller that wants to
// inspect or record what an app says without being one of the terminals it is
// said to.
type Sink interface {
	Said(seq Sequence)
}

// Repeatable is a Target that can be attached to more than once, because each
// attach starts it rather than resuming it.
//
// Discovered on the Target rather than required by it, the way http.Flusher is:
// most targets are not repeatable and say so by not implementing this. A
// container is the example — once its PID 1 has exited there is nothing left
// to attach to — and a local program is the counter-example, since its origin
// is a path and running it again is exactly as well defined as running it the
// first time.
//
// The method answers rather than merely existing so that a provider can decide
// per target: a program whose path has since been removed is no more
// repeatable than a container.
type Repeatable interface {
	Repeatable() bool
}

// Ender can end the program it is running, so a run can be started over while
// it is still going rather than only once it has ended on its own. Optional
// the way Repeatable is, and only meaningful alongside it: a target that is
// both is what ^K q r restarts. End returns once the program is gone, however
// it went; ctx bounds the wait.
type Ender interface {
	End(ctx context.Context) error
}

// Exiter is a target whose program ends with a status: ExitCode is how the
// last run ended, 0 for success, 128 plus the signal for one a signal ended.
// A container is not one; a program the run starts is, and an Attached reports
// through Exited when every one of those has ended.
type Exiter interface {
	ExitCode() int
}

// Noticer says for itself what its page should explain about how the target
// is served, in place of the explanation built from TTY and Stdin — which
// names the docker flags a container was started without, and is wrong for a
// target that has no such flags. Optional the way Repeatable is. An empty
// notice is nothing to explain.
type Noticer interface {
	Notice() string
}

// Marker says whether the program running now was started marking its
// commands (OSC 133), as tunneld's own shell is: a command line typed before
// its first prompt is then one of its commands, read once the shell is
// ready. Optional the way Repeatable is.
type Marker interface {
	Marks() bool
}

// Targets opens an origin's reference as a Target. It is the half of the
// provider contract the attacher depends on — resolving what the operator
// typed — where Target is the half Server depends on. One provider
// implements both, which is why both live here.
//
// The assertion that a provider satisfies these lives in the provider, not
// here: attach/docker and attach/shell import this package for the contract,
// so naming either of them from here is an import cycle.
type Targets interface {
	// Scheme is the scheme this provider answers — what tunneld does to the
	// origin — and Provider is the authority beside it, which is where it does
	// it. Empty is this machine, which only exec:// has.
	//
	// The pair is the whole of how the attacher chooses, and it is a pair rather
	// than one word because the two are separate questions: attach://dockerd
	// and a future exec://dockerd are the same daemon asked for different
	// things, and exec:// and exec://dockerd are the same thing asked of
	// different places.
	Scheme() v1.Scheme
	Provider() v1.Provider
	//
	// origin is what to open: its Ref, and for a provider that runs a
	// program its Args, Dir and Env, which a provider that attaches to
	// something already running ignores.
	Open(ctx context.Context, origin v1.Origin, log *slog.Logger) (Target, error)
}

// answers is the key a provider is registered under and an origin is looked up
// by: the verb and the authority, spelled the way an origin spells them. The
// one function both sides call, so a provider cannot be registered under a key
// no origin can produce.
func answers(verb v1.Scheme, provider v1.Provider) string {
	return string(verb) + "://" + string(provider)
}

// CopyOutput copies a target's output into the ends ServeAttach handed it. It
// is the single place the wire format between a provider and this package is
// decided, so a provider that uses it cannot drift from the others.
//
// Every provider streams one thing, whatever it has underneath: a container's
// attach socket, a pseudo-terminal, a pipe. Whether that one stream carries a
// second channel inside it is therefore the same question everywhere, and the
// answer is the one Docker's attach protocol already gives.
//
// With a terminal there is nothing to split. The target merged stdout and
// stderr at the source, the bytes are raw, and errw is left alone — ServeAttach
// does not even open that channel, since Options.Stderr is !TTY and Kubernetes'
// own clients treat a TTY session carrying one as malformed.
//
// Without a terminal the two arrive multiplexed: an 8-byte header per chunk
// carrying stream id and length. Demultiplexing is what puts the target's
// stderr on a channel of its own instead of printing the headers into
// somebody's terminal.
//
// The stream ending is the normal end of an attach rather than a failure. The
// process exiting, the visitor leaving and the tunnel shutting down all arrive
// here as a dead reader, and each transport spells that its own way — EOF, a
// closed socket, a closed file, the EIO a pseudo-terminal gives once its last
// writer is gone. Every one of them comes back as nil, so a provider returns
// this directly.
func CopyOutput(out, errw io.Writer, r io.Reader, tty bool) error {
	var err error
	if tty {
		_, err = io.Copy(out, r)
	} else {
		_, err = stdcopy.StdCopy(out, errw, r)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EIO) ||
		errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// Attacher stands a loopback server in for each origin that names something to
// serve rather than an address to reach — a container, a local program — and
// tells origins where with Serve, so their Dial is what the tunnel dials.
// What it returns shuts every server the attach started.
type Attacher interface {
	Attach(ctx context.Context, origins Servable, log v1.Logger) (Attached, error)
}

// Servable is the origins Attach is handed: the run's list, Serve, which
// records the loopback address it stands up for one of them, and
// AppendServed, which adds one already served at that address in the same
// step, so nothing reads it before it can be dialed. Kept off v1.Origins so
// the packages that read the list cannot reroute it.
type Servable interface {
	v1.Origins
	Serve(i int, at *url.URL)
	AppendServed(origin v1.Origin, at *url.URL) v1.Origin
}

// Option configures an AttacherImpl at construction.
type Option = v1.Option[*AttacherImpl]

// AttacherImpl serves the origins the operator typed that the router cannot
// proxy to itself.
//
// An http or https origin passes through untouched; an origin whose scheme a
// provider claims — attach://dockerd for a container, exec:// for a local program —
// is served here, by a loopback attach server, and the origins are told its
// address with Serve. The origin itself is unchanged, which is the whole
// point: the origin keeps its ID for the bare ?<id> routing parameter, for the
// addresses reported and for the map printed, so
// a container is an origin like any other and nothing downstream learns a
// second shape.
type AttacherImpl struct {
	// targets is the providers by the scheme each one answers, which is how
	// Attach picks between them. A map rather than a list because the lookup is
	// the dispatch, and because two providers claiming one scheme is a wiring
	// mistake that should collapse rather than depend on order.
	targets map[string]Targets
	banner  func() string
	logs    logs.Log
	sinks   []Sink
	// hold is whether a program an Attach starts waits for Attached.Start.
	hold bool
}

// New returns a AttacherImpl, configured by opts. It carries no Targets until
// WithTargets sets some; an origin whose scheme none of them answers fails at
// Attach rather than at construction.
func New(opts ...Option) *AttacherImpl {
	return v1.Apply(&AttacherImpl{banner: func() string { return "" }}, opts...)
}

// WithTargets sets what turns an origin's reference into something attach can
// serve, one provider per scheme. The defaults are the Docker daemon and this
// machine's own programs; a test hands in a stub.
//
// Each provider names the verb and authority it answers, so there are no keys
// to keep in step with the values. Repeating the option appends, and a later
// provider replaces an earlier one that answered the same pair.
func WithTargets(targets ...Targets) Option {
	return func(b *AttacherImpl) {
		if b.targets == nil {
			b.targets = make(map[string]Targets, len(targets))
		}
		for _, t := range targets {
			b.targets[answers(t.Scheme(), t.Provider())] = t
		}
	}
}

// WithLogs sets where the frames this attacher serves read tunneld's own recent
// log lines from. Unset, a frame has none to show and says so.
func WithLogs(logs logs.Log) Option {
	return func(b *AttacherImpl) { b.logs = logs }
}

// WithBanner sets the build line every terminal this attacher serves shows along
// the bottom of its frame.
//
// Passed in rather than worked out here. It names the command, which an
// embedding program renames, the versions, which the root resolves from
// build information, and the provider it links to, which a flag settles —
// none of it knowable from a subpackage. Read as each terminal is served, so
// the flags have been read by then.
//
// It is drawn as styled text, so it can carry an OSC 8 hyperlink the way the
// frame's own address does; the default marks tunneld's name in it as a link
// to the provider.
func WithBanner(banner func() string) Option {
	return func(b *AttacherImpl) {
		if banner != nil {
			b.banner = banner
		}
	}
}

// WithSinks adds sinks told what every terminal this attacher serves says about
// itself. They run after the built-in sinks, in the order given, and the same
// set reaches every session the attacher starts.
func WithSinks(sinks ...Sink) Option {
	return func(b *AttacherImpl) { b.sinks = append(b.sinks, sinks...) }
}

// WithHold has every program an Attach starts (an exec:// origin) wait for
// Attached.Start rather than start at Attach, so that it starts once the run
// knows the tunnel's origin. A container is attached at Attach either way.
func WithHold() Option {
	return func(b *AttacherImpl) { b.hold = true }
}

// answered is every verb://provider pair this attacher has a provider for, in
// order, for the message a caller gets when their origin names none of them.
// Sorted, so the list reads the same twice: the registry is a map.
func (b *AttacherImpl) answered() []string {
	keys := make([]string, 0, len(b.targets))
	for k := range b.targets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Attach implements Attacher.
//
// A failure unwinds everything already attached. The command is about to return
// an error, and a listener left behind would outlive it inside an embedding
// program.
func (b *AttacherImpl) Attach(ctx context.Context, origins Servable, log *slog.Logger) (Attached, error) {
	asked := newAsk()
	servers := &attached{exits: &exits{ch: make(chan []int, 1)}, asked: asked, attacher: b, servable: origins, ctx: ctx, log: log}
	for _, origin := range origins.All() {
		// Anything no provider claims is an address the tunnel dials itself.
		// http and https are the whole of that today; the origin parser
		// refuses every other scheme, so this is a pass-through rather than a
		// judgement.
		u := origin.URL()
		provider, served := b.targets[answers(v1.Scheme(u.Scheme), v1.Provider(u.Host))]
		if !served {
			if u.Scheme != "http" && u.Scheme != "https" {
				_ = servers.Close()
				return nil, fmt.Errorf("attach: nothing answers %s://%s, only %s",
					u.Scheme, u.Host, strings.Join(b.answered(), ", "))
			}
			continue
		}

		// The reference and the words after a program on the command line,
		// as the origin carries them.
		target, err := provider.Open(ctx, origin, log)
		if err != nil {
			_ = servers.Close()
			return nil, err
		}
		server, err := serve(ctx, target, b.banner(), b.logs, b.sinks, asked, b.hold, log)
		if err != nil {
			_ = target.Close()
			_ = servers.Close()
			return nil, err
		}
		servers.origins = append(servers.origins, attachedOrigin{at: origin.Index, srv: server})
		servers.exits.mu.Lock()
		servers.exits.servers = append(servers.exits.servers, server)
		servers.exits.mu.Unlock()
		server.session.setEnded(servers.exits.ended)
		log.Info("serving a reference as an origin", "reference", u.Host+u.Path, "scheme", u.Scheme, "origin", server.URL())
	}
	// A closer that can be shown on a console says so by carrying the method,
	// and only when it can: one origin in the whole run, and that one served.
	// Not merely one served origin — a shell beside a dev server is one
	// served origin among two, and a console that showed the shell would be
	// showing a viewer's-eye slice of a run whose face is the panel with both
	// tiles. That run gets the report on the console and the panel in a tab.
	// A caller then asks by type assertion and gets a straight answer, rather
	// than re-deriving from the origin list what was already decided here.
	// Recorded only once every origin is served, so a failure above leaves
	// origins as it was handed over. Only where each is dialed changes: a
	// token's scope is held against what the origin is, and a program served
	// over loopback http is still a program.
	for _, o := range servers.origins {
		origins.Serve(o.at, o.srv.URL())
	}
	servers.exits.mu.Lock()
	servers.exits.attached = true
	servers.exits.mu.Unlock()
	servers.exits.ended()

	if len(servers.origins) == 1 && origins.Len() == 1 {
		return sole{servers}, nil
	}
	return servers, nil
}

// sole is an attached list of exactly one, from a run of exactly one origin,
// which is the only shape that can put a terminal on a console: with several
// origins, served or not, a console has no way to say which it is watching and
// no room to watch them at once — that is what the public hostname, its routing
// parameter and the panel are for.
//
// A wrapper rather than a flag, because what a caller wants to know is whether
// to ask, and a method set is how Go says that. attached keeps show unexported
// to this file so the only way to reach it is through here.
type sole struct{ *attached }

func (s sole) Show(ctx context.Context, in io.Reader, out io.Writer) error {
	return s.attached.show(ctx, in, out)
}

// Attached is what an Attach call hands back: the servers it started, and the
// three things every one of them can do — be closed, be told the public
// addresses, and say when a viewer has asked the run to end.
//
// None of those is conditional, which is why they are here rather than
// discovered by type assertion one at a time. Exactly one thing is: an attached
// list of one served origin also carries Show, since that is the only shape a
// console can put on a screen. That one stays an assertion, because it is the
// only one that can answer no.
type Attached interface {
	io.Closer
	Announce(public []string)
	// Mirror copies every served origin's output to w a line at a time,
	// behind prefixes[index] (an origin with no prefix is not copied): the
	// run's own terminal, when no frame is drawn on it. Called before Start,
	// so nothing a program prints is missed.
	Mirror(w io.Writer, prefixes []string)
	// Exited delivers the exit statuses, in origin order, each time every
	// program these servers started has ended on its own (not for a restart).
	// Never, when they started none.
	Exited() <-chan []int
	// Start runs the programs these servers start (exec:// origins), which
	// wait for it so that they start knowing the tunnel's origin. Nothing
	// for a container, attached from the start, or a program already
	// running; safe to call more than once.
	Start()
	Done() <-chan struct{}
	// Terminal is the session serving origin index, false for an origin
	// this run dials rather than serves, or an index past the run.
	Terminal(index int) (Terminal, bool)
	// Add serves origin, a program or a container, while the run lasts,
	// and adds it to the run's origins at the next index, answering it as
	// added. A program starts at once. It lasts as long as the run and
	// does not count toward Exited.
	Add(origin v1.Origin) (v1.Origin, error)
	// Remove closes what Add served for origin, by its Index, ending its
	// program or its attach; nothing for an origin it does not serve.
	Remove(origin v1.Origin) error
	// AgentShell is the run's agent shell, origin, a program, served now
	// when the run serves none yet, and the one served when it does.
	AgentShell(origin v1.Origin) (*AgentShell, error)
}

// AgentShell is the run's agent shell: a program on loopback like the rest,
// held for Start when served before it, but never one of the run's origins,
// never mirrored and never what ends the run. Its terminal and where it
// answers are the one served, serving it first when it is not yet. A nil
// AgentShell is a run without one, and answers so.
type AgentShell struct {
	attached *attached
	origin   v1.Origin
}

// agentShellPrograms are the shells an agent shell runs as they are, by their
// file names: those whose syntax what is typed into it is written in. Any
// other runs sh in its place, and without sh there is no agent shell.
var agentShellPrograms = []string{"zsh", "bash", "sh", "ksh", "dash"}

// errNoAgentShell is what a nil AgentShell answers.
var errNoAgentShell = errors.New("attach: this run has no agent shell; it has one when started with -")

// Terminal is the agent shell's session, what the MCP terminal tools type
// into, served now when it is not yet.
func (a *AgentShell) Terminal() (Terminal, error) {
	server, err := a.served()
	if err != nil {
		return nil, err
	}
	return server.session, nil
}

// Program is the program the agent shell runs: the shell its origin names,
// or sh in its place.
func (a *AgentShell) Program() (string, error) {
	if _, err := a.served(); err != nil {
		return "", err
	}
	a.attached.mu.Lock()
	defer a.attached.mu.Unlock()
	return a.attached.agentShellProgram, nil
}

// At is where the agent shell's server answers, served now when it is not
// yet: its page, /alive, and the read-only /attach/watch.
func (a *AgentShell) At() (*url.URL, error) {
	server, err := a.served()
	if err != nil {
		return nil, err
	}
	return server.URL(), nil
}

// served is the agent shell's server, served on its first ask.
func (a *AgentShell) served() (*Server, error) {
	if a == nil || a.attached == nil {
		return nil, errNoAgentShell
	}
	return a.attached.serveAgentShell(a.origin)
}

// attached is every attach server an Attach call started, with the place in the
// origin list each of them took.
//
// The index is kept because that is the only thing that connects a server to
// the address it will answer on: the tunnel hands back one public URL and the
// origins are told apart by their routing parameter, so origin n's address is
// derived from n.
type attached struct {
	// mu guards origins, which Add grows while the run lasts, and the
	// agent shell, nil until it is first asked for; started is
	// whether Start has been called, after which nothing is held.
	mu         sync.RWMutex
	origins    []attachedOrigin
	agentShell *Server
	// agentShellProgram is the program the agent shell runs, once served.
	agentShellProgram string
	started           bool
	exits             *exits
	asked             *ask

	// What Add serves with: the attacher's providers and frame, the
	// run's origins, and the run's lifetime, not a caller's.
	attacher *AttacherImpl
	servable Servable
	ctx      context.Context
	log      *slog.Logger
}

// exits is where the programs one Attach started report ending, and where the
// run learns that all of them have.
type exits struct {
	mu      sync.Mutex
	servers []*Server
	ch      chan []int
	// attached is whether Attach has every server: a program that ends before
	// then is checked once it has.
	attached bool
}

// ended checks, as one program ends, whether every program has: if so their
// statuses go on ch, replacing any the run has not read.
func (e *exits) ended() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.attached {
		return
	}
	var codes []int
	for _, srv := range e.servers {
		code, program, over := srv.session.status()
		if !program {
			continue
		}
		if !over {
			return
		}
		codes = append(codes, code)
	}
	if codes == nil {
		return
	}
	select {
	case <-e.ch:
	default:
	}
	e.ch <- codes
}

// Exited is where the run learns every program has ended.
func (b *attached) Exited() <-chan []int {
	if b.exits == nil {
		return nil
	}
	return b.exits.ch
}

// show puts the one origin attached here on the given streams.
//
// Unexported, and reached only through the sole wrapper Attach returns
// when there is exactly one: an attached list of several has nothing to draw, and
// the length check that used to live here was a guard against a caller that
// can no longer exist.
func (b *attached) show(ctx context.Context, in io.Reader, out io.Writer) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.origins) != 1 {
		return fmt.Errorf("attach: %d origins to show, want exactly one", len(b.origins))
	}
	return b.origins[0].srv.Show(ctx, in, out)
}

// Done closes when a viewer of any of these origins asks the run to end. One
// channel for all of them, because what they are asking for is the process,
// which there is only one of — and literally one: every Server an Attach starts
// shares the same ask, so this is that channel and not a relay of several.
//
// Named for what a caller does with it rather than what fills it, so the
// select it belongs in reads the same way three times over: a context is
// done, a tunnel is done, and so is this.
//
// Callable more than once, and called that way: the run waits on this to know
// it should stop, and a console waits on it to tell a detach from an exit.
// That second caller is why the channel is shared rather than relayed. The
// console checks it the moment the frame has given the terminal back, in the
// same breath as the frame's own ask; a relay goroutine would not have run
// yet, and the console would leave "Press Ctrl+C to stop the tunnel..." on a
// prompt the run is about to walk away from.
func (b *attached) Done() <-chan struct{} {
	if b.asked == nil {
		return make(chan struct{})
	}
	return b.asked.ch
}

// Terminal is the session of the server that took index.
func (b *attached) Terminal(index int) (Terminal, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, o := range b.origins {
		if o.at == index {
			return o.srv.session, true
		}
	}
	return nil, false
}

// Add implements Attached: origin opened by the provider its scheme names,
// served on loopback, and only then added to the run's origins with that
// address, so the router never sees it undialable.
func (b *attached) Add(origin v1.Origin) (v1.Origin, error) {
	if b.attacher == nil || b.servable == nil {
		return v1.Origin{}, errors.New("attach: this run's origins are fixed")
	}
	u := origin.URL()
	provider, served := b.attacher.targets[answers(v1.Scheme(u.Scheme), v1.Provider(u.Host))]
	if !served {
		return v1.Origin{}, fmt.Errorf("attach: nothing answers %s://%s, only %s",
			u.Scheme, u.Host, strings.Join(b.attacher.answered(), ", "))
	}
	target, err := provider.Open(b.ctx, origin, b.log)
	if err != nil {
		return v1.Origin{}, err
	}
	a := b.attacher
	server, err := serve(b.ctx, target, a.banner(), a.logs, a.sinks, b.asked, false, b.log)
	if err != nil {
		_ = target.Close()
		return v1.Origin{}, err
	}
	b.mu.Lock()
	added := b.servable.AppendServed(origin, server.URL())
	b.origins = append(b.origins, attachedOrigin{at: added.Index, srv: server})
	b.mu.Unlock()
	b.log.Info("serving a reference as an added origin", "reference", u.Host+u.Path, "scheme", u.Scheme, "origin", server.URL(), "index", added.Index)
	return added, nil
}

type attachedOrigin struct {
	at  int
	srv *Server
}

// Remove implements Attached.
func (b *attached) Remove(origin v1.Origin) error {
	b.mu.Lock()
	var srv *Server
	for i, o := range b.origins {
		if o.at == origin.Index {
			srv = o.srv
			b.origins = slices.Delete(b.origins, i, i+1)
			break
		}
	}
	b.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Close()
}

// Close shuts every attach server down, and with it every container client
// they own. The first error is returned and the rest still close: a partial
// shutdown is worse than a lost error message.
func (b *attached) Close() error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var err error
	for _, o := range b.origins {
		if cerr := o.srv.Close(); err == nil {
			err = cerr
		}
	}
	if b.agentShell != nil {
		if cerr := b.agentShell.Close(); err == nil {
			err = cerr
		}
	}
	return err
}

// Mirror copies each server's output to w behind the prefix for its index.
func (b *attached) Mirror(w io.Writer, prefixes []string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	mu := &sync.Mutex{}
	for _, o := range b.origins {
		if o.at < len(prefixes) && prefixes[o.at] != "" {
			o.srv.session.mirror.Store(&mirror{mu: mu, w: w, prefix: prefixes[o.at]})
		}
	}
}

// Start runs every program a server here was holding for it, the agent
// shell's included.
func (b *attached) Start() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.started = true
	for _, o := range b.origins {
		o.srv.Start()
	}
	if b.agentShell != nil {
		b.agentShell.Start()
	}
}

// AgentShell implements Attached.
func (b *attached) AgentShell(origin v1.Origin) (*AgentShell, error) {
	agentShell := &AgentShell{attached: b, origin: origin}
	if _, err := agentShell.served(); err != nil {
		return nil, err
	}
	return agentShell, nil
}

// serveAgentShell is the agent shell's server: the one served, or origin
// served now when there is none yet.
func (b *attached) serveAgentShell(origin v1.Origin) (*Server, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.agentShell != nil {
		return b.agentShell, nil
	}
	if b.attacher == nil {
		return nil, errors.New("attach: this run serves no agent shell")
	}
	u := origin.URL()
	provider, served := b.attacher.targets[answers(v1.Scheme(u.Scheme), v1.Provider(u.Host))]
	if !served || u.Scheme != string(v1.ExecScheme) {
		return nil, fmt.Errorf("attach: an agent shell is a program, not %s", u.Redacted())
	}
	if !slices.Contains(agentShellPrograms, filepath.Base(u.Path)) {
		sh, err := exec.LookPath("sh")
		if err != nil {
			return nil, fmt.Errorf("attach: no agent shell: %s is not %s, and this machine has no sh", u.Path, strings.Join(agentShellPrograms, ", "))
		}
		b.log.Warn("the agent shell is sh", "not", u.Path, "reason", "what is typed into it is written for "+strings.Join(agentShellPrograms, ", "))
		origin = origins.NewOrigin(&url.URL{Scheme: string(v1.ExecScheme), Path: sh})
		u = origin.URL()
	}
	target, err := provider.Open(b.ctx, origin, b.log)
	if err != nil {
		return nil, err
	}
	a := b.attacher
	server, err := serve(b.ctx, target, a.banner(), a.logs, a.sinks, b.asked, a.hold && !b.started, b.log)
	if err != nil {
		_ = target.Close()
		return nil, err
	}
	b.agentShell, b.agentShellProgram = server, u.Path
	b.log.Info("serving the agent shell", "program", u.Path, "at", server.URL())
	return server, nil
}

// Announce gives each server the public address it answers on, taken from
// public by the index the origin had.
//
// It is what the root's Announce reaches. Declared on Attached, which the
// Attacher contract names, so a caller has it rather than having to ask for it:
// every attached list can be told its addresses, and an interface that says so
// is better than one a caller discovers by type assertion and a happy guess.
//
// A short list is not an error. It means the caller had fewer addresses than
// origins, and a server without one simply has nothing to show.
func (b *attached) Announce(public []string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, o := range b.origins {
		if o.at < len(public) {
			o.srv.Announce(public[o.at])
		}
	}
}

// Server is the loopback HTTP origin standing in for one Target.
type Server struct {
	target   Target
	session  *session
	listener net.Listener
	srv      *http.Server
	log      *slog.Logger
	// ctx is this Server's lifetime — the tunnel's, narrowed by a cancel of
	// its own — held rather than passed because the only place that needs it
	// is a handler, and a handler's signature is fixed. the attach handler
	// explains why a request's own context will not do.
	ctx    context.Context
	cancel context.CancelFunc

	// asked closes when a viewer asks the whole run to end. Not this origin's
	// own shutdown — that is cancel — but the process's: the frame offers it,
	// and what acts on it is the command, which is watching through Done.
	// Shared with every other Server the same Attach started; see ask.
	asked *ask
}

// ask is one channel for the process, closed the first time a viewer of any
// served origin asks the run to end. Every Server an Attach starts is handed the
// same one, so what an Attached's Done returns is the ask itself: closed on the
// asking goroutine, and already closed by the time the frame that asked has
// returned its terminal. attached.Done says why that timing is load-bearing.
type ask struct {
	once sync.Once
	ch   chan struct{}
}

func newAsk() *ask { return &ask{ch: make(chan struct{})} }

// close records the ask. Idempotent: every viewer of every origin reaches the
// same channel, and any of them may be the second to ask.
func (a *ask) close() { a.once.Do(func() { close(a.ch) }) }

// Show puts this origin's terminal on the given streams, as one more viewer
// of the same session. It returns when that viewer leaves or the run ends.
func (s *Server) Show(ctx context.Context, in io.Reader, out io.Writer) error {
	return s.session.viewLocally(ctx, in, out)
}

// Done closes when a viewer has asked the run to end — of this origin or of
// any other the same Attach started, since the ask is shared. The channel is
// never sent on and closes at most once, so a caller may select on it forever.
func (s *Server) Done() <-chan struct{} { return s.asked.ch }

// Serve binds a loopback listener and starts serving the terminal on it,
// returning as soon as the port is live so the tunnel never proxies to a
// socket that is not up yet.
//
// The address is 127.0.0.1 rather than a wildcard, deliberately. The page is
// unauthenticated by design — the tunnel hostname is the secret — so the local
// network is not somewhere it belongs. That is the whole of what the bind
// buys, and it is worth being precise about the half it does not: anything
// already running on this machine still reaches the port, a page loaded in the
// operator's own browser included. the attach handler's origin check is what
// covers that half, on the one route where it matters.
//
// asked is where a viewer's request to end the run lands, shared by every
// Server one Attach starts so that an Attached has one channel to offer; a caller
// starting a Server on its own passes newAsk().
//
// The Server takes ownership of target: Close closes both.
func Serve(ctx context.Context, target Target, banner string, logs logs.Log, sinks []Sink, asked *ask, log *slog.Logger) (*Server, error) {
	return serve(ctx, target, banner, logs, sinks, asked, false, log)
}

// serve is Serve, with hold for a program that waits for Start.
func serve(ctx context.Context, target Target, banner string, logs logs.Log, sinks []Sink, asked *ask, hold bool, log *slog.Logger) (*Server, error) {
	// This points klog at the tunnel's own logger, once per process.
	//
	// ServeAttach's machinery — cri-streaming and the wsstream underneath it —
	// logs through klog.Background(), which writes to stderr and has never heard
	// of --log-level. That silently breaks a documented promise: the flag's
	// default is silence, and Logger really does hand back a discard handler. The
	// line it breaks on is not an exotic one either. Any abrupt disconnect prints
	//
	//	E0827 17:37:35.563392 conn.go:353] "Error on socket receive" err="read tcp ...: connection reset by peer"
	//
	// and an abrupt disconnect is how sessions normally end: a killed browser, a
	// closed laptop, a dropped network, the Cloudflare edge reaping a connection.
	//
	// klog.SetLogger is process-global, which is the cost. It is the same trade
	// tunneld already makes and documents for pkgbrowser.Stdout/Stderr in
	// browser.BrowserImpl.Open (v1alpha1/browser) — a package global set on a
	// dependency's behalf, because owning the process's output is worth more
	// than leaving a global untouched. Routed here rather than in the command
	// so the guarantee holds for an embedding program that never executes the
	// command. The first Server's logger wins, which for a process with one
	// --log-level is the only logger there is.
	klogRouted.Do(func() { klog.SetLogger(logr.FromSlogHandler(log.Handler())) })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("attach %s: listen: %w", target.Name(), err)
	}

	// A cancel of our own, so Close means the same thing however it is
	// reached. The tunnel failing on its own cancels nothing — nobody
	// signalled — and neither srv.Close (which deliberately leaves hijacked
	// connections alone) nor target.Close (which only reaps idle transport
	// connections) reaches a live session. Without this, a Close on that path
	// leaves the session's goroutines and its daemon connection running until
	// the websocket idle timeout unwinds them. The binary exits and never
	// notices; an embedding program, which is the case Attach says it
	// cares about, keeps running.
	sctx, cancel := context.WithCancel(ctx)
	s := &Server{
		target:   target,
		listener: listener,
		log:      log,
		ctx:      sctx,
		cancel:   cancel,
		asked:    asked,
	}
	// One attach for the life of the Server, shared by every page that opens
	// it. Started here rather than on the first connection so a viewer never
	// waits on the target, and so what happened before anybody looked is on
	// the screen when they do.
	//
	// The frame offers an exit, and this is what it reaches: closing the ask
	// says a viewer asked, and nothing here acts on it — ending the run is the
	// command's to do, and it is watching.
	s.session = newSession(sctx, target, banner, logs, sinks, hold, func() {
		log.Info("a viewer asked the run to end", "target", target.Name())
		s.asked.close()
	}, log)

	mux := http.NewServeMux()
	// "GET /{$}" is the root exactly, not a prefix — an origin's stray request
	// gets a 404 rather than the terminal page a second time. GET also answers HEAD,
	// which is what the reachability probe sends.
	//
	// The page handler renders the terminal page. A render failure is logged
	// and answered with a plain error rather than a half-written page.
	//
	// watched is the page served as a watch page, at whatever address its
	// server gives it: it asks for its socket and its /alive under that
	// address. An origin's asks for them at the root, where its tunnel's
	// router takes them by the query alone.
	servePage := func(w http.ResponseWriter, watched bool) {
		var rendered strings.Builder
		// The notice is page chrome, not container output: it states how the
		// container was started, which was already true before the socket opened
		// and is not changed by anything printed after it. html/template escapes
		// it like any other value — it is our own prose, but it travels next to a
		// name the operator typed.
		//
		// notice names what a container was started without, or "" when it was
		// started with both -t and -i and there is nothing to explain.
		//
		// The wording names the docker run flag rather than the symptom, because
		// that is the lever: nothing tunneld can do fixes a container already
		// running without a TTY, and the reader's next move is to restart it.
		var notice string
		noticer, told := s.target.(Noticer)
		switch {
		case told:
			notice = noticer.Notice()
		case !s.target.TTY() && !s.target.Stdin():
			notice = "no TTY and no stdin (started without -it) — output only"
		case !s.target.TTY():
			notice = "no TTY (started without -t) — no line editing, no resize"
		case !s.target.Stdin():
			notice = "stdin closed (started without -i) — keystrokes go nowhere"
		}
		// Origin is what the frame puts in its top-left corner, said again
		// here because the overlay covers that corner: a page that has lost
		// its socket should still name what it was showing.
		//
		// What the button offers is not decided here. It depends on whether
		// the run is still going, which is not knowable when the page is
		// built and is exactly knowable when it is asked — see /alive.
		data := struct {
			Notice  string
			Origin  string
			Watched bool
		}{notice, s.target.Origin(), watched}
		if err := page.Execute(&rendered, data); err != nil {
			s.log.Error("attach render failed", "container", s.target.Name(), "error", err)
			http.Error(w, "attach: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := io.WriteString(w, rendered.String()); err != nil {
			s.log.Debug("attach write failed", "error", err) // visitor went away
		}
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { servePage(w, false) })
	mux.HandleFunc("GET /watch", func(w http.ResponseWriter, _ *http.Request) { servePage(w, true) })
	// Whether coming back is worth offering, asked after a socket has gone
	// rather than answered when the page was built: a page is served while the
	// terminal is live and read when it is not, and the two endings a viewer
	// sees are the same. Their own socket dropping — a lid, an idle timeout —
	// leaves a terminal that is still there, and the session ending on a
	// container leaves nothing at all.
	//
	// The answer is the word to put on the button, because there are three
	// outcomes and not two: reconnecting to a run still going is not the same
	// as starting a program over, and a page that called both of them the same
	// thing told somebody who had just detached from their shell that pressing
	// it would replace it.
	mux.HandleFunc("GET /alive", func(w http.ResponseWriter, _ *http.Request) {
		offer := s.session.offer()
		if offer == "" {
			w.WriteHeader(http.StatusGone)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, offer)
	})

	// The attach handler hands the request to ServeAttach, which owns the
	// websocket upgrade and the v4.channel.k8s.io framing on it.
	//
	// embedded is the page being framed by another, a panel's tile, which
	// says so by the path it dials: a panel shows the provider's messages
	// once, in its own bar, and a viewer drawing them again inside every tile
	// repeats the same warning down the page. Both paths are the same socket in every
	// other respect, the Origin check included.
	attach := func(w http.ResponseWriter, r *http.Request, embedded, watching bool) {
		// Refuse a handshake that came from somewhere else. A websocket is exempt
		// from the same-origin policy — new WebSocket() reaches any host the page
		// can resolve, with no preflight in the way — and the Handshake wsstream
		// installs replaces the one golang.org/x/net/websocket ships with: it
		// negotiates a subprotocol and looks at Origin not at all.
		//
		// So the bind in Serve is not the whole defence. Loopback keeps this page
		// off the local network; it does nothing about a page already running in
		// the operator's browser, which reaches 127.0.0.1 exactly as easily as we
		// do. Without this check, any tab they open can sweep ws://127.0.0.1:<port>
		// for something that speaks v4.channel.k8s.io and, on the first hit, hold
		// stdin and stdout to the container — no tunnel hostname needed.
		//
		// Host is what to compare against because it is the address the page was
		// served from, in all three shapes this origin is reached in: the public
		// hostname through the tunnel (cloudflared forwards the inbound Host rather
		// than rewriting it to the origin's), 127.0.0.1:port on a direct visit,
		// and the public hostname again inside a panel's frame, whose document
		// is served from it.
		//
		// An absent Origin passes, deliberately. A browser always sends one on a
		// handshake, so no Origin means a non-browser client — curl, a script, a
		// test — which was never the thing at risk here. Refusing it would break
		// them and buy nothing.
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "attach: cross-origin websocket refused", http.StatusForbidden)
				return
			}
		}

		// ServeAttach hands the Target r.Context(), and on this one handler that
		// context is a promise it cannot keep: Go cancels a request's context when
		// its handler returns, and this handler cannot return while ServeAttach is
		// still inside the Target. So the Target waits for a cancel that is
		// waiting for the Target. Nothing else rescues it either — the connection
		// is hijacked by the websocket upgrade, and http.Server.Close does not
		// touch hijacked connections.
		//
		// Deriving from the Server's own lifetime instead breaks the circle: a
		// tunnel shutting down cancels this before ServeAttach returns, which is
		// the only moment at which cancelling it is worth anything. Please do not
		// "simplify" this back to r.Context().
		ctx, cancel := context.WithCancel(s.ctx)
		defer cancel()
		if embedded {
			ctx = context.WithValue(ctx, embeddedKey{}, true)
		}
		if watching {
			ctx = context.WithValue(ctx, watchingKey{}, true)
		}

		r = r.WithContext(ctx)

		name := s.target.Name()
		opts := &remotecommand.Options{
			Stdin:  s.target.Stdin(),
			Stdout: true,
			// A TTY merges stdout and stderr at the source, so a second stream
			// would only ever be empty — and Kubernetes' own clients treat a
			// TTY session with a stderr channel as malformed.
			Stderr: !s.target.TTY(),
			TTY:    s.target.TTY(),
		}
		remotecommand.ServeAttach(w, r, s.session, name, "", name, opts,
			idleTimeout, remotecommand.DefaultStreamCreationTimeout,
			remotecommand.SupportedStreamingProtocols)
	}
	mux.HandleFunc("GET /attach", func(w http.ResponseWriter, r *http.Request) { attach(w, r, false, false) })
	mux.HandleFunc("GET /attach/embedded", func(w http.ResponseWriter, r *http.Request) { attach(w, r, true, false) })
	// A watcher's socket: the same terminal, read-only. What a watcher types,
	// pastes or scrolls into the program goes nowhere, and the frame offers
	// it neither quit nor restart.
	mux.HandleFunc("GET /attach/watch", func(w http.ResponseWriter, r *http.Request) { attach(w, r, false, true) })
	mux.HandleFunc("GET /attach/watch/embedded", func(w http.ResponseWriter, r *http.Request) { attach(w, r, true, true) })

	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		// No WriteTimeout: an attached terminal is a stream that may say
		// nothing for hours and is still perfectly healthy. idleTimeout on the
		// websocket is what reaps a dead one.
	}
	context.AfterFunc(ctx, func() { _ = s.Close() })

	go func() {
		if err := s.srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Error("attach origin failed", "container", target.Name(), "error", err)
		}
	}()
	return s, nil
}

// Announce tells the terminal the public address it answers on, which is what
// its frame shows in the corner. Before this it shows nothing there.
func (s *Server) Announce(public string) { s.session.announce(public) }

// Start runs the program this server starts, if it was holding it.
func (s *Server) Start() { s.session.start() }

// URL is the loopback address the tunnel proxies to.
func (s *Server) URL() *url.URL {
	return &url.URL{Scheme: "http", Host: s.listener.Addr().String()}
}

// Close ends every session, stops the origin and releases the target, in that
// order: cancelling first is what unblocks a Target parked in a read on a
// hijacked connection, which neither of the closes below can touch.
//
// It is safe to call twice, which it is: once from the context and once from
// the caller's defer. A context.CancelFunc is documented to tolerate it,
// http.Server.Close is idempotent, and a Target's Close is required to be —
// see Target.Close.
func (s *Server) Close() error {
	s.cancel()
	err := s.srv.Close()
	// The session before the target: it holds the stream the target is
	// serving, and closing it is what lets the target's own Close finish
	// rather than wait out an attach nobody is reading.
	if serr := s.session.close(); err == nil {
		err = serr
	}
	if terr := s.target.Close(); err == nil {
		err = terr
	}
	return err
}
