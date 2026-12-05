package v1alpha1

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/user"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cnuss/libtunnel"
	ltv1 "github.com/cnuss/libtunnel/v1"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/tunnel-pizza/tunneld/v0exp1"
	v1 "github.com/tunnel-pizza/tunneld/v1"
	"github.com/tunnel-pizza/tunneld/v1alpha1/attach/shell"
	"github.com/tunnel-pizza/tunneld/v1alpha1/auth"
	"github.com/tunnel-pizza/tunneld/v1alpha1/cache"
	"github.com/tunnel-pizza/tunneld/v1alpha1/console"
	"github.com/tunnel-pizza/tunneld/v1alpha1/display"
	"github.com/tunnel-pizza/tunneld/v1alpha1/logs"
	"github.com/tunnel-pizza/tunneld/v1alpha1/mcp"
	"github.com/tunnel-pizza/tunneld/v1alpha1/origins"
	"github.com/tunnel-pizza/tunneld/v1alpha1/pid"
	"github.com/tunnel-pizza/tunneld/v1alpha1/preflight"
	"github.com/tunnel-pizza/tunneld/v1alpha1/router"
	"github.com/tunnel-pizza/tunneld/v1alpha1/run"
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/netutil"
	"github.com/tunnel-pizza/tunneld/v1alpha1/util/stdioutil"
	"golang.org/x/term"
)

// WithName sets the built command's name — the verb in usage strings and
// what cobra matches when the command is mounted under another root. Unset,
// the name is v1.CommandName.
func WithName(name string) Option {
	return func(b *BuilderImpl) { b.name = name }
}

// WithOrigin seeds the local origins to expose, in order: the first is the
// default origin and each later one answers on a bare ?n parameter. Repeated
// options append. An origin argument on the command line replaces the whole
// seeded set rather than adding to it.
//
// A missing scheme implies http and a missing host implies localhost, so
// ":8000", "localhost:8000" and "http://localhost:8000" name one origin.
func WithOrigin(origins ...string) Option {
	return func(b *BuilderImpl) { b.origins = append(b.origins, origins...) }
}

// WithProvider sets the quick-tunnel provider host to mint against. Unset,
// the provider is v1.DefaultProvider.
func WithProvider(host string) Option {
	return func(b *BuilderImpl) { b.provider = host }
}

// WithLogLevel sets the tunnel's log level (debug|info|warn|error) on
// stderr. Unset, the level comes from v1.LogEnv, and silence if that is
// unset too.
func WithLogLevel(level string) Option {
	return func(b *BuilderImpl) { b.logLevel = level }
}

// WithIdentityProviders seeds the providers a run looks for a mint credential
// with, in order. The flag and v1.IdentityProvidersEnv both beat it.
//
// An empty list turns the lookup off, and a run that finds no credential mints
// anonymously — which is what every run did before there was anything to find.
func WithIdentityProviders(names ...string) Option {
	return func(b *BuilderImpl) { b.identityProviders = names }
}

// WithOpen settles whether a public URL is opened in a browser once the tunnel
// is live — the multiview panel when there is one, otherwise the default
// origin. Exactly one page is opened either way, since a fan of tabs is rarely
// what anyone wanted.
//
// Unset, and that is the ordinary case, the run works it out: see opening. The
// signals it reads are the ones a person would — a terminal to have been
// started from, a display to open on, a console already drawing the terminal —
// and they are right often enough that there is no flag for this and no
// environment variable either.
//
// This is the lever for the run they are wrong about, and for a program with
// an opinion of its own: a service embedding tunneld knows nobody is watching,
// however interactive its own streams look.
func WithOpen(open bool) Option {
	return func(b *BuilderImpl) { b.open = &open }
}

// WithMultiview sets whether the tunnel's own address answers with a panel
// framing every origin. It does nothing with a single origin, which has
// nothing to sit beside and keeps the bare address for itself. Unset, the
// behaviour is v1.DefaultMultiview.
func WithMultiview(multiview bool) Option {
	return func(b *BuilderImpl) { b.multiview = multiview }
}

// WithQR seeds whether a run prints its address as a QR code on stderr once
// the tunnel is up, for a phone to read off the screen. --qr and v1.QREnv
// both beat it. Unset, it prints none.
func WithQR(show bool) Option {
	return func(b *BuilderImpl) { b.qr = show }
}

// WithDetach seeds whether a run is left running in the background: this
// process starts it again in a session of its own and returns once its
// addresses are out, handing back the same run instead when it is already
// going. -d, --detach and v1.DetachEnv all beat it. It needs WithPid, which
// is how the run says it is up. Unset, a run stays in the foreground.
func WithDetach(detach bool) Option {
	return func(b *BuilderImpl) { b.detach = detach }
}

// WithList seeds whether the command lists the runs registered on this
// machine and exits. -l, --list and v1.ListEnv all beat it. It needs WithPid.
func WithList(list bool) Option {
	return func(b *BuilderImpl) { b.list = list }
}

// WithKill seeds whether the command stops the runs registered on this
// machine and exits. -k, --kill and v1.KillEnv all beat it. It needs WithPid.
func WithKill(kill bool) Option {
	return func(b *BuilderImpl) { b.kill = kill }
}

// WithSilent seeds whether a run prints only its address on stdout, once the
// tunnel is up, and none of its own lines on stderr: no banner, no map of
// origins, no spinner, no stop hint, and no frame or tab. Errors and the log
// still reach stderr. -s, --silent and v1.SilentEnv all beat it. Unset, a run
// prints everything.
func WithSilent(silent bool) Option {
	return func(b *BuilderImpl) { b.silent = silent }
}

// WithMCP seeds whether a run serves MCP on its stdin and stdout, for an MCP
// client that starts it as a stdio server. --mcp and v1.MCPEnv both beat it.
// Unset, it serves none there.
func WithMCP(serve bool) Option {
	return func(b *BuilderImpl) { b.mcp = serve }
}

// WithStdout redirects the help text and the version banner. Command passes
// it to the command's SetOut, so calling SetOut on the built command
// overrides this. Unset, output goes to the process's stdout.
//
// A running tunnel writes nothing there: its addresses go to stderr with the
// rest of what a person reads.
func WithStdout(w io.Writer) Option {
	return func(b *BuilderImpl) { b.stdout = w }
}

// WithStderr redirects the banner, the origin map, and the tunnel's logs.
// Command passes it to the command's SetErr, so calling SetErr on the built
// command overrides this. Unset, output goes to the process's stderr.
func WithStderr(w io.Writer) Option {
	return func(b *BuilderImpl) { b.stderr = w }
}

// Name returns the configured command name, defaulting to v1.CommandName.
func (b *BuilderImpl) Name() string {
	if b.name == "" {
		return v1.CommandName
	}
	return b.name
}

// flagEnv is the flag → environment variable registry: every flag with an
// env-expressible value, bound to the constant naming it in v1. Explicit
// rather than derived — viper's AutomaticEnv would mangle a name out of each
// flag, which puts the authority over the operator-facing strings in a key
// replacer instead of in v1, where the rest of this package's knobs are
// declared. It also keeps LogEnv spelled TUNNELD_LOG rather than the
// TUNNELD_LOG_LEVEL a derivation would produce.
// originsKey is what the origins variable binds to in the per-builder
// environment. It is not a flag name — origins have no flag — so it is spelled
// here rather than in flagEnv, which exists to pair flags with variables.
const originsKey = "origins"

