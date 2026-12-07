# Contributing

This document is for everyone working on `tunneld` — humans and AI agents alike.
It covers the layout, the local dev loop, the conventions that bite, and how a
change gets from a branch to a release.

## Where to find things

Deep-link by filename; line numbers will drift.

| Topic                                          | Source                                                           |
| ---------------------------------------------- | ---------------------------------------------------------------- |
| Process shell (signals → context → Execute)    | [`main.go`](./main.go)                                           |
| Stable interface (`Builder`)                   | [`v1/v1.go`](./v1/v1.go)                                         |
| `Origin`, `Scheme`, `Provider` (aliased in `v1`) | [`v1/origin/`](./v1/origin)                                    |
| Shapes in tunneld's answers that need nothing from `v1alpha1` (`Machine`, `Session`) | [`v1/types/`](./v1/types)                                   |
| `Err*` sentinels + env / default constants     | [`v1/v1.go`](./v1/v1.go)                                         |
| `New`, `BuilderImpl`, the internal contracts + options | [`v1alpha1/v1alpha1.go`](./v1alpha1/v1alpha1.go)                 |
| Builder options, `Command` (flags, env binding, the tunnel run), `Origins`, `flagEnv`, `publicURL` | [`v1alpha1/builder.go`](./v1alpha1/builder.go) |
| Version resolution + build banner              | [`v1alpha1/version.go`](./v1alpha1/version.go)                   |
| Origins, their key, the options that build one, `Parse`, `Resolve` and `servedSchemes` | [`v1alpha1/origins/`](./v1alpha1/origins) |
| Spec cache, one file per run (`Cache`)         | [`v1alpha1/cache/`](./v1alpha1/cache)                            |
| Choosing a tab or a console, browser launch, multiview panel, framing headers, template (`Display`) | [`v1alpha1/display/`](./v1alpha1/display) |
| Several origins behind one loopback address: `?n`, the `+ws` origin, Referer, the sticky cookie, the page for an origin nothing answers on, and the MCP server `WithMcp` puts on the control path (`Router`) | [`v1alpha1/router/`](./v1alpha1/router) |
| A run's tunnel from its spec to its end: the mint, the addresses and the map, the browser or the console, the save, the wait (`Run`) | [`v1alpha1/run/`](./v1alpha1/run) |
| `Target`, `Targets`, `Server`, the terminal frame, `Terminal` (a session as an agent types into and reads it), and the `Attacher` implementation | [`v1alpha1/attach/`](./v1alpha1/attach) |
| Docker provider of `Target` and `Targets`      | [`v1alpha1/attach/docker/`](./v1alpha1/attach/docker)            |
| Local-program provider, pty settings, the terminal shim (`ttyshim/`, rebuilt by `make ttyshim`), and pipes on a machine with no pseudo-terminals | [`v1alpha1/attach/shell/`](./v1alpha1/attach/shell)             |
| The MCP server served to agents on the control path | [`v1alpha1/mcp/`](./v1alpha1/mcp) |
| A microVM's hooks (`HooksService`: exec, run, output, files; the lifecycle hooks and `hooks.d`) on a listener of their own, and `HooksService` on the router too, behind the tunnel's secret, documented in [`docs/hooks.md`](./docs/hooks.md); the proto, and the Go and JavaScript generated from it by `make proto` (which needs Node, for `npx`), the JavaScript published as `@tunnel-pizza/tunneld-proto` | [`v1alpha1/hooks/`](./v1alpha1/hooks), [`proto/`](./proto), [`gen/`](./gen) |
| A run as a microVM's lifecycle hooks drive it: `Lifecycle`, which the hooks call and the run implements (`LifecycleImpl`), holding the first mint until the `run` hook | [`v1alpha1/lifecycle/`](./v1alpha1/lifecycle) |
| What every MCP tool shares, what each answers and how it refuses, and one package per tool | [`v1alpha1/mcp/tool/`](./v1alpha1/mcp/tool), [`v1alpha1/mcp/types/`](./v1alpha1/mcp/types), [`v1alpha1/mcp/errors/`](./v1alpha1/mcp/errors) and its [`refusals/`](./v1alpha1/mcp/errors/refusals), [`v1alpha1/mcp/tools/`](./v1alpha1/mcp/tools) |
| An MCP run's stdout held for its client alone: fd 1 copied for the transport, pointed at stderr | [`v1alpha1/util/stdioutil/`](./v1alpha1/util/stdioutil) |
| Where a run's spec, `.pid` and `.log` go: `$TUNNELD_CACHE_DIR`, else `<user cache dir>/tunneld` | [`v1alpha1/util/cacheutil/`](./v1alpha1/util/cacheutil) |
| Experiments: the only way in to what lives under `v0exp1/internal/` | [`v0exp1/v0exp1.go`](./v0exp1/v0exp1.go) |
| The shell built in for a machine with none (Elvish), and the commands it brings (u-root) | [`v0exp1/internal/shell/builtin/`](./v0exp1/internal/shell/builtin) |
| Ring of tunneld's own log lines (`logs.Log`)   | [`v1alpha1/logs/`](./v1alpha1/logs)                             |
| Messages of the day: parsing, and rendering for the frame and the panel (`Motd`) | [`v1alpha1/motd/`](./v1alpha1/motd) |
| Password protection: the challenge, PBKDF2 checks, the cookie, the login page (`Auth`) | [`v1alpha1/auth/`](./v1alpha1/auth) |
| Drawing a served terminal on the local console  | [`v1alpha1/console/`](./v1alpha1/console)                        |
| godoc examples                                 | [`v1alpha1/example_test.go`](./v1alpha1/example_test.go)         |
| What a person running it reads first, and Acknowledgements | [`README.md`](./README.md)                          |
| The Acknowledgements section held to `go.mod` and the pages' jsDelivr pins | [`readme_test.go`](./readme_test.go) |
| Every origin form, the frame, flags and environment in full | [`docs/reference.md`](./docs/reference.md)          |
| Embedding: the options, `Run`, the `v1` surface, the examples table | [`docs/embedding.md`](./docs/embedding.md)  |
| e2e harness + runner                           | [`e2e/e2e_test.go`](./e2e/e2e_test.go)                           |
| Worked examples                                | [`examples/`](./examples)                                        |
| Sample pages the examples serve                | [`examples/sites`](./examples/sites)                             |
| Build / lint / test commands, `THIRD_PARTY_LICENSES` (`make licenses`) | [`Makefile`](./Makefile)                 |
| npm launcher: finds the platform binary, hands it the process; refusing an ambiguous line | [`v1/v1.cjs`](./v1/v1.cjs) |
| How a run is found and handed back: `<key>.pid` for `npx tunneld -k` and `-l`, `-d`'s start and signal, the summary | [`v1alpha1/pid/`](./v1alpha1/pid) |
| The launcher's tests, under `node --test` (part of `make test`) | [`v1/v1.test.cjs`](./v1/v1.test.cjs)                  |
| npm manifest (version stays 0.0.0; the tag is the release) | [`package.json`](./package.json)                          |
| Claude Code plugin: its manifest (own version, bumped by hand) and MCP servers | [`claude-plugin/`](./claude-plugin)       |
| The repo's plugin marketplace, the same as tunnel.pizza's | [`.claude-plugin/marketplace.json`](./.claude-plugin/marketplace.json) |
| OpenCode plugin: the npm package's export, the Claude Code plugin's servers in OpenCode's shape (`opencode plugin add tunneld`) | [`opencode-plugin/index.ts`](./opencode-plugin/index.ts) |
| Release + skip release regex                   | [`.github/workflows/ci.yml`](./.github/workflows/ci.yml)         |
| The light check for a PR stacked on another branch | [`.github/workflows/pr.yml`](./.github/workflows/pr.yml)     |
| CodeQL scan                                    | [`.github/workflows/codeql.yml`](./.github/workflows/codeql.yml) |
| OpenSSF Scorecard scan                         | [`.github/workflows/scorecard.yml`](./.github/workflows/scorecard.yml) |
| Dependabot config                              | [`.github/dependabot.yml`](./.github/dependabot.yml)             |
| Cosign verification recipe                     | [`SECURITY.md`](./SECURITY.md)                                   |
| Orientation for AI agents                      | [`CLAUDE.md`](./CLAUDE.md)                                       |

## Module layout

The module root is the `tunneld` command; the library tiers sit under it with
stable/alpha versioning:

```
github.com/tunnel-pizza/tunneld           — package main. Signals → context →
                                            Execute, and nothing else.
github.com/tunnel-pizza/tunneld/v1        — stable Builder contract, Err*
                                            sentinels, env / default constants.
github.com/tunnel-pizza/tunneld/v1alpha1  — current implementation: command
                                            assembly, the tunnel it runs, the
                                            version resolution. May change
                                            between alpha revisions.
```

