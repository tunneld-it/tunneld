# tunneld reference

The [README](../README.md) is how to use tunneld. This is how each part of it
behaves, and why. `tunneld` below is `npx tunneld` if you haven't installed it.
For embedding tunneld in a Go program, see [embedding.md](./embedding.md).

- [Origins](#origins), and [when nothing is listening](#when-nothing-is-listening)
- [Several origins on one address](#several-origins-on-one-address), and [WebSockets](#websockets)
- [Programs](#programs)
- [Containers](#containers)
- [The frame](#the-frame)
- [No arguments at all](#no-arguments-at-all)
- [The console you started it from](#the-console-you-started-it-from)
- [Identity](#identity)
- [Multiview](#multiview)
- [Output contract](#output-contract)
- [The browser](#the-browser)
- [Flags](#flags), [In the background](#in-the-background), [The npm launcher](#the-npm-launcher), [Logs](#logs) and [Environment](#environment)
- [Running in a container](#running-in-a-container)

## Origins

The origins are the arguments. One per local service, in order: the first is the
default and each later one answers on `?n`. A missing scheme implies `http` and
a missing host implies `localhost`, so `:8000`, `localhost:8000` and
`http://localhost:8000` are one origin. At least one is required, from argv,
from `TUNNELD_ORIGINS`, or seeded in code — and argv beats the variable, which
beats the seed, each replacing the one under it rather than adding to it.

```sh
tunneld :3000 :4000 attach://dockerd/my-container
```

A served origin is spelled by the verb, with the provider that answers it in
the authority and the reference after: `attach://dockerd/<container>` is not
proxied but served, and tunneld answers it with a browser terminal attached to
the container, the way `docker attach` attaches — `<container>` is a name, an
id, or a Compose service name. See [Containers](#containers). An
`exec:///<path>` origin is served the same way,
by running the program on a pseudo-terminal — and a bare argument this machine
can run is that origin written short, so `tunneld htop` exposes htop rather
than a hostname that resolves nowhere. See [Programs](#programs). Marking one
origin `http+ws` (or `https+ws`) names the one that owns WebSockets; see
[WebSockets](#websockets).

### Remote origins

An origin on this machine or its network sees the `Host` a request arrived
with, the tunnel's hostname, and an `https` one is reached whatever its
certificate says. That covers `localhost` and names under it, loopback, private
and link-local addresses, single-label names such as a Compose service (`web`),
and names under `.local`, `.internal`, `.lan` and `.home.arpa`.

Any other origin is remote, on a public name or address, such as
`https://api.example.com`. It answers its own name only, so it is sent its own
`Host`, with the tunnel's hostname in `X-Forwarded-Host` and `https` in
`X-Forwarded-Proto` when the edge sent neither. Its certificate is verified
as any client would verify it: what the tunnel sends it may be a credential.

An origin `origin_add` added on a public name is dialed only at a public
address, whatever the name resolves to, so a public name pointed at this
machine or its network reaches nothing. One added on a local name, and the
origins tunneld was started with, are dialed wherever their names lead.

### When nothing is listening

Start the app before or after `tunneld :3999`: the address comes up either way
and serves the app as soon as it answers.

tunneld dials each `http` and `https` origin once when the tunnel comes up, for
a second at most, and logs one it finds nothing on at `warn`. Program and
container origins are its own to serve and are not dialed.

A visitor who arrives first gets tunneld's page, not the edge's "Bad gateway":

- **Nothing is running on port 3999 yet…** An origin on this machine is named
  by its port, one elsewhere by its host.
- Start a process on port 3999. This page will automatically refresh.
- **Got this link?** Ask whoever shared it to start something on port 3999, and
  keep this tab open.

The page checks every few seconds, backs off to every ten, pauses while hidden,
and reloads the same URL once the origin answers, in a tile of the
[multiview panel](#multiview) too. It loads nothing from elsewhere, is
`noindex`, and sends no `Referer` on its one link.

The answer is a `503` with `Retry-After: 2` and `Cache-Control: no-store`,
marked `X-Tunneld-Unreachable: <origin host>` so a script can tell it from the
origin's own 503. It is a 503 because Cloudflare's edge replaces a 502 with a
gateway page of its own. A browser loading a page (a `GET` or `HEAD` that
accepts `text/html`, for a document or a frame) gets the page; a `fetch`, an
asset, a `POST`, a WebSocket handshake and `curl` get one line:

```
nothing is running on port 3999 yet: start a process on it, or ask whoever shared this address to
```

Only a failed dial counts: refused, no route, or no answer in time. An origin
that accepts the connection and hangs up still gets a bare `502`, because
something is listening there.

Each such request is logged at `warn` as `origin did not answer`; see
[Logs](#logs).

### Caching

A response your app sends without a `Cache-Control` header goes out with
`Cache-Control: no-store`, so Cloudflare's edge never keeps a copy your dev
server didn't ask it to (#179). On `localhost` nothing caches, and an edge that
did would keep serving a stylesheet you've since changed. A response that sets
its own `Cache-Control` keeps exactly what it set.

## Several origins on one address

Pass one argument per local service. They share one public hostname: the first
is the default, and each later one answers on a **bare `?n`** parameter, `n`
being that argument's 0-based position.

```sh
tunneld http://localhost:3000 http://localhost:4000
```

```
tunneld v0.0.68 (libtunnel v0.1.11, built go1.26.5, cache 3f1c0e2a9b7d4c68)
https://0t8qsb6pq3.tunneld.domain/
  -> http://localhost:3000
  -> http://localhost:4000
```

That one address is the [multiview panel](#multiview), with a tile per origin.
With `--multiview=false` the panel goes away and each origin is named by its
own address instead:

```
tunneld v0.0.68 (libtunnel v0.1.11, built go1.26.5, cache 3f1c0e2a9b7d4c68)
https://0t8qsb6pq3.tunneld.domain/?0
  -> http://localhost:3000
https://0t8qsb6pq3.tunneld.domain/?1
  -> http://localhost:4000
```

The parameter is a routing directive tunneld's router consumes — a loopback
server in front of the origins, which is what the tunnel forwards to — so it
never reaches the origin, and a *valued* parameter (`?1=x`) stays ordinary
application data. A browser then sticks to whichever origin it landed on:
subresources follow their document's URL via `Referer`, and a top-level visit
to `?n` is remembered with a cookie. So a frontend on `:3000` and an API on
`:4000` both work behind a single hostname, without one tunnel per port.

**Getting back to the default origin takes `?0`, not a bare `/`.** Stickiness
cuts both ways: once a browser has visited `?1`, a link to `/` carries no index
of its own, so it routes by the referring page's — and the cookie still names
origin 1 besides. Only an explicit index clears a previous choice, routing and
rewriting the cookie in one move.

That is why the map above prints `?0` for the default origin rather than a bare
URL: every address stays correct however much you have clicked around. A single
origin has nothing to route between and prints the plain URL.

### WebSockets

A WebSocket handshake carries nothing that says which origin it belongs to. It
has no `Referer` — that header is not part of the handshake — so the routing
that works for ordinary subresources cannot work for a socket, and one that
arrives without an index falls back to a per-browser cookie or to the first
origin.

An app you control can carry the index itself, by building the socket URL from
the page's own:

```js
new WebSocket("wss://" + location.host + "/socket" + location.search)
```

A third-party dev server cannot be told to. Mark its origin instead, and every
otherwise-unroutable handshake goes there:

```sh
tunneld :4000 http+ws://localhost:5173
```

`http+ws`, `http+wss`, `https+ws` and `https+wss` all work and mean the same
thing — the suffix names the origin, it does not describe a transport, and the
origin is dialed by its base scheme either way. It is inert with a single
origin, which has nothing to route between. It is routing configuration, not
part of the address: marking an origin, or unmarking it, keeps the tunnel's
hostname.

**Only one origin may be marked**, and that is the shape of the problem rather
than a limit of the flag: two services opening their own sockets behind one
hostname cannot be told apart, however they are spelled. Mark two and the
first keeps the claim: the second origin is still served, its marker dropped
with a warning that names both.

An explicit index still wins over the marker, so a page carrying its own — a
terminal's page, and every tile of the multiview panel — is unaffected.

### The control path

Every tunnel, one origin or several, keeps `/_tunneld/` for tunneld itself: a
path under it is answered by tunneld and never reaches an origin. Everything
else is the origins', passed through exactly as it was sent.

| Path | Auth | Answers |
| ---- | ---- | ------- |
| `GET /_tunneld/ping` | none | `200 pong`: the edge, the tunnel and tunneld are all up, whatever state the origins are in |
| `GET /_tunneld/.env` | token | the run's cache file as last saved — `LIBTUNNEL_SPEC` and what the run settled on — with a password's `TUNNELD_WWW_AUTHENTICATE` redacted (`Basic pw="$pbkdf2-sha256$i=600000$…$…"`: every parameter as set, but pw's salt and hash; the file on disk keeps them), or a bare `404` before the first save |
| `POST /_tunneld/mcp` | token, or a token for it from the [owner](#the-owner) or, on an SSO tunnel, a listed person | an [MCP](https://modelcontextprotocol.io) server for agents: see [Agents](#agents) |
| `GET /_tunneld/client.json` | none | the tunnel's own OAuth client, a [Client ID Metadata Document](https://datatracker.ietf.org/doc/draft-ietf-oauth-client-id-metadata-document/): see [Single Sign-On](#single-sign-on) |
| `GET /_tunneld/callback` | none | where the provider sends a browser back after it signs in |
| `POST /_tunneld/token` | none (a subject token in the body) | the owner's [tunnel token](#tunnel-tokens), traded for the provider's subject token ([RFC 8693](https://www.rfc-editor.org/rfc/rfc8693)) |

Everything but `ping`, the login pages, the sign-in's two routes and the
token exchange needs
`Authorization: token <secret>`, the running tunnel's secret base64-encoded —
the encoding the spec's own JSON gives it, so whoever holds the spec holds the
token. On a tunnel set to [Single Sign-On](#single-sign-on), a listed
person's access token opens it too, `.env` excepted: `.env` takes the secret
(and, for `PATCH`, a grant) and nothing else, whatever the protection.
`/_tunneld/mcp` takes only a token issued for it. Without one of these, or
before the run has saved, the answer is a `401` with no body, whether or not
the path exists. Its `WWW-Authenticate` is
[RFC 9728](https://www.rfc-editor.org/rfc/rfc9728)'s
`Bearer resource_metadata="https://<host>/.well-known/oauth-protected-resource"`
(for `/_tunneld/mcp` on a tunnel set to Single Sign-On,
`…/oauth-protected-resource/_tunneld/mcp`), with
`error="invalid_token"` when a Bearer credential was sent: a tunnel's password
opens its origins, never `/_tunneld/`.

That metadata URL is the origins' path, and tunneld answers it only when
nothing else does. A `GET` or `HEAD` of `/.well-known/oauth-protected-resource`
goes to the origin first; only a `404`, or no origin listening, is answered
with tunneld's metadata: the tunnel's hostname as the `resource`, and the
provider (`https://tunnel.pizza`, or `--provider`'s) as its authorization
server. Its `scopes_supported` are `openid`, `profile` and `offline_access`,
which a client registered for refresh tokens asks for to stay signed in past
its access token's hour, and the [scopes](#scopes) that reach an origin,
`tunnel:http`, `tunnel:attach` and `tunnel:exec`; the MCP server's are the
first three, `tunnel:exec` and `tunnel:origins`. Anything else the origin answers, its own metadata or a `401` from
protection of its own, is what the client gets. Behind a password the origin
is out of reach, so the gate answers it with tunneld's. A run with
`--no-cache` saves nothing to disk but keeps its secret in memory, so
`/_tunneld/` works as on any run.

`/.well-known/oauth-protected-resource/_tunneld/mcp` is the MCP server's own
metadata, with `https://<host>/_tunneld/mcp` as the `resource`. It names
tunneld's own server, so tunneld answers it and the origin is never asked.
It exists only where a token can open the MCP server: a tunnel set to
[Single Sign-On](#single-sign-on), one whose mint named an
[owner](#the-owner), or one with neither an owner nor any protection. That
last one takes a token from anyone signed in at the provider, whoever they
are: its terminals are open in a browser to anyone with the hostname
already. Such a token acts only on a terminal whose address its holder was
given; `terminal_sessions`, which would list what the tunnel serves, refuses
it, so a tunnel nobody owns is reached, never found, and `origin_add` and
`origin_remove` refuse it too. Anywhere else it is a bare `404`, so an MCP client is
never sent to sign in for a token the tunnel would refuse, and takes the
secret instead (see [Agents](#agents)).

Every answer under `/_tunneld/`, a `401` included, carries `X-Cache-Key`: the
run's cache key, the name of the `<key>.env` its spec is saved in.

```sh
curl https://<host>/_tunneld/ping
curl -H "Authorization: token <secret>" https://<host>/_tunneld/.env
```

### Agents

A run serves one [MCP](https://modelcontextprotocol.io) server to agents, over
streamable HTTP at `/_tunneld/mcp`. It is for whoever holds the tunnel's
secret, like everything else under `/_tunneld/`: a password on the tunnel
does not open it, and the secret opens it whether or not there is a
password. An access token issued for `https://<host>/_tunneld/mcp` opens it
too, from the tunnel's [owner](#the-owner) on any tunnel, or from a listed
person on one set to [Single Sign-On](#single-sign-on). Whether a token is
issued for the MCP server at all is the provider's to decide.

Agents reach these tools through tunnel.pizza's MCP server, which relays
each call here; its tool descriptions are the ones an agent reads. The
descriptions this server lists are a line each.

```sh
claude mcp add --transport http tunneld https://<host>/_tunneld/mcp \
  --header "Authorization: token <secret>"
```

With a token, the client finds the provider on its own from the `401`:

```sh
claude mcp add --transport http tunneld https://<host>/_tunneld/mcp
```

#### The owner

A mint answer may name the tunnel's owner: `X-Tunneld-Owner: github:<id>`,
in the form a provider token's `sub` takes. On tunnel.pizza that is the
GitHub account whose token minted the tunnel, nobody for an anonymous mint
(tunnel.pizza#56; until it ships, no mint names an owner).
tunneld takes whatever the latest mint answered: the owner counts as listed
for the MCP server on any tunnel, and as listed on a tunnel set to Single
Sign-On. A password tunnel still asks its owner for the password at the
gate. The run writes the owner into the cache file as `TUNNELD_OWNER`, for
whoever opens it, and drops the line when a mint names nobody; the line is
never read back, and setting `TUNNELD_OWNER` yourself does nothing.

It offers these tools so far:

| Tool | A token needs | Answers |
|---|---|---|
| `terminal_sessions` | none beyond opening the server; refused to a token an unowned public tunnel let in, which acts only on a terminal it was given the address of | the machine and the run's origins of one `scheme`, `{machine: {hostname, username, pid, pwd}, sessions: [{index, scheme, provider, ref}]}`: `scheme` (required) is `exec`, `attach` or `http` (an https origin is `http` too); `machine` is the run's `HOSTNAME`, `USERNAME`, `PID` and `PWD` as its `.env` holds them; `index` is the origin's place among all the run's origins (a bare `?n` in a URL, none for a single origin); `provider` is `dockerd` for a container and left out for this machine; `ref` is an exec origin's program path, an attach origin's container, or an http origin's host and port. Never an origin's arguments or its URI |
| `terminal_screen` | the scope of the origin's scheme: `tunnel:exec` for a program | what the terminal at `url` shows now, `{width, height, rows, cursor: {row, col}, alt_screen, title}`: its size, the person's, which an agent never sets; the visible rows as displayed, a long line split at the width, as text with trailing blanks dropped, not the history above them; `url` as for `terminal_exec`; refuses a `url` that names no origin, an origin that is not a terminal, then a token without the scope |
| `terminal_read` | the scope of the origin's scheme: `tunnel:exec` for a program | what the program at `url` has printed, at once, `{text, cursor, dropped, program, truncated}`: read on from where this sign-in last stopped, or from `cursor` when given (the first read starts from everything kept, the last 1 MiB at least); `text` is its output as the terminal shows it, a line the terminal wrapped kept whole; a row is logged once it settles (it scrolls off, a read or wait answers it, input goes in, or the screen is erased), so rows a program redraws in place (a spinner) come once, as they last stood; faint text from the cursor on, on the line in progress, is a suggestion, not input, and is left out; a full-screen program's screen is not kept, so what is needed from `screen` is read when it comes; a program that repaints everything it has shown (Claude Code's Ctrl-L) brings old rows back into the log; then the cursor's row as far as the cursor; while a full-screen program is up it leaves no text, and the answer carries `screen`, as `terminal_screen` gives it; `cursor` is where the read stopped; `dropped` says output was no longer kept, so some was missed; `text` past 64 KiB keeps its end and says `truncated`. A `cursor` from another terminal, or from before tunneld started again, is a tool error |
| `terminal_wait` | the scope of the origin's scheme: `tunnel:exec` for a program | `terminal_read`, once `until`, an RE2 regular expression, matches the text, the program prints nothing for `idle_ms` (left out, 500 without `until` and 0 with it, so a pause in the output does not end a wait for a match; 0 never), or `timeout_ms` passes (10000 when left out, at most 25000), `{text, cursor, dropped, program, matched, timed_out, truncated}`; neither `matched` nor `timed_out` means it fell quiet. A match answers once the screen has been unchanged for 50 ms (at most 250 ms), so a row a program is part way through redrawing is not answered torn. While a full-screen program is up, `until` matches the screen's rows and `idle_ms` counts from the screen's last change. A bad `until` is a tool error |
| `terminal_exec` | the scope of the origin's scheme: `tunnel:exec` for a program | types into the terminal at `url`, as the person at it would and in their view, then waits for the reply as `terminal_wait` does, from where this sign-in last read (so what anyone else at the terminal did since comes first; for a sign-in that never read, from where the input went in), answering as it does; `idle_ms: 0` with no `until` answers at once, reading nothing. `input` is a list of steps sent in order, each exactly one of `{text}`, typed as it is, or `{key}`, one key by name (`Enter`, `Tab`, `Esc`, `Backspace`, `Delete`, `Space`, `Up`, `Down`, `Left`, `Right`, `Home`, `End`, `PageUp`, `PageDown`, `F1` to `F12`, `Ctrl-<letter>`), so `[{"key":"Esc"},{"text":":wq"},{"key":"Enter"}]` leaves vim; an `Esc` with steps after it goes alone, 150 ms ahead of them, so a program does not read it and the next key as Alt (the gap is only within one call); an `Enter` right after text goes 100 ms after it, so a program that tells a paste by its speed reads a key press, not a newline in a paste; a step it cannot send, or a bad `until`, sends nothing. `command` is a line typed after `input`, then `Enter`. `attachments`, `[{path, data, mode}]`, are files written to this machine before anything is typed, so a script travels as data and only the line that runs it is typed (`sh /tmp/probe.sh`): `path` absolute, missing directories made 0700, a file already there replaced; `data` a `data:` URI, base64 (`data:text/x-shellscript;base64,...`) or percent-encoded; `mode` octal, 0600 when left out; 1 MiB in all. Each is written to a temporary file beside it and renamed into place, so nothing runs one half written. The write is not shown in the terminal, so the command names what it runs. A bad attachment refuses the call before anything is written; attachments alone are written and nothing is typed. A program that has exited and can run again is started again first, as a tab arriving does. An agent is no viewer: it has no say in the terminal's size |
| `origin_add` | `tunnel:origins`, for a web address only; the client that started tunneld, over stdio, and the tunnel's secret need no token, and only they may add a program or a container; a token an unowned public tunnel let in is refused | adds an origin to the running tunnel at the next index, answering `{machine, session}`, the session's `address` its `?n`. `origin` is as the command line takes one: a web address (`:3000`, `https://api.example.com`), a program (`sh`, `exec:///bin/bash`), which starts at once, or a container (`attach://dockerd/web`). `headers` (optional, a web address only) is an object of header names to values, set on every request forwarded to it in place of any a visitor sent under those names, never logged or answered back; `Host` and the connection's own headers are refused. Every served origin is told its address again, since the first goes from the bare address to `?0` once there are two. An added origin does not change the hostname or the cache key, is listed by `-l` with the run's own, lasts as long as the run, does not count toward the run ending when its programs have, and is not drawn in the multiview panel. |
| `origin_remove` | `tunnel:origins`, as for `origin_add` | not implemented yet: a tool error saying so, as `origin_add` does. It is to remove an origin, `origin` its index or public address, leaving its index a hole, answering `{machine, session}` |

**Commands, and how they exit.** The shell tunneld starts marks its commands
(OSC 133): a prompt, a command starting, and a command ending with its
status. A terminal draws none of these. So a `terminal_exec` with a
`command` is answered with `command_cursor` (where the line went in),
`running`, and, once it has ended, `exit_code`. Its wait lasts until the
command ends or `timeout_ms` passes, so the default 500 ms idle doesn't apply
unless `idle_ms` is given. `terminal_read` and `terminal_wait` with
`cursor: <command_cursor>` read that command's output from the start and
answer the same three fields, and `terminal_wait` ends when the command does.
A `command` sent while a command is running is refused, since it would be
typed into the running program; the refusal names the running command's
cursor. `input` alone (an answer to a prompt, `Ctrl-C`) is sent either way.

The marks come from how the shell is started, and only when tunneld starts
it with no arguments. The person's own startup file is read first each time:
- bash: `--rcfile` with a file that reads `~/.bashrc`, adds the end mark to
  `PROMPT_COMMAND`, and adds the start mark to `PS0` (bash 4.4 and later)
- zsh: a `ZDOTDIR` whose files read your own `.zshenv`, `.zprofile` and
  `.zshrc`, then add `precmd` and `preexec` hooks, and hand `ZDOTDIR` back
- fish: `--init-command` with `fish_prompt` and `fish_preexec` handlers
- sh, dash, ksh, mksh, ash: `ENV` naming a file that reads your own `$ENV`,
  then carries the end mark and `$?` in `PS1`
- the built-in Elvish shell: your own `rc.elv`, then `edit:` hooks

A shell with no hook before a command (the POSIX shells, bash before 4.4)
marks no start, so a command a person types there isn't seen as running,
though one `terminal_exec` typed is. Where nothing is marked, a program
other than a shell or a shell given arguments, the three fields are absent
and nothing is refused.

**Programs, and how they exit.** For a terminal that runs a program, rather
than a container, `terminal_read`, `terminal_wait` and `terminal_exec` answer
`program: {exited, exit_code}`. `exit_code` is there once the program has
exited: 0 for success, 128 plus the signal for one a signal ended. A wait
ends when the program exits, its output all read, so neither `matched` nor
`timed_out` is set. Any shell or program counts, one `origin_add` started
included. Input sent to a program that has exited starts it again, as a tab
arriving does, and `program` is then the new run's.

The terminal tools keep a read position per terminal for each sign-in: a
token's `code_jti`, one per OAuth sign-in and kept across refreshes, or
its `sub` and `act` when it has none, or the secret's own. A position
unused for an hour is forgotten. Every session an app runs under one
sign-in shares it, so an agent that may share a terminal with another
passes back the `cursor` each answer gives, which reads from where it says
whatever the position.

**Progress, and traces.** Every call is an OpenTelemetry span,
`tools/call <tool>`, of kind server, continuing the trace its HTTP request
names in `traceparent` (and `tracestate`); over stdio it starts its own. The
span carries:
- `mcp.method.name`, `gen_ai.operation.name` (`execute_tool`) and
  `gen_ai.tool.name`;
- `tunneld.auth.by` (`stdio`, `secret` or `token`), and for a token its
  `tunneld.auth.sub` and `tunneld.auth.act`;
- the tool's own `tunneld.*` attributes, each listed by hand, so a span never
  carries a command's arguments, a file's contents, a header's value, an
  origin's program arguments or a program's output. `terminal_exec` records a
  command line's first word and how many follow it, and nothing when the
  first word is an assignment (`VAR=value`);
- an event for what the tool waited on ("Waiting for the command to end",
  "Starting the program", ...), and an error status for a refusal or a
  failure.

A call whose client passes `_meta.progressToken` is sent
`notifications/progress` every five seconds while it runs, whatever happens,
and once more as it ends, before the answer. The message is one of a few
words in turn, from a random one: "Digging...", "Shoveling...",
"Tunneling...", "Burrowing...", "Excavating...". `progress` counts up from 1,
with no `total`. `_meta` names the tool as `tunneld.it/tool` and, in
`otlp.tunneld.it/traces`, carries every span of the call that ended since the
notification before, as an OTLP/JSON `ExportTraceServiceRequest` in a string.
`otlp.tunneld.it/logs` carries, the same way as an `ExportLogsServiceRequest`,
the records at info and above logged with the call's context, each under
the call's trace and span: today that is the call's own line, `mcp: call`,
with the tool, the token's `sub` and `act`, how the call ended and how long
it took. A record logged without the call's context, as tunneld's others
are, stays in the run's own log, since one can carry an origin's arguments.
Each key is there only when it has something. The call's own span and line
are in the last notification. A call without a token is sent none,
and a notification that fails to send is dropped, never the call.

**Refusals, as data.** A tool error tunneld refuses a call with is texts
for the model to read, what went wrong and then what to do, and, in
`structuredContent`, the tool's output with `refusal` set and the rest empty.
`refusal` is `{code, ...}`: a code that does not change, and the values the
texts name. It never names a tool, so a client relaying the tools under its
own names can write its own message. A tool error without `refusal` is
tunneld failing, not refusing.

| `code` | Fields | Why |
|---|---|---|
| `not_implemented` | | the tool is not there yet |
| `no_terminal` | | the run serves no program or container |
| `unlisted` | `url`, `reason` | `url` names no origin of the run |
| `not_a_terminal` | `url`, `index`, `scheme` | origin `index` is dialed, not a terminal |
| `no_scope` | `scope` | the token lacks `scope` |
| `shell_busy` | `url`, `command_cursor`, `interrupt` | a command line while a command runs; read from `command_cursor` to wait for it, or send `interrupt` as input alone |
| `not_a_pattern` | `until`, `reason` | `until` is not RE2 |
| `stale_cursor` | `cursor` | `cursor` is another terminal's, or from before tunneld started again |
| `bad_cursor` | `cursor` | `cursor` is not one |
| `unreadable` | `cursor`, `reason` | the read failed otherwise |
| `nothing_to_send` | | no input, command or attachments |
| `bad_attachment` | `path`, `reason` | the attachment at `path` is refused, nothing written; no `path` when it is their size |
| `unwritable` | `reason` | the attachments could not be written; nothing typed |
| `unsendable` | `reason` | an input step is not exactly one of text or a known key |
| `undiscoverable` | | an unowned public tunnel is not listed |
| `unowned` | | nobody may change an unowned tunnel's origins |
| `origins_fixed` | | this run cannot serve a program or container it was not started with |
| `not_an_origin` | `origin` | `origin` reads as no origin |
| `serves_by_sign_in` | `origin`, `scheme` | a sign-in adds web addresses only |
| `unserved` | `origin`, `reason` | the program or container could not be stood up |
| `bad_header` | `header`, `reason` | a header a request cannot carry, or one tunneld sets |
| `unknown_scheme` | `scheme` | no origin has `scheme` |

The secret opens every tool. A token opens a tool only with the scope it
needs, if it needs one: without it, the call answers a tool error naming the scope, so the
client can ask the provider for it. The MCP server's metadata lists
`tunnel:exec` in `scopes_supported`, for the tools that act on a program's terminal; listing needs none. A token can carry `act` (RFC 8693
§4.1), the client acting for the person when a provider made it by token
exchange. Each call logs one line, with the tool, the token's `sub`, its
`act`, and how the call ended, and never its arguments or its answer.

The server is `v1alpha1/mcp`, mounted on every run, and like the rest of
`v1alpha1` may change in any release.

## Programs

An `exec:///<path>` origin runs a program on this machine and exposes its
terminal, the same way a container's is exposed:

```sh
tunneld exec:///usr/bin/htop
```

The empty authority is this machine — that is the whole of what `exec://` with
no provider says, and why the path is absolute.

The program starts with `HTTP_ORIGIN` set to the tunnel's origin,
`https://<hostname>`, the address its first origin answers on. A cached run
knows its hostname from the spec it resumes and starts the program at once; an
uncached one starts it once the tunnel is up and its spec is saved, so the
program never starts without it. If the tunnel comes up on another hostname
than the cache named (the cached spec was refused and a new one minted, or a
new spec arrived mid-run), the run logs a warning and the program keeps the
old value until it is restarted (`Ctrl+K` then `q`, `r`). A signal would not
do: a running program's environment cannot be changed from outside it.

It also starts with `TUNNELD_ENV` naming the run's spec file, which exists by
then and holds the hostname as `LIBTUNNEL_HOSTNAME` among the run's other
lines. With no file (`--no-cache`, or no cache directory) `TUNNELD_ENV` is
unset. Neither variable is ever inherited from a run this one was started
under.

The rest of the run's environment reaches it, but never
`TUNNELD_WWW_AUTHENTICATE` (the password's hash), `LIBTUNNEL_TOKEN` (the mint
credential) or `LIBTUNNEL_SPEC` (the tunnel's spec, secret included, which
libtunnel exports into tunneld's own environment). So a tunneld started in a
run's terminal mints a tunnel of its own rather than being handed this one.
That keeps them out of `env` and of what the program starts; a program
running as the same user can still read tunneld's own environment from
`/proc/<pid>/environ`, and the run's spec file.

A bare argument that names a program on `$PATH` is that origin written short,
since a word that resolves to a program is not a hostname anybody meant:

```sh
tunneld htop
```

What it becomes is the resolved path — `exec:///usr/bin/htop` — which is what
the frame shows, what the origin map prints, and what somebody pastes back to
reach the same program rather than whatever their own `$PATH` finds. A bare
name says which program only on the machine that looked it up.

The words after a program are the program's, the way the words after
`docker run`'s image are the container's:

```sh
tunneld claude --resume
tunneld :3000 htop -d 5
```

Origins are read left to right, and a word that names a program takes the
words after it as its arguments — up to the first word that can only be an
origin: a bare port like `:3000`, a URL with a scheme, or the program's own
word again. That word starts the next origin, so `tunneld bash :8000` is a
shell beside a service, `tunneld bash bash` is two shells, and
`tunneld htop -d 5 :3000` is the same run as the second line above. A flag, a
path, any other bare word or a `host:port` after a program is the program's,
but not a bare `--`, which ends the origins (see
[Handing off to a command](#handing-off-to-a-command)): a program that needs
one is quoted with its arguments, `tunneld 'npx -- foo'`. A
program can also be quoted together with its arguments, which every shell hands
over as one word — `tunneld :8000 "python3 -m http.server 8000"`. A quoted
group is complete: the words after it are origins again, so
`tunneld 'next dev' bash :3000` is three origins, where `tunneld bash 'next dev'
:3000` is two — a bare program is greedy, so put it last or follow it with a
port or URL. Quoting is also how a program with arguments reads inside a
comma-separated `TUNNELD_ORIGINS`, beside the `?arg=` form below. The
arguments ride the origin as a query, in order, which is how the frame shows
them and how the same run is spelled from the environment or an embedding
program:

```sh
TUNNELD_ORIGINS='exec:///usr/bin/claude?arg=--resume&arg=--model&arg=opus'
```

The arguments are part of what names the tunnel: `claude --resume ABC` and
`claude --resume DEF` are two sessions, so they get two hostnames, and running
the same invocation again from the same directory gets the same one back.

`exec://htop` — the word with its scheme on and nothing after it — is looked up
the same way, because an authority with nothing after it cannot be a provider
being asked for something; it resolves to the same `exec:///usr/bin/htop`.

The lookup is this machine's own — `$PATH` and the executable bit on Unix,
`PATHEXT` on Windows — so the same argument names a program here and a host
somewhere else, and an explicit scheme always wins. A word that resolves only
through the working directory is left alone: a file that happens to sit where
you started tunneld does not become a public origin because you typed its name.

The program starts with the run, once the run knows the tunnel's origin (see
`HTTP_ORIGIN` above), not when the first viewer opens the page, so what it
printed before anybody looked is on the screen when they do. It gets a real
pseudo-terminal, so a full-screen program draws,
keystrokes reach it, and resizing the browser resizes it. Nothing replays when
the page opens — unlike a container, it has not been running since before you
looked.

**A run ends when its programs do.** Once every program the run started has
exited on its own (a restart does not count), the run ends: cleanly, exit status
0, when they all exited 0. When one failed, the run ends with that program's
status (128 plus the signal for one a signal ended) if nobody is at a terminal,
as in CI, so `tunneld :3001 'node scripts/test.mjs'` passes or fails with the
script; with somebody at a terminal it stays up, so the program can be fixed
and started again. A run with containers and addresses beside its programs ends
the same way: they are not programs the run started.

**A program that ends can be started again**, while the run stays up. The page
offers a **restart** where a container's offers only a reconnect, and the next
visit runs it once more on a clean screen. That is a new program and not a
resumed one: nothing it had open before is still open. A container cannot be
offered this, since once its PID 1 has exited there is nothing left to attach
to.

You do not have to wait for it to end. `Ctrl+K` then `q` `r` ends the program and
starts it again, for everyone watching, with the address unchanged — the same
argv, working directory and environment it had the first time. The program is
asked first (`SIGTERM` to it and everything it started) and killed if it has
not left after five seconds.

It is an origin like any other, so it takes an index, gets a multiview tile,
frames itself as `exec:///usr/bin/htop`, and mixes freely with the rest:

```sh
tunneld :3000 attach://dockerd/my-container htop
```

**A machine with no pseudo-terminals** still runs the program. Where
`/dev/ptmx` is missing but devpts is mounted, as in some sandboxes, tunneld opens
`/dev/pts/ptmx` instead and nothing changes. Where there are none at all, on
Linux (amd64 or arm64), tunneld stands in for one: the program runs on one end
of a socket with tunneld's terminal shim preloaded (`LD_PRELOAD`), and asking
about its terminal (`isatty`, `tcgetattr`, the window size, `/dev/tty`) is
answered as a terminal would. vi and less draw at the page's size and redraw on
resize, shells and python edit lines, and Ctrl-C and Ctrl-Z reach the job in
front. Keys typed while a program reads whole lines stay in the line as a
terminal keeps them, arrow keys included (shown as `^[[A`), so what is typed
ahead of a prompt, an up-arrow before the REPL has redrawn, reaches it. A statically linked program, or a Go program, asks the kernel instead
and cannot be helped: it is served over pipes, and a warning at startup and a
line on the page say so. If the shim does not load (a `noexec` temp
directory), the run carries on over pipes and the log says why. One thing
differs from a terminal: `Ctrl-D` on an empty line to a program reading lines
(`cat > notes`) ends input for the rest of the run, so the shell that started
it exits too, as it does over pipes.

Over pipes (those programs, and Windows):
- **Typing:** tunneld does the job of the missing terminal. Your keys are echoed,
  Enter sends the line, and Backspace and `Ctrl-U` edit it.
- **Ctrl-C** interrupts what is running (not on Windows). `Ctrl-D` on an empty
  line ends the program's input.
- **Shells:** a shell run with no arguments (`sh`, `bash`, `zsh`, `fish`, …) is started
  with `-i`, so it prompts and survives `Ctrl-C`. bash, including an `sh` that
  is a link to it, also gets `--noediting`, so it does not echo each line a
  second time.
- **What is lost:** no line editing beyond that, no resize, and no full-screen
  programs.

## Containers

An `attach://dockerd/<container>` origin exposes a terminal attached to a
running container instead of an HTTP service:

```sh
tunneld attach://dockerd/my-container
```

The scheme is the verb and the authority is where it happens: `attach` is what
tunneld does, `dockerd` is the daemon it does it to. That is what leaves room
for a second way into the same container to sit beside the first — the day
there is one it is `exec://dockerd/<container>`, differing in the word that
says what, not in the word that says to what.

`<container>` is a container name or id, or — when neither matches — a Compose
service name. Compose calls a service `web` in project `proj` by the container
name `proj-web-1`, so the name you wrote in the compose file is never the name
the daemon knows; tunneld looks it up by the labels Compose already wrote:

```sh
tunneld attach://dockerd/web
```

A container literally named `web` still wins. The lookup is scoped to tunneld's
own Compose project when it is running inside one; otherwise it spans the host,
and a service name matching more than one container is an error listing them
rather than a guess.

It is an origin like any other, so it takes an index, gets a multiview tile,
and mixes freely with HTTP origins:

```sh
tunneld :3000 attach://dockerd/my-container
```

The semantics are `docker attach`'s, which means most of the behaviour was
decided when the container was started. Without `-t` there is no TTY, so no
line editing and no resize; without `-i` keystrokes reach nothing. The page
shows a small notice bar naming which of those applies — e.g. `no TTY and no
stdin (started without -it) — output only` — rather than leaving you guessing.
With a TTY, Ctrl-C reaches PID 1 and stops the container — that is what
`docker attach` does, not something tunneld adds.

The container's existing output replays when the page opens, so a quiet
container still looks alive.

## The frame

A program's terminal and a container's are served the same way.

The terminal sits inside a frame, with what the session is written into the
border itself: the origin and the address it answers on along the top, and
along the bottom the keys, the build, the machine serving it, how many people
are watching, and the size everyone has settled on.

```
╭─ attach://dockerd/tunneld-example ───────────────────────────────── https://0t8qsb6pq3.tunneld.domain/ ╮
│➜  ~ ls                                                                                                 │
│                                                                                                        │
╰─ ^K  commands ── tunneld v0.0.68 (libtunnel v0.1.11, built go1.26.5) ── my-laptop (2 viewers) [104×2] ╯
```

The origin is written the way you typed it, so the same string pasted back into
a command line still works, and the name inside it is the reference you gave
rather than the id the daemon resolved it to — a Compose service stays the name
you wrote in the compose file. Opposite it is the tunnel's own address for this
origin, which with several origins carries the `?n` that reaches this one, so it
is the address to send somebody else — and it is a hyperlink, so a terminal
that understands OSC 8 opens it in a tab of its own. The frame has nothing to
show there until the tunnel is up, because a container is attached before the
tunnel exists.

The build along the bottom starts with tunneld's name, and that is a link too,
to the provider (tunnel.pizza, or `--provider`'s), so whoever you sent the
address to can find out what is serving it. The "nothing is running" page's
credit links there too, and a sign-in names it: "Sign in with tunneld.it"
under `--provider=tunneld.it`. Its query says it came from a frame and which release drew it,
and nothing about the tunnel, the origin or your machine. The page opens every
link with no `Referer` and no `opener`: the hostname is the tunnel's only
secret, and a `Referer` would carry it to whatever site a link names.

Centred along the top is whatever the terminal calls itself. A terminal carries
a title and a subtitle and they are not the same thing — a prompt framework
sets the title to the running command's whole line and the subtitle to its name
— so they are joined when they differ and said once when they do not. The same
pair names the browser tab, ahead of the origin — a tab loses its end when the
row gets crowded, and a row all beginning `attach://dockerd/` would say nothing. That is the shell talking, not tunneld guessing: a prompt framework
like Oh My Zsh sets the terminal's tab title from its `preexec` hook, which is
the same thing your terminal reads to name a tab. A shell that sets none leaves
the space empty, and one that has not spoken since you connected shows whatever
it last said.

A narrow window drops what it cannot hold, in order: the build first, then the
counts, and the keys last. Above the frame, centred and one row each, sit the
messages the provider sent with the mint, as text with their links by name.
They can change while the run is up: a spec sent to `/_tunneld/.env` that
differs from the running one only in its messages is taken in place, with no
reconnect, and every frame redraws (and resizes, when the number of rows
changes). An open multiview panel picks the change up on its next load.

Every key reaches the program or the container except one:

| Key | |
| --- | --- |
| `Ctrl+K` | Opens the frame's commands. The program never sees it. |
| wheel | Scrolls back through what has gone past, when the program has nothing of its own to scroll. Any key returns you to the live screen. |
| then `q` | The ways out, on a row of their own. Any other key closes it. |
| then `q` `q` | Quit. Ends the run — the tunnel, every origin, and every program it started. |
| then `q` `r` | Restart. Ends the program and starts it again, for everyone watching; the address stays. Offered for a program, not a container. |
| then `q` `d` | Detach. Closes your tab's socket; everyone else keeps watching. |
| then `l` | Show tunneld's own recent log lines over the terminal. `esc` goes back. |
| then `r` | Show the address as a QR code, for a phone pointed at the screen. `esc` goes back. |
| then `c` | Copy the whole history and the live screen. |
| then `f` | Follow on or off: see below. |
| then `esc` | Cancel, and the keystroke is spent on cancelling. |
| — | Messages from the provider sit above the frame in every view. No key moves them. |

`Ctrl+K` is the frame's, and it does cost you a key — kill-to-end-of-line — but
it is the cheaper of the two on offer. The other candidate, `Ctrl-D`, ends a
shared session for everybody watching.

The wheel is decided per notch. A program that asked for the mouse gets it as a
mouse event; a full-screen program gets it as arrow keys, the way a terminal
with alternate scroll would send it; otherwise it is the frame's, and scrolls
back through what the terminal kept — as many lines as a sixteenth of the
memory free when the session starts holds, at about 12 KB a line, from a
thousand to a hundred thousand. A container's memory limit counts. Scrolling is
per viewer, so two people can be reading different places in one terminal. The
bottom border says how far back you are, output arriving while you read stays
below you rather than pulling you down to it, and the first key you press puts
you back on the live screen and still reaches the program.

The frame asks whatever it is drawn on for the mouse — your terminal on the
console, xterm in the tab — which is what makes the wheel reach it, and what
stops either from doing its own drag-select. So the frame does that too, the
same way in both places: drag across the pane, double-click a word,
triple-click a row, or Shift-click to extend what is selected; a drag after a
double or triple click grows a word or a row at a time. The selection is
highlighted and copied to your clipboard on release, with `copied` in the
bottom border to say so. A double click on the address in the top border
copies the address; `Cmd` or `Ctrl`+click opens it. A single click does
neither, since a terminal reports Shift, Alt and Ctrl with a click but not
Cmd, and a single click could be the Cmd+click that opens it. In the tab the copy goes through the browser's clipboard API; on the
console it goes through OSC 52, which iTerm2 honours once "Applications in
terminal may access clipboard" is on, VS Code's terminal honours as is, and
Terminal.app does not — there the highlight shows and nothing is copied.
Inside tmux the copy goes twice, plain and in tmux's passthrough: tmux
forwards the first with `set-clipboard on` and the second with
`allow-passthrough on`, and its defaults are neither, so the border says `sent
to tmux` rather than claiming it landed. Inside screen it goes in screen's own
wrapping, in pieces screen keeps whole. A copy longer than a terminal will take
(74,994 bytes encoded) is not sent, and the border says `too large to copy`.

The frame's selection is the pane's rows on screen. For more than a screen,
`Ctrl+K` then `c` copies the whole history and the live screen, or past
what a terminal will take (74,994 bytes encoded) the end of it, from a whole
line; the border says how many lines went, as `copied (852 lines)`. `Ctrl+K` then `f` turns following off: the view stays where it is
and output arrives below it, with the border saying how far behind it is,
the way the wheel leaves it; the commands' row draws `follow` on red while it
is off. `Ctrl+K` then `f` again,
or any key for the program, is the live screen. The commands' row has no
`esc` chip, so it fits 80 columns; any key that is not a command cancels.

When a terminal goes, the page says so — and offers a way back only when there
is one. Your own connection dropping leaves the terminal running, so it offers
to reconnect; a container whose shell has exited leaves nothing, so it offers
nothing.

`Ctrl-C` and `Ctrl-D` end the program, and what that costs depends on what is
behind the origin. A program can be started again, so they go straight through
— the worst a mistake does is send you back to the page. A container cannot:
once its PID 1 has exited the container is gone and the terminal is over for
everybody watching. So on a container the frame asks a second time, and says
in its border which key is waiting. Typing anything else answers it, and so
does waiting a couple of seconds — a press long after the first is a new
intention rather than the other half of a pair.

**The page is unauthenticated.** The tunnel hostname is the only secret, the
same as every other origin tunneld exposes — but here the thing behind it is a
shell. Anyone with the link has it.

**Nothing of tunneld's own reaches it.** A served terminal's program starts
without any `TUNNELD_` or `LIBTUNNEL_` variable, nor any other name tunneld
keeps from the programs it starts, `TUNNELD_ENV` aside. A shell unsets the same
names again once the person's own startup files have run, since those may
export one back; not on Windows, where tunneld starts a shell as it is. Anybody at the shell can still read the files and processes
its user can, tunneld's included.

## No arguments at all

```sh
tunneld
```

exposes a shell — the one origin every run can have, needing no port to be
listening: `$SHELL`, else the first of `zsh`, `fish`, `bash`, `ksh`, `mksh`,
`dash`, `ash` and `sh` on `$PATH`, else the shell built into tunneld. The most
a person can do at a prompt comes first, so an image with both `bash` and
`dash` (Debian, Ubuntu) gives `bash`. It is the ordinary program path, so the terminal is
drawn on your console as well:

```
https://0t8qsb6pq3.tunneld.domain/
  -> exec:///bin/zsh
```

An argument, `TUNNELD_ORIGINS`, or a seed from an embedding program all outrank
it. A `$SHELL` naming a program that is not there is passed over, with a warning
naming it, rather than read as an address: a tunnel to nothing is never the
answer.

**In a Kubernetes pod** (`KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT`
set), a bare run first looks for the pod's own apps: TCP sockets already
listening in the pod's network that no process it can see holds, which is what
a `kubectl debug` container or a sidecar finds. Each port counts once, one only
on loopback stays private, and only those that speak HTTP or HTTPS are kept:
each is heard out for 100 ms (a banner rules it out), then offered a TLS
handshake, then asked `HEAD /` with tunneld's `User-Agent`, at most a second
each. Those become the run's first origins, `http://localhost:<port>` or
`https://localhost:<port>`, and the shell comes after them. So

```sh
kubectl debug <pod> -it --image ghcr.io/tunneld-it/tunneld
```

beside nginx puts nginx on the tunnel's bare address and a shell on `?1`. With
nothing found that speaks HTTP, it is the shell alone.

With `-i` and no `-t`, stdin is a pipe and none of the streams is a terminal,
but kubectl relays them onto yours: the spinner still turns while the tunnel
comes up, and since Ctrl+C there ends kubectl and leaves the tunnel running,
the run is stopped with Enter instead, which the hint says.

The built-in shell is [Elvish](https://elv.sh), for a machine with no shell of
its own — a container image with none of those shells, a scrubbed environment. It
is tunneld's own executable run again as the shell, so it is served like any
program, on a pseudo-terminal where Ctrl-C ends what is running and not the
shell. It has its own line editor (history, completion, the arrow keys) and its
own language, which is not POSIX: `export`, `$(…)` and `&&` are spelled
differently. History lasts as long as the session; nothing is stored. Not on
Windows, which has no pseudo-terminal to serve it on: there, a run with no
shell of its own is refused for having no origin.

It brings commands with it: every one of [u-root](https://github.com/u-root/u-root)'s
that builds for the system — `ls`, `cat`, `grep`, `find`, `tar`, `wget`
and well over a hundred more on Linux, fewer on macOS, where the ones
that drive Linux itself (`mount`, `ip`, `insmod`) do not build. They go at the
end of the shell's `$PATH`, so a command the machine has is the one that runs
and these only fill what is missing. Each is tunneld's own executable again,
under the command's name, from a temporary directory that is removed when the
shell exits.

## The console you started it from

With exactly one `attach://` or `exec://` origin, the terminal is drawn on
your own console too:

```sh
tunneld zsh
```

The URL is printed first, then the frame takes the screen — the same frame a
browser gets, joined to the same session. Both ends see one terminal, count
each other in the viewer count, and interleave what they type.

No browser opens for it: the terminal is already on a screen
you are looking at, and a tab on top of it is a second copy of the one thing
you can see — counted as another viewer, competing for the same keystrokes.
Paste the URL somewhere if you want it there too.

`^K q d` gives the console back and leaves the tunnel up — the run says how to
stop it once you are looking at a prompt again. `^K q q` ends the run. So does
the program ending on its own: the frame stays up with its last screen and an
`ended` chip in the border, and the next key gives the console back with the
run already over, nothing left waiting for Ctrl+C.
There is no `Ctrl-C` for tunneld while the frame is drawing: the console is in
raw mode, so that keystroke belongs to the program, which is the same thing it
means in the browser.

Without a terminal to draw — several origins, an `http://` one, or a console
that is not a terminal — the run says what to press instead:

```
https://0t8qsb6pq3.tunneld.domain/
  -> http://localhost:3000
Press Ctrl+C to stop the tunnel...
```

It goes to stderr, like the origin lines above it: stdout is the machine
interface and carries addresses alone.

Nothing happens unless both of the command's own streams are terminals. stdout
is a machine interface — one public URL per origin — and a frame drawn into a
pipe is a wall of escapes where a script expected an address.

While the console is drawing, tunneld's own log lines stop going to it. They
are still kept, and `^K l` is where to read them.

`l` is the only way to see what tunneld is saying about itself. Those lines go
to the console it was started on, which is not where a viewer is — so a
reconnect, a restart, or the edge disowning the hostname would otherwise
explain nothing to the person actually looking at the terminal.

`x` is the one way out of a terminal you opened from your own machine: the
command ends, and its context takes the tunnel and everything under it. A
container is not tunneld's to stop and keeps running; a program is, and does
not.

Pasting works as it does in any terminal, and an app that asked to be told
the difference between pasted and typed text still is.

## Identity

The mint request can carry a credential, so a provider that gates minting can
tell who is asking. tunneld does not create one — it looks where this machine
already keeps one, and sends what it finds:

```sh
tunneld :3000                               # the default, github,anthropic
tunneld --identity-providers=anthropic :3000
tunneld --identity-providers= :3000         # send nothing
```

Every provider in the list is asked at once, and the first **in the list** to
find a credential wins: the order is a preference, not a race, so which lookup
happens to finish first never decides. Once the answer is known, the ones
still looking are stopped. A list of several costs the slowest lookup it has
to wait for, not their sum.

`github` asks `gh auth token` first, since a logged-in `gh` is the identity the
machine is actually using, and falls back to `GITHUB_TOKEN`, `GH_TOKEN`,
`GITHUB_PERSONAL_ACCESS_TOKEN` and `ACTIONS_RUNTIME_TOKEN`, in that order. The
last of those is the Actions runner's own token, scoped to the runner's
services rather than the GitHub API; it is sent because it is the only
credential a default Actions job has, and what it is worth is the mint
provider's call.

`anthropic` reads the OAuth token a Claude Code workspace keeps at
`/home/claude/.claude/remote/.oauth_token`. Anywhere else there is no such
file, and it finds nothing without a wait.

Finding nothing is ordinary: the tunnel mints anonymously, as every tunnel did
before this. A name the list carries that tunneld has no provider for is an
error before anything is minted, so a typo does not quietly send nothing.

`LIBTUNNEL_TOKEN` is the operator's own override and outranks all of it — set
it and no provider is consulted at all.

The credential never appears in a log line, an error, the origin map or the
cached spec. `--log-level=debug` says which provider answered, never what it
answered with.

## Multiview

Several origins behind one hostname are also served as one page, at the
tunnel's own address:

```sh
tunneld :3000 :4000 :5000
```
```
tunneld v0.0.68 (libtunnel v0.1.11, built go1.26.5, cache 5d2a7e61c0b8f394)
https://0t8qsb6pq3.tunneld.domain/
  -> http://localhost:3000
  -> http://localhost:4000
  -> http://localhost:5000
```

One iframe per origin, two columns, and an odd count gives the last tile the
full width of the final row. Each tile is drawn the way the terminal frame
draws itself — xterm's own stylesheet and the frame's palette — with the local
address on the top border, the route that reaches it at the other corner as a
link into a tab of its own, and chips on the bottom border for what the page
can do for the frame: reload it where it is, and once it has gone somewhere,
step it back. The border goes white on the tile that has the keyboard, the way
a console marks its active pane, so a keystroke's destination is never a
guess. Anything the provider said with the mint sits in a bar above the
tiles, the same bar the frame draws, in the colour of how loudly it was said.
When a browser is opened at all, this is the page it lands on.

A tile whose origin is not up yet shows [tunneld's page saying
so](#when-nothing-is-listening), which reloads itself once the origin
answers. A tile showing a gateway's page instead — the edge's, while the
tunnel between is down — is reloaded by the panel every few seconds until it
is not.

The panel is served in front of the origin proxy, so it needs no port and no
origin ever sees the request. It answers **only** the tunnel's own address:
path `/`, an empty query, and a top-level navigation that did not come from a
page already on this host. Everything else belongs to an origin — a subresource
at `/app.js`, a page at `/dashboard`, a frame, a `fetch`, and anything carrying
a query at all. Without that narrowing the panel would swallow every asset an
origin serves, or draw itself inside one of its own tiles.

The query has to be *empty*, not merely free of a routing index, because an
app's root legitimately takes parameters that the caller does not choose. An
OAuth provider redirecting to `https://<host>/?code=…&state=…` reaches the
default origin, as it must. The panel takes no parameters of its own, so it
gives up nothing by answering exactly one address.

Two things worth knowing:

- The page pulls xterm.js's stylesheet from jsDelivr, pinned by version and
  checked with subresource integrity, the same copy a terminal's page loads
  along with xterm.js itself. Those requests are the browser's, made when a
  page opens; `--multiview=false` removes the panel's.
- **Origins that refuse framing are un-refused, narrowly.** An app sending
  `X-Frame-Options: DENY` or a CSP `frame-ancestors` directive would otherwise
  render as a blank tile, so those two headers are dropped — but only on
  requests the panel itself makes, identified by `Sec-Fetch-Dest` being a frame
  and `Sec-Fetch-Site` being `same-origin`.

  A top-level visit keeps everything the origin sent, and so does another
  site's attempt to frame your tunnel: that arrives cross-site and is left
  alone. Nothing else in the policy is touched — `script-src`, `connect-src`
  and the rest survive directive by directive — and a browser too old to send
  `Sec-Fetch` headers strips nothing, so the failure mode is a blank tile
  rather than a quietly weakened origin. `--multiview=false` turns the whole
  thing off.

## Output contract

**stdout** carries the public addresses, one per line and nothing else, so
`tunneld > addresses` is a machine interface and `| head -1` is the default
origin. It carries the help text and `tunneld version` too, which is what keeps
those pipeable.

**stderr** carries everything human: the build banner, the origin each address
reaches, a line for an origin [nothing is listening
on](#when-nothing-is-listening), with `--qr` the address as a QR code, and the
tunnel's own logs at `--log-level`. With the panel on there is one address, and
every origin it serves is listed beneath it. Whatever the provider said with the
mint — a note, a warning or a caution — is not printed here: it is shown on
every terminal frame and above the panel's tiles, where the reader is, every
run, cached spec or fresh.

On a terminal holding both, with `--multiview=false`, that reads as a map:

```
tunneld v0.0.68 (libtunnel v0.1.11, built go1.26.5, cache 3f1c0e2a9b7d4c68)
https://0t8qsb6pq3.tunneld.domain/?0
  -> http://localhost:3000
https://0t8qsb6pq3.tunneld.domain/?1
  -> http://localhost:4000
```

**`-s` (`--silent`, `TUNNELD_SILENT`) is the contract for a script that wants
one line.** stdout carries exactly one: the address a browser would open (the
panel's when there is one, otherwise the default origin's), written once the
tunnel is up, the moment the stop hint would otherwise be printed, and nothing
after it for the life of the run, even when a new spec brings up a new tunnel.
stderr loses the banner, the origin lines, the spinner and the stop hint, and
no frame is drawn and no tab opened. `-s` only takes away; it adds nothing to
stderr. Errors, the logs at `--log-level` and `--qr`'s code still go there. A
program's own output goes where it would without `-s`: behind its name on
stderr when there is no terminal to draw a frame on (a log, a pipe, `docker
logs`), and nowhere when there is one, since no frame is drawn. A run that cannot
start still exits non-zero with nothing on stdout, so the line appearing is the
tunnel being ready. Read it without waiting for the run to end, which it does
not: `$(tunneld -s :3000 | head -1)` would wait for tunneld to exit, since
nothing more is written for a closed pipe to stop it.

```sh
read -r url < <(tunneld -s :3000)   # bash or zsh: returns at the line, the tunnel stays up
```

An address reaches exactly one of the two streams. stdout did carry bare URLs
once while stderr carried a full map, and every address then printed twice
wherever both streams landed together; the de-duplication meant to hide that
could only recognise one file descriptor being literally the other, which a
container's two pipes are not, so it never fired where it was needed most.
Splitting each address from the origin it reaches is not that duplication: the
map still says which origin an address serves, and a script still gets the
addresses without a parser.

**Compose output.** With no frame drawn on the console (several origins,
`--multiview=false` with more than one, or no terminal at all, as in CI), and
not for an `--mcp` run, every origin's lines reach stderr too, behind a prefix
naming it, the way `docker compose up` shows its services. At a terminal with
the [multiview panel](#multiview) up there is none: the panel is where the
origins are watched.

```
[next] ▲ Next.js 16.4.2
[next] - Local:  http://localhost:3000
[:3000] GET / 200 41ms
[:3000] GET /_next/static/chunks/main.js 200 3ms
```

- A program's or container's output, a line at a time, named by its base
  name, while the same output is still served at its address. It is what the
  terminal draws, so a line-oriented program (a dev server, a test suite)
  reads well and a full-screen one (`htop`, `k9s`) does not.
- A line per request to an address the tunnel dials, named by its port for
  one on this machine (`:3000`) and its host otherwise: method, path, status,
  and how long it took.
- In a color per origin when stderr is a terminal. Keystrokes in that
  terminal go nowhere, as with `docker compose up`.

The process runs until `SIGINT`/`SIGTERM`, or until every program it started
has exited (see [Programs](#programs)), and exits non-zero if the tunnel fails
first, or with a failed program's status when nobody is at a terminal.

## The browser

Nothing configures this. Once the tunnel is live, tunneld works out whether
anybody is there to look at it:

| It opens a page when | It stays quiet when |
| --- | --- |
| a terminal is on one of its own streams | none of stdin, stdout or stderr is a terminal — a pipeline, a service manager, a CI step, a container |
| the machine has a display | `$CI` is set to anything truthy |
| an ssh session forwarded one (`ssh -X`) | an ssh session did not, so the tab would open where nobody is sitting |
| | the console is already drawing the terminal, which would make the tab a second copy competing for the same keystrokes |

The decision lives in `display.Open`, which is told what the run is doing and
works out what that means — there is no "should I" for a caller to answer.
Every branch says on `--log-level=debug` why it went the way it did, which is
the only account of a decision nobody typed:

```
DEBUG not opening a browser reason="an ssh session with no display to open on"
```

An embedding program can override it, and nothing else can: there is no flag
and no environment variable. See
[embedding.md](./embedding.md#the-browser).

## Flags

The surface is deliberately small. Everything else the engine can do — origin
TLS, spec replay, edge pinning, the cache directory — is reachable through
`libtunnel`'s own `LIBTUNNEL_*` variables, which pass straight through; see
[its README](https://github.com/cnuss/libtunnel#environment-variables).

Flags go before the origins, docker's rule: parsing stops at the first origin,
and every word after it is positional — an origin, or a program's argument. So
`tunneld --log-level debug :3000`, not `tunneld :3000 --log-level debug`; the
environment variables are not argv and work regardless.

Every flag has an environment mirror, and the flag wins: **flag > environment >
default.**

| Flag | Variable | Effect |
| ---- | -------- | ------ |
| `--no-cache` | `TUNNELD_NO_CACHE` | Don't cache the tunnel spec: mint a fresh hostname every run. Cached, it goes to `<user cache dir>/tunneld/<key>.env` — one file per working directory and set of origins, where the key names that pairing and the banner prints it. Never the working directory by default: a spec is credentials, and a checkout is the one place they must not land. `TUNNELD_CACHE_DIR` moves it, with the run's `.pid` and `.log`, and has no flag; an embedding program's `v1alpha1.WithCacheDir` beats it. |
| `--provider` | `TUNNELD_PROVIDER` | Quick-tunnel provider host to mint against. Default `tunnel.pizza`. |
| `--log-level` | `TUNNELD_LOG` | `debug`\|`info`\|`warn`\|`error` on stderr. Default silent. The run's log file and the terminal's log view keep info and above regardless, and debug too when this asks for it; see [Logs](#logs). |
| `--multiview` | `TUNNELD_MULTIVIEW` | Answer the tunnel's own address with a panel framing every origin. **Default on**, and inert with a single origin, which keeps the bare address for itself. |
| `--qr` | `TUNNELD_QR` | Print the address as a QR code on stderr once the tunnel is up, beneath the origins it reaches, and open no browser tab (an embedding program's `WithOpen(true)` still opens one): the one address a browser would open, the panel when there is one, so one code however many origins. Plain half-block text with no escapes, light modules drawn, so it reads right on a dark terminal; on a light one it is inverted, which many cameras still read. Error correction is level M, which recovers about 15% of a code where the frame's level L recovers 7%, for a code that is text and may be copied on its way to a phone; for the addresses tunnel.pizza mints the two are the same size. Not printed when the console is about to draw a frame, where `Ctrl+K` then `r` is the code. **Default off.** |
| `--mcp` | `TUNNELD_MCP` | Serve MCP on stdin and stdout, for the MCP client that started the run: a plugin's stdio server. stdout then carries JSON-RPC and nothing else, so the addresses a run would print there go to stderr, as does whatever else writes to stdout while it runs: a library, or a program the run starts, and a pipe on stdin is the client's rather than a `kubectl debug -i` session's, so no line on it stops the run: the client closing it does, as a signal would, once that client has sent something on it. A stdin that closes with nothing ever sent (`/dev/null`, or one closed from the start) has no client on it, and the run keeps serving MCP over HTTP, as does a run whose stdout can't be held for the client, which says so in its log. The tunnel's MCP server at `/_tunneld/mcp` is there either way. **Default off.** |
| `-s`, `--silent` | `TUNNELD_SILENT` | Print only the address on stdout, once the tunnel is up, and none of tunneld's own lines on stderr: no banner, origin lines, spinner or stop hint, and no frame or tab. Errors, logs and `--qr` still reach stderr; a program's output goes where it would without `-s`, and nowhere on a terminal. See [Output contract](#output-contract). **Default off.** |
| `-d`, `--detach` | `TUNNELD_DETACH` | Run in the background: the run is started again in a session of its own, and the prompt comes back once its address is out, with a summary on stderr (none with `-s`). The same run already going is handed back instead. Not on Windows. See [In the background](#in-the-background). **Default off.** |
| `-l`, `--list` | `TUNNELD_LIST` | List the runs registered on this machine, a line each, and exit; with `-s`, as one JSON array. Takes no origins. See [In the background](#in-the-background). **Default off.** |
| `-k`, `--kill` | `TUNNELD_KILL` | Stop every run registered on this machine, or the one a pid after it names, the way Ctrl+C would, and exit. See [In the background](#in-the-background). Not on Windows. **Default off.** |
| `--preflight` | `TUNNELD_PREFLIGHT` | Check every network path a tunnel depends on, say which route a run would take, and exit; mints nothing and opens no tunnel. With `-s`, the report as JSON. See [Preflight](#preflight). **Default off.** |
| `--identity-providers` | `TUNNELD_IDENTITY_PROVIDERS` | Identity providers to find a mint credential with, all asked at once, the first in the list to find one winning. **Default `github,anthropic`**: `gh auth token` and then the GitHub environment variables, then a Claude Code workspace's OAuth token. Empty sends no credential. A name with no provider behind it is an error before the tunnel is minted, so a typo does not quietly send nothing. `LIBTUNNEL_TOKEN` outranks all of it. |

So the whole thing runs from a container with no command line at all:

```sh
docker run -e TUNNELD_ORIGINS=http://host.docker.internal:3000,http://host.docker.internal:4000 \
           -e TUNNELD_LOG=info \
           ghcr.io/tunneld-it/tunneld
```

| Command | Effect |
| ------- | ------ |
| `tunneld version` | Print the build identifier — tunneld's, libtunnel's, and the Go toolchain's — and exit. |

A subcommand's name is read as the subcommand, not as a program: to expose a
program called `version`, spell it `exec:///path/to/version`.

`-d`, `-l` and `-k` are the binary's, and the npm launcher passes them on as
typed, so `tunneld -k` and `npx tunneld -k` are one flag; see
[In the background](#in-the-background).

## Handing off to a command

**`--` hands the process to a command.** The words after the first bare `--`
are a command, and the words before it the run's own:

```sh
tunneld /bin/bash -- python3
```

```dockerfile
ENTRYPOINT ["/usr/local/bin/tunneld", "/bin/bash", "--"]
CMD ["/sbin/init"]
```

The run is started again with the words before the `--`, in a session of its
own, `/dev/null` for stdin. Then tunneld becomes the
command: the command is found on `$PATH` and run in tunneld's own process,
keeping its pid, which in a container is PID 1. So an init that must be
PID 1, such as systemd, can be the command. The command gets the environment
as tunneld got it, and stdin and stdout untouched. Nothing it does is
tunneled. The command is started at once, without waiting for the tunnel.

The command's exit is the process's, a container's included. When the
command exits, the run ends too: in a container the kernel ends everything
with PID 1, and anywhere else the run sees its parent go within a second and
stops. An origin exiting does not end the command. The run prints no Ctrl+C
hint, since Ctrl+C is the command's.

**The command's terminal is the command's.** The run left behind writes
nothing to it, not even its address. Once its log file is open, its stdout and
stderr are that file (`<key>.log` in its cache directory, as a `-d` run's are
once it is up): the banner, the address, an origin's mirrored lines, warnings,
even a panic's trace. `tunneld -l`, from the command's shell or
`docker exec`, lists the run's address, and the log has the rest.

Two exceptions:

- **Its log lines, until it's serving.** With `--log-level`
  (`TUNNELD_LOG`), the lines it shows reach the command's terminal as well
  as its log until the run is serving: waiting on a microVM's `run` hook,
  with the hooks served and the origins routed, or with its tunnel up. So a
  start that hangs or fails shows where the command's output is, a
  microVM's console included. From then on, only the log has them, but a
  microVM's hooks: each hook's line, its scripts' output and, at debug, what
  reaches the hooks' listener stay on the terminal for the whole run.
- **A run that ends in an error.** It leaves one line on the command's
  terminal, and so in `docker logs`, so a tunnel that never came up doesn't
  go unnoticed:

```
tunneld: unable to fetch tunnel spec: … (log: /root/.cache/tunneld/<key>.log)
```

**tunneld as PID 1** (`ENTRYPOINT ["tunneld"]`, nothing handed off): its exit
takes the machine or container down, and a line still in a pipe goes with
it. So an exit that's an error says its line on `/dev/console` as well, when
that isn't stderr already, and the exit waits 2 seconds for whatever carries
the console and stderr off the machine.

- A command not found is refused before the run is started.
- `--` with nothing after it hands nothing off: the run is the words before
  it, as if the `--` were not there.
- A `--` ahead of every origin works too: `tunneld -- /sbin/init` hands off
  beside this machine's shell, as a run with no origins serves.
- `tunneld -l` and `tunneld -k` reach the run left behind, from the command's
  own shell or `docker exec`: it is registered like any other. `-k` ends the
  tunnel and leaves the command running.
- With `-d`, refused: there is nothing left to return to.
- Only from tunneld's own command line, since the run is started again from
  it; not on Windows, which has no exec.

## In the background

**`-d` detaches.** `-d`, `--detach` or `TUNNELD_DETACH` starts the run again
in a session of its own, on the caller's stdout and stderr with `/dev/null`
for stdin, and waits for it to say it is up. The banner, the addresses, the
origin each reaches and, with `--qr`, the code arrive exactly as a foreground
run's would. Then the run caches its settings, points its stdout and stderr at
its log file (see [Logs](#logs)), and signals, and the prompt comes back with
a summary read from the files beside it: the directory, the pid and the log,
then what the run shares, said as a sentence, and each address and what it
reaches:

```
🚇 tunneld is now running in the background

    cwd  ~/project
    pid  73146
    log  ~/Library/Caches/tunneld/894bb9b319b7b699.log

  Your applications (http://localhost:3000, /bin/bash) are now available,
  tunneled through https://0tc62f7m9b.tunneld.domain/, at the following
  addresses:

  https://0tc62f7m9b.tunneld.domain/    → multiview
  https://0tc62f7m9b.tunneld.domain/?0  → http://localhost:3000
  https://0tc62f7m9b.tunneld.domain/?1  → /bin/bash
```

One origin reads "Your application (/bin/bash) is now available, tunneled
through https://…/, at the following address:", with its one line after. In
colour on a terminal, unless `NO_COLOR` is set. Under `--no-cache` there are
no cached settings to read, so it says less: the pid and the log. With `-s`
there is no summary at all: the address on stdout is everything. The
addresses are on stdout either way, and nothing of the caller's is held after
that, so `addr=$(tunneld -d -s :3000)` returns with the address, and nothing
lands on a prompt later. With no terminal to read from, the run draws no frame
and opens no browser tab.

The run started again is the same command line, so `-d` must stay among the
options: `tunneld -d :3000 claude`. That run is told it is one to signal
through `TUNNELD_NOTIFY_PID`, the starting process's pid, so it never
detaches again. It sends `SIGUSR2` only to a parent with that pid, since
`SIGUSR2` ends a process that has not asked for it.

A run that ends before it is up (a bad origin, a mint that fails) has already
said so on the caller's streams, and its exit status is passed on. Ctrl+C
while `-d` is waiting ends the run, since nothing has been handed back yet.

**`-d` of a run already going hands that run back.** The same run started
again is refused (see [The npm launcher](#the-npm-launcher), "The same run
twice"). Under `-d` the pid it was refused for comes back, and that run is
handed back the way this one would have been: its addresses on stdout, the
summary on stderr, headed "🚇 tunneld is already running in the background",
exit status 0. With `-s`, the addresses and nothing else. So
`addr=$(tunneld -d -s :3000)` gives the same address however many times it
runs. Under `--no-cache` there are no cached settings to read the addresses
from, so stdout is empty.

The running run comes over a pipe on the started run's fd 3, named in
`TUNNELD_STATUS_FD`. A run takes the pipe only when `TUNNELD_NOTIFY_PID` also
names its parent, and makes it close-on-exec, so no program an origin starts
inherits it. A refused run writes one line of JSON there, naming the run it was
refused for:

```
{"pid":43697,"env":"/Users/me/Library/Caches/tunneld/894bb9b319b7b699.env","log":"/Users/me/Library/Caches/tunneld/894bb9b319b7b699.log"}
```

`env` and `log` are there when the files are. They are paths, not contents:
the settings file also holds the cached spec, which never leaves it. Every run
closes the pipe once it has registered.

`-d` needs a run that registers, which the binary's always does and an
embedding program's does with `v1alpha1.WithPid(pid.New())`. Not on Windows
yet.

**`-l` lists every run.** `-l`, `--list` or `TUNNELD_LIST`, with no origins.
A line each on stdout: the pid, then the address, directory and origins from
the run's cached settings, or its key under `--no-cache`. The origins are
the ones the run serves, those `origin_add` added included, in index order:

```
73146  https://0tc62f7m9b.tunneld.domain/  ~/project  http://localhost:3000, /bin/bash
73190  4a1f0c2d9e8b7a65
```

With `-s`, it is one JSON array on stdout instead, `[]` for none, for a
script: each run's `pid` and `key`, then, those it has, its `address`, the
`addresses` of its origins as a run prints them, its directory as `cwd`, its
`origins` as served, and the paths of its settings file, `env`, and its
`log`. Every path is absolute. The settings file's path, never what it
holds, since the spec is one of the settings:

```json
[{"pid":73146,"key":"894bb9b319b7b699","address":"https://0tc62f7m9b.tunneld.domain/","addresses":["https://0tc62f7m9b.tunneld.domain/?0","https://0tc62f7m9b.tunneld.domain/?1"],"cwd":"/Users/me/project","origins":["http://localhost:3000","exec:///bin/bash"],"env":"/Users/me/Library/Caches/tunneld/894bb9b319b7b699.env","log":"/Users/me/Library/Caches/tunneld/894bb9b319b7b699.log"}]
```

A run is one holding its
`<key>.pid`'s lock in the cache directory; a file whose lock nobody holds is a
run that ended without removing it, and is cleared. With none, it says
"no runs" on stderr, or, with `-s`, `[]`.

**`-k` ends every run.** `-k`, `--kill` or `TUNNELD_KILL`. Every tunneld run on the machine,
for this user — detached or in the foreground of another terminal, started
through npx or not — gets `SIGINT`, which is what Ctrl+C sends a foreground
run, so each tears down the same way: the programs its origins started, the
attach servers, the tunnel. `-k` waits for them, names each one it stopped by
pid and key, and exits non-zero if one is still going after 30 seconds.

`-k <pid>` ends just that run, the same way. It signals runs and nothing
else, so a pid that is no run is refused: "no run with pid 1234", status 1.
More than one word after it is refused too. A restart is `tunneld -k`, then
`tunneld -d …`. A zombie, a run that has ended but whose parent has not yet
reaped it, as a shell that is PID 1 may not, counts as stopped.

**How `-k` finds a run.** The binary registers every run as `<key>.pid` in the
cache directory, beside the `<key>.env` its spec is cached in — whether or
not the spec is, since `--no-cache` is about the hostname and a run that mints
a fresh one is still a run. It holds the file open for as long as it runs and
removes it after teardown, and locks it. `-k` signals the pid written in each
file whose lock is held, and nothing else: the kernel drops the lock however a
process ends, `kill -9` included, so a file nobody holds is a run that is gone
even when the pid in it has since been handed to another program, and `-k`
clears it without signalling anything.

**The same run twice is refused.** The file is locked as well as held, so a
second run of the same thing — the same directory, origins and arguments,
which is the same key — finds the lock taken and stops before it mints
anything, with `ErrRunning` and exit status 75. The binary names the pid; the
launcher, seeing 75, says what to do about it:

```
tunneld: already running as pid 43697
tunneld: it is running in the background or another terminal: npx tunneld -k ends it
```

That is the foreground. Under `-d` the running one is handed back instead
(see [In the background](#in-the-background)).

Two of them would answer on one hostname, and one ending would take the
other's registration with it. The kernel drops the lock with the file,
however the process ends, so a run that died leaves nothing to refuse the
next one.

Registering is the binary's, not the builder's by default: a program that
mounts tunneld as a subcommand is a process `-k` would end whole, so it opts in
with `v1alpha1.WithPid(pid.New())`. See [embedding.md](./embedding.md).

`make clean` removes the cache directory, registrations included, so a run
started before it has to be ended by pid.

`-k` is not offered on Windows yet. Nothing there can deliver a Ctrl+C to a
process on another console, so a stop would skip the teardown `-k` exists to
run, and a run nothing can end cleanly is not one to leave behind.

## The npm launcher

`npx tunneld` runs a small Node launcher, `v1/v1.cjs`, that finds the binary
for the machine and hands it the command line. Everything above is the
binary's, `-d`, `-l` and `-k` included. The launcher adds one thing of its
own.

**An ambiguous line is refused.** A bare program takes every word after it,
up to a port or a URL, so

```sh
npx tunneld claude "next dev"
```

is, as written, one program, `claude`, with `next dev` as its argument. The
shell has removed the quotes before anything runs, but a word with whitespace
in it, whose first word is a program on `$PATH`, is most likely a quoted group
meant as an origin of its own. When one sits among a bare program's
arguments, and is not the value of a flag in front of it (`sh -c "npm run
dev"` is one program on purpose), the launcher stops before the run starts
and exits 1, naming both readings, each ready to paste back:

```
tunneld: ambiguous: 'next dev' could be claude's argument or an origin of its own.
  Say which with quotes:
    npx tunneld 'next dev' claude    two origins
    npx tunneld 'claude "next dev"'  one origin
```

Two origins is the bare program moved last. One origin is the program quoted
together with its arguments, which is a single word with whitespace in it and
so never a bare program; the binary splits it back into the program and its
arguments. Neither line is refused in turn. A prompt,
`npx tunneld claude "fix the bug"`, is not refused at all, because `fix` is
not a program.

## Logs

A run keeps its own log in three places, and `--log-level` decides only one
of them.

- **stderr** shows what `--log-level` asks for, and nothing by default.
- **The terminal's log view** (`Ctrl+K` then `l`) keeps the recent lines.
- **The log file**, `<key>.log` beside the cached spec in
  `<user cache dir>/tunneld/`, keeps the whole run. It is opened as soon as
  the run knows its key, and what was logged before that is written in first.
  Each run appends behind a `--- <time> pid <n>` line, so a restart keeps the
  tail of the run it replaced. A file past 16 MB is started over.

The log view and the file record info and above whatever stderr shows, and
debug too when `--log-level debug` asks for it. Debug is per request and per
keystroke, which a file kept by default would grow by with every visitor.

A request an origin does not answer is a `warn` line, `origin did not
answer`, naming the origin and the dial's error, every time. What stderr
carries without `--log-level` is the one plain line per outage
[beneath the map](#when-nothing-is-listening), which is not a log line and is
not repeated per request.

A detached run points its own stdout and stderr at the same file, so what
bypasses the logger, a panic's trace included, lands there too. The file is
written by the Go side alone; the npm launcher only reads it, for the path
its summary prints.

## Protection

### Password

A tunnel can ask for a password before anything behind it answers: the app,
the multiview panel, every terminal. Set it in the environment:

```sh
TUNNELD_WWW_AUTHENTICATE='Basic pw="$pbkdf2-sha256$i=600000$<salt>$<hash>"' tunneld :3000
```

The value is a `WWW-Authenticate` challenge whose `pw` parameter is the
password's PBKDF2-SHA256 hash (600,000 iterations, a 16-byte salt, the
password NFC-normalized), never the password itself. tunnel.pizza's status
page sets it for you, hashing in your browser. `Basic` is taken once, with
`pw` and optionally `realm` and `charset`; `Bearer`, once, is
[Single Sign-On](#single-sign-on); anything else stops the run with an error
naming the variable.

There is **no flag** for it, on purpose: a command line is readable by every
user on the machine through `ps`, and lands in shell history.

What a visitor gets:

- **A browser** opening a page is sent to `/_tunneld/login`, enters the
  password, and gets a cookie (`__Host-tunneld-auth`, 30 days, `HttpOnly`,
  `Secure`, host-only). `/_tunneld/logout` signs it out and leaves the
  browser on the login page, signed out; on a public tunnel it goes back to
  `next`. Changing the password, or the
  tunnel's secret, signs everyone out.
- **Anything else** (curl, `fetch`, an SDK) gets a `401` with
  `WWW-Authenticate: Basic realm="<realm>", charset="UTF-8"` and no body (the
  `realm` you set, else the hostname the request was sent to), and
  gets through with `curl -u :<password>`.
- Wrong passwords are slowed: at most two checks run at once, and five wrong
  ones from one address within a minute get `429` with `Retry-After: 60`.
  Every wrong one that is checked is logged (`a login`, `via=form` or
  `via=basic`); a right Basic one is not, since an API client sends it on
  every request, and neither is a refusal while an address is held.
- The login page can't be framed by another site (`frame-ancestors 'self'`;
  the multiview panel's tiles may show it). The cookie is `__Host-`, so no
  other tunnel on the shared domain can set one that shadows it, and one the
  app sets under the same name on a longer path doesn't lock a visitor out:
  the first four are tried.
- While a password is set, every response carries
  `Cloudflare-CDN-Cache-Control: no-store`, so the edge never hands a cached
  copy to someone who did not log in.

Where it comes from, first match wins: the environment if the variable is set
at all, else the run's cache file. A password set while running (below) is
written to the cache file, so running the same thing again from the same
directory comes up protected; Public is written as a bare
`TUNNELD_WWW_AUTHENTICATE=` line, so it stays Public. Under `--no-cache` the
`.env` lives in memory: a password works for that run and nothing is written.

Changing it on a running tunnel is a `PATCH` to `/_tunneld/.env`:

- with the tunnel secret (`Authorization: token <secret>`), as for any
  variable, answered `200` with the file as `GET` serves it. A protected
  run's file comes back with the password's salt and hash redacted, which is
  not a challenge `PATCH` takes: to write the whole file back, leave that
  line out; or
- with a **grant**: every `GET /_tunneld/.env` made with the secret answers an
  `X-Tunneld-Grant`, a single-use token good for a minute that may change only
  `TUNNELD_WWW_AUTHENTICATE`, never the spec. tunnel.pizza hands it to the
  owner's browser, which PATCHes the tunnel directly with
  `Authorization: Bearer <grant>`, so neither the password nor its hash passes
  through tunnel.pizza. The answer is `204` with `X-Tunneld-Authenticate`.
  `/_tunneld/.env` answers CORS for the provider's origin
  (`https://<provider>`) and no other.

A PATCH is all or nothing: a value that does not parse is a `400` and changes
nothing. `GET /_tunneld/.env` answers an `ETag`; a PATCH carrying `If-Match`
that names a file other than the current one is a `412` that changes nothing,
so a caller that read the file and writes it back cannot overwrite a newer
one. `If-Match` takes `*`, a list, and the tag weakened (`W/"…"`), as a
compressing hop would return it.
A PATCH carrying `LIBTUNNEL_SPEC` while the run is still taking the last one
(waiting to be read, or a new tunnel being minted from it) is a `429` with
`Retry-After: 1` that changes nothing, never a `200` the run then drops.

Every mint tells the provider what the tunnel's gate is:
`X-Tunneld-Authenticate` with the challenge as a visitor would see it (its
`realm` as set, if one is), absent when the tunnel is public. tunnel.pizza leaves "This tunnel is
publicly accessible." out of a protected tunnel's messages. Every answer under `/_tunneld/`, `ping` among them, carries `X-Tunneld-Authenticate`
with the challenge in public form, the same way, absent when the tunnel is
public.

Every mint also says what the tunnel serves: `X-Tunneld-Origins`, each origin
in order as scheme, host and path (`exec:///bin/bash, http://localhost:3000`).
A query, a fragment and credentials are dropped first, since they can hold a
secret. tunnel.pizza shows the list to the tunnel's owner and to agents the
owner approves, and an origin's place in it is its `n` in `?n`. With it goes
`X-Tunneld-Host`, the machine's hostname (the `HOSTNAME` a run saves in its
`.env`), so `localhost` in an origin has a machine to name, and
`X-Tunneld-Agent`, the `AI_AGENT` of the agent host that started the run
(`claude-code_2-1-309_agent`, `opencode`), empty when none did.

**An app with its own Basic auth.** A request carries one `Authorization`, so
a client cannot send the tunnel's password and the app's at once. Get the
cookie first, then send the app's:

```sh
curl -c jar -u ':<tunnel password>' https://<host>/
curl -b jar -u '<app user>:<app password>' https://<host>/api
```

### Single Sign-On

A tunnel can let in only the people it lists, signed in through the provider
(tunnel.pizza, or `--provider`'s):

```sh
TUNNELD_WWW_AUTHENTICATE='Bearer realm="<host>", sub="github:1234567 github:7654321"' tunneld :3000
```

`realm` is the tunnel's hostname and `sub` the people, space-separated, each
`<provider>:<id>` (GitHub's numeric user id, which a rename never reassigns),
at most 100. tunnel.pizza's status page writes it for you. `sub` is never sent
to a visitor; the public form is
`Bearer realm="<host>", resource_metadata="https://<host>/.well-known/oauth-protected-resource", scope="openid profile offline_access tunnel:http"`.
`Basic` and `Bearer` may be set together: either lets a visitor in. The
tunnel's [owner](#the-owner), when its mint named one, counts as listed
without being in `sub`.

What a visitor gets:

- **A browser** opening a page is sent through `/_tunneld/login` to the
  provider, signs in, and comes back with the same `__Host-tunneld-auth`
  cookie a password gives. Someone signed in but not listed gets a `403` page saying
  who they signed in as, with a way to use another account.
  `/_tunneld/logout` leaves the browser on the login page, signed out:
  signing in again is its button, and the provider may not ask anything if
  the browser is still signed in there and allowed this tunnel before.
  The tunnel signs in as its own OAuth client, `/_tunneld/client.json`, which
  names a key of its own (`private_key_jwt`, one Ed25519 key in `jwks`)
  derived from the tunnel's secret with HKDF-SHA256, so whoever holds the
  spec holds the key. tunneld signs the sign-in's code exchange with it
  ([RFC 7523](https://www.rfc-editor.org/rfc/rfc7523) §2.2), and the
  provider checks it against that document. Before the run has a secret,
  the document is a `503` with `Retry-After: 2`.
- **A program** with an access token from the provider sends
  `Authorization: Bearer <token>`. tunneld checks it against the provider's
  published keys ([RFC 9068](https://www.rfc-editor.org/rfc/rfc9068)): issued
  by the provider, for this hostname (or for `/_tunneld/mcp`, for the MCP
  server), unexpired, for someone listed, holding a [scope](#scopes) for
  what it asks. A good one reaches the app without `Authorization`; a bad one
  is a `401` with `error="invalid_token"`; someone not listed a `403`, no
  body; one without the scope a `403` with `error="insufficient_scope"`
  naming it; the provider unreachable a `503` with `Retry-After: 30`. MCP
  clients find all of this on their own from the `401`.
- **The app** behind the tunnel gets `X-Tunneld-Sub: github:<id>` on every
  request Single Sign-On let in. tunneld drops any `X-Tunneld-Sub` a visitor
  sends, protected or not, so the app can trust it.
- A listed person's token opens what its [scopes](#scopes) reach, and under
  `/_tunneld/` only the MCP server, given a token issued for it. It never
  opens `/_tunneld/.env`, which takes the tunnel secret (or, for `PATCH`, a
  grant) as on any tunnel. The tunnel secret still opens all of `/_tunneld/`.
- Changing the list signs everyone out, as changing a password does.

**An app with its own Bearer auth.** On a tunnel set to Single Sign-On, an
`Authorization: Bearer` from a visitor with no tunneld cookie is tunneld's to
judge and never reaches the app. Sign in in a browser first; with the cookie,
the app's own `Bearer` passes untouched.

### Tunnel tokens

The tunnel's [owner](#the-owner) can have the tunnel mint a long-lived token
for scripts and CI jobs, from tunnel.pizza's status page (⋯ → Create
token…). It works on any protected tunnel, Password, Single Sign-On or both:

```sh
curl -H "Authorization: Bearer $TOKEN" https://<host>/
```

- **Minting.** The owner's browser asks the provider for a 60-second subject
  token, then sends it to `POST /_tunneld/token` as a form:
  `grant_type=urn:ietf:params:oauth:grant-type:token-exchange`,
  `subject_token`, `subject_token_type=urn:ietf:params:oauth:token-type:access_token`
  and `expires_in`, one of `604800`, `2592000`, `5184000`, `7776000` (7, 30,
  60, 90 days) or `0` for none. A tunnel token reaches the app alone: its
  [scope](#scopes) is `tunnel:http`, and a `scope` asking for anything else
  is `invalid_scope`. tunneld checks the subject token against the
  provider's published keys: issued by the provider, to the provider itself
  (`client_id`), with scope `tunnel:token` (which no OAuth client can ask
  for), for this hostname, naming the owner. The answer is RFC 8693's:
  `access_token`, `issued_token_type`, `token_type: Bearer`,
  `scope: tunnel:http` and, unless there is none, `expires_in`. A refusal is `400` with an RFC 6749 error; a tunnel
  with no secret yet a `503` with `Retry-After: 2`; the provider unreachable
  a `503` with `Retry-After: 30`. CORS answers the provider's origin only.
  Nothing is stored, here or at the provider.
- **The token** is a JWT (`EdDSA`, `typ` `at+jwt`): `iss` and `aud`
  `https://<host>`, `sub` the owner, `client_id` the tunnel's own, `scope`,
  `iat`, `exp` unless it has no expiry, and a random `jti`. It is signed with an
  Ed25519 key derived from the tunnel's secret (HKDF-SHA256, info
  `tunneld token key`).
- **At the gate**, a Bearer token whose `iss` is the tunnel itself is checked
  with that key: unexpired, for the owner the mint named. A good one reaches
  what its [scopes](#scopes) reach, without `Authorization` (on Single
  Sign-On, with `X-Tunneld-Sub` naming the owner); a bad one is a `401`;
  before the run has a secret, a `503` with `Retry-After: 2`.
- **Revoking.** There is no list and no per-token revoke: a new secret
  (tunnel.pizza's Reset Tunnel) changes the key, which ends every token the
  tunnel ever minted, and every sign-in.

### Scopes

A token, the provider's or a [tunnel token](#tunnel-tokens), reaches an
origin only holding the scope of the origin's scheme:

| Scope | Reaches |
|---|---|
| `tunnel:http` | `http://` and `https://` origins: the app |
| `tunnel:attach` | `attach://` origins: terminals on something already running |
| `tunnel:exec` | `exec://` origins: programs tunneld runs |

`tunnel:origins` reaches no origin: it lets a token call the MCP server's
`origin_add` and `origin_remove`, which change what the run serves, as the
tunnel's secret and the stdio client can without one. A token adds web
addresses only: starting a program or attaching a container is for the stdio
client and the secret. An
origin one adds still needs its own scheme's scope to reach.

A token holding none of these opens nothing, the panel (`/`) included, and is
a `403` with
`WWW-Authenticate: Bearer error="insufficient_scope", scope="tunnel:http", resource_metadata="…"`.
One routed (`?n`) to an origin whose scope it lacks is the same `403`
naming that scope. A token with no `scope` claim holds none. The tunnel's
password, a sign-in's cookie and the tunnel secret are not tokens and reach
everything they did.

## Environment

Every knob with an env-expressible value has a mirror constant in `v1`, and
**env beats code** — an operator reconfigures a deployed binary without a
rebuild. Variables are read lazily, where the knob takes effect, so a value set
after construction still lands.

| Variable | Mirrors | Effect |
| -------- | ------- | ------ |
| `TUNNELD_ORIGINS` | the arguments | Local origins, comma-separated in the order argv would take them. An origin URL containing a literal comma has to arrive as an argument, which is parsed for no separator. |
| `TUNNELD_NO_CACHE` | `--no-cache` | Whether to skip the spec cache, so every run mints a fresh hostname. Any value `strconv.ParseBool` accepts. |
| `TUNNELD_RECORD_ID` | *(no flag)* | A provider's record to mint the hostname back by, at startup or in a microVM's `run` payload `env` ([hooks](./hooks.md)): handed to libtunnel as `LIBTUNNEL__CLOUDFLARE_RECORD_ID`, with `TUNNELD_NO_CACHE=1`, so no cached spec hints the mint with another, `LIBTUNNEL__CLOUDFLARE_MINT_WAIT=0`, so the mint waits for no DNS to spread, and `TUNNELD_READY_ON_CONNECT=true`, so the tunnel is up at its first edge connection: a provider handing one over knows the run's environment. Neither record id reaches a program tunneld starts, `hooks.d` scripts aside, which see libtunnel's, nor a served terminal, its startup files exporting one back included. |
| `TUNNELD_CACHE_DIR` | *(no flag)* | The directory a run's cached spec, `.pid` and `.log` go in, directly; a relative one is resolved against the working directory. Unset, `<user cache dir>/tunneld/`. A spec is credentials, so one inside a checkout is one `git add` can commit. `-k` and `-l` look there too. `make clean` does not remove it. |
| `TUNNELD_HOOKS_ADDR` | *(no flag)* | The address a microVM's hooks are served on, such as `:32768` (IPv6 and IPv4), or `0.0.0.0:32768` (IPv4 alone): see [A microVM's hooks](./hooks.md). Set, the tunnel is minted only once the provider's `run` hook comes. Unset, none is opened and the tunnel starts at once. Nothing but what reaches the address guards it. |
| `TUNNELD_HOOKS_DIR` | *(no flag)* | The directory whose executables answer a microVM's lifecycle hooks: see [A microVM's hooks](./hooks.md#lifecycle-hooks). Unset, `/etc/tunneld/hooks.d`. |
| `TUNNELD_HOOKS_PATHS` | *(no flag)* | Lifecycle paths served beside the providers' own, comma-separated. |
| `TUNNELD_HOOKS_<HOOK>_TIMEOUT` | *(no flag)* | How long a lifecycle hook may take, from 1 s up to its ceiling: see [Time](./hooks.md#time). |
| `TUNNELD_PROVIDER` | `--provider` | Quick-tunnel provider host. |
| `TUNNELD_LOG` | `--log-level` | Level of the tunnel's stderr logger. Unset, it is silent. The name predates the flag, which is why it is not `TUNNELD_LOG_LEVEL`. |
| `TUNNELD_MULTIVIEW` | `--multiview` | Whether to serve the multiview panel. Any value `strconv.ParseBool` accepts. |
| `TUNNELD_IDENTITY_PROVIDERS` | `--identity-providers` | Identity providers to find a mint credential with, comma-separated and in order. Empty sends no credential. |
| `TUNNELD_QR` | `--qr` | Whether to print the address as a QR code on stderr. Any value `strconv.ParseBool` accepts. |
| `TUNNELD_MCP` | `--mcp` | Whether to serve MCP on stdin and stdout. Any value `strconv.ParseBool` accepts. |
| `TUNNELD_SILENT` | `-s`, `--silent` | Whether to print only the address on stdout, and none of tunneld's own lines on stderr. Any value `strconv.ParseBool` accepts. |
| `TUNNELD_DETACH` | `-d`, `--detach` | Whether to run in the background, handing the prompt back once the address is out. Any value `strconv.ParseBool` accepts. |
| `TUNNELD_LIST` | `-l`, `--list` | Whether to list the runs registered on this machine and exit. Any value `strconv.ParseBool` accepts. |
| `TUNNELD_KILL` | `-k`, `--kill` | Whether to stop the runs registered on this machine and exit. Any value `strconv.ParseBool` accepts. Not on Windows. |
| `TUNNELD_PREFLIGHT` | `--preflight` | Whether to check the network and exit instead of running. Any value `strconv.ParseBool` accepts. |
| `HTTP_ORIGIN` | *(no flag)* | Written, never read: set for the programs a run starts to the tunnel's origin, `https://<hostname>`; see [Programs](#programs). |
| `TUNNELD_OWNER` | *(no flag)* | Written, never read: the tunnel's owner as its latest mint named it; see [The owner](#the-owner). Absent when the mint named nobody. |
| `TUNNELD_WWW_AUTHENTICATE` | *(no flag)* | Password protection or Single Sign-On; see [Protection](#protection). Environment only: a command line is readable by every user on the machine. Set and empty means public, deliberately. Unset once read, and left out of the environment of every program the run starts, so none inherits it. |

Binding is [spf13/viper](https://github.com/spf13/viper), one instance per
built command rather than the package global, with each variable bound
explicitly to the constant naming it in `v1` — so the operator-facing strings
live in one registry instead of being derived from flag names.

Names follow `TUNNELD_<KNOB>` for core knobs and `TUNNELD__<IMPL>_<KNOB>` —
double underscore — for implementation-scoped ones, so two implementations can
each expose a `TIMEOUT` without colliding.

An override that is set but unparsable is reported, never silently ignored — a
typo'd knob that quietly did nothing would be indistinguishable from one that
worked. That holds for the flag mirrors (`TUNNELD_LOG=loud` is an error, the
same as `--log-level loud`), which return an error wrapping `v1.ErrInvalidEnv`
naming the variable and the bad value.

The tunnel engine carries its own `LIBTUNNEL_*` surface for everything this one
doesn't expose. Those variables pass straight through and are documented in
[libtunnel](https://github.com/cnuss/libtunnel#environment-variables), not
mirrored here.

## Preflight

`tunneld --preflight` (or `npx tunneld --preflight`) answers, in seconds and
before anything is built around it, whether a tunnel can come up on this
network and, if not, what is in the way. It checks every path a run depends on
at once, each check in its own goroutine with 5 s for everything it does,
waiting on another check included, so the report takes about 5 s however many
paths time out. A check that has not resolved by then fails with `no answer
within 5s`, and so does any check that could not find out: unknown is a
failure, never a pass. The lines keep a fixed order, grouped under Network,
DNS, Edge and Install, each printed once it and every line above it have
resolved (the name first, the result and its mark, `✓`, `!` or `✗`, at the
end of the line), then the route a run would take and one sentence saying
whether tunneld will work here and how, and it exits. It mints nothing and
opens no tunnel: every check is a lookup, a request that changes nothing, or a
handshake closed as soon as it completes. `--provider` picks the host checked,
as for a run.

Only the `address check`, the `GET` and `POST` to the provider's `/ping`, direct
`HTTP/2` and the `relay` decide the route and the last line. Every other check is
informational: its failure is painted yellow rather than red, and changes
neither.

In a sandbox whose only way out is an HTTPS proxy, with no DNS at all:

```text
tunneld preflight  tunnel.pizza

Network
  proxy              tunnel.pizza:443 goes through http://proxy.internal:3128; the edge on 7844 is dialed directly (HTTPS_PROXY=http://proxy.internal:3128)  ✓
  without proxy      blocked without the proxy, so the proxy is the only way out: Get "https://tunnel.pizza/ping": dial tcp: lookup tunnel.pizza on 127.0.0.11:53: server misbehaving  ✓
  captive portal     plain HTTP does not get out, so a portal cannot be seen from here: Get "http://captive.apple.com/hotspot-detect.html": dial tcp: lookup captive.apple.com on 127.0.0.11:53: server misbehaving  ✗
                     → allow plain HTTP on port 80 to see one, or open a browser to check for a sign-in page

DNS
  tunnel.pizza       lookup tunnel.pizza on 127.0.0.11:53: server misbehaving  ✗
                     → the system resolver cannot find tunnel.pizza
  interception       nothing to check: the system resolver did not answer  ✗
  made-up name       the system resolver did not answer  ✗
  edge SRV           lookup _v2-origintunneld._tcp.argotunnel.com on 127.0.0.11:53: server misbehaving  ✗
                     → SRV lookups are refused here; a run falls back to DNS-over-HTTPS
  DoH                tunnel should retry: lookup region1.v2.argotunnel.com on 127.0.0.11:53: Post "https://dns.google/dns-query": dial tcp 8.8.8.8:443: connect: network is unreachable  ✗
                     → DNS-over-HTTPS to cloudflare-dns.com (1.1.1.1) and dns.google (8.8.8.8) is blocked
  address check      through the proxy, which resolves the tunnel's name  ✓

Edge  https://tunnel.pizza/ping, port 7844, or the relay on 443
  tunnel.pizza ping  reachable, 203.0.113.9 not on a blocklist  ✓
  GET                200 OK, certificate issued by "WE1 (Google Trust Services)"  ✓
  POST               200 OK  ✓
  HTTP/2             no edge address: DNS found none  ✗
                     → allow DNS lookups of region1.v2.argotunnel.com
  relay              wss://tunnel.pizza/relay, edge handshake inside as h2.cftunnel.com  ✓

Install  this platform's binary
  release            github.com 302 → github.com 302 → release-assets.githubusercontent.com 200 (Azure Blob storage)  ✓
  npm                registry.npmjs.org 200 → registry.npmjs.org 200 (Cloudflare)  ✓

route: relay
tunneld will work here using an HTTPS mint through the proxy at proxy.internal:3128, the proxy's resolver, and an address check through the proxy, over the relay (a WebSocket on HTTPS 443).  ✓
```

On an open network the last line is "tunneld will work here using a direct
HTTPS mint to tunnel.pizza, DNS-over-HTTPS, and an address check on HTTPS 443,
over direct HTTP/2 (TCP 7844)". When it cannot, the sentence names the first
thing in the way and what to ask for: "tunneld will not work here: the address
check failed (...). A run cannot confirm its address without one of them:
...". Color, on a terminal only, and never under `NO_COLOR`; a pipe or a file
gets the same layout without escapes.

A failing check is followed by what to ask of whoever controls the network.
The report goes to stdout. Preflight is informational: when no route works,
what failed is said on stderr as well, and the exit status is 0 either way, so
a setup script that runs it is never failed by the report. A script that has
to gate on the answer reads the `route:` line, `none` when nothing works.

**`--preflight -s`** prints the report as one JSON object on stdout instead,
once every check has resolved, and nothing on stderr. The exit status is 0 here
too. `route` is `direct HTTP/2`, `relay` or `none`; `assessment` is the last
line's sentence; `checks` are the lines in order, each with its `category`,
`name`, `ok`, `warn`, `detail`, `hint` (left out when it has none) and
`decides`, true for the checks the route rests on:

```json
{"provider":"tunnel.pizza","route":"direct HTTP/2","assessment":"tunneld will work here using a direct HTTPS mint to tunnel.pizza, DNS-over-HTTPS, and an address check on HTTPS 443, over direct HTTP/2 (TCP 7844).","checks":[{"category":"Network","name":"proxy","ok":true,"warn":false,"detail":"none: tunnel.pizza:443 goes direct","decides":false},…]}
```

| Check | What it asks | When it fails |
| ----- | ------------ | ------------- |
| `proxy` | The proxy variables set (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`, `ALL_PROXY`, either case, passwords left out) and whether the provider goes through one. A run takes it for the mint, the relay and the address check, and dials the edge on 7844 directly. | Never; a warning (`!`) when upper and lower case differ (Go reads the upper), when only `HTTP_PROXY` is set (HTTPS goes direct), when only `ALL_PROXY` is set (tunneld does not read it), or when the proxy is SOCKS (the relay speaks HTTP CONNECT only). |
| `without proxy` | With a proxy only: the provider's `/ping` asked directly, so a proxy refusing it can be told apart from a network that does. When the proxy fails and this gets through, the mint's hint says to set `NO_PROXY=<provider>`. | Only when it cannot be asked at all; blocked without the proxy is an answer. |
| `captive portal` | The pages devices ask for to tell whether a network wants a sign-in, all at once over plain HTTP: Apple's (`captive.apple.com/hotspot-detect.html`, and older iOS's `www.apple.com/library/test/success.html`, both `Success`), Android and Chrome's (`connectivitycheck.gstatic.com/generate_204`, a 204), Windows' (`www.msftconnecttest.com/connecttest.txt`, `Microsoft Connect Test`) and Firefox's (`detectportal.firefox.com/success.txt`, `success`). Some portals let one through, often Apple's so a phone shows its sign-in sheet, and hold the rest. | Any of them answers otherwise, a redirect to a sign-in page above all, and the line names which and where it was sent; or none gets out over plain HTTP, since no portal can then be seen. |
| `<provider>` | The provider's addresses from the system resolver. | The resolver cannot find it. |
| `interception` | Whether the system resolver's answer for the provider really is the provider: a private address never is, and any other has to present the provider's certificate. Answers differing from DNS-over-HTTPS prove nothing, since a CDN answers by where it is asked from. Through a proxy the answer is only reported, since a run does not use it. When the mint's GET fails after this, its hint names the interception. | The answer is private, or cannot present the provider's certificate: a hotel's or airport's portal, or a filtering resolver. Also when there is nothing to check, the system resolver not having answered, or the address does not answer. |
| `made-up name` | A name that cannot exist, `tunneld-preflight-<random>.example.com`, from the system resolver. | A warning when it answers: the resolver answers every name, as a captive portal or an advertising resolver does, and none of its answers can be trusted. A failure when the resolver does not answer at all. |
| `edge SRV` | The edge's SRV record, `_v2-origintunneld._tcp.argotunnel.com`, and its targets' addresses. | SRV lookups are refused; a run falls back to DNS-over-HTTPS. |
| `DoH` | `region1.v2.argotunnel.com` over DNS-over-HTTPS, from `cloudflare-dns.com` and `dns.google` at pinned addresses. Its answer is the edge address when SRV gives none. | DoH is blocked. |
| `address check` | The step after the mint: a run asks for its new address from here and prints it only once that comes back through the tunnel. Through the proxy when one applies, which resolves the tunnel's name; otherwise the name over DNS-over-HTTPS, or the system resolver when DoH cannot be reached, and HTTPS 443 directly. No tunnel exists to ask for, so a name always there in the zone mints go to stands in for it, the one the ping names in `x-tunnel-host` (`ping.tunneld.to` for tunnel.pizza), or the provider itself when the ping names none: a network that lets the provider through and not the tunnel zone fails here, as a run would. Its addresses are dialed as a run dials the tunnel's, in order, IPv4 first, each but the last for at most 2 s, with a TLS handshake, and the line names the one that answered. A warning when an address failed before another answered, naming it: a machine with no working IPv6 that drops packets to an IPv6 address is the usual one, and a run spends those 2 s on it each time it checks. | There is no proxy, and neither DNS-over-HTTPS nor the system resolver answers, or none of the addresses answers on 443: a run would mint and never print its address. |
| `<provider> ping` | Under Edge. Whether the provider's edge lets this address through to its mint: a HEAD to `/ping`, which its edge answers ahead of every gate, through the proxy a run uses. tunnel.pizza's answer names the address it saw this machine at (`x-ip`, which a proxy or NAT makes different from any address the machine has) and says whether the mint's blocklist (DroneBL, Barracuda) lists it (`x-dnsbl`), and names the tunnel zone's always-present host the address check dials (`x-tunnel-host`). Early signal only: the route and the last line stay the mint's and the edge's own checks. | A warning when the address is listed (a mint from here is held about 30 s and refused unless it carries a token the provider signed, as `create_tunnel`'s `LIBTUNNEL_TOKEN` is); a failure when it does not answer, does not offer the check, answers without a verdict, or answers anything else. |
| `GET` | The provider's `/ping`, through the proxy a run would use, with the certificate's issuer, so a TLS-intercepting proxy is visible. A certificate tunneld does not trust is named by issuer, with where its CA goes: the system store or `SSL_CERT_FILE`, which Go reads (`NODE_EXTRA_CA_CERTS` it does not). | HTTPS to the provider does not get through. |
| `POST` | The provider's `/ping` with a POST, the mint's method, sent at the same time as the GET. The mint itself is `POST /tunnel`, which this never sends. tunnel.pizza's edge answers `/ping` for GET, HEAD and POST itself, never from its origin, so a cold start cannot time the Mint lines out; a provider without it still shows whether HTTPS and a POST get there. | A POST is refused where the GET was answered (403, 405 or 407, or any `X-Proxy-Error`, which the line repeats). |
| `HTTP/2` | A TLS handshake with the edge on TCP 7844, as `h2.cftunnel.com`, dialed from both sources of its address at once, the SRV targets and the DoH answer, each as soon as it resolves; the first handshake to complete counts. Judged on the handshake, not the connect, which some networks accept and then drop. | TCP 7844 is blocked. A filter matching on server name has to allow `h2.cftunnel.com`, not `argotunnel.com`. |
| `relay` | The WebSocket at `wss://<provider>/relay` (then tunnel.pizza's), through the proxy when one applies, and the edge's TLS completed inside it. | WebSocket upgrades are refused, or something answers TLS for the relay with a certificate tunneld does not trust, named by issuer as for `GET`. |
| `release` | This platform's release binary, `https://github.com/tunneld-it/tunneld/releases/download/<version>/tunneld-<os>-<arch>` (`latest` for a build that is not a release), followed one redirect at a time with a `HEAD` on each, so nothing is downloaded: `github.com` redirects to `release-assets.githubusercontent.com`, GitHub's CDN in front of Azure Blob storage, with a signed address that expires within the hour. The line is the chain of hosts and statuses. Informational: it does not change the route. | A host on the chain does not get through, or answers anything but the file; or there is no binary for this platform. |
| `npm` | This platform's package as `npx` fetches it: its metadata from the registry (`registry.npmjs.org`, Cloudflare, or `npm_config_registry`), then a `HEAD` on its tarball and each redirect after it. `www.npmjs.com`, the website, is never on that path. Informational. | The registry or the tarball does not get through, or there is no package for this platform. |

The route is the first of direct HTTP/2 and the relay that works, in the order
a run tries them; `none` when neither does, when the mint's GET or POST cannot
get through, or when the address check cannot succeed. A run never uses QUIC:
it reaches the edge over HTTP/2 on TCP only, since some networks drop UDP to
the edge while cloudflared retries QUIC there forever, so there is no QUIC
check.

## A microVM's hooks

`TUNNELD_HOOKS_ADDR=:32768` opens a listener of its own for whatever runs a
microVM: `HooksService`, which runs commands, reads their output, and reads
and writes files, and the provider's lifecycle hooks, which the scripts in
`/etc/tunneld/hooks.d/` answer. The router's own listener, which the tunnel
reaches, serves `HooksService` too, behind the tunnel's secret, and never the
lifecycle hooks; the tunnel sends it over HTTP/2 without TLS, so `Exec`'s
two-way stream crosses, and `Run` serves a caller that can't stream its
request. All of it is in [A microVM's hooks](./hooks.md).

## Running in a container

`ghcr.io/tunneld-it/tunneld` is the same binary and nothing else: one layer on
`scratch`, `/usr/local/bin/tunneld`, running as root. The shell it offers is its
built-in one. Another image can take that layer on top of its own, the way
rowdy's `layers-from` does, to carry tunneld without installing it. Docker Hub has the same image, same digest and tags, as `tunneld/tunneld` and
`tunneld/debug`. Every flag has an environment mirror, which is what a container is
configured with:

```sh
docker run --rm -e TUNNELD_ORIGINS=http://host.docker.internal:8080 \
  ghcr.io/tunneld-it/tunneld
```

An `attach://dockerd/` origin needs the daemon socket, which is root-equivalent on the
host — a container holding it can start a privileged container and own the
machine:

```sh
docker run --rm -v /var/run/docker.sock:/var/run/docker.sock \
  -e TUNNELD_ORIGINS=attach://dockerd/my-container ghcr.io/tunneld-it/tunneld
```

Images are signed by digest, so a moved tag cannot inherit a signature, in
both registries (`tunneld/tunneld:<tag>` verifies the same way):

```sh
cosign verify ghcr.io/tunneld-it/tunneld:<tag> \
  --certificate-identity-regexp '^https://github.com/tunneld-it/tunneld/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```