// funcName is fn's name without its package or receiver, "pod" for b.pod: a
// method value's runtime name ends in "-fm".
func funcName(fn any) string {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	return strings.TrimSuffix(name[strings.LastIndex(name, ".")+1:], "-fm")
}

// splitList parses a list-valued variable: comma-separated, surrounding space
// trimmed, empty entries dropped so a trailing comma is not an origin. Comma
// is the separator the tunnel engine uses for its own list variables, and the
// reason an origin carrying one has to arrive as an argument instead.
func splitList(value string) []string {
	items := make([]string, 0, strings.Count(value, ",")+1)
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

var flagEnv = map[string]string{
	"provider":  v1.ProviderEnv,
	"no-cache":  v1.NoCacheEnv,
	"log-level": v1.LogEnv,
	"multiview": v1.MultiviewEnv,

	"identity-providers": v1.IdentityProvidersEnv,

	"qr":        v1.QREnv,
	"mcp":       v1.MCPEnv,
	"preflight": v1.PreflightEnv,
	"silent":    v1.SilentEnv,
	"detach":    v1.DetachEnv,
	"list":      v1.ListEnv,
	"kill":      v1.KillEnv,
}

// Command assembles the configured command. It is the terminal step; the
// command is built once and cached, so repeated calls return the same
// *cobra.Command rather than a second one with a second set of flags bound to
// these fields.
func (b *BuilderImpl) Command() *cobra.Command {
	b.commandOnce.Do(func() {
		name := b.Name()

		// Report the first collaborator New would have seeded and did not: a
		// BuilderImpl assembled as a bare struct rather than through New.
		// One check, here at the first place Command needs every
		// collaborator rather than inside RunE, so a bare struct is refused
		// before any flag is bound to a field nobody seeded.
		//
		// The cache is not among them: nil is a legal state there, and the
		// one --no-cache leaves a run in.
		//
		// A missing collaborator short-circuits with a minimal command whose
		// RunE returns the error and nothing else — no flag binding, no env
		// binding, so nothing downstream ever touches the nil field either.
		for _, c := range []struct {
			name    string
			missing bool
		}{
			{"browser", b.display == nil},
			{"attacher", b.attacher == nil},
			{"router", b.router == nil},
			{"motd", b.motd == nil},
			{"auth", b.auth == nil},
			{"log", b.log == nil},
			{"run", b.run == nil},
		} {
			if c.missing {
				err := fmt.Errorf("builder has no %s: construct it with New", c.name)
				b.command = &cobra.Command{
					Use:           name,
					SilenceUsage:  true,
					SilenceErrors: true,
					RunE: func(*cobra.Command, []string) error {
						return err
					},
				}
				return
			}
		}

		// Help is for the person about to run this, so it opens with what the
		// command is for and three lines worth pasting, and stops. The routing
		// contract, the served schemes and the +ws marker are in the README
		// and docs/reference.md, where there is room to say why.
		long := name + ` puts what is running on this machine on a public URL:
a port, a program, or a container. No account.

`
		examples := [][2]string{
			{":3000", "localhost:3000, on a public URL"},
			{"claude", "a terminal running claude, in a browser tab"},
			{":3000 bash", "a dev server and a shell, side by side on one URL"},
		}
		width := 0
		for _, e := range examples {
			width = max(width, len(name)+1+len(e[0]))
		}
		for _, e := range examples {
			long += fmt.Sprintf("  %-*s  %s\n", width, name+" "+e[0], e[1])
		}

		// What a bare run exposes. An embedder that seeded origins made them
		// this command's default, so help says which — otherwise the one
		// thing a seeded build does differently from a bare one is the one
		// thing --help does not mention. Unseeded, it is auto's.
		if len(b.origins) > 0 {
			long += "\nWith no origin arguments, this command exposes: " + strings.Join(b.origins, ", ") + "\n"
		} else {
			long += "\nWith no arguments at all, it shares your $SHELL, or another shell it finds.\n"
		}

		long += `
In a terminal's frame, Ctrl+K then q shows a QR code for a phone,
d detaches, and x ends the run.

Flags go before the origins. Addresses go to stdout, everything else
to stderr. More: https://github.com/tunnel-pizza/tunneld#readme`

		cmd := &cobra.Command{
			// [flags] spelled first, because that is where they go: flag
			// parsing stops at the first origin. Left out, cobra appends it
			// at the end, which is the one place a flag is not read.
			Use:   name + " [flags] [origin ...]",
			Short: "Put a local port, program, or container on a public URL",
			Long:  long,
			// Origins are the arguments, so any number is accepted here and
			// the count is judged in RunE, where a value from the environment
			// or a seed counts as well as one from argv.
			Args:          cobra.ArbitraryArgs,
			SilenceUsage:  true, // usage answers a flag error, not a tunnel failure
			SilenceErrors: true, // the caller prints the error, prefixed, exactly once
			// Persistent, so it also covers a subcommand — and placed here rather
			// than in RunE because cobra runs this hook ahead of required-flag
			// validation, which is what lets a variable satisfy a required flag.
			// Ahead of cobra's required-flag validation, so a flag satisfied
			// by its variable counts as supplied. Run calls the same thing,
			// for a caller who never executes the command.
			PersistentPreRunE: func(cmd *cobra.Command, _ []string) error { return b.applyEnv(cmd) },
			// RunE is the built command's body, and it is one line: everything it
			// does is Run, which a caller with no command reaches directly. The
			// context is cobra's, set by ExecuteContext, and it is the shutdown
			// handle either way.
			RunE: func(cmd *cobra.Command, _ []string) error { return b.Run(cmd.Context()) },
		}

		// Hand the configured writers to cobra rather than keeping a second
		// mechanism beside its own: SetOut/SetErr is where a *cobra.Command
		// records this, and OutOrStdout/ErrOrStderr then answer for the whole
		// command — help, usage, and the version banner as well as the URLs. A
		// caller that would rather set them on the built command still can, and
		// wins, being the later and more specific call.
		if b.stdout != nil {
			cmd.SetOut(b.stdout)
		}
		if b.stderr != nil {
			cmd.SetErr(b.stderr)
		}

		// Each flag binds over the field it defaults from, so a seeded value is a
		// default and an argv value overwrites it.
		// Each usage string names the flag's environment mirror, so --help doubles
		// as the reference for configuring a container. The registry behind those
		// names is flagEnv, declared above Command.
		// Negative, where the option behind it is positive: a command line says
		// what is unusual about this run, and an embedder configuring a
		// default should not have to read a negation twice.
		cmd.Flags().BoolVar(&b.noCache, "no-cache", b.noCache,
			"don't cache the tunnel spec: mint a fresh hostname every run [$"+v1.NoCacheEnv+"]")
		cmd.Flags().StringVar(&b.provider, "provider", cmp.Or(b.provider, v1.DefaultProvider),
			"quick-tunnel provider host to mint against [$"+v1.ProviderEnv+"]")
		// StringSlice rather than StringArray: applyEnv hands a variable's
		// value to pflag.SliceValue.Replace, and only the slice type splits
		// the comma-separated list the mirror carries.
		cmd.Flags().StringSliceVar(&b.identityProviders, "identity-providers", b.identityProviders,
			"identity providers to find a mint credential with, in order; empty sends none [$"+v1.IdentityProvidersEnv+", comma-separated]")
		cmd.Flags().StringVar(&b.logLevel, "log-level", b.logLevel,
			"tunnel log level on stderr: debug, info, warn, error (default: silent) [$"+v1.LogEnv+"]")
		cmd.Flags().BoolVar(&b.multiview, "multiview", b.multiview,
			"answer the tunnel's own URL with a panel framing every origin [$"+v1.MultiviewEnv+"]")
		cmd.Flags().BoolVar(&b.qr, "qr", b.qr,
			"print the address as a QR code on stderr once the tunnel is up [$"+v1.QREnv+"]")
		cmd.Flags().BoolVar(&b.mcp, "mcp", b.mcp,
			"serve MCP on stdin and stdout, for the MCP client that started this run [$"+v1.MCPEnv+"]")
		cmd.Flags().BoolVar(&b.preflight, "preflight", b.preflight,
			"check every network path a tunnel needs and exit, minting nothing [$"+v1.PreflightEnv+"]")
		cmd.Flags().BoolVarP(&b.silent, "silent", "s", b.silent,
			"print only the address on stdout, once the tunnel is up, and nothing else of tunneld's own [$"+v1.SilentEnv+"]")
		cmd.Flags().BoolVarP(&b.detach, "detach", "d", b.detach,
			"run in the background, handing the console back once the address is out [$"+v1.DetachEnv+"]")
		cmd.Flags().BoolVarP(&b.list, "list", "l", b.list,
			"list the runs registered on this machine and exit [$"+v1.ListEnv+"]")
		cmd.Flags().BoolVarP(&b.kill, "kill", "k", b.kill,
			"stop the runs registered on this machine, or the one a pid after it names, and exit [$"+v1.KillEnv+"]")

		// Docker's rule: options before the image. Flag parsing stops at the
		// first origin, and every word after it is positional — so the words
		// after a program are the program's, `tunneld claude --resume` runs
		// claude with --resume, and nothing has to guess whose flag a word
		// is. The cost is the one docker charges: tunneld's own flags go
		// first, and `tunneld :3000 --log-level debug` is `tunneld --log-level
		// debug :3000`. The environment is not argv and works anywhere.
		cmd.Flags().SetInterspersed(false)
		// The version subcommand prints the build banner and exits — the
		// build id of the binary plus the tunnel library it links against,
		// since that library is what actually speaks to the edge and a bug
		// report needs both numbers.
		//
		// The banner is written to OutOrStdout explicitly. cmd.Print and
		// friends route through OutOrStderr, which falls back to os.Stderr,
		// and a version a script cannot read off stdout is a version nobody
		// can pipe.
		cmd.AddCommand(&cobra.Command{
			Use:   "version",
			Short: "Print the " + name + " build identifier and exit",
			Args:  cobra.NoArgs,
			Run: func(cmd *cobra.Command, _ []string) {
				// Against the root's flags rather than this subcommand's:
				// applyEnv binds a variable onto the flag that mirrors it, and
				// the flags a run is configured by live on the parent. Without
				// this the banner would report a cache key for a run that
				// TUNNELD_NO_CACHE has already turned off. A bad value is the
				// run's error to report, not this one's — printing a version
				// is not the place to refuse.
				_ = b.applyEnv(b.command)
				fmt.Fprintln(cmd.OutOrStdout(), VersionLine(b.cached(b.Origins)))
			},
		})

		b.command = cmd
	})
	return b.command
}

// Run brings the tunnel up, reports the public URLs, and blocks until ctx is
// canceled or the tunnel fails. ctx is the shutdown handle — canceling it (a
// signal, in the binary's case) tears the tunnel down during startup as well
// as after, so this returns rather than hanging. A tunnel that fails on its
// own returns the cause.
//
// This is the command's body, and calling it is the other way in. A program
// that wants a tunnel and not a CLI configures the builder with options and
// calls this; it never assembles a command it will not show anybody, and
// never risks ExecuteContext parsing an os.Args it was not given. The binary
// goes the long way round, through Command and ExecuteContext, because a
// process shell is what cobra is for.
//
// The command is still where the streams and the flag values live, so this
// assembles it — Command is cached, so from inside RunE that is the same
// command already running. Reached directly, no argv has been parsed, so the
// origins are whatever the environment and the seeds settle on; reached
// through RunE, arguments have replaced them. Either way the environment is
// bound first: PersistentPreRunE does it for a command being executed, and
// applyEnv is idempotent, so doing it again here costs nothing and a direct
// caller is not the one path where env stops beating code.
//
// The engine is github.com/cnuss/libtunnel driving Cloudflare's edge in
// process — no cloudflared binary, no account, no DNS to configure.
func (b *BuilderImpl) Run(ctx context.Context) (err error) {
	cmd := b.Command()
	if err := b.applyEnv(cmd); err != nil {
		return err
	}
	stderr := cmd.ErrOrStderr()

	// Ahead of everything a run sets up: it needs no origins, no log file
	// and no logger, and opens nothing.
	// Informational whatever it finds: what failed is said on stderr, and the
	// process still exits 0, so a setup script running it is never failed by
	// the report.
	// Silent, the report is one JSON object on stdout instead, and nothing
	// on stderr.
	if b.preflight {
		out := cmd.OutOrStdout()
		if b.silent {
			return json.NewEncoder(out).Encode(preflight.New(b.provider, Version()).Run(ctx, nil))
		}
		if err := preflight.New(b.provider, Version()).Run(ctx, out).Close(out); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", cmd.Name(), err)
		}
		return nil
	}

	// -l needs no origins either: the runs are what the registry holds.
	// Silent, they are one JSON array on stdout, [] for none.
	if b.list {
		if cmd.Flags().NArg() > 0 {
			return errors.New("--list takes no origins: it lists every run")
		}
		if b.pid == nil {
			return errors.New("--list: this program does not register its runs")
		}
		runs, err := b.pid.Runs()
		if err != nil {
			return fmt.Errorf("--list: %w", err)
		}
		if b.silent {
			return pid.ListJSON(cmd.OutOrStdout(), runs)
		}
		if len(runs) == 0 {
			fmt.Fprintln(stderr, cmd.Name()+": no runs")
			return nil
		}
		pid.List(cmd.OutOrStdout(), runs)
		return nil
	}

	// -k stops runs, every one or the pid it is given, as Ctrl+C would.
	if b.kill {
		var only int
		switch args := cmd.Flags().Args(); {
		case len(args) > 1:
			return errors.New("--kill takes at most one pid: it stops every run, or the one it names")
		case len(args) == 1:
			n, err := strconv.Atoi(args[0])
			if err != nil || n <= 0 {
				return fmt.Errorf("--kill: %q is not a pid", args[0])
			}
			only = n
		}
		if b.pid == nil {
			return errors.New("--kill: this program does not register its runs")
		}
		runs, err := b.pid.Runs()
		if err != nil {
			return fmt.Errorf("--kill: %w", err)
		}
		if err := pid.Stop(stderr, cmd.Name(), runs, only); errors.Is(err, errors.ErrUnsupported) {
			return fmt.Errorf("--kill is not supported on %s yet", runtime.GOOS)
		} else if err != nil {
			return err
		}
		return nil
	}

	// A command after --: the run is started again with the words before it,
	// in a session of its own, and this process becomes the command, which
	// keeps its pid: PID 1 in a container, for an init such as systemd.
	if _, command := b.argv(); len(command) > 0 {
		if b.detach {
			return errors.New("--detach with a command after --: the command takes this process, so nothing is left to return")
		}
		// The run is started again from this process's own command line, as
		// -d starts it, with the command and its -- taken off the end.
		at := len(os.Args) - len(command) - 1
		if at < 1 || os.Args[at] != "--" || !slices.Equal(os.Args[at+1:], command) {
			return errors.New("a command after -- is handed off only from this process's own command line")
		}
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("--: %w", err)
		}
		return handoff(exe, os.Args[1:at], os.Environ(), command)
	}

	// -d: the run is started again in a session of its own and this returns
	// once it is up. That run is one a launcher waits on, so it never
	// detaches again.
	if b.detach && (b.pid == nil || !b.pid.Launched()) {
		return b.background(cmd, stderr)
	}

	// The run a command after -- was handed off from ends with it.
	ctx, handedOff := pid.HandedOff(ctx)

	// An MCP run's stdin and stdout are its client's (mcp.WithStdio), locked
	// before anything writes: the transport holds stdout alone, and what the
	// run, a library or a child would print there goes to stderr.
	var stdin io.Reader
	var stdout io.Writer
	if b.mcp {
		client, restore, err := stdioutil.LockStdout()
		if err != nil {
			return fmt.Errorf("--mcp: stdout: %w", err)
		}
		defer restore()
		stdin, stdout = os.Stdin, client
		cmd.SetOut(stderr)
	}

	// The logger: resolve the tunnel's log sink from the level the
	// command settled on — the --log-level flag, or v1.LogEnv bound
	// onto it by PersistentPreRunE. An unrecognized level is an
	// error either way: somebody typed it, and a silent downgrade
	// to info would hide the typo. Neither set is silence: a
	// library that logs uninvited pollutes its importer's output.
	//
	// Resolved first, ahead of the origins, because settling those
	// warns about the ones it drops and this is what those
	// warnings go to.
	log, err := b.logger()
	if err != nil {
		return err
	}

	// The origins this run exposes, settled argv > environment >
	// seed and parsed. Anything unusable was dropped with a
	// warning rather than failing the run, so what is left is what
	// the tunnel gets.
	origins := b.settle()

	// The run's log file, as soon as the run has a key to name it by: what
	// was logged settling the origins is written in first, and everything
	// after lands in it as it happens — a run that fails from here on leaves
	// a record of why. Closed last, after the teardown has logged.
	b.log.Open(origins)
	defer b.log.Close()

	// A run a hand-off left behind shares the command's terminal: from here
	// on its streams are its log's, the address and an origin's mirrored
	// lines included. Its log lines still reach the terminal until the run is
	// serving (serving), so a start that hangs or fails is seen where the
	// command's output is; after that, nothing it prints lands there but one
	// line should it end in an error, naming the log.
	serving := func() {}
	if handedOff {
		path := "none"
		if f := b.log.File(); f != nil {
			path = f.Name()
		}
		terminal, rerr := release(b.log.File())
		if rerr != nil {
			log.Warn("cannot let go of the command's terminal", "error", rerr)
		} else {
			b.logOut = terminal
			_, _ = b.logger()
			defer func() {
				b.logOut = nil
				b.log.Detach()
				if exit := (v1.ExitError{}); err != nil && !(errors.As(err, &exit) && exit.Quiet) {
					fmt.Fprintf(terminal, "tunneld: %v (log: %s)\n", err, path)
				}
				_ = terminal.Close()
			}()
		}
		serving = b.log.Detach
	}

	// A misspelled provider is an error, and it is worth finding out now:
	// everything below this opens something — a daemon connection, a
	// listener, a tunnel — and a typo should cost none of it.
	if err := b.identity.Known(b.identityProviders); err != nil {
		return err
	}

	// Registered once the run is known to be one, and before the mint, so
	// -k can end a run that is still coming up. Released last, after
	// everything below has torn down: the file is gone only once the run is.
	// Whether or not the spec is cached: --no-cache is about the hostname,
	// and a run that mints a fresh one is still a run -k should find. The
	// same run already going is refused here, before anything is minted.
	if b.pid != nil {
		release, err := b.pid.Register(origins, log)
		// A silent run started by -d says nothing of its own: what it was
		// refused for is handed back by the process that started it.
		if exit := (v1.ExitError{}); errors.As(err, &exit) && b.silent && b.pid.Launched() {
			exit.Quiet = true
			return exit
		}
		if err != nil {
			return err
		}
		defer release()
	}

	// Everything below opens something — the attach servers, the tunnel,
	// the browser probe — and all of it comes down with this when Run
	// returns, whichever way it returns.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// The cache this run reads and writes through. Off is a cache that finds
	// nothing and keeps nothing rather than a nil to test for, so the load
	// and the save below are one line each. A local rather than the field,
	// so a run started with --no-cache does not leave an embedder's builder
	// without a cache for the next one.
	spec := b.cache
	switch {
	case spec == nil:
		spec = cache.None{}
	case b.noCache:
		// --no-cache is about the hostname, not the control path: an
		// in-memory cache keeps the spec, the secret and .env for this run
		// and writes nothing, so a password still works.
		spec = cache.New(cache.WithDir(""))
	}
	b.runCache = spec

	// Every program the run starts learns where its spec file is, before
	// Attach, which is where a program not held for Start starts. Unset when
	// there is no file, so one inherited from a run this one was started
	// under is not passed on as this run's.
	if path := spec.Path(origins); path != "" {
		_ = os.Setenv(v1.SpecPathEnv, path)
	} else {
		_ = os.Unsetenv(v1.SpecPathEnv)
	}
	// Set below or by the run, once this run knows its origin.
	_ = os.Unsetenv(v1.HTTPOriginEnv)

	// A container is not an HTTP service, so tunneld serves one on
	// its behalf and records the loopback address on origins as where it
	// is dialed. What each origin is stays what the operator typed — it is
	// what the reported map and the panel show.
	attached, err := b.attacher.Attach(ctx, origins, log)
	if err != nil {
		return err
	}
	defer attached.Close()

	log.Info("tunneld starting", "version", Version(), "libtunnel", libtunnel.Version(), "origins", origins.Len())

	// The banner goes out before the tunnel is asked for a URL, not after it
	// answers. Minting is the slow part and the part that fails, and tying
	// the banner to success meant a start that failed printed nothing at all
	// — no version, no sign the program had run. Everything above this line
	// is configuration, so a bad flag or an origin that cannot be reached
	// still fails without one.
	if !b.silent {
		fmt.Fprintln(stderr, VersionLine(b.cached(func() Origins { return origins })))
	}

	// The provider travels by environment. From builds its own backend, so
	// there is no handle to set it on, and it is the same knob either way:
	// libtunnel reads the variable over a code-set host. Best effort — a
	// provider that cannot be set falls back to the default, which is where
	// an unset one would have gone anyway.
	if b.provider != "" {
		_ = os.Setenv(ltv1.CloudflareProviderEnv, b.provider)
	}

	// A microVM's hooks, on a listener of their own when one is named, for
	// as long as the run: never the router's, which the tunnel reaches.
	// Opened here, early, so the build's ready hook is answered while the
	// rest comes up, and before the run asks them when it may mint (see
	// run.WithHooks).
	if addr := os.Getenv(v1.HooksAddrEnv); addr != "" && b.hooks != nil {
		if _, err := b.hooks.Serve(ctx, addr); err != nil {
			return err
		}
	}

	// The credential the mint request carries, looked for at the first mint,
	// not here: a run that waits for its start must not carry one from
	// before. Once, since looking costs a subprocess. Nothing found is the
	// ordinary case: the mint is anonymous, as every mint was before this
	// existed.
	var credential struct {
		once  sync.Once
		token string
	}
	token := func(ctx context.Context) string {
		credential.once.Do(func() { credential.token = b.identity.Token(ctx, b.identityProviders, log) })
		return credential.token
	}

	// Several origins share one hostname, and which one a request reaches is
	// decided here rather than in the tunnel: the router serves ?n, the +ws
	// origin, the Referer and the cookie on a loopback address, with the
	// panel in front of it when there is one, and the tunnel forwards to that
	// one address. A lone origin is routed too — nothing to choose between, but
	// tunneld's /_tunneld/ control path answers on every tunnel.
	// Loaded here, before anything is routed, because the cache file is one
	// of the places the password comes from, and the password has to be in
	// place before a visitor can reach anything. The variable is registered
	// with the cache so a PATCH to .env checks and applies it the same way.
	loaded := spec.Load(cache.WithOrigins(origins), cache.WithLog(log), cache.WithAuth(b.auth),
		cache.WithMutable(v1.WWWAuthenticateEnv,
			func(v string) error { _, err := auth.Parse(v); return err },
			func(v string) { _ = b.auth.Set(v) }))

	// The password: the environment if the variable is set at all (set and
	// empty is a deliberate Public), else the file's line if it has one
	// (present and empty, likewise), else unset, which is public today and
	// what a provider default will fill. LookupEnv rather than viper, which
	// would read set-and-empty as unset. A value that does not parse stops
	// the run: a password the operator asked for and silently did not get is
	// worse than not starting. Read once and unset: every program the run
	// starts, the shell a viewer types into among them, would inherit the
	// hash, and a stale one once the password changes.
	value, set := os.LookupEnv(v1.WWWAuthenticateEnv)
	_ = os.Unsetenv(v1.WWWAuthenticateEnv)
	if !set {
		value, set = spec.Mutable(v1.WWWAuthenticateEnv)
	}
	if set {
		if err := b.auth.Set(value); err != nil {
			return fmt.Errorf("%s: %w", v1.WWWAuthenticateEnv, err)
		}
		spec.SetMutable(v1.WWWAuthenticateEnv, value)
	}

	// Compose output: with no frame to be drawn on the console, every origin's
	// lines reach stderr behind a prefix naming it — a program's or
	// container's output, a line per request for an address — as docker
	// compose up shows its services. Not for an MCP run, whose client reads
	// stderr as a log, and not with the multiview panel up for somebody at a
	// terminal, who watches the origins there. Set before any program starts,
	// so nothing is missed.
	panel := b.multiview && origins.Len() > 1 && display.IsInteractive(cmd)
	var requested []string
	if !b.mcp && !panel && b.console.For(attached, cmd) == nil {
		served, dialed := composePrefixes(origins, console.IsTerminal(stderr))
		attached.Mirror(stderr, served)
		requested = dialed
	}

	// A cached run knows its hostname from the spec it resumes, so the
	// programs it starts can start now, told the origin, rather than wait for
	// the tunnel. An uncached one leaves them to the run, which starts them
	// once the tunnel is up. After the password is unset, so none inherits it.
	var cached struct {
		Hostname string `json:"hostname"`
	}
	if json.Unmarshal([]byte(loaded), &cached) == nil && cached.Hostname != "" {
		_ = os.Setenv(v1.HTTPOriginEnv, "https://"+cached.Hostname)
		attached.Start()
	}

	// An MCP client closing stdin ends the run, as a signal would. It cancels
	// the run's context only: the router and the server outlive it until the
	// tunnel has drained.
	running, end := context.WithCancel(ctx)
	defer end()

	// The router lasts the run, not one tunnel: the run cancels it once it is
	// over and its tunnel has drained. It is stood up here, immediately before
	// the tunnel it is handed to, so nothing between the two can return and
	// leave it serving with no tunnel to end it.
	local, err := b.router.Route(ctx,
		router.WithOrigins(origins),
		router.WithWrap(b.display.Panel(b.multiview, origins, log)),
		router.WithRequestLog(stderr, requested),
		// The run's cached spec on the control path: the cache keeps the
		// origins it was loaded under, above, and saved under once the
		// tunnel is up. The tunnel secret guards it, and a grant the cache
		// issues may PATCH the password, from the provider's origin.
		router.WithCache(spec),
		router.WithAuth(b.auth),
		router.WithOrigin(b.origin),
		router.WithLog(log),
		router.WithMcp(mcp.New(
			mcp.WithContext(ctx),
			mcp.WithOrigins(origins),
			mcp.WithAttached(attached),
			mcp.WithCache(spec),
			mcp.WithLog(log),
			mcp.WithStdio(stdin, stdout),
			mcp.WithEnded(end),
		)),
		// TODO(#209): tell the operator when a visitor finds an origin that
		// is not listening, once per outage. The router logs every such
		// request at warn; showing it belongs here in the builder, at a point
		// where a line cannot land in the middle of a frame, not on the
		// request's goroutine deep in the router.
	)
	if err != nil {
		return err
	}
	ctx = running

	// kubectl debug -i: Ctrl+C ends kubectl and never reaches this process, so
	// a line on stdin is what stops the run, as a signal would.
	piped := isPod() && isPipe(cmd.InOrStdin()) && !b.mcp
	hint := stopHint
	if piped {
		var stop context.CancelFunc
		ctx, stop = context.WithCancel(ctx)
		defer stop()
		go func() {
			_, _ = cmd.InOrStdin().Read(make([]byte, 1))
			stop()
		}()
		hint = detachHint
	}
	// Ctrl+C is the command's that this run was handed off from.
	if handedOff {
		hint = ""
	}

	// The run takes its origins from a channel; the settled set is the only
	// one sent.
	settled := make(chan v1.Origins, 1)
	settled <- origins

	// A spec becomes a tunnel, the tunnel comes up and is shown, and the run
	// waits on it — the run's, start to end. What was settled above is handed
	// over with it, and so is everything a tunnel is shown through.
	return b.run.Run(ctx,
		run.WithSpec(loaded),
		run.WithTunnel(b.newTunnel),
		run.WithToken(token),
		run.WithHooks(b.hooks),
		run.WithServing(serving),
		run.WithUserAgent(UserAgent()),
		run.WithLocalURL(local),
		run.WithLog(log),
		run.WithCommand(cmd),
		run.WithOrigins(settled),
		run.WithAttached(attached),
		run.WithCache(spec),
		run.WithTracking(b.tracking()),
		run.WithDisplay(b.display),
		run.WithMultiview(b.multiview),
		run.WithConsole(b.console),
		run.WithMotd(b.motd),
		run.WithRouter(b.router),
		run.WithPid(b.pid),
		run.WithLogs(b.log),
		run.WithQR(b.qr),
		run.WithOpen(b.open),
		// A log line lands on top of a spinner, so a run with its logger on
		// gets the lines instead.
		run.WithSpinner(b.logLevel == "" && !b.silent),
		run.WithSilent(b.silent),
		run.WithPiped(piped),
		run.WithHint(hint),
		run.WithAuth(b.auth),
		run.WithReadyOnConnect(os.Getenv(v1.ReadyOnConnectEnv) == "true"),
	)
}