Application code constructs from `v1alpha1` (`v1alpha1.New(opts...)`) and matches
errors against `v1`. There is no façade re-exporting both: a constructor has to
import what it constructs, `v1alpha1` already imports `v1` for the sentinels,
and Go does not allow the cycle.

`main.go` stays thin on purpose. Everything the command *does* — flags, help
text, validation, the tunnel — is assembled by the builder, so another program
can embed tunneld as a subcommand of its own with
`v1alpha1.New(v1alpha1.WithName("expose"))`
and get the identical behaviour. A feature that only works when tunneld is
`os.Args[0]` is a feature in the wrong package.

## Design conventions

Conventions, not machinery — nothing here enforces them.

**Surface/engine split.** `v1.Builder` is only what a caller calls once the
builder exists: `Command` and `Name`. Everything `Command`'s `RunE` composes
that owns an external effect — the edge, the disk, the daemon, the browser, an
HTTP probe — is an internal contract in
[`v1alpha1/v1alpha1.go`](./v1alpha1/v1alpha1.go): `Cache`, `Display`,
`Attacher`, `Router`, `Console`, `Identity`, `Motd`, `Pid`, `Log`, implemented respectively by
`cache`, `display`, `attach`, `router`, `console`, `identity`, `motd`, `pid`, `logs`. The tunnel itself is `libtunnel.From`, called directly: with
`From("")` minting fresh there is one call and nothing to choose between, so
no contract stands in front of it — only `WithTunnelFactory`, the seam a test
drives a fake through. `Origins` is not among them: it maps a value to
a value, so it is a type in [`v1/v1.go`](./v1/v1.go) with one implementation in
`v1alpha1/origins` and no option to swap it. Each
has one implementation, named `XImpl`, in its own `v1alpha1/<name>`
subpackage, seeded by `New` and replaceable with the matching `With*` option —
except `Pid`, which `New` leaves nil: being found and ended by `npx tunneld -k`
is the binary's, so `main.go` passes `pid.New()` and an embedder opts in.
A function that maps a value to a value (`publicURL`, `Version`) gets no
interface — origin parsing, for instance, sits at the top of `Command`'s
`RunE` rather than behind a contract of its own. The assertion block in
`v1alpha1.go` is where a default that drifts from its contract fails — at
build, not at the first run.

A function with one caller is inlined; the doc comment stays where the body
went.

**One way to configure anything.** `v1.Option[T]` is `func(T)`. Every package
aliases it to its own `Option`, exposes `With*` constructors returning it, and
its `New(opts ...Option)` applies its defaults first and the caller's after —
later wins. That holds for the builder's flag seeds, the contract injectors
and each implementation's tunables alike, and a package with no tunables still
takes the variadic so adding one changes no caller. An option is a plain
function, so it can be applied anywhere a setter used to be called: `New`
seeds its own defaults with the same `With*` options a caller passes —
`WithMultiview(v1.DefaultMultiview)` goes through the same `v1.Apply` path as
a caller's own `WithMultiview(false)`.

**Command assembles once.** `Command` is guarded by `commandOnce` (see
[`v1alpha1/v1alpha1.go`](./v1alpha1/v1alpha1.go)) and that is correctness, not
an optimization: the command's flags bind *over* the builder's own fields, so a
second assembly would register a second set of flags against the same storage.
If a knob ever needs the same protection, give it its own `sync.Once` — one per
knob, not one shared "frozen" flag, so an unrelated late configuration is not
silently dropped.

**Seeds are defaults, not settings.** Every `With*` option's value becomes the default
of the flag that binds over it, so an argv value always wins. That is what lets
an embedder supply a working origin (`WithOrigin`) while leaving the user free
to override it. Origins are the arguments rather than a flag, so the same rule
is applied by hand in `RunE`: argv replaces the variable, which replaces the
seed.

**Every implementation is a `v1alpha1/<name>` subpackage.** One per contract,
unconditionally — `cache`, `browser`, `attach` — and the `v1alpha1`
root stays implementation-agnostic:
`New`, the contracts, the options and `Command`. A second implementation of a
contract gets a subpackage of its own beside the first. The same applies to
anything with a world of its own: [`v1alpha1/panel`](./v1alpha1/panel) is a
panel, a template and header surgery, none of which the root needs to know
about. A `go:embed`ed asset settles it on its own — the directive cannot reach
outside its package, so the template has to live beside the code. This keeps a backend's
dependencies out of the import graph of anyone using a different one, and gives
each backend a natural home for its own `TUNNELD__<IMPL>_<KNOB>` environment
variables (see the naming rules in [`v1/v1.go`](./v1/v1.go)).

## Local development

Requires Go 1.27.3 or later — the floor comes from `libtunnel`, the tunnel engine
(see the comment in [`go.mod`](./go.mod)).

```sh
git clone https://github.com/tunneld-it/tunneld.git
cd tunneld
make test     # unit tests, Go and the npm launcher's (needs Node 20+); never opens a tunnel
make e2e      # builds the binary and every example, drives their offline paths
make binary   # build ./tunneld for the host
npm run dev -- -d :3000   # the launcher against dist/'s binary for the host, built first
```

`npm run dev` builds only this machine's `dist/` binary (`make host`) and runs
the launcher on it, so trying a launcher change is one line rather than a
publish.

The container tests under [`v1alpha1/attach/`](./v1alpha1/attach) skip
themselves unless a Docker daemon answers *and* the `alpine` image is already
local, so `make test` goes green on a machine that has neither — and a skipped
test proves nothing. To actually run them, start Docker and `docker pull
alpine` once; CI's `docker` lane does exactly that.

Run it against a local service:

```sh
go run . http://localhost:3000 http://localhost:4000
```

Or run an example, which seeds its own origins:

```sh
make run basic
make run multi-origin
```

`go run` rather than a make target wherever flags are involved: make reads a
leading `--` as one of its own options and refuses. The `run` target takes an
example *name*, which is a bare word, so it works — `make run basic --provider x`
does not.

## Test layout

Three tiers, each with a distinct job — don't blur them:

- **`*_test.go` next to the code** — unit tests: anything with fabricated
  inputs or fakes, however elaborate. Includes fuzz targets and the godoc
  examples in [`v1alpha1/example_test.go`](./v1alpha1/example_test.go).
- **`examples/`** — real-world, simple-ish API usage written for humans. An
  example demonstrates; it never asserts. Assertion logic belongs in `e2e/`.
- **`e2e/`** — the harness builds the `tunneld` binary and every example
  binary, and drives them. If a check can pass without executing a binary, it
  is a unit test, not e2e.

One tier mints a real tunnel, and only one row in it does. Everything up to the
mint — parse, validate, refuse or proceed — is covered without the public
internet, which is why most e2e cases drive a binary with `--help` or `version`
and assert on what comes back: an example is a network program that would
otherwise mint a hostname and block forever.

The `basic` row is the exception, and it earns the hostname. It starts the
example for real, waits for the address on stdout, fetches it back through the
edge, and interrupts it — the one check that tunneld actually carries traffic
rather than merely reporting that it opened something. A live row is expensive
and can be rate limited by the provider, so it runs for whoever is developing
and on a single CI cell. Two reasons not to mint belong to the machine and are
applied to every live row: `-short`, which is how a run without the internet
opts out (`go test -short ./e2e`), and Windows, which cannot deliver
`os.Interrupt` to a child and so cannot assert the teardown. Anywhere else is the row's own `skip` function. Its
assertions are a `[]func(t *testing.T, r *runner)` run in order, each reading
what it needs out of the buffered streams, so one can be dropped or reordered
without touching the others.

Test the *thing*, not the incident: name a test after the behaviour it pins
(`TestFlagReplacesSeededURLs`), and let its doc comment say why that behaviour
matters. Internal (`package v1alpha1`) and external (`package v1alpha1_test`)
test files coexist in one directory — reach for the external form by default,
and the internal one only to cover unexported behaviour.

### One test file per source file

A test file mirrors its source file and takes its name: `something.go` is
tested by `something_test.go`, and that is the only test file for it. Don't
mint a second file per topic, per concern, or per test style —
`version_internal_test.go`, `builder_edge_cases_test.go`,
`env_validation_test.go` all name a *use case* rather than a source file, and
none of them should exist.

The pull is real, so it's worth naming why we resist it. A topic-named file
looks tidy the day it's added and stops being findable a month later: the tests
for one symbol scatter across files whose names only their author can predict,
nothing tells you which file a new test belongs in, and two files quietly grow
overlapping coverage of the same function. Pairing with the source file removes
the judgment call — there is exactly one answer, and it's the same answer every
time.

If a test file grows unwieldy, that's a signal about the *source* file, not the
test file. Split the source, and the tests split with it along the same seam.

