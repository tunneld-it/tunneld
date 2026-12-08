# A microVM's hooks

`TUNNELD_HOOKS_ADDR=:32768` opens a listener of its own for whatever runs a
microVM, with two things on it:

- **[`HooksService`](#hooksservice)**: the VM's caller runs commands, reads
  their output, and reads and writes files, as gRPC.
- **[Lifecycle hooks](#lifecycle-hooks)**: the provider's calls as a microVM is
  built, run, suspended, resumed and terminated, each answered by the
  scripts in `/etc/tunneld/hooks.d/`.

The listener speaks HTTP/1.1, and HTTP/2 without TLS. Anything else on it is a
404. The router's own listener, which the tunnel reaches, serves `HooksService`
too, behind the tunnel's secret ([over the tunnel](#over-the-tunnel)), and
never the lifecycle hooks. On the hooks listener, nothing guards them but the
listener itself: what reaches the address is the gate,
the provider's token on a microVM's endpoint or a host-only network, and anyone who
reaches it can run commands as tunneld's user. Serve it on a port of its own,
and leave that port out of the tokens callers get. Unset,
nothing is opened.

- **Which addresses:** `:32768` listens on IPv6 and IPv4 both where the
  machine has both. An IPv4 host, `0.0.0.0:32768` or `127.0.0.1:32768`,
  listens on IPv4 alone.
- **Bound at once:** the address is bound the moment tunneld starts, before
  anything else, and served once the run is up. A provider that asks `ready`
  while tunneld is still starting waits for its answer instead of being
  refused. An address that can't be bound ends the run, saying why.
- **What reaches it:** with `TUNNELD_LOG=debug`, every connection is logged as
  it's accepted (`hooks connection`, its remote address) and every request as
  it arrives (`hooks request`, its method, path, remote address and HTTP
  version), before anything answers it. A provider that never connects, or
  asks at a path or with a method tunneld doesn't serve, shows there.

> [!WARNING]
> **Set, the tunnel waits for the provider's `run` hook.** No `run` hook, no
> tunnel. A microVM image is built from a snapshot of the running process, so
> whatever tunneld had minted by then, every microVM run from the image would
> share. With `TUNNELD_HOOKS_ADDR` set:
> - **At once:** the origins are attached, the router and MCP are served,
>   and then the hooks listener opens, so `ready` and `validate` are
>   answered while the image builds, with everything but the tunnel up.
> - **On `run`:** the mint credential is looked for and the tunnel minted,
>   once per microVM.
>
> A run stopped before `run` comes ends quietly, having minted nothing.
>
> **Don't build an image with a populated `TUNNELD_CACHE_DIR`.** The cached
> spec is read while the image builds, so every microVM from it would resume
> the same hostname and secret. A fresh image has no cache, and each microVM
> saves its own once its tunnel is up.

For what tunneld does otherwise, see the [README](../README.md) and the
[reference](./reference.md).

## `HooksService`

`HooksService` is at `/_tunneld/tunneld.hooks.v1.HooksService/<Method>`,
defined in
[`proto/tunneld/hooks/v1/hooks.proto`](../proto/tunneld/hooks/v1/hooks.proto),
over Connect, gRPC and gRPC-Web. `Exec`'s two-way stream needs HTTP/2; `Run`
is the same command for a caller that can't stream its request.

**`Exec`** is one two-way stream:

1. The caller sends the spec: `cmd`, `args`, and optionally `cwd`, `env`,
   `detached`, and a terminal size `tty` with `term`.
2. The command starts from `cwd`, in tunneld's environment for a program it
   starts, without the tunnel's secrets, with `env` over it. It leads a
   process group of its own, on pipes, or on a terminal of that size with
   `TERM`.
3. The stream answers the command's id, then `started` with its pid and
   when, then its output as it comes, stdout and stderr apart (a
   terminal's is all stdout), then `exited`: the code, or 128 plus the
   signal for one a signal ended, with the signal's name.
4. A missing `cwd` exits 1 and says so, and a command not found exits
   127, before anything starts.
5. After the spec, the caller sends stdin and resizes. Closing its side
   closes the command's stdin, so a caller that sends nothing gives it an
   empty one; on a terminal, it types the terminal's end of input, Ctrl-D.
6. A caller that hangs up ends the command, and everything it started in
   its session, every group a shell made included: SIGTERM, then SIGKILL
   five seconds on. A `detached` command's stream ends once it has started
   instead, and the command runs on.

**`Run`** is `Exec` for a caller with nothing to send after the spec, a
fetch-only one such as a Worker: it takes the spec alone as its request,
and answers the same events. It is one server stream, so it works over
HTTP/1.1, Connect's fetch transport, and gRPC-Web. The command's stdin is
empty, a `detached` command's stream ends once it has started, and the
request ending is a hang-up, as for `Exec`.

The command's output never comes before `started`, so the caller has the
pid first. The command's environment never carries `TUNNELD_HOOKS_ADDR`,
so a tunneld it starts opens no hooks of its own.

**Every event is kept** as an `ExecRecord`, one protojson line under a
`tunneld.exec` key: to stderr, the VM's log beside tunneld's own lines
(stdout stays a run's addresses), and to `exec/<cmd_id>.jsonl` in tunneld's
run directory (`v1alpha1.WithCacheDir`, `TUNNELD_CACHE_DIR`, or `tunneld`
under the user's cache directory). Output is kept in pieces of at most
48 KiB, and no more than 16 MiB of a command's stdout and stderr; output
past that is cut, and one record says it was `dropped`. The stream itself
is not limited, and the exit is always kept.

**`Output`** reads a command's kept output from a `cursor` on, both streams
or one, with the cursor to read on from, the exit code once it has one,
and whether any output was cut, wherever the cursor is. The cursor is a
place in the command's file, so a read from one reads only what follows
it. With `timeout_ms` and nothing new, it waits up to that long, at most 25
seconds, for more or for the exit. A machine with no run directory keeps no
output, and `Output` says so.

**Files.** A relative path is from where a command starts, tunneld's own
working directory.

- **`ReadFile`** answers a file's bytes, or the range asked for (`offset`,
  `length`), cut at its end. A path that isn't there is `NOT_FOUND`, an
  offset past the end `OUT_OF_RANGE`, and a directory
  `FAILED_PRECONDITION`. More than 64 MiB at once is `RESOURCE_EXHAUSTED`:
  read a big file in ranges.
- **`WriteFile`** writes a file whole, through a temporary file beside it
  and a rename, so nothing ever reads it half written. Missing parents are
  made 0755. Its permissions are `mode` when given; a file already there
  keeps its own, and a new one is 0644. A directory in the way, or a mode
  past 0777, is refused.
- **`MkDir`** makes a directory and its missing parents, 0755 or `mode`,
  which a directory already there is set to as well. A file in the way is
  refused.
- **The answers:** `WriteFile` and `MkDir` both answer the path, made
  absolute, and the permissions it ended with.

## Over the tunnel

The router's listener, the one the tunnel reaches, serves `HooksService` at
the same `/_tunneld/tunneld.hooks.v1.HooksService/<Method>`, for the provider
holding the tunnel's spec. It needs `Authorization: token <secret>`, the
tunnel's secret base64-encoded, the same token `/_tunneld/mcp` takes; a
request without it is refused with a 401, Connect's `unauthenticated`. The
lifecycle hooks are never on it.

The tunnel sends this path to the router over HTTP/2 without TLS, and every
other request over HTTP/1.1, so `Exec`'s two-way stream crosses it, for a
caller whose client streams both ways over HTTP/2. A caller that can't stream
its request, fetch for one, runs a command with `Run`; `Output`, `ReadFile`,
`WriteFile` and `MkDir` are one request each:

```sh
curl -sN https://<hostname>/_tunneld/tunneld.hooks.v1.HooksService/Run \
  -H "Authorization: token $SECRET" \
  -H 'Content-Type: application/connect+json' \
  --data-binary @<(printf '\0\0\0\0\x25{"cmd":"sh","args":["-c","uname -a"]}')
```

The body is one Connect envelope: a flags byte, the message's length in four
bytes, then the JSON. `buf curl` writes it for you:

```sh
buf curl --protocol connect --schema proto \
  -H "Authorization: token $SECRET" \
  -d '{"cmd":"sh","args":["-c","uname -a"]}' \
  https://<hostname>/_tunneld/tunneld.hooks.v1.HooksService/Run
```

From JavaScript or TypeScript, `@tunnel-pizza/tunneld-proto` is the service
generated for `@bufbuild/protobuf` v2 and Connect, published with each release
at tunneld's version:

```ts
import { createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { HooksService } from "@tunnel-pizza/tunneld-proto";

const client = createClient(HooksService, createConnectTransport({
  baseUrl: `https://${hostname}/_tunneld`,
  interceptors: [(next) => (req) => {
    req.header.set("Authorization", `token ${secret}`);
    return next(req);
  }],
}));
for await (const ev of client.run({ cmd: "sh", args: ["-c", "uname -a"] })) {
  // ev.event.case is "cmdId", "started", "output" or "exited"
}
```

## Lifecycle hooks

A microVM's provider posts its lifecycle hooks to the hooks port:
`POST /aws/lambda-microvms/runtime/v1/<hook>`. tunneld answers each by running
the executables in `/etc/tunneld/hooks.d/`, in name order, each as
`<file> <hook>`. What a hook does is the image's to say: flush an app before
a snapshot, drain it before termination, check that it's up while the image
builds. tunneld's own part is the `run` hook, which starts its tunnel (see
above) before that hook's scripts run, so the mint and the scripts go on
together. On every other hook it runs the scripts and answers for them.

**`run` starts the tunnel, then runs its scripts,** and answers once they're
done. Whether its scripts see `HTTP_ORIGIN=https://<hostname>`:
- **With `TUNNELD_READY_ON_CONNECT=true`,** where the tunnel counts as up at
  its first edge connection, `run` waits for that before its scripts start,
  so they see it.
- **Otherwise** `run` doesn't wait for the tunnel. Its scripts see
  `HTTP_ORIGIN` if the `run` payload's `env` carries it, which a provider that
  knows the hostname can put there. Every hook after `run` sees it.
- **A `run` payload's `HTTP_ORIGIN` wins** over the `https://<hostname>`
  tunneld would set once the tunnel is up: the provider knows the address its
  sandboxes answer on, a local one's `http://<name>.localhost:<port>` among
  them. Scripts, origins, `Exec` and the served shell all get the payload's;
  tunneld's log says so once, at info, when the two differ.

And:
- A `run` that comes before tunneld is ready to start its tunnel waits for it,
  holding no other hook up.
- If tunneld is still not ready, or, waiting, the tunnel not up, at the
  hook's limit, or the tunnel can't be started, the answer is a `500`
  (`tunneld run: …`) and no script runs.
- A second `run` runs its scripts again at once and leaves the tunnel as it
  is.
- A `run` that comes after the run has stopped answers `500`
  (`tunneld run: the run has ended`).

**The `run` payload can hand tunneld environment.** The string a microVM is
run with (`run-microvm --run-hook-payload`) arrives in `run`'s body. tunneld
reads it as the base64 of JSON with an `env` object of names to string
values, and sets each name in its own environment before the first mint. The
mint reads them, so a value known only once a microVM runs
(`LIBTUNNEL__CLOUDFLARE_RECORD_ID`, the record its hostname is resumed by) is
in the first mint rather than in a second that replaces it, and the image
never changes:

```sh
payload=$(printf '%s' '{"env":{"LIBTUNNEL__CLOUDFLARE_RECORD_ID":"abc123"}}' | base64)
aws lambda-microvms run-microvm --image-identifier … --run-hook-payload "$payload"
```

- **Where it is in the body:** the `runHookPayload` beside the `microvmId`,
  as the provider documents it, or else the whole body.
- **Base64,** so nothing needs escaping in the body's JSON, an environment
  variable or a shell. The provider's limit of 16,384 bytes is on the base64,
  which leaves about 12 KB of JSON.
- **Every name in `env`** is set, as it is, before the `run` hook's scripts
  start, so they see it. Other keys in the JSON are left alone.
- **Names starting `LIBTUNNEL_` or `TUNNELD_`** are tunneld's own: they're
  kept from the programs it starts (origins, `Exec`, hooks.d scripts), but for
  `LIBTUNNEL__CLOUDFLARE_RECORD_ID`, which hooks.d scripts see. Any other name
  in `env` reaches them.
- **`TUNNELD_RECORD_ID` in `env`** short-circuits as it does at startup
  ([reference](./reference.md#environment)): the first mint is by that
  record (`LIBTUNNEL__CLOUDFLARE_RECORD_ID`), with no cached spec as a hint
  and no wait for DNS, and the tunnel is up at its first edge connection.
- **Only the first `run` counts.** A second one's `env` is ignored, since the
  tunnel already exists.
- **A payload that won't decode, isn't such JSON, or has no `env`,** sets
  nothing, and `run` answers as it would without one. Plain JSON, not
  base64, sets nothing either. tunneld's log warns which it was (never what
  the payload held), since the first mint then goes without it. An empty
  body warns of nothing.
- **hooks.d scripts get the whole payload** as `TUNNELD_HOOK_RUN_HOOK_PAYLOAD`
  (still base64, as sent) and in the body on stdin.

| Hook        | When the provider calls it                        | Body | Its timeout   |
| ----------- | ------------------------------------------------- | ---- | ------------- |
| `ready`     | While the image builds, once `ENTRYPOINT` starts  | none | 1–3600 s      |
| `validate`  | On a microVM from the new image, before it's used | none | 1–3600 s      |
| `run`       | After a microVM starts from the snapshot          | JSON | 1–60 s        |
| `suspend`   | Before a microVM is snapshotted                   | none | 1–60 s        |
| `resume`    | After a microVM is restored                       | none | 1–60 s        |
| `terminate` | Before a microVM is destroyed, never on a suspend | none | 1–60 s        |

Any hook name of lowercase letters, digits and dashes runs, so a hook a
provider adds later reaches the scripts with no tunneld release. Other names
are a 404, and other methods a 405.

**Where the hooks are posted:**
- **Every path in `hooks.LifecyclePaths`** is always served. It is keyed by
  provider, and `"aws.microvm"`, at `/aws/lambda-microvms/runtime/v1/`, is
  its one entry today.
- **A provider that posts elsewhere:**
  `TUNNELD_HOOKS_PATHS=/other/runtime/v1,/third/hooks`, or
  `hooks.WithLifecyclePaths` in code, serves those prefixes as well.

Each path is answered alike, with the same limits. A path must be a clean
absolute one, and not under `/_tunneld/`; anything else refuses the start.

### Which files run

`/etc/tunneld/hooks.d/`, or the directory `TUNNELD_HOOKS_DIR` names (or
`hooks.WithHooksDir`; a relative one is from tunneld's working directory),
read again for every hook. A file dropped in takes part
from the next one. A missing or empty directory is no error: every hook
answers 200.

**An image that enables `ready` needs a script for it.** With none, `ready`
answers 200 at once, and the provider snapshots the image then, its app
perhaps still starting, for every microVM run from it. The script checks the
app and exits 75 while it isn't up, 0 once it is; the
[plain-app recipe](#a-plain-app-as-the-command) shows one.

- **Names:** as `run-parts --lsbsysinit` takes them:
  - LANANA's (`^[a-z0-9]+$`);
  - the LSB's hierarchical names (`^_?([a-z0-9_.]+-)+[a-z0-9]+$`, such as
    `my.pkg-hook`);
  - Debian's cron names (`^[a-zA-Z0-9_-]+$`).

  A `README.md`, a `50-app.sh`, a `.dpkg-old`, an editor's backup or a
  hidden file is skipped, and an executable skipped for its name is said in
  tunneld's log at info.
- **Executable regular files,** or links to them. Anything else is skipped.
- **Order:** by name, byte-wise, so `10-…` runs before `50-…` and `90-…`.

```
/etc/tunneld/hooks.d/
├── 10-wait-network   # the base image's
├── 20-postgres       # the database layer's: suspend → CHECKPOINT
├── 50-app            # the app's: ready → its health check
└── 90-metrics        # a monitoring layer's: every hook → an event
```

Every script runs for every hook and decides from `$1` whether it has anything
to do.

### How each runs

`/etc/tunneld/hooks.d/50-app suspend`, executed directly, no shell between;
its `#!` line says what runs it. Each script gets:

- **its environment:** tunneld's for a program it starts, plus:
  - `TUNNELD_HOOK`, the hook's name;
  - `TUNNELD_HOOK_<FIELD>` for each string field of a JSON object body, its
    name from `camelCase` to `UPPER_SNAKE`. On `run`, that's
    `TUNNELD_HOOK_MICROVM_ID` and `TUNNELD_HOOK_RUN_HOOK_PAYLOAD`: the
    microVM's id, and the string passed to
    `run-microvm --run-hook-payload`. A field that isn't a string sets
    nothing, and one over 64 KiB arrives on stdin only, since Linux takes no
    longer string in an environment; tunneld's log warns which;
  - `TUNNELD_HOOKS_ADDR`, so a script can reach the hooks' listener, and
    `LIBTUNNEL__CLOUDFLARE_RECORD_ID`, the tunnel's record, the `run`
    payload's included. No other program tunneld starts sees either. The
    record ID finds the tunnel: whoever holds it can resume it, so a script
    shouldn't log it where others can read it.

  What else it has:
  - **Kept from it:** the tunnel's password (`TUNNELD_WWW_AUTHENTICATE`), the
    mint credential (`LIBTUNNEL_TOKEN`) and the tunnel's spec
    (`LIBTUNNEL_SPEC`), and any other `LIBTUNNEL_` or `TUNNELD_` name the
    `run` payload set.
  - **The image's environment** as it is, `TUNNELD_*` and `LIBTUNNEL_*`
    included, and the `run` payload's other names, from `run`'s scripts on.
  - **Set by tunneld:** `LIBTUNNEL__CLOUDFLARE_PROVIDER` (`TUNNELD_PROVIDER`'s
    value) and `TUNNELD_ENV` (the run's spec file, when it keeps one) from the
    start; once the tunnel is up, `HTTP_ORIGIN` (`https://<hostname>`, or a
    `run` payload's, from `run`'s scripts on) and `LIBTUNNEL_HOSTNAME` (the
    hostname). `QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING`, which tunneld's
    tunnel sets for itself, reaches a script only when tunneld was started
    with it.
- **`/` as its working directory.**
- **the body on stdin,** whole, a copy for each script: `run`'s JSON, empty
  for the hooks that have none. A body over 1 MiB is a 413, and one still
  arriving at the hook's limit is answered out of time; nothing runs for
  either.
- **a session of its own,** so ending it ends what it started.

Its stdout and stderr go to tunneld's stderr, the VM's log, a line at a time
behind its name and the hook: `hooks.d/50-app suspend: flushed 12 rows`. On a
hand-off (`tunneld -- <cmd>`), they and each hook's own line stay on the
command's terminal for as long as the run lasts, after the rest of tunneld's
lines have gone to its log.

### The answer

Scripts run one at a time, in order. Each one's exit status decides:

| A script exits | It means                                     | The hook answers |
| -------------- | -------------------------------------------- | ---------------- |
| `0`            | Done                                         | The next script runs; once all are done, `200` |
| `75`           | Not yet, `EX_TEMPFAIL`: ask again            | `503`            |
| anything else  | Failed                                       | `500`            |

The first script that doesn't exit 0 stops the hook, and those after it don't
run. A `500`'s body names the script, its exit status and the last 4 KiB of
its stderr. A script a signal ended has failed with 128 plus the signal, and one that
won't start with 127 (not found, its `#!` interpreter included) or 126 (not
allowed), as a shell says it.

`terminate` is the exception: every script runs whatever the ones before it
did, since the VM goes either way and one package's failed flush mustn't
skip another's cleanup. Its answer still names the first failure.

The provider asks again on a `503` only for `ready` and `validate`, and each time the
scripts run again from the first. A script there should check and exit at
once, 0 or 75, never wait in a loop. On the other hooks a `503` is a failure
like any other answer that isn't `200`.

### Time

The provider never tells the VM a hook's timeout, so a hook ends at whichever comes
first:

- **The provider hanging up,** when it closes the request. The running script is
  ended, and nothing is answered.
- **The hook's limit:**
  - `TUNNELD_HOOKS_<HOOK>_TIMEOUT` when it's set;
  - otherwise its ceiling, 3600 s for `ready` and `validate` and 60 s for
    every other hook, one a provider adds later included.

  A hook is never held longer than the provider could wait for it.

```sh
TUNNELD_HOOKS_SUSPEND_TIMEOUT=25   # the image's suspendTimeoutInSeconds is 30
TUNNELD_HOOKS_READY_TIMEOUT=300    # its readyTimeoutInSeconds is 600
```

**The timeout variables:**
- **Names:** the hook's name in `UPPER_SNAKE`, dashes as underscores.
- **Values:** whole seconds, the provider's unit, or a Go duration such as `1m30s`.
- **Bounds:** one above the ceiling is held to it, with a warning. One
  under 1 s, the provider's least, or one that isn't a number, refuses the
  start.

Set a few seconds under the image's own timeout, tunneld answers before the provider
gives up. The answer and the log say which script ran out of time, and on
`ready` the `503` arrives while it will still ask again.

**At the limit:**
- the running script's session gets SIGTERM five seconds before it, or
  halfway to it for a limit under 10 s, so a short one still leaves the
  script time, and SIGKILL at it;
- a script that heeds SIGTERM by exiting 0 before the limit has finished,
  and the hook goes on; one that exits otherwise, or is still running at the
  limit, is out of time, and what is left of its session, a child that
  ignored SIGTERM included, is killed with it;
- no script starts once its SIGTERM would already be due;
- the hook answers `503` on `ready` and `validate`, so a check that hangs
  becomes "not yet", and `500` on the rest. Either names the script:
  `hooks.d/20-postgres suspend: out of time, its limit 25s`, or
  `hooks.d/90-metrics suspend: not started, out of time, its limit 25s`.

The limit is the whole hook's, every script in it, because the provider's timeout is
the hook's. A script with long work should leave it in the background, as
any init hook should. A child a script leaves behind once it has exited runs
on.

Hooks are answered one at a time: one arriving while another runs waits for
it, its time counting from when it came.

## Settings

| Variable | Effect |
| -------- | ------ |
| `TUNNELD_HOOKS_ADDR` | The address the hooks are served on, such as `:32768`. Set, the tunnel waits for the `run` hook. Unset, none is opened, the tunnel starts at once, and nothing below is read. |
| `TUNNELD_HOOKS_DIR` | The directory whose executables answer the lifecycle hooks. Unset, `/etc/tunneld/hooks.d`. |
| `TUNNELD_HOOKS_PATHS` | Lifecycle paths served beside `hooks.LifecyclePaths`, comma-separated. |
| `TUNNELD_HOOKS_<HOOK>_TIMEOUT` | How long `<hook>` may take, in seconds or as a duration, from 1 s up to its ceiling. |

All are environment only. In code, `v1alpha1.WithHooks` takes a
`hooks.New(...)` with `hooks.WithHooksDir`, `hooks.WithLifecyclePaths` and
`hooks.WithTimeout`, and a variable that is set wins over its option, so a
deployed binary can be reconfigured without a rebuild; paths add up.
`hooks.WithListener` is the exception: a listener handed over in code
replaces `TUNNELD_HOOKS_ADDR`'s. On
Windows, where a script's children can't be ended with it, every lifecycle
hook answers 501. The command tunneld hands its process to after `--` never
sees `TUNNELD_HOOKS_ADDR`, so a tunneld it starts opens no hooks of its own.

## Recipes

### A plain app as the command

```dockerfile
ENV TUNNELD_HOOKS_ADDR=:32768
COPY 50-app /etc/tunneld/hooks.d/50-app
ENTRYPOINT ["/usr/local/bin/tunneld", "/bin/bash", "--"]
CMD ["node", "/app/server.js"]
```

```sh
#!/bin/sh
# /etc/tunneld/hooks.d/50-app
case "$1" in
  ready|validate)
    curl -fsS --max-time 2 http://127.0.0.1:3000/healthz || exit 75 ;;
  run)
    curl -fsS -X POST http://127.0.0.1:3000/admin/tenant \
      --data-urlencode "id=$TUNNELD_HOOK_MICROVM_ID" \
      --data-urlencode "payload=$TUNNELD_HOOK_RUN_HOOK_PAYLOAD" ;;
  suspend)   exec curl -fsS -X POST http://127.0.0.1:3000/admin/flush ;;
  terminate) exec curl -fsS -X POST http://127.0.0.1:3000/admin/drain ;;
esac
```

- **On `run`,** set up whatever is the microVM's own. Everything made before
  the snapshot, every microVM from the image shares.
- **On `terminate`,** drain the app without making it exit. It's PID 1, and its
  exit takes the VM down, tunneld in it, before the `200`.

### systemd as the command

```dockerfile
ENV TUNNELD_HOOKS_ADDR=:32768
COPY 50-systemd /etc/tunneld/hooks.d/50-systemd
STOPSIGNAL SIGRTMIN+3
ENTRYPOINT ["/usr/local/bin/tunneld", "/bin/bash", "--"]
CMD ["/sbin/init"]
```

One script hands each hook to systemd as a target, `microvm-<hook>.target`:

```sh
#!/bin/sh
# /etc/tunneld/hooks.d/50-systemd
# Hooks can come while systemd is still booting.
case "$(systemctl is-system-running 2>/dev/null)" in
  running|degraded) ;;
  *) [ "$1" = ready ] && exit 75   # still booting: 503, asked again
     systemctl is-system-running --wait >/dev/null 2>&1 ;;
esac
# A hook with no target is nothing to do.
systemctl cat "microvm-$1.target" >/dev/null 2>&1 || exit 0
[ "$1" = run ] && systemctl set-environment \
  TUNNELD_HOOK_MICROVM_ID="$TUNNELD_HOOK_MICROVM_ID" \
  TUNNELD_HOOK_RUN_HOOK_PAYLOAD="$TUNNELD_HOOK_RUN_HOOK_PAYLOAD"
exec systemctl start "microvm-$1.target"
```

`systemctl start` waits for the target's jobs and fails if one does, which the
hook answers as a `500`. The units say what each hook means:

```ini
# /etc/systemd/system/microvm-ready.target: the build passes once the app is up
[Unit]
Requires=app.service
After=app.service

# /etc/systemd/system/app-flush.service: runs before a snapshot
[Service]
Type=oneshot
ExecStart=/usr/local/bin/app flush
[Install]
WantedBy=microvm-suspend.target

# /etc/systemd/system/microvm-terminate.target: stops the app, never powers off
[Unit]
Conflicts=app.service
After=app.service
```

Two traps:
- **Never `systemctl suspend` or `poweroff` from a script.** They suspend the
  VM's kernel or power it off, for real, before tunneld can answer the hook.
- **Don't hang the hooks on `suspend.target`, `sleep.target` or
  `poweroff.target`.** Those mean the kernel sleeping or the VM going down.

### Upstart and supervisord

```sh
# Upstart: jobs declare `start on microvm-suspend`; emit waits for them.
exec initctl emit "microvm-$1"

# supervisord: an event listener hears it, but can't report back.
exec supervisorctl signal USR2 app
```