// applyEnv copies environment values onto the flags the command line did not
// set, which is what makes the precedence flag > env > default.
//
// A value that the flag refuses is an error wrapping v1.ErrInvalidEnv, naming
// the variable and the offending value: env beats code, so a typo'd override
// that silently fell back would be indistinguishable from one that worked.
//
// Idempotent, because two paths reach it: PersistentPreRunE for a command
// being executed, and Run for a caller who never executes one. A flag it has
// already set is marked Changed, and a Changed flag is skipped, so the second
// call does nothing — and a flag the command line set is skipped by the same
// test, which is the precedence rule itself.
func (b *BuilderImpl) applyEnv(cmd *cobra.Command) error {
	env := b.environment()
	var err error
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if err != nil || f.Changed || !env.IsSet(f.Name) {
			return
		}
		value := env.GetString(f.Name)

		// A repeatable flag takes the whole list at once. Replace, not
		// Append: the flag's default may be a seeded value, and the
		// environment overrides a seed rather than extending it — the same
		// rule pflag's stringArray applies to the command line.
		if slice, ok := f.Value.(pflag.SliceValue); ok {
			err = slice.Replace(splitList(value))
		} else {
			err = f.Value.Set(value)
		}
		if err != nil {
			err = fmt.Errorf("%s=%q: %w: %w", flagEnv[f.Name], value, v1.ErrInvalidEnv, err)
			return
		}
		// Marking it changed is what stops cobra from reporting a required
		// flag as missing when its variable supplied it.
		f.Changed = true
	})
	return err
}