When a bug sends you looking for somewhere to put its test, the answer is
always the `_test.go` beside the file that had the bug, as another case in the
table that already covers that function. Use cases are what table rows are for;
files are for code.

`readme_test.go` at the root follows the same rule rather than breaking it:
`README.md` is a source file too, and its test sits beside it. What it holds
is the Acknowledgements section against `go.mod` and against the versions the
pages load from jsDelivr, so a new dependency fails `make test` until the
README says what it is for.

`v1/v1.test.cjs` is the same rule in Node's spelling: `v1/v1.cjs` is the one
source file that is not Go, so its tests sit beside it under the name
`node --test` looks for, and run with the rest under `make test`.

Two deliberate exceptions:

- **`v1alpha1/example_test.go`** — godoc examples. `example_test.go` is an
  established Go idiom and renders as documentation on pkg.go.dev, so it keeps
  its name.
- **`e2e/`** — a test-only package, so there's no source file to pair with.

One consequence worth knowing: a source file whose tests need both unexported
access and an outside-the-package view still gets one test file, so it is
`package <pkg>` (internal) and the external view is covered elsewhere.
[`v1alpha1/builder_test.go`](./v1alpha1/builder_test.go) is that case — it
reaches `flagEnv` and the fakes behind `Command`'s tunnel run, so the whole
file is internal, and the genuine consumer's view is covered by `e2e`.

## Before you push

- `gofmt -w .`
- `go vet ./...`
- `make test`
- `make e2e`

Or `make all`, which is all of the above plus the Windows cross-build.

CI runs the same on every PR, and adds one lane `make all` leaves out:

- `make race` — the unit packages under the race detector, the same list as
  `make test`. It sits outside `make all` because it is the only target
  needing a C toolchain: the detector links through cgo, so the target
  overrides the `CGO_ENABLED=0` the rest of the Makefile exports. The
  workflow runs this exact target, so a race CI finds reproduces locally with
  the same command. The e2e package stays out: its harness builds the binaries
  it drives with a plain `go build`, so the detector would instrument the
  harness and never the code under test.

## Conventions that bite

Easy to get wrong from the diff alone:

- **Origins are arguments, and they settle in `RunE`.** There is no flag to
  bind them to, so `Command` binds `TUNNELD_ORIGINS` under a key of its own and
  `RunE` applies argv > variable > seed by hand. Each layer replaces the one
  under it; none merges into it.
- **`TUNNELD_ORIGINS` splits on commas** — a single variable has no other way
  to carry a list, and viper does not split one for you. Argv does not split at
  all, which is the mirror's one limitation: an origin carrying a literal comma
  has to arrive as an argument.
- **`TUNNELD_DEBUG` is internal.** It is not a flag, not in `flagEnv`, not
  in the cache file's tracked settings, and not in the reference: it exists
  for developing the plugins. Set to `true`, it changes one thing: a run that
  an agent started (any variable in `agentEnv` set) with no origins given
  detects the shell, as a bare run outside an agent would, instead of
  nothing. That shares the machine's shell on a public address the moment
  the agent's MCP client starts the run, so it never ships in a plugin's
  `mcp.json`.
- **Flag variables are applied in `PersistentPreRunE`, not `RunE`.** Cobra runs
  that hook *before* `ValidateRequiredFlags`, which is the only reason a
  variable alone can satisfy a required flag. Marking `f.Changed` there is the
  other half.
- **The `?n` routing parameter must stay bare.** `https://host/?1` routes to
  origin 1; `?1=x` is application data the router forwards untouched. See
  `publicURL` in [`v1alpha1/builder.go`](./v1alpha1/builder.go).