// environment is this builder's environment binding, built on first use: every
// flag paired with the variable that mirrors it, plus the origins key that has
// no flag to hang off. Origins reads it as well as Command, and can be called
// on a builder whose command was never assembled, which is why it is built
// here rather than during assembly.
func (b *BuilderImpl) environment() *viper.Viper {
	b.envOnce.Do(func() {
		b.env = viper.New()
		for flag, envVar := range flagEnv {
			// BindEnv only errors when given no name at all, which the
			// registry above cannot produce.
			_ = b.env.BindEnv(flag, envVar)
		}
		// Origins are arguments rather than a flag, so they have no entry in
		// flagEnv and no flag for PersistentPreRunE to copy a value onto. They
		// get a key of their own, which Origins reads them back by.
		_ = b.env.BindEnv(originsKey, v1.OriginsEnv)
	})
	return b.env
}

// logger is the run's one logger, with what --log-level shows pointed at the
// level the command settled on — the flag, or v1.LogEnv bound onto it by
// PersistentPreRunE. An unrecognized level is an error: somebody typed it, and
// a silent downgrade to info would hide the typo. Unset shows nothing, since a
// library that logs uninvited pollutes its importer's output; the log's ring
// and file keep the run's lines either way.
//
// What it shows goes to the built command's own stderr, so logs never pollute
// the machine-readable URLs on stdout and an embedding program that called
// SetErr sees them where it is looking. Never os.Stderr directly — that is only
// where cobra falls back to when nothing was set.
//
// Called as often as anything needs the logger, and it is the same logger
// every time: what a call changes is where the shown lines go, which is
// whatever the command's stderr and level are now. The error says the level
// was refused, which is RunE's to report; a caller that only wants somewhere
// to warn (Origins) takes the logger and leaves the report to the run.
func (b *BuilderImpl) logger() (*slog.Logger, error) {
	if b.log == nil {
		return slog.New(slog.DiscardHandler), nil
	}
	if b.logLevel == "" {
		b.log.To(nil, 0)
		return b.log.Logger(), nil
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(b.logLevel)); err != nil {
		b.log.To(nil, 0)
		return b.log.Logger(), fmt.Errorf("%w: %q, want debug, info, warn or error (--log-level or $%s)", v1.ErrInvalidLogLevel, b.logLevel, v1.LogEnv)
	}
	stderr := b.Command().ErrOrStderr()
	if b.logOut != nil {
		stderr = b.logOut
	}
	var handler slog.Handler = slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level})
	if console.IsTerminal(stderr) {
		handler = logs.Pretty(stderr, level)
	}
	b.log.To(handler, level)
	return b.log.Logger(), nil
}