- **Routing is tunneld's, not the tunnel's.** The tunnel is handed one URL —
  the router's loopback address, a lone origin's run included — and every
  rule that picks an origin lives in
  [`v1alpha1/router`](./v1alpha1/router), with the panel in front of it
  (#176). The `+ws` marker comes off the scheme in the parser and is kept
  as an index on the `origins` type (not on `v1.Origins`, which embedders
  implement), handed to `Router.Route`; no URL downstream carries it, and a
  check that needs to know about it is a check reading the wrong thing
  (#173). The router lives until the tunnel's `Done`, not the run's
  context: the tunnel drains what the edge sent it for a grace period, and
  each of those requests comes through the router. `/_tunneld/` is tunneld's
  own (`router.ControlPath`): the router's mux answers it — `ping` today —
  and a path under it never reaches an origin. Only that prefix goes through
  the mux, since a `ServeMux` redirects unclean paths and would rewrite what
  origins are sent.
- **An origin nothing answers is a 503 with a page, and only a failed dial
  is.** The router's `ErrorHandler` answers a dial that nothing took —
  refused, no route, timed out — with `unreachable.html`, or a line of text
  for anything but a browser loading a page: a 503 with `Retry-After`,
  `no-store` and `X-Tunneld-Unreachable`. A 503 because the edge paints its
  own page over an origin's 502, where a 503 is expected through with its
  body; the marker because the page asks after the origin with a `HEAD` and
  has to tell tunneld's 503 from the app's own. Anything else stays the bare
  502 — something is listening — and nothing from the request is read into
  either answer. The page reloads itself, so the multiview panel leaves it
  alone: the panel retries a gateway's status, and 503 is not one, which is
  what keeps two things from reloading one tile. The router never writes to
  the console: it logs every failed dial at warn. `Router.Unanswered` dials
  the http origins once the tunnel is up, and the builder logs what it finds;
  showing either to the person who ran the command is the builder's, from one
  place, still to do (#209).
- **The panel answers the tunnel's bare address, and every condition narrowing
  that is load-bearing.** `Display.Panel` answers only path `/`,
  an *empty* query, a top-level document, and no same-host referer. Drop the
  path check and the panel swallows every `/app.js` an origin serves; loosen
  the query check to "no routing index" and an OAuth callback at `/?code=…`
  lands on a page of frames; drop the Sec-Fetch check and it draws itself
  inside its own tiles; drop the referer check and a `fetch` from an origin
  page gets HTML. See [`v1alpha1/display`](./v1alpha1/display).
- **The framing-header removal must stay narrowed to the panel's own frames.**
  The unframer drops `X-Frame-Options` and CSP's `frame-ancestors` so a tile
  is not blank, and it runs only on a request the panel reads as a tile,
  gated on `Sec-Fetch-Dest` being a frame *and* `Sec-Fetch-Site` being
  `same-origin`. Widening either condition would strip a real protection from
  top-level visits or hand another site the ability to frame somebody's
  tunnel. Everything else in a policy is preserved directive by directive;
  the scrub happens in `WriteHeader`, because headers are immutable after the
  first write.
- **The page's CSS is layout only.** Colour, type, borders and radius come
  from Basecoat; the CDN build ships component classes without Tailwind's
  utilities, so the rule of thumb is that a style earns its place only when no
  class can supply it. Both CDN URLs carry a subresource-integrity digest —
  recompute it (`openssl dgst -sha384 -binary <file> | openssl base64 -A`) when
  bumping the version, or the page silently loses its stylesheet.
- **The default origin is `?0`, not a bare URL, whenever there is more than
  one.** Routing falls back to the referring page and then to a sticky cookie,
  so a plain address stops reaching origin 0 once a browser has visited `?1`.
  Only an explicit index clears a previous choice. A lone origin has nothing to
  route between and keeps the plain URL — which is why `publicURL` takes the
  origin count.
- **A running tunnel splits its report across both streams**: each public
  address goes to stdout, one per line and nothing else, and the origin that
  address reaches goes to stderr beneath it, along with the banner and every
  log line. stdout also carries the help text and `tunneld version`, so all
  three stay pipeable.
- **An address reaches exactly one stream.** stdout carried bare URLs once
  while stderr carried a full map, so every address printed twice wherever both
  streams landed together, and the `os.SameFile` de-duplication that hid it
  could only see one descriptor being literally the other — which a container's
  two pipes are not, so it never fired in the place it mattered. Printing an
  address on one stream and its origin on the other is what replaced that;
  don't put an address back on stderr without solving the duplication first.
- **`examples/` is intentionally duplicated, except for the pages.** Each
  `main.go` is a copy-pasteable starter and stays standalone — don't refactor
  the wiring into a shared helper. The sample HTML in
  [`examples/sites`](./examples/sites) is the deliberate exception: nobody
  copies those, and one of each means a fix to the scrolling or the sticky
  header lands everywhere instead of drifting between examples.
- **e2e builds its binaries at runtime**, so the test cache can't see source
  changes — `make e2e` passes `-count=1` to force a rebuild.
- **Skip-release token must be line-anchored.** The regex in
  [`ci.yml`](./.github/workflows/ci.yml) (`resolve tag` step) is
  `^[[:space:]]*\[skip release\][[:space:]]*$`. Inline prose mentions are safe;
  a standalone line in the commit body opts out.
- **Cosign / Scorecard tags are annotated.** `ossf/scorecard-action` publishes
  annotated tags; pinning the tag-object SHA fails Sigstore verification
  ("imposter commit"). Pin to the commit underneath (see existing entries in
  [`scorecard.yml`](./.github/workflows/scorecard.yml)).

- **A mint credential is found, never made.** `v1alpha1/identity` has
  `attach`'s shape for `attach`'s reason: a list the operator wrote, dispatched
  by name to providers that each know a different kind of machine. The package
  owns the `Provider` contract, the name-keyed registry, the lookup — every
  provider asked at once, the first in the list to find one winning — and the
  `LIBTUNNEL_TOKEN` rule; a provider is a directory under it
  (`identity/github`, `identity/anthropic`), and adding one touches neither the builder nor either
  contract. The builder's `Identity` contract has two methods because the two
  questions are asked at two moments — `Known` before `Attach` opens anything, so
  a typo costs nothing, and `Token` just before the mint, so a run that fails
  earlier never pays for a `gh` subprocess. `Token` returns no error: a
  provider that finds nothing has not failed, and the run mints anonymously
  either way. The credential itself is never logged, never put in an error, and
  never written to the spec cache — debug says which provider answered, never
  what. The `gh` subprocess needs `Cmd.WaitDelay` and not just a context:
  cancelling kills `gh`, but its children inherit the pipe `Output` reads, and
  `Output` blocks until every writer closes it, so a grandchild outliving its
  parent holds the call open for as long as it runs.

### Container origins

`v1alpha1/attach/` serves an `attach://dockerd/` origin as a browser terminal, and
`v1alpha1/attach/docker/` is the provider behind it. The split is
load-bearing: `attach` knows HTTP and the `v4.channel.k8s.io` stream protocol
and nothing about Docker, and `docker` is the reverse. Another provider
implements `attach.Target` — five methods, four of its own plus the embedded
`remotecommand.Attacher`'s `AttachContainer` — and `attach` does not change.

`docker.TargetImpl` is that provider, and `shell.TargetImpl` is the second:
a local program run on a pseudo-terminal. What opens one by reference —
`TargetsImpl.Open` in either — sits behind `attach`'s own `Targets` contract,
which is how `attach.AttacherImpl.Attach` is tested with a stub and no daemon.

**A served origin is spelled by verb, provider, reference.** The scheme says
what tunneld does — `attach`, `exec` — the authority says where it does it, and
the path is what it does it to. `attach://dockerd/api` and a future
`exec://dockerd/api` are the same daemon asked for different things;
`exec:///usr/bin/htop` and a future `exec://dockerd/api` are the same thing
asked of different places. The empty authority is this machine, which only
`exec://` has.

**One provider, one pair.** `Targets.Scheme()` and `Targets.Provider()` are the
whole of the dispatch: `WithTargets` keys providers by the pair each one says
it answers (`answers()` builds that key, and both sides call it, so a provider
cannot be registered under a key no origin can produce), and `Attach` looks the
pair up rather than branching on it. A pair no provider claims and a scheme
that is not `http`/`https` is an error there, naming what *is* answered —
dialing `exec:///usr/bin/htop` as an address would mint a hostname in front of
nothing. `Target.Origin()` is the other half: the provider spells the whole
origin, because the parts join differently with and without an authority, which
is why neither scheme is spelled anywhere in `frame.go`.

**The reference is the path, and the authority decides how much of it.** With a
provider named, the leading separator belongs to the URL rather than the
reference — `attach://dockerd/api` is the container `api`. Without one the path
is a filesystem path and keeps every byte, because an absolute path has to be
the URL's path: `url.URL` percent-escapes the separators of a host. `Attach` is
the one place that rule lives. The parser resolves a bare word to its absolute
path for the same reason the origin carries it: it then names the same program
on any machine that reads it.

**An authority with nothing after it is looked up as a program first.**
`exec://htop` cannot be a provider being asked for something — there is nothing
to ask for — so the reading that can succeed wins over the one that cannot. The
lookup is `origins.Resolve`, held in the `servedSchemes` table rather than called
by name in the loop, so whatever the bare-word shorthand accepts, `exec://`
accepts.

The parser has to agree about which schemes are served, and `servedSchemes` in
[`v1alpha1/origins/origins.go`](./v1alpha1/origins/origins.go) is that list. A scheme added to
one and not the other is an origin the parser drops before the attacher ever sees
it, or one the attacher refuses after the parser waved it through.

A provider does not read its own stream. `attach.CopyOutput` does, and it is
where the wire format is agreed: raw with a terminal, and Docker's 8-byte
multiplexing header without one, since a provider that has no terminal has two
streams to carry over one. It is also where the several ways a transport
spells "the stream ended" — EOF, a closed socket, a closed file, `EIO` from a
pseudo-terminal — become the nil that says an attach finished normally.

The assertion that a provider satisfies `Target` and `Targets` lives in the
provider, never beside the interfaces: both providers import `attach`, so
naming one from there is an import cycle.

Two things there will bite if you change them without knowing why:

- **The page builds its socket URL as `"/attach" + location.search`.** A
  websocket handshake carries no `Referer`, so the router cannot route it as a
  subresource and would fall back to the sticky `tunneld-origin` cookie,
  which is last-write-wins across tabs. Drop the suffix and two container tiles
  fight over one socket.
- **`attach.AttacherImpl.Attach` serves an origin in place.** It records the
  loopback address on the origins with `Serve`, so `Dialable()` stays the same
  length and order as `All()`: index *n* means origin *n* for `?n` routing,
  `publicURL`, the reported map and the multiview tiles, and the origin keeps
  its scheme, which a token's scope is held against.
- **One attach per `Server`, not per page.** `attach.session` opens the target
  once, so a refresh is not an event the container can see. Every byte goes
  through a terminal emulator, and a viewer arriving late renders the screen —
  cells, cursor, scrollback — rather than replaying the bytes that once
  produced it. Replaying bytes into a fresh terminal is what used to leave the
  app and the browser disagreeing about where the cursor was, so the app's next
  redraw landed at the wrong origin and drew over the restored screen.
- **One frame per viewer, one emulator between them.**
  [`attach/frame.go`](./v1alpha1/attach/frame.go) is a Bubble Tea model
  rendering the emulator that [`session.go`](./v1alpha1/attach/session.go)
  feeds. Per viewer, because command mode is per viewer — a shared model would
  put everyone into it when one person opened it — and because a frame
  that is new renders a whole screen, which is what a late joiner needs anyway.
  The split is worth keeping: `session.go` is locks, pipes and goroutines,
  `frame.go` is a value type with none of them.
- **A frame has no terminal to measure.** Its output is a websocket, so the
  renderer's first size report is zero, and a renderer that believes it has no
  rows draws none. The frame waits `sizeGrace` before answering, because the
  session's settled size is a guess about *somebody else's* window: answered at
  once, a joining viewer's first frame is a box of the wrong width with the
  cursor somewhere inside it, redrawn as soon as the page says how big it
  actually is. Nothing is the better first frame, and the renderer paints
  nothing at zero on its own. The answer still has to come as a message rather
  than a size pushed in from outside — whichever landed second would win, and
  when that is the zero nothing is ever drawn again.
- **The frame composes into a buffer, and everything is copied in.** Neither
  `vt.Emulator.Draw` nor `uv.StyledString.Draw` clips to the area it is handed
  — both clip to the *screen* — so drawn straight into the frame's buffer,
  anything larger than its area paints over the border and out of the window.
  That is the ordinary path, not a corner case: a viewer whose window shrinks
  renders once with the new pane and the old emulator. Both go through a buffer
  of their own size and are blitted, which is also what makes a label truncate
  instead of erasing the border to its right.
- **The public address arrives after the servers do.** An
  `attach://dockerd/` origin is attached *before* the tunnel is minted — its
  loopback address is what the tunnel is handed to proxy to — so at the only
  moment `Attach` could be told where it answers from outside, nobody knows.
  The run calls `Announce` on the `Attached` that `Attach` returned once `public`
  is known, with one address per origin, indexed the way `display` was.
- **The build line is configuration, the address is an announcement.** Both are
  root knowledge a subpackage cannot work out, but the banner names the command
  — which an embedding program renames — and versions the root resolves from
  build information, and none of it changes while the process runs. So it
  arrives through `attach.WithBanner` at construction, where the address has to
  arrive later through `Attached.Announce`.
- **A hyperlink needs both ends.** The frame marks its address with OSC 8, the
  build line arrives with tunneld's name marked the same way (a link to
  tunnel.pizza, built by `frameLine` in the root), and `index.html` sets
  xterm's `linkHandler` — without one xterm underlines the link and does
  nothing when it is clicked, which is worse than not marking it. The handler
  opens with `noopener,noreferrer`: noopener because the container's output
  reaches this terminal and an origin that printed its own OSC 8 would
  otherwise be handed a reference to the window, and noreferrer because a
  Referer carries the page's hostname, the tunnel's only credential, to
  whatever site the link names. The page's `<meta name="referrer">` says the
  same for everything it loads, which costs nothing only because its own
  requests route by the `?n` in `location.search`, never by a Referer.
- **The page needs the WebGL renderer, and it is not an optimization.** xterm's
  DOM renderer draws every cell as text in a clipped row, which a full-screen
  program's box drawing does not survive: at the page's font size U+2502
  carries 16.5px of ink through a 15px row, so a vertical rule loses its ends
  once per row and reads as dashes, and a fractional cell advance puts each
  row's glyphs on different device pixels so the rightmost columns stop lining
  up. The addon draws box-drawing and block characters itself, sized to the
  cell. xterm's own `customGlyphs` option says it "doesn't work with the DOM
  renderer"; VS Code's terminal is the same library making the same choice.
  Loading it is allowed to fail — a context the machine will not give, a GPU
  that takes it back later — and disposing falls back to the DOM renderer,
  which is a worse terminal and still a terminal.
- **A cursor is drawn only when the program wants one.** The emulator answers
  with a position whether or not anything should be shown there, and a
  full-screen program hides the cursor at startup and then leaves the position
  wherever its last write ended. `session.watch` records DECTCEM and the frame
  asks before drawing, or the cursor skates around the screen on every redraw.
- **Everything the terminal says about itself is in the debug log.**
  `session.said` logs one line per sequence at debug — kind, cmd, data, set —
  because the only way to learn what a given app sends is to watch one send
  it. Claude Code, for instance, sets no title at its login screen but does
  once a session is running.
- **A terminal has a title and a subtitle, and they are not the same thing.**
  The window title (OSC 2) is the title; the tab title (OSC 1) is the subtitle.
  A prompt framework sets the first to the running command's whole line and the
  second to its name; an app setting both with one OSC 0 sets them identically.
  The frame joins them when they differ and says one when they do not, and the
  same pair names the browser tab through `View.WindowTitle` — ahead of the
  origin, because a tab loses its end and a row of them all starting
  `attach://dockerd/` would say nothing.
- **A title is arbitrary text from somebody else's program.** It is drawn over
  the top border, so anything in it that measures wide and paints blank —
  control characters, zero-width joiners, a byte that is not a character —
  clears the border and leaves a hole in the box. `frame.title` drops invalid
  UTF-8 and then reduces what is left to printable runes, before any of it is
  measured.
- **What an app says about itself is read before the emulator sees it.** A
  container's output does not go straight to the emulator: `sink.Write` feeds
  `attach/scan.go`, a 7-bit byte scanner that owns every OSC and reports every
  private-mode CSI. It exists because the emulator's own parser cut the data —
  `x/ansi` ends an OSC string at a raw `0x9C`, which is also a UTF-8
  continuation byte, so `✳` (`E2 9C B3`), `“` (`E2 80 9C`) and `末` (`E6 9C
  AB`) in a title were split mid-character and the tail printed to the screen
  (#66). Filed upstream as charmbracelet/x#848, fixed by PR #946, unmerged; the
  module is `x/ansi`, not `x/vt`. The scanner never treats a byte `>= 0x80` as
  control, which is xterm's own rule in UTF-8 mode, so nothing is cut. The
  `Sink` contract fans each sequence out: the session's built-ins set the
  titles (OSC 0/1/2, which the emulator never sees), track the cursor (DECTCEM),
  hand the emulator what paints or answers (`paints` — OSC 8 and the colour
  pairs, which is vt's `registerDefaultOscHandlers` minus what we own, so a vt
  bump re-checks it), forward the rest to each viewer's real terminal (OSC 52
  both ways, 7/9/133/777), and log; `attach.WithSinks` appends more. An
  unterminated OSC is bounded at 1 MiB. 8-bit C1 introducers are unsupported.
- **The shell's title is caught, not guessed.** The container still emits the
  OSC — a prompt framework sets it from `preexec`, so it carries the running
  command's name — and now the scanner catches it and the session sets the
  subtitle from it, which the frame shows as it arrives. The tab title (OSC 1)
  rather than the window title (OSC 2):
  the same fact said shorter, where the window title is the whole command line
  and, at rest, `user@host:~`, which in a frame that already names the host and
  the origin is mostly things said twice. There is no marker separating "a command is running" from "this
  is the prompt", so interpreting it would mean guessing at somebody's shell
  configuration. The two names are stashed under `titleMu`, because the stream
  goroutine writes what a frame's goroutine reads.
- **A paste is a message, not keystrokes.** The frame's renderer turns
  bracketed paste on in the viewer's terminal, so the browser stops sending
  pasted text as a burst of keys and sends it wrapped instead. A model that
  only answers `KeyPressMsg` swallows it and pasting does nothing at all. It
  goes to the container through `em.Paste`, not `SendText`: the emulator read
  the app's own `\x1b[?2004h`, so it is the only thing here that knows whether
  *this* app wants its pastes bracketed, and text written past it arrives as
  though it had been typed — which is a shell running a half-finished command
  off a pasted newline.
- **The frame's key is `Ctrl+K`, and the page is in the way of it.** Not
  because xterm could not encode it — it could — but because the browser claims
  the chord for its address bar, so `index.html` `preventDefault`s it and sends
  the byte itself. The byte is the one a terminal sends, so `frame.go`'s rule
  is about a key rather than about a private signal, and a keystroke that
  reaches xterm some other way still works. It costs the program
  kill-to-end-of-line, which is the cheaper of the two keys on offer: `Ctrl-D`
  reaches the shell and ends a shared session for everyone, and
  `frame.commanded`'s `q` is how to ask for that on purpose.
- **A viewer arriving after the run ended starts the next one.** Only for a
  target that implements `attach.Repeatable` and says yes, which today is a
  program: its origin is a path, so running it again is as well defined as
  running it the first time. `session.stream` builds one run — the pipe, the
  replies goroutine, the `done` channel — and `session.revive` builds another,
  which is why `stdin` and `done` are guarded by `mu` and read through
  `ended()` rather than off the field. The screen is reset with RIS rather than
  replaced, so every viewer keeps drawing the same emulator; a screen carrying
  the last program's output would claim a state the new one was never in. A
  container implements none of this: once PID 1 exits there is nothing to
  attach to, and the frozen final screen is the honest thing to serve.
- **Ctrl-C and Ctrl-D are asked for twice, and only where nothing can come
  back.** A program origin lets them straight through: the origin is a path, so
  the cost of a mistake is opening the page again, and a terminal that argues
  with Ctrl-C is not a terminal. A container cannot come back, so the frame
  holds the first press and says in its border which key is waiting — a key
  that appears to do nothing reads as a key that is broken. `session.recoverable`
  is the split, and it is `attach.Repeatable` answering. The border names the
  key and says to press it again, and nothing about what it will do: most of
  the time these end nothing — Ctrl-C at a shell prompt clears the line — and
  which time this is, is not knowable from here. The arming lets go after
  `armGrace`, and the tick carries the arming it belongs to so a spent one
  cannot disarm the next.
- **Zero origins means `auto`: `$SHELL`, resolved before it is
  adopted.** There is no knob: a bare run always has an origin, the chain
  ending at the shell built into tunneld. `e2e` strips `SHELL` in
  `strippedEnv` so a case does not inherit a developer's. The parse
  loop's fallback for a word it cannot resolve is to read it as an address, so
  an unrunnable `$SHELL` would become a proxy to `http://localhost/bin/nope` —
  a tunnel to nothing that reports no problem. `origins.Resolve` runs first and a
  failure leaves the count at zero, which already has a message naming the
  lever. Argv, `TUNNELD_ORIGINS` and a `WithOrigin` seed all settle above it.
- **The browser decision is derived, and split where the knowledge is.**
  `--no-open` and `TUNNELD_NO_OPEN` are gone, and so is the gate at the call
  site. `Display.Open` decides, because putting the tunnel in front of a
  person is that package's job and there are two ways to do it: a tab, or the
  console the run was started from. The run hands it `display.When` — a
  console to draw on if there is one, the caller's own instruction, and
  whether any of the command's streams is a terminal — and everything else it
  needs is knowledge about this machine (`$CI`, ssh, the display variables),
  which is the browser package's own. Facts in, no verdict, so there is no
  "should I" for a caller to get wrong and no second place where this is
  decided. Order inside is load-bearing: `Mirror` comes before `Forced`,
  because a console already showing the thing is a fact about the run rather
  than an opinion about it. Every branch logs its reason at debug, the only
  record of a decision nobody typed.

  **`OPEN=false` is the hammer, and the one exception.** No flag, no
  `TUNNELD_` mirror, no README row: every other variable read here is half of
  a knob an operator is meant to find, and this is a way out of the console
  for the case the console is in the way — reading the run's own log lines
  while it happens, which a full-screen frame is drawn over. The builder reads
  it and hands `Open` the two facts that follow rather than gating the call:
  no screen to draw on, and a caller who decided against a tab. So there is
  still one switch deciding how a run is shown, and `stopHint` still fires,
  because a run under the hammer is a run with no screen. Only the exact value
  `false` swings it, which is what makes a bare word cheap to claim — anything
  else in the environment spelled `OPEN` leaves the derived decision alone.

  `Open` decides but does not draw. `v1alpha1/console` owns what a console
  costs on the way in and out — a log ring that must stop writing through a
  full-screen frame, and a prompt that has to be told the tunnel is still up
  once the frame gives it back — so a package about browsers is not also the
  thing that runs a terminal. `display` imports `console` and not the other
  way round: a tab and a console are two ways of doing one thing, and the
  package that chooses between them is the one that names the other, so
  `console.Screen` is declared once rather than twice.

  **`Attach` hands back an `attach.Attached`, not an `io.Closer` with secrets.**
  Close, `Announce` and `Done` are on the type, because every attached list can
  do all three — they were spelled as optional interfaces discovered by type
  assertion, which is a lie a caller has to write an `if` around. Exactly one
  thing is conditional: `Show`, which only a single served origin carries, and
  that one stays an assertion because it is the only one that can answer no.
  `Done` rather than `Quit` so the select it belongs in reads the same way
  three times: a context is done, a tunnel is done, and so are the origins.

  **A run is asked where its output goes, not what that means.** `console.For`
  and `display.IsInteractive` both take `console.Streams` — the three accessors
  `*cobra.Command` already has — so neither package imports cobra, neither call
  site spells out an `IsTerminal` chain, and what counts as a terminal is
  `console.IsTerminal` in one place. `Streams` is declared in `console` because
  that is where terminal knowledge lives; `display` names it the way it names
  `console.Screen`.

  **`console.Loading` blocks, and that is the design.** A spinner and its
  caller write to the same stream, so anything that let the caller carry on
  would race a public address against a frame landing on top of it. Waiting
  means the line is the caller's again the moment it returns, with no handle
  to remember. It takes `ctx` and a `ready` channel and ends on either; taking
  `tun.Ready()` steals nothing, because libtunnel hands out a channel per call
  that delivers once and closes, so the run's own receive still gets the
  value. It goes on **stderr** — stdout is one public address per origin, and
  a carriage return in it is a corrupted machine interface — and only when
  `display.IsInteractive` and the logger is silent, since a log line lands on
  top of a spinner.

  **One vocabulary: a `console.Terminal` is `Show`n on a `console.Screen`.**
  `Terminal` is what the attacher hands back, `Screen` is what a run was started
  on, and both carry `Show` — no `Mirror`/`Draw`/`Drawer` alongside them
  meaning the same thing. `attach` implements `Show` on its side.

  **Nobody counts origins to find out whether a console can show one.** `Attach`
  answers by carrying the method: a closer satisfies `console.Terminal` only
  when it wrapped exactly one server, which is one served origin since nothing
  else gets one. `console.For` asks that question and the stream question
  together and returns nil for either no — nil being load-bearing, because
  `display` reads it to decide whether a tab is what this run gets instead.
  It returns `console.Screen` rather than `*ConsoleImpl` for the same reason:
  a nil pointer in an interface field is not nil, and the guard on the other
  side would wave it through.

  The seam moved the tests with it. `browser` owns the decision, so
  `TestOpenDecides` drives `Open` with a recording `WithLaunch` and asserts
  whether the attempt was made. `v1alpha1` owns reporting the facts, so its
  cases read `h.browser.when` — a fake browser never runs the decision, and a
  case there asserting "nothing opened" would be asserting nothing at all.
  `h.run` sets stdin either way, since cobra otherwise falls back to the
  process's own, which is a terminal when the suite is run from one.
- **`RunE` is one line; the run is `Run`.** The body used to be a 357-line
  closure inside `Command`'s struct literal, reachable only by executing a
  cobra command. It is a method now, and `RunE` calls it with `cmd.Context()`.
  Two consequences worth keeping: `Run` assembles the command itself rather
  than taking one, because `Command` is cached and that is where the streams
  and the flag values live — from inside `RunE` it is the same command already
  running. And `applyEnv` is called from both `PersistentPreRunE` and `Run`,
  because nothing runs `PersistentPreRunE` for a direct caller and env has to
  beat code on both paths. It is idempotent: a flag it set is marked `Changed`,
  and a `Changed` flag is skipped.
- **The console is a viewer, and the gate is where the care is.**
  `session.viewLocally` is `AttachContainer` without the two things that exist
  only for a websocket: the stated colour profile and TERM, which a real
  terminal answers for itself, and the resize channel, which is Bubble Tea's
  job from SIGWINCH — `follow` still runs with a nil channel, for the other
  thing it does, which is ending the viewer when the run does. What decides
  whether to draw at all is `mirrorable` in the builder: one origin, a served
  scheme, and a terminal on both of the command's own streams — checked there
  and not on `os.Stdin`/`os.Stdout`, because an embedding program redirects
  them. It is decided before the browser because the browser is told about it:
  a mirrored run opens no tab, `WithOpen(true)` or not. Its first two checks —
  one origin, served scheme — are what the attacher already worked out, since it
  stands a server up only for a served origin and `attached.Mirror` refuses
  anything but a list of one. They are said again because the answer is needed
  before the mirror starts: the browser is told, and the log ring is muted.
- **A drawing console mutes the log's stderr.** stderr writes straight through
  a full-screen frame. `Mute(true)` stops records reaching stderr while the
  ring and the file keep every line, so nothing is lost and `^K l` is where they
  are read; the mirror unmutes on its way out, so a detached console gets its
  logs back with its prompt.
- **One logger, from `New` on.** `v1alpha1/logs` is the `Log` contract: the
  first thing `New` builds, handed to the console (to mute) and the attacher (to
  read the recent lines), and the logger every later caller gets. It is
  `slog.NewMultiHandler` over three handlers — the ring (`Pretty`, uncoloured),
  the run's `<key>.log` (slog's text handler, buffered until `Open` names the
  file), and a slot for stderr that `To` points wherever `--log-level` says,
  replaying `With`/`WithGroup` onto whatever is current. So a logger derived
  before the level was known still ends up in the right place. The ring and the
  file keep info and above regardless of the stderr level; `logger()` in the
  builder only points the slot, and is called as often as anything wants the
  logger.
- **A keystroke can end the process, and the path is deliberate.** `x` in the
  frame calls `session.endRun`, which closes the ask every Server one `Attach`
  started shares, because what they are asking for is the process and there is
  only one; and the run selects on it through `Attached.Done`. Nothing
  in `attach` acts on it — a frame can end its own viewer, and ending a run is
  the command's, which is what owns the context everything else hangs from.
- **The page asks whether coming back is worth offering.** A socket ending
  says nothing about why: this viewer's own connection dropping leaves a
  terminal still running, and a container whose shell exited leaves nothing at
  all, and both arrive at the overlay identically. So `gone()` fetches
  `/alive`, which is 204 while a run is up or the target can be started again
  and 410 when it cannot, and the button stays hidden until the answer comes.
  `make run attach` is the case: zsh is the image's entrypoint, so Ctrl-D ends
  PID 1 and the container with it.
- **The page says what pressing it will do.** `restart` for a target that can
  be started again, `reconnect` for one that cannot — the template picks from
  `session.recoverable`, the same answer that decides whether a viewer's
  arrival starts anything. Reconnecting to a stopped container gets the last
  screen and nothing else, and a button promising otherwise is a lie the page
  tells once per visit.
- **`^K q r` is `End` then `revive`, and a viewer must not mistake it for the
  run ending.** A run ending on its own drops every viewer (`goneMsg`, and
  `follow` returns); a restart ends the run on purpose and wants them kept.
  So `session.restart` publishes a `restarting` channel for as long as it is
  in flight, `redraw` skips `goneMsg` while one is, and `follow`, on seeing the
  run's `done` close, waits for the restart to finish and carries on if the
  session now has a different `done`. `attach.Ender` is what makes a target
  restartable alongside `Repeatable`: the shell provider implements it as
  `SIGTERM` to the program's session (`startOn`, and `ownGroup` over pipes,
  give it a session of its own), then `SIGKILL` after `endGrace`. The session
  matters for a child that ignores the hangup the terminal sends when its
  leader exits — `shell_test.go` pins that with a `trap '' HUP` child — and for
  a shell's jobs, which bash puts in process groups of their own even over
  pipes, where a group signal never reaches them.