// Origins reports the local origins this command exposes, in order: the first
// is the default and each later one answers on a bare ?n routing parameter.
//
// Three layers settle argv > environment > seed, which is the precedence a
// flag has over its variable over its default. Each layer replaces the one
// under it rather than extending it: a caller that names origins means those
// origins, not those plus whatever the program was built with. Argv is read
// off the built command, so before it runs this reports what the environment
// or the seed would expose, and from inside the run it reports what did.
//
// Two shorthands are filled in, both of them what people actually type: a
// value with no scheme implies http, and a value with no host implies
// localhost, so ":8000", "localhost:8000" and "http://localhost:8000" are one
// origin written three ways.
//
// A bare word this machine can run is a program rather than a hostname, so it
// is rewritten under v1.ExecScheme before the http default claims it: `tunneld
// htop` exposes htop's terminal, not the unresolvable host "htop".
//
// Anything else is dropped with a warning rather than failing the run — an
// unparsable URL, a scheme that is none of http, https, v1.AttachScheme or
// v1.ExecScheme, a served value carrying more than a reference, a URL with no
// host at all. One typo used to take every other origin down with it, and the
// ones that work are what somebody is waiting on; the warning names the value
// that did not, which is what a person needs to fix it. A run left with no
// origins at all is still an error, reported by the command rather than here.
//
// A second origin claiming the websockets loses only its marker, not itself: a
// handshake carries nothing to tell two claimants apart, so the first one
// keeps the designation and the later one is exposed as the plain origin it
// otherwise is.
//
// The warnings go to the same sink and level as the tunnel's own logs, so an
// unset --log-level (or v1.LogEnv) means a dropped origin is dropped silently
// — the same silence everything else in a default run keeps.
// tracking is what this run settled on, keyed by the variable that names each
// knob, for the cache to write beside the spec.
//
// Settled rather than read back out of the environment, because most of these
// never arrive that way: `tunneld :3000 --log-level debug` sets no
// TUNNELD_LOG, and a file recording only what the environment happened to
// hold would be empty for the common run. The origins line is the cache's,
// from the run's origins as they are at each save.
//
// It is written and never read — Load takes the spec and nothing else. A cache
// that fed these back into the next run would pin a choice made once into
// every run afterwards, which is the rule the saved allowlist already keeps.
//
// PWD is here rather than on the origins because the cache has no business
// asking what directory a key was computed from, and in any run that is this
// process's own: both come from os.Getwd. An embedder that overrode the
// origins' directory is the one case where the two differ, and this line is
// then what the process was doing rather than what the key was made of.
//
// No credential belongs in this map. The mint token is the account's where a
// spec is one tunnel's, and nothing that names one is a knob a run settled.
func (b *BuilderImpl) tracking() map[string]string {
	out := map[string]string{
		v1.ProviderEnv:          b.provider,
		v1.LogEnv:               b.logLevel,
		v1.MultiviewEnv:         strconv.FormatBool(b.multiview),
		v1.NoCacheEnv:           strconv.FormatBool(b.noCache),
		v1.IdentityProvidersEnv: strings.Join(b.identityProviders, ","),
		v1.QREnv:                strconv.FormatBool(b.qr),
		v1.MCPEnv:               strconv.FormatBool(b.mcp),
		v1.SilentEnv:            strconv.FormatBool(b.silent),
	}
	// Facts about the run rather than knobs, so they carry no v1 constant and
	// nothing reads them back: which build wrote the file, and where it was
	// standing. A spec that stops replaying after an upgrade is a question
	// about the build that minted it, and the file is the only place left
	// holding the answer.
	out["TUNNELD_VERSION"] = Version()
	// libtunnel's number as well as tunneld's, for the reason the banner
	// carries both: it is what actually speaks to the edge, and a spec that
	// stops replaying is as likely to be its credential chain changing under
	// the file as anything in this repo.
	out["LIBTUNNEL_VERSION"] = libtunnel.Version()
	// Which machine wrote it. The key is the working directory and the
	// origins, so the same project path on two machines is the same filename:
	// on a synced directory, an NFS home or a volume mounted from more than
	// one host, they overwrite each other and nothing else in the file says so.
	if host, err := os.Hostname(); err == nil {
		out["HOSTNAME"] = host
	}
	// The shell as the environment gave it, which is where a run with no
	// origin of its own finds one. The origins line says whether that
	// happened; this says what it was reading when it decided, including on
	// the run where the answer was "nothing I can run" and no origin came of
	// it at all.
	out["SHELL"] = os.Getenv("SHELL")
	// The command line, raw and space-joined, argv[0] and all: the settled
	// knobs above say what the run resolved to, and this says what somebody
	// actually typed to get it —
	// which is the difference between "multiview was on" and "they passed
	// --multiview", and the only line that survives an embedding program
	// mounting tunneld under its own verb.
	//
	// Not quoted or escaped per argument, because a shell already ate one
	// layer of quoting and reconstructing it would be a guess. An argument
	// carrying a single quote of its own leaves a line no parser can read
	// back, which is why nothing reads these back and why a cache test pins
	// that such a line cannot cost the spec above it.
	out["CMD"] = strings.Join(os.Args, " ")
	// When, and which process. The file carries no clock otherwise — mtime is
	// it, and a rerun of the same tunnel overwrites in place, so what survives
	// is the last run rather than the first. A timestamp inside also survives
	// a copy or a restore, which mtime does not.
	//
	// The parent as well as this process, because tunneld is a thing other
	// programs run: a pid alone says a process wrote this and is now gone,
	// where a pid and its parent say what was driving it.
	out["TS"] = time.Now().Format(time.RFC3339)
	out["PID"] = strconv.Itoa(os.Getpid())
	out["PPID"] = strconv.Itoa(os.Getppid())
	if u, err := user.Current(); err == nil {
		// Both, rather than a name falling back to a number: a container user
		// often has only the uid, and where it has both they answer different
		// questions — which account, and which account the filesystem saw.
		out["USERNAME"] = u.Username
		out["UID"] = u.Uid
	}
	if wd, err := os.Getwd(); err == nil {
		out["PWD"] = wd
	}
	return out
}