- **A run is told its size when it starts, whether or not anything changed.**
  `negotiate` only speaks when the window moves, and the viewer who asks for a
  restart is the size the session already settled on — so a second run would
  sit at whatever `startOn` made, which is nothing, and a full-screen program
  with no room draws an empty screen. `stream` pushes `paneOf(s.size)` at every
  run for that reason.
- **A provider stops reading the resize channel when its attach ends.** The
  channel belongs to the session and outlives one run, so a reader that only
  stopped when it closed goes on taking sizes meant for the run after it —
  which is the same blank screen, arrived at from the other side. Both
  providers select on a context cancelled by their own return.
- **`s.Target.AttachContainer`, never `s.AttachContainer`.** A session has an
  `AttachContainer` of its own — the per-viewer one — so the embedded Target's
  is shadowed, and the short spelling has the session attach to itself.
- **Software flow control is off on a pty this package creates.** A pty arrives
  with `IXON` set, so `Ctrl-S` never reaches the program: the line discipline
  eats it and stops the program's writes, which freezes the screen for every
  viewer at once with the session perfectly healthy behind it. Flow control is
  there to stop a sender overrunning a serial line, and there is no serial line
  — the path is a websocket over a tunnel with a pipe and an emulator in it,
  all of which buffer or block on their own — so `shell.unmeter` clears `IXON`,
  `IXOFF` and `IXANY` before the program writes a byte. Only available for a
  program origin: a container's tty belongs to the container.