// cached is origins when this run would cache them, and nil when it would
// not — what the build banner names, so it never reports a key for a file
// nothing will write. Asked of origins only then, and Run hands over the ones
// it settled: settling a bare run's again would probe the machine again.
func (b *BuilderImpl) cached(origins func() Origins) Origins {
	if b.noCache || b.cache == nil {
		return nil
	}
	return origins()
}

func (b *BuilderImpl) Origins() Origins { return b.settle() }

// settle is Origins as the list itself, which the attacher records each
// served origin's address on.
func (b *BuilderImpl) settle() *origins.OriginsImpl {
	// A refused --log-level is the run's error to report, not this one's; here
	// it just means the warnings below go nowhere.
	log, _ := b.logger()

	settled := b.origins
	if env := b.environment(); env.IsSet(originsKey) {
		settled = splitList(env.GetString(originsKey))
	}
	if args, _ := b.argv(); len(args) > 0 {
		settled = args
	}

	if len(settled) == 0 {
		return b.auto()
	}
	return origins.Parse(log, settled)
}

// auto is what a run exposes when no origin is given anywhere (no
// argument, no TUNNELD_ORIGINS, no WithOrigin seed): this machine's shell, as
// shell finds one. Empty when there is none.
func (b *BuilderImpl) auto() *origins.OriginsImpl {
	// A refused --log-level is the run's error to report; here it means the
	// lines below go nowhere.
	log, _ := b.logger()
	log.Info("autodetect: starting")

	detect := func(funcs ...func(v1.Logger) *origins.OriginsImpl) *origins.OriginsImpl {
		for _, fn := range funcs {
			log.Debug("autodetect", "fn", funcName(fn))
			if origins := fn(log); origins != nil {
				return origins
			}
		}
		return nil
	}

	detected := detect(b.agent, b.pod, b.shell)
	if detected == nil {
		log.Warn("autodetect: no origins detected")
		// Empty, not nil.
		return origins.New()
	}
	return detected
}