- **Keys go to the container through the emulator, not around it.**
  `session.sendKey` hands the decoded key to `vt`, which encodes what a
  terminal in the app's current modes would send; bytes written straight to
  stdin would not know whether the app had asked for application cursor keys.
  `asKeyEvent` is exact rather than approximate — Bubble Tea's `Key` and
  ultraviolet's carry the same fields, and Bubble Tea's key codes *are*
  ultraviolet's constants.
- **The emulator's replies have to be drained.** It answers a device-attributes
  query or a cursor-position report the way a real terminal does, and those
  answers go back to the app through the same stdin the viewers type on. Leave
  them unread and the buffer fills, the write that fills it never returns, and
  the terminal stops drawing for everyone — a deadlock, not a slow path.

## Adding an example

Examples live in `./examples/<name>/main.go`. Keep each example self-contained
(there's no shared internal package — the duplication is intentional, so each
example is copy-pasteable on its own).

An example starts the origins it exposes, so someone can run it against a
clean machine and see a tunnel work. That holds even when the origin isn't an
HTTP server: `examples/attach` creates and starts the container it attaches
to, and pulls the image if it has to, rather than telling a reader to go run
`docker` first. An example that needs setup done for it has moved the
interesting part into a README nobody reads. The pages an example does serve
come from
[`examples/sites`](./examples/sites), shared across examples; add one there
rather than inlining HTML in a `main.go`. Hang startup on the built command's
`PreRunE`, not on plain code before `ExecuteContext`: cobra answers `--help`
before it reaches that hook, which is what keeps `--help` from binding a port.
`Command` returns an ordinary `*cobra.Command`, so the hook is free — but
`PersistentPreRunE` is already taken by the environment binding, so use the
non-persistent one.