// shell is the shell a run with nothing else to expose exposes: $SHELL,
// else the first of shell.Shells on $PATH, else the one built into tunneld
// (v0exp1.Experimental().Builtin().Origin), so a run with no origin always has
// one — a container image that sets no $SHELL, a scrubbed CI environment, a
// $SHELL inherited from a host that names a shell the image does not have.
// The built-in one is an experiment, and a nil Builtin is that experiment
// turned off: the chain then ends at sh.
//
// Each shell passed over says why on the log, and the one chosen says which it
// is: a shell nobody named is the one choice here somebody will want
// explained. A $SHELL that names nothing runnable warns, since it was set and
// is wrong; one of those names missing from $PATH is ordinary, and debug.
//
// Each is parsed like any origin, but only once resolved: Parse reads a word
// it cannot resolve as an address, which would make a $SHELL naming nothing
// runnable a proxy to http://localhost/bin/nope. Empty when there is none.
func (b *BuilderImpl) shell(log v1.Logger) *origins.OriginsImpl {
	if sh := os.Getenv("SHELL"); sh == "" {
		log.Debug("$SHELL is not set; looking for another shell")
	} else if path, ok := origins.Resolve(sh); ok {
		log.Info("no origin given; exposing this machine's shell", "shell", path)
		return origins.Parse(log, []string{path})
	} else {
		log.Warn("not exposing $SHELL", "shell", sh, "reason", "it names no program that can be run; looking for another shell")
	}
	for _, name := range shell.Shells {
		if path, ok := origins.Resolve(name); ok {
			log.Info("no origin given; exposing this machine's shell", "shell", path)
			return origins.Parse(log, []string{path})
		}
		log.Debug("no shell of that name on $PATH", "shell", name)
	}
	builtin := v0exp1.Experimental().Builtin()
	if builtin == nil {
		log.Warn("not exposing a shell", "reason", "there is none on this machine, and the built-in one is turned off")
		return nil
	}
	origin, err := builtin.Origin()
	if err != nil {
		log.Warn("not exposing a shell", "reason", err)
		return nil
	}
	log.Info("no origin given and no shell on this machine; exposing the shell built into tunneld", "shell", origin.URL())
	return origins.Parse(log, []string{origin.URL().String()})
}