Every example opens a tunnel and then blocks, so most are checked through their
own `--help`. Give each a configuration that shows up there — a seeded origin
list, a flag default it flips — then add a row to the `cases` table in
`e2e/e2e_test.go` (name + a substring unique to that example's help) and to the
examples table in [`docs/embedding.md`](./docs/embedding.md#examples). A substring that would also match another example is a
case that can pass against the wrong binary.

A row can instead carry `assert`, a list of checks run in order against the
example running for real, and `skip`, which decides where minting a public
hostname is worth it. `basic` is the one row that does; adding a second means
a second tunnel per test run, so it wants a reason the help text cannot give.
A row with no `assert` is never gated — `--help` costs nothing and runs
everywhere, including the lanes that mint no tunnel.

## Adding a flag

The flag surface is deliberately small: `--provider`, `--log-level`,
`--no-cache`. Origins are not among them — they are the arguments.
Everything else the tunnel engine can do is reachable through `libtunnel`'s own
`LIBTUNNEL_*` environment variables, which pass straight through — reach for
those before adding a flag.

When a flag really is warranted, five things move together:

1. a `With*` option in [`v1alpha1/builder.go`](./v1alpha1/builder.go), so an
   embedder can seed it — with the doc that says what it seeds and that the
   flag overrides it;
2. its environment mirror, as a `TUNNELD_<KNOB>` constant in `v1/v1.go` — the
   one registry for operator-facing strings;
3. the field on `BuilderImpl` and the `cmd.Flags()` binding in `v1alpha1` — the
   binding's default is the seeded field, never a literal — plus a row in
   `flagEnv` in [`v1alpha1/builder.go`](./v1alpha1/builder.go) pairing the flag with
   the constant;
4. a case in the table in `v1alpha1/builder_test.go`, plus a row in
   `e2e/e2e_test.go` if the flag has a refusable value; and
5. the **Flags** and **Environment** tables in
   [`docs/reference.md`](./docs/reference.md#flags), and a row in the README's
   **Configuration** table when it is something a person running tunneld will
   reach for.

A knob that carries a credential has no flag at all, only its variable, read
where it takes effect: a command line is readable by every user on the machine
through `ps` and lands in shell history. `TUNNELD_WWW_AUTHENTICATE` is the one
today, read with `os.LookupEnv` because set-and-empty is a choice there.

Step 3's `flagEnv` row is the one that is easy to forget, and
`TestFlagEnvRegistryIsComplete` in `v1alpha1/builder_test.go` fails without it: a
flag with no mirror works on the command line and is silently unreachable from
a container's environment.

## Adding a collaborator

A new thing `Command`'s `RunE` composes that has an external effect gets a
contract, not a function. Seven things move together, and
`TestNewWiresEveryCollaborator` plus the assertion block catch the ones that
are easy to forget:

1. the interface in `v1alpha1/<name>/<name>.go`, beside its `XImpl`, with
   flag-settled configuration as method arguments rather than constructor
   state, and an alias for it in [`v1alpha1/v1alpha1.go`](./v1alpha1/v1alpha1.go)
   beside the others (`type Cache = cache.Cache`). One interface each: every
   package that takes one (the run, the router, a frame) imports it from
   there rather than declaring a narrower copy, and a fake that needs only
   part of it embeds the interface for the rest;
2. `v1alpha1/<name>/<name>.go` with `XImpl`, `type Option =
   v1.Option[*XImpl]`, `New(opts ...Option) *XImpl`, and a `With*` per
   tunable;
3. the field on `BuilderImpl`, in the collaborators group;
4. `With<Name>(x <Name>) Option` in `v1alpha1.go`, and the default in `New`;
   a collaborator another package reads (the log ring, the motd board) is
   built before the builder in `New` and shared into that package through its
   own `With*` option;
5. a line in the assertion block, one in the wiring check at the top of
   `Command`, and a row in `TestNewWiresEveryCollaborator`;
6. a fake in `v1alpha1/builder_test.go` and a case in `TestRun` for what
   `Command`'s `RunE` does with it;
7. a row in the file map above.

## Branch / PR flow

Every change is a branch and a PR; an issue is optional. When the PR settles
one, its body carries a `Closes #<n>` line for it, so the merge auto-closes it.

```sh
git switch -c <type>/<topic>                              # 1. branch
# ... edits, commit ...
git push -u origin <type>/<topic>
gh pr create --title "<type>: …" --body "…"               # 2. PR
# CI green ⇒
gh pr merge <pr#> --squash --delete-branch
```

**A PR may carry several fixes**, with or without issues behind them. Name the
branch for what they share (`feat/mcp-stdio`) and give every issue it closes
its own line:

```text
Closes #370
Closes #342
```

`Closes #370, #342` closes only #370: GitHub reads a keyword per issue. Every
merge to `main` is a release, so a theme that lands as one PR is one release
rather than several.

**PRs may be stacked**, though nothing requires it. A PR whose base is another
PR's branch carries the next step while the first is in review:

- It gets [`pr.yml`](./.github/workflows/pr.yml), not `ci.yml`: gofmt, vet and
  the unit tests on one Linux runner, a few minutes rather than the matrix,
  the builds and the signing. `ci.yml` runs only for PRs into `main`.
- Merge bottom-up, into `main` only — never into another PR's branch. When
  the bottom one squash-merges, its branch is deleted and GitHub retargets the
  next onto `main`.
- The squash rewrote the commits the next PR was built on, so rebase it off
  them and push. That push runs `ci.yml` in full, which is what its merge
  needs:

  ```sh
  git fetch origin
  git rebase --onto origin/main <old-base-tip> <next-branch>
  git push --force-with-lease
  ```

  `<old-base-tip>` is the last commit of the branch that merged. Locally,
  `git rebase --update-refs` keeps a stack's branches moving together.
- `pr.yml`'s check is not a required one: branch protection guards `main`
  alone, so there is nothing to add to its required contexts.

`main` is protected (the `build-test` matrix and `race` required; no force-push). Don't push directly to it
for routine work — PR flow gives CI + auto-release a clean audit trail. Pushing
to `main` auto-bumps a patch tag and signs the release (see Releasing below).

Don't commit secrets. [`.gitignore`](./.gitignore) covers `.env*`, `.claude/`,
`*.local`, etc. Keep the `*.local` line broad rather than narrowing it to
names.

The cached tunnel spec needs no entry. It is credentials, and it lands under
the user's own cache directory, `<user cache dir>/tunneld/`, unless
`TUNNELD_CACHE_DIR` names another one (in code, `v1alpha1.WithCacheDir`).
Don't point either at this checkout. `make clean` removes the default cache
directory, along with the compose example's volume and the local image, and
leaves a `TUNNELD_CACHE_DIR` alone.

## Pull requests

- A PR may carry several fixes (see [Branch / PR flow](#branch--pr-flow)).
  Fewer PRs beat finer ones: fold related fixes into the open branch.
- Include test coverage for behavior changes — unit tests beside the code
  (`something.go` → `something_test.go`) for library changes, e2e tests
  (`e2e/e2e_test.go`) for anything visible at the command line.
- **Keep the docs in sync with the surface.** The README is for the person
  running tunneld; [`docs/reference.md`](./docs/reference.md) carries the
  flag surface in full and [`docs/embedding.md`](./docs/embedding.md) the
  public API. Any change to either updates them in the same PR:
  - a new/changed/removed flag → the **Flags** table in the reference and,
    if it is user-facing enough, the README's **Configuration** table;
  - a new/changed/removed method on `Builder` (or the `v1` surface) → the
    **API at a glance** block in the embedding doc;
  - a renamed package/version tier → its **Packages** tree;
  - a new direct dependency → the README's **Acknowledgements**, which
    `readme_test.go` will not let you forget.
  Treat their code blocks as documentation that must compile against the
  current API — stale snippets are a review blocker.
- Signed commits preferred. The repo enables commit signing locally; CI does
  not enforce signatures.

## Commit messages

Short subject (≤ 72 chars), imperative mood ("Add X", not "Added X").
Wrap body at ~72 cols. Explain the *why*; the diff covers the *what*.

## Releasing

Patch releases are automatic. Every push to `main` runs the jobs in
[`ci.yml`](./.github/workflows/ci.yml): `prepare` first, then the
`build-test` matrix, `race`, `binaries`, `licenses` and `image` all needing it, and
`release` needing all of those:

- **`prepare`** resolves the version — the patch bump of the latest `v*` tag, or
  the tag itself when one was pushed by hand — and only resolves it. Nothing
  is pushed yet. It runs on every event: a pull request gets a throwaway
  version (`v0.0.0-pr<n>.<sha>`) and `release=false`, and a `main` commit that
  opted out with `[skip release]` or already carries a tag gets `release=false`
  too. Only `release` reads that flag; the build jobs run regardless. It also
  answers `signed`: whether this run's token can sign and push, which is no
  for a fork's or dependabot's pull request.
- **`binaries`** is a matrix of six cells, one per platform in the Makefile's
  `PLATFORMS`, each running `make binaries VERSION=<tag> PLATFORMS=<platform>`
  on a Linux runner: the same target, its list narrowed to one, a pure-Go
  cross-compile with `-trimpath`.
  Each cell then signs its own binary with cosign in keyless mode — a blob
  signature depends on the bytes and this workflow's identity, not on a tag —
  and uploads binary and `.sigstore` bundle as one artifact. It runs on pull
  requests too, so the build, the signing and the artifact hand-off are
  exercised before a merge — signing skips on a PR from a fork or from
  dependabot, whose token gets no OIDC token; those still build and upload —
  and it is what stands between a broken build and a tag: `release` needs
  every cell, so a failure here leaves no tag pushed and no release opened.
- **`image`** is a matrix of two cells, `linux/amd64` and `linux/arm64`, each
  building the [`Dockerfile`](./Dockerfile) natively (it builds on
  `BUILDPLATFORM` and lets Go cross-compile to `TARGETARCH`, so no QEMU) and
  pushing to `ghcr.io/tunneld-it/tunneld` **by digest only** — no tag, not
  even a temporary one — then signing that digest. The version is stamped
  inside, so `tunneld version` in the container names the release; what is
  not yet public is the name. This is what puts the image on the same footing
  as the binaries: an image that stops building fails here, under its own
  name, before any tag exists. The build is the same on every run, pull
  requests included, and a run whose token can push does: a PR's digest is an
  untagged manifest in ghcr that nothing will ever tag, invisible to a pull,
  which is the price of every PR exercising exactly what a release runs. A
  fork's or dependabot's PR builds into the layer cache and stops there.
- **`licenses`** runs `make licenses`: the license notices of the Go standard
  library and of every module any of the six platforms links, in one
  `THIRD_PARTY_LICENSES` file, uploaded as the `dist-licenses` artifact. It
  runs on pull requests too, and a module with no notice at its root fails it,
  so a dependency cannot reach a release without one. The notices go wherever
  the binaries do, because most of what tunneld links (cloudflared and
  libtunnel among it) asks for its notice to travel with a redistributed
  binary.
- **`release`** downloads the six binaries and their bundles, the notices, and
  the two digests, restores the binaries' executable bit — `upload-artifact` zips its
  input and that zip carries no mode bits, so they arrive `0644`, and npm
  packs a file with the mode it finds — and then, in order: pushes the tag;
  creates a GitHub Release with auto-generated notes; signs the two things
  that could not be signed earlier — the source archives, which GitHub
  generates once the tag exists, and `checksums.txt`, which covers all six
  binaries — and uploads binaries, `THIRD_PARTY_LICENSES`, checksums and every
  bundle; tags the image
  with `docker buildx imagetools create`, writing a manifest list over the two
  digests already in the registry under the release tag and `latest` (nothing
  is rebuilt), and signs the list's own digest; warms `proxy.golang.org` so
  [pkg.go.dev](https://pkg.go.dev/github.com/tunnel-pizza/tunneld) surfaces
  the version; and, only with the repository variable `NPM_PUBLISH` set to
  `true`, publishes the six platform packages,
  `@tunnel-pizza/tunneld-<platform>`, to npm with provenance, through npm's
  trusted publisher binding for this repo and workflow (no token). `make
  npm-packages` makes each from `dist/`: the binary the launcher resolves,
  the notices, and `package.json` made over with the platform's name, `os`
  and `cpu`, so npm installs only the host's.

  `tunneld` itself is published by hand, from the Actions tab: run the
  **publish** workflow (`publish.yml`), with the release's tag or none for the
  latest release, once npm serves the six, which takes minutes and sometimes
  tens of minutes. It preflights (npm serves every platform package at that
  version, and no `tunneld` yet), then rewrites `package.json` to the tag, the
  repository's description and the six as `optionalDependencies`, writes
  `npm-shrinkwrap.json` pinning them, and publishes with provenance. `--ignore-scripts` throughout:
  `prepublishOnly` refuses a hand-run `npm publish`. Both publish to `latest`.
  For a `beta` instead, merge with `[skip release]`, run the CI workflow by
  hand from `main` with the dist-tag input set to `beta`, then **publish** with
  `beta`. Promote later without rebuilding:
  `npm dist-tag add tunneld@<version> latest`.

Source archives, binaries and the image are all signed with cosign in keyless
mode; [SECURITY.md](./SECURITY.md) carries the verification recipes. The image
is signed **by digest**, not by tag: a tag can be moved to point at other
bytes, and a signature that followed it would vouch for whatever it moved to.
Each architecture's manifest is signed in its cell and the manifest list is
signed in `release`, so verifying by tag lands on a signed index whose members
are signed.

Untagged manifests accumulate in ghcr: two per pull-request run, two per
release that failed after `image`. They are invisible to `docker pull`, cost
nothing that matters, and are the same class of leftover as a run's
artifacts; the next successful release does not depend on them. A periodic
sweep of untagged versions is the answer if the count ever matters.

`make image` builds the image for the host platform from the same
`Dockerfile`, which is how you catch a break before a tag does.

To opt a commit out of the auto-bump, put `[skip release]` on its own
line in the commit body. (It must be the only thing on its line, so
prose mentioning the token inline doesn't accidentally suppress.)

For a minor or major bump, tag locally and push the tag — the workflow
treats a manual tag as the version of record and skips the bump:

```sh
git tag v0.2.0
git push --tags
```

Tags must follow `vMAJOR.MINOR.PATCH` (Go module semver).

## License

By contributing you agree your contributions are licensed under the
[Functional Source License, FSL-1.1-MIT](./LICENSE.md).