func (b *BuilderImpl) pod(log v1.Logger) *origins.OriginsImpl {
	listed := origins.New()

	is_linked := func() bool {
		envs := []string{"KUBERNETES_PORT_443_TCP_ADDR", "KUBERNETES_PORT_443_TCP_PORT"}
		for _, env := range envs {
			if os.Getenv(env) == "" {
				return false
			}
		}
		return true
	}

	// Where the kubelet mounts a pod's service account token, unless the pod
	// opts out (automountServiceAccountToken: false). An ephemeral container
	// (kubectl debug) never gets it. Asked of the file and never read: it is a
	// credential. No environment variable says it: Kubernetes sets none.
	has_sa := func() bool {
		info, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/token")
		return err == nil && !info.IsDir()
	}

	// The listeners this container shares the pod's network with but cannot
	// see the processes of: TCP sockets already listening that no process here
	// holds, as an ephemeral container (kubectl debug) or a sidecar finds them.
	// Each port once, none only on loopback, which stay private, and only
	// those that speak HTTP or HTTPS, as the URL to reach each. None without
	// /proc, which is anywhere but Linux.
	shares := func() []*url.URL {
		listeners := netutil.ForeignListeners(os.DirFS("/"))
		log.Debug("autodetect: foreign listeners", "addrs", listeners)
		reachable := netutil.ReachableListeners(listeners)
		log.Debug("autodetect: reachable listeners", "addrs", reachable)
		attachable := netutil.AttachableListeners(reachable, UserAgent())
		log.Debug("autodetect: attachable listeners", "urls", attachable)
		return attachable
	}

	if !isPod() {
		log.Debug("autodetect: not a pod")
		return nil
	}

	// TODO: decide what a token changes (a sidecar's shell, the Kubernetes
	// API), and what service links (enableServiceLinks) do.
	log.Info("autodetect: pod", "service_account", has_sa(), "service_links", is_linked())

	if shared := shares(); len(shared) > 0 {
		// The pod's apps first, so the bare address is one of them.
		for _, u := range shared {
			log.Debug("autodetect: adding a pod listener", "origin", u)
			listed.Add(origins.Parse(log, []string{u.String()}).All()...)
		}

		log.Debug("autodetect: adding a shell")
		if shell := b.shell(log); shell != nil {
			listed.Add(shell.All()...)
		}
	}

	// Nil, not empty, so detect goes on to the next way.
	if listed.Len() == 0 {
		return nil
	}
	return listed
}

func (b *BuilderImpl) agent(log v1.Logger) *origins.OriginsImpl {
	if !isAgent() {
		log.Debug("autodetect: not an agent")
		return nil
	}

	// FUTURE: we will allow agents to dynamically add and remove origins using MCP commands.
	listed := origins.New()

	if os.Getenv(debugEnv) == "true" {
		log.Debug("autodetect: debug mode enabled for agents, adding a shell")
		if shell := b.shell(log); shell != nil {
			listed.Add(shell.All()...)
		}
	}

	return listed
}

// composePrefixes is each origin's prefix for compose output, by index:
// served for the origins whose output is copied (programs and containers),
// dialed for the addresses whose requests are logged, "" in the other list.
// A program or container is named by its base name, an address on this
// machine by its port (":3000"), any other by its host; in a color of its own
// when color, cycling through six.
func composePrefixes(origins Origins, color bool) (served, dialed []string) {
	colors := []string{"36", "35", "33", "32", "34", "31"}
	served, dialed = make([]string, origins.Len()), make([]string, origins.Len())
	for _, o := range origins.All() {
		if o.Index < 0 || o.Index >= origins.Len() {
			continue
		}
		prefix := "[" + o.Name() + "] "
		if color {
			prefix = "\x1b[" + colors[o.Index%len(colors)] + "m[" + o.Name() + "]\x1b[0m "
		}
		if o.Scheme == v1.HttpScheme {
			dialed[o.Index] = prefix
		} else {
			served[o.Index] = prefix
		}
	}
	return served, dialed
}

// debugEnv is internal and unpublished: "true" gives an agent's run a shell.
// CONTRIBUTING lists what it changes.
const debugEnv = "TUNNELD_DEBUG"

// agentEnv is the environment an agent host gives what it starts: any one of
// them set makes a run an agent's.
var agentEnv = []string{
	"AI_AGENT",
	"CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_MESSAGING_SOCKET",
	"CLAUDE_CODE_MESSAGING_TOKEN",
	"CLAUDE_PROJECT_DIR",
	"CLAUDE_CODE_SESSION_ID",
	"CLAUDECODE",
	"CLAUDE_PLUGIN_ROOT",
	"CLAUDE_PLUGIN_DATA",
}

func isAgent() bool {
	for _, env := range agentEnv {
		if os.Getenv(env) != "" {
			return true
		}
	}
	return false
}

// background is how -d starts the run again; a test stands in for it.
var background = pid.Background

// handoff is how a command after -- is handed the process; a test stands in
// for it.
var handoff = pid.Handoff

// release is how a run a hand-off left behind lets go of the command's
// terminal; a test stands in for it.
var release = pid.Release

// argv is the run's words: the origins, and the command after the first --,
// none without one. A -- ahead of every origin is flag parsing's, which keeps
// where it was; one after an origin is still among the words, since parsing
// stops at the first.
func (b *BuilderImpl) argv() (origins, command []string) {
	flags := b.Command().Flags()
	args := flags.Args()
	if n := flags.ArgsLenAtDash(); n >= 0 {
		return args[:n], args[n:]
	}
	if i := slices.Index(args, "--"); i >= 0 {
		return args[:i], args[i+1:]
	}
	return args, nil
}

// background runs this executable again with its own arguments, left in the
// background once it is up, and says so: the summary on stderr, or, silent,
// nothing more than the address the run printed. The same run already going
// is handed back instead, its addresses on stdout.
func (b *BuilderImpl) background(cmd *cobra.Command, stderr io.Writer) error {
	if b.pid == nil {
		return errors.New("--detach: this program does not register its runs")
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("--detach: %w", err)
	}
	status, err := background(exe, os.Args[1:], os.Environ())
	already := errors.Is(err, v1.ErrRunning) && status.Pid > 0
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return fmt.Errorf("--detach is not supported on %s yet", runtime.GOOS)
	case err != nil && !already:
		return err
	}
	run := pid.Run{Pid: status.Pid}
	if runs, err := b.pid.Runs(); err == nil {
		for _, r := range runs {
			if r.Pid == status.Pid {
				run = r
			}
		}
	}
	if already {
		for _, address := range pid.Addresses(run) {
			fmt.Fprintln(cmd.OutOrStdout(), address)
		}
	}
	if !b.silent {
		pid.Summary(stderr, run, already, style(stderr))
	}
	return nil
}

// style is how the summary is painted on stderr: in color where it is a
// terminal that wants it, to its width.
func style(stderr io.Writer) pid.Style {
	s := pid.Style{Color: console.IsTerminal(stderr) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"}
	if f, ok := stderr.(*os.File); ok {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil {
			s.Columns = w
		}
	}
	return s
}

// isPod is whether this process runs in a Kubernetes pod's container, which
// the kubelet says in the environment of every one, ephemeral or not.
func isPod() bool {
	envs := []string{"KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT"}
	for _, env := range envs {
		if os.Getenv(env) == "" {
			return false
		}
	}
	return true
}

// isPipe is whether stdin is a pipe. In a pod's container that is kubectl
// debug -i (or a container's stdin: true): without it stdin is /dev/null, and
// with -t it is a terminal.
func isPipe(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeNamedPipe != 0
}

// stopHint is what a console with nothing left to draw is told. The addresses
// are printed, the tunnel is up, and from here the run is a block on a signal
// — which is worth saying out loud, because a terminal sitting at no prompt
// with no cursor looks the same whether it is waiting or wedged.
const stopHint = "Press Ctrl+C to stop the tunnel..."

// detachHint is stopHint for a run kubectl debug -i is attached to: Ctrl+C
// there ends kubectl and never reaches this process, and a line on stdin is
// what does.
const detachHint = "Ctrl+C detaches and leaves the tunnel running.\nPress Enter to stop the tunnel..."
