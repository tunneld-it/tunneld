# A microVM's lifecycle hooks, as `/etc/tunneld/hooks.d/`

Written 2026-12-03, against tunneld v0.1.101 with the hooks listener
(`TUNNELD_HOOKS_ADDR`, `HooksService`) in place.

## The problem

AWS's Lambda microVMs call lifecycle hooks into the VM, on the hooks port:
`POST /aws/lambda-microvms/runtime/v1/<hook>`. The answer is the only thing
that goes back. A `200` within the hook's timeout means done, go ahead; anything
else, or no answer in time, is a failure. The hooks AWS knows today
([lifecycle hooks][aws-hooks], [build hooks][aws-build-hooks]):

| Hook        | When AWS calls it                                  | Body            | Answers           | Timeout   |
| ----------- | -------------------------------------------------- | --------------- | ----------------- | --------- |
| `ready`     | While the image builds, after `ENTRYPOINT` starts  | none            | `200`, `503` more | 1–3600 s  |
| `validate`  | On a microVM from the new image, before it's used  | none            | `200`, `503` more | 1–3600 s  |
| `run`       | After a microVM starts from the snapshot           | JSON, see below | `200`             | 1–60 s    |
| `suspend`   | Before a microVM is snapshotted                    | none            | `200`             | 1–60 s    |
| `resume`    | After a microVM is restored                        | none            | `200`             | 1–60 s    |
| `terminate` | Before a microVM is destroyed, never on a suspend  | none            | `200`             | 1–60 s    |

- **`503` on `ready` and `validate`** is "not yet": AWS asks again until the
  timeout. AWS says to answer it at once rather than hold the request open; a
  timeout while a request is held fails the build.
- **`run`'s body** is the only per-microVM data AWS delivers: `microvmId`, which
  Lambda adds, and `runHookPayload`, the string of at most 16 KB passed to
  `run-microvm --run-hook-payload` ([runtime payloads][aws-payload]):

  ```json
  {"microvmId": "mvm-01234567-abcd-ef01-2345-6789abcdef01", "runHookPayload": "tenant-specific-string"}
  ```

- **What a failure costs:**
  - A failed or timed-out `run` can send the microVM straight to terminating
    without it ever running.
  - The microVM stays suspended while `resume` runs, and AWS holds traffic
    until it answers. A failed resume is a `502` to the caller.
  - A failed `ready` or `validate` fails the image build.

AWS calls only the hooks the image enables, each with its timeout, set when the
image is created (`microvmImageHooks` for `ready` and `validate`, `microvmHooks`
for the rest). AWS's advice is to serve the hooks on a port of their own, which
the auth tokens callers get leave out. `TUNNELD_HOOKS_ADDR` is that port.

What a hook should *do* is the image's to say, not tunneld's: flush an app
before a snapshot, drain it before termination, check it is up during the build.
And images run under different inits, or none: systemd, Upstart, supervisord,
runit, s6, tini, or a plain app as PID 1. There is no common way to tell an init
"event X happened". systemd and Upstart take one over D-Bus, supervisord's is
fire-and-forget, and the rest have none.

## The pattern

What software that must run under any init does: **run executables from a
directory, each with the event as its argument.**

- systemd's own `/usr/lib/systemd/system-sleep/*`, run with `pre suspend` and
  `post suspend`
- NetworkManager's `/etc/NetworkManager/dispatcher.d/*`, run with the interface
  and the event
- Debian's `run-parts`, whose naming rules this borrows

Each init then plugs in with a line or two in a file of its own.

## The spec

### Where

- **The directory** is `/etc/tunneld/hooks.d/`. `TUNNELD_HOOKS_DIR` names
  another, and `hooks.WithHooksDir` does the same in code. A missing or empty
  directory is no error: there is simply nothing to run.
- **The endpoint** is `POST /aws/lambda-microvms/runtime/v1/<hook>`, on the
  hooks listener only (`TUNNELD_HOOKS_ADDR`), beside `HooksService`. The
  router's listener, which the tunnel reaches, never serves it, as it never
  serves `HooksService`.
  - Another method on that path is a `405`.
  - A hook name that isn't `^[a-z][a-z0-9-]*$` is a `404`.
  - Any name that is valid runs, the six above or one AWS adds later, so a new
    hook reaches the scripts without a tunneld release.
- **Another provider** that hooks a VM the way AWS does can post under a path
  of its own. `TUNNELD_HOOKS_PATHS` (comma-separated) and
  `hooks.WithLifecyclePaths` serve more prefixes beside AWS's, which is always
  served.
  - Each prefix is answered exactly as AWS's, with AWS's ceilings and `503`.
  - A prefix must be a clean absolute path of `[A-Za-z0-9._~/-]`, and not
    under `/_tunneld/`. Anything else refuses the start.
- **Without a hooks listener** (`TUNNELD_HOOKS_ADDR` unset) nothing is served
  and the directory is never read.

### Which files run

- **Names:** as `run-parts --lsbsysinit` has it, `^[A-Za-z0-9_-]+$`. That skips
  editor backups, `.dpkg-old`, hidden files and a `README.md`.
- **Executable regular files only,** or symlinks to them. Anything else is
  skipped and said at debug level.
- **Order:** by name, byte-wise, so `10-…` comes before `50-…` and `90-…`.
- **When it's read:** the directory is read on every hook, so a file dropped in
  while the VM runs takes part from the next one.

### How each runs

- **Arguments:** `<file> <hook>`, e.g. `/etc/tunneld/hooks.d/10-flush suspend`.
- **Environment:** tunneld's environment for a program it starts
  (`envutil.Environ`: no tunnel password, mint token, spec or
  `TUNNELD_HOOKS_ADDR`), plus `TUNNELD_HOOK=<hook>`.
  - The body's fields as well, so a `/bin/sh` script needs no JSON parser,
    which the image may not have.
    - Each top-level string field of a JSON object body becomes
      `TUNNELD_HOOK_<NAME>`, where `<NAME>` is the field's `camelCase` turned
      into `UPPER_SNAKE`.
    - On `run` today that's `TUNNELD_HOOK_MICROVM_ID` from `microvmId`, and
      `TUNNELD_HOOK_RUN_HOOK_PAYLOAD` from `runHookPayload`.
    - It applies to any hook, so a field AWS adds later, on `run` or on a hook
      that has no body yet, reaches the scripts without a tunneld release, as
      a new hook name does.
    - The `TUNNELD_HOOK_` prefix keeps a field from setting any of tunneld's
      own variables. `TUNNELD_HOOK` itself can't be produced, because a field
      name is never empty.
  - Fields that aren't strings (numbers, booleans, objects, arrays) set no
    variable. A body that isn't a JSON object sets none. A field whose name
    doesn't convert to `[A-Z0-9_]+` is skipped. All of them still arrive whole
    on stdin.
- **Working directory:** `/`, as systemd-sleep's scripts get.
- **stdin:** the request's body, as it came. That's `run`'s JSON, and empty for
  the hooks AWS sends none with.
  - The body is read whole before the first script runs. Over 1 MiB it's a
    `413` and nothing runs; AWS's largest is about 16 KB.
  - Each script reads its own copy, so one script reading stdin leaves the
    body whole for the next.
  - `Content-Type` is ignored.
- **stdout and stderr:** to tunneld's stderr (the VM's log), a line at a time
  behind `hooks.d/<file> <hook>: `.
- **Process group:** each runs leading one of its own, so ending one ends what
  it started.

### Order, failure and the answer

- **One script at a time,** in order. Scripts can depend on the ones before
  them, as `dispatcher.d`'s do.
- **Exit status maps to the answer:**

  | A script exits | Answer | Meaning                                               |
  | -------------- | ------ | ----------------------------------------------------- |
  | `0`            | –      | Done; the next script runs                            |
  | `75`           | `503`  | Not yet (`EX_TEMPFAIL`, sysexits.h's "try again later") |
  | anything else  | `500`  | Failed                                                |

- **On `terminate`, every script runs anyway.** The VM is going away whatever
  the answer, and one package's failed flush mustn't skip another's cleanup.
  The answer is still a `500` naming the first failure. Only the limit stops
  `terminate` early.
- **On every other hook, the first that exits non-zero stops it.** Those after
  it don't run.
  - A `500`'s body names the script, its exit status and the last 4 KiB of its
    stderr. A failed flush before a snapshot must not go unnoticed behind a
    `200`. (`run-parts --exit-on-error`.)
  - A `503` says only which script asked for more time.
- **All exit 0, or there are none:** `200`.
- **Signals:** a script a signal ended counts as failed, 128 plus the signal.
- **`503` and retries:** AWS asks again only on `ready` and `validate`, and
  each time the scripts run again from the first. A script there should check
  and exit at once, 0 or 75, never wait in a loop. On the other hooks a `503`
  is a failure like any other answer that isn't `200`. It is passed on
  unchanged, without being turned into a `500`.

### Time

AWS never tells the VM a hook's timeout. The image sets each one when it's
created, and AWS's docs don't say whether AWS closes the request when it gives
up. So a hook ends at whichever comes first:

- **The request closing:** AWS hanging up.
- **The hook's limit:** `TUNNELD_HOOKS_<HOOK>_TIMEOUT` when it's set, otherwise
  AWS's own maximum.

**The ceiling,** hardcoded at AWS's maximums:

| Hook                                                        | Ceiling | Answer at the limit |
| ----------------------------------------------------------- | ------- | ------------------- |
| `ready`, `validate`                                         | 3600 s  | `503`               |
| `run`, `suspend`, `resume`, `terminate`, and any other name | 60 s    | `500`               |

- No hook can be held longer than AWS could ever wait for it.
- A `suspend` script still running when the snapshot is taken ends, at the
  latest, 60 s after its hook began, and never runs on beside `resume`.
- A hook name AWS adds later gets the runtime ceiling, since all of AWS's
  runtime hooks share it. A new build hook would need its 3600 s named in
  tunneld.

**A limit of the image's own,** optional, one per hook:

```sh
TUNNELD_HOOKS_SUSPEND_TIMEOUT=25   # the image's suspendTimeoutInSeconds is 30
TUNNELD_HOOKS_READY_TIMEOUT=300    # its readyTimeoutInSeconds is 600
```

- **Name:** `TUNNELD_HOOKS_` plus the hook name in `UPPER_SNAKE` (dashes become
  underscores), then `_TIMEOUT`. It's in the plural `TUNNELD_HOOKS_*`, beside
  `TUNNELD_HOOKS_ADDR` and `TUNNELD_HOOKS_DIR`: that's tunneld's
  configuration. `TUNNELD_HOOK_*` is the hook being answered, and a body
  field can't produce one of these names.
- **Value:** whole seconds, the unit of the image's `suspendTimeoutInSeconds`
  and the others, so it's copied straight across. A Go duration (`25s`,
  `1m30s`) works as well.
- **Above the ceiling:** brought down to it, with a warning at startup.
- **Checked at startup:** tunneld reads every `TUNNELD_HOOKS_*_TIMEOUT` in its
  environment and refuses to start on a value that is under 1 second or not a
  number, rather than failing at the first hook. AWS's minimum of 1 second only matters
  without one of these, where the 60 s ceiling applies. Because it matches the
  pattern, a hook name AWS adds later takes one too.
- **No flag:** these are environment only, like `TUNNELD_HOOKS_ADDR`. Hook names
  are open-ended, so they can't each be a flag, and the flag-mirror test only
  requires an environment variable for every flag, not the other way round.
- **What it's for:** set a few seconds under the image's own timeout, tunneld
  answers before AWS gives up.
  - The answer and the VM's log say which script ran out of time, where AWS
    timing out would have left nothing saying.
  - On `ready`, the `503` arrives while AWS will still ask again.

The limit covers the whole hook, every script in it, because AWS's timeout is
per hook.

When the request closes or the limit comes:
- the running script's process group gets SIGTERM, then SIGKILL five seconds
  on, and no further script runs. At the limit the grace counts within it,
  so the answer is never late: SIGTERM goes out five seconds before it, or
  halfway for a limit under 10 s;
- stderr says which script and why: `hooks.d/20-postgres suspend: out of
  time, its limit 25s` or `…: request closed`.

The answer at the limit:
- **`503` on `ready` and `validate`:** AWS asks again until its timeout, so a
  check that hangs becomes "not yet" rather than a request held open, which
  AWS ends the build over.
- **`500` on the rest,** naming the script and the limit.

A request that has closed has nobody to answer, so nothing is answered.

The scripts of one hook share its time. A script with long work should leave it
in the background, as any init hook should; on `ready` and `validate`, it
should check and exit `75` rather than wait.

### One hook at a time

Hooks are answered one at a time. One arriving while another runs waits for it.
AWS shouldn't overlap them, but a `terminate` during a long `suspend` then runs
after it, never beside it.

### What tunneld itself does on a hook

Nothing. The scripts are the whole of it. tunneld doesn't shut down on
`terminate` or touch its tunnel on `suspend`. On `terminate` AWS destroys the
VM after the `200`, and tunneld with it. Anything tunneld should do of its own
on `suspend` or `resume`, such as closing and reconnecting the tunnel's edge
connections, is a later change and would come after the scripts going down and
before them coming up.

### Beside it

- **The hand-off** strips `TUNNELD_HOOKS_ADDR` from the command's environment,
  as a command `Exec` runs and a script here already get it stripped. Otherwise
  a shell as the command that later runs `tunneld` would try to bind the hooks
  port again.

## Recipes

### systemd (`/sbin/init` as the command)

```sh
# /etc/tunneld/hooks.d/50-systemd
#!/bin/sh
# Hooks can arrive while systemd is still booting.
case "$(systemctl is-system-running 2>/dev/null)" in
  running|degraded) ;;
  *) [ "$1" = ready ] && exit 75   # still booting: 503, AWS asks again
     systemctl is-system-running --wait >/dev/null 2>&1 ;;
esac
# A hook with no target defined is nothing to do.
systemctl cat "microvm-$1.target" >/dev/null 2>&1 || exit 0
# run's fields, for units that want them (PassEnvironment= or systemctl show-environment).
[ "$1" = run ] && systemctl set-environment \
  TUNNELD_HOOK_MICROVM_ID="$TUNNELD_HOOK_MICROVM_ID" \
  TUNNELD_HOOK_RUN_HOOK_PAYLOAD="$TUNNELD_HOOK_RUN_HOOK_PAYLOAD"
exec systemctl start "microvm-$1.target"
```

`ready` answers `503` while systemd boots rather than waiting, since AWS asks
again. The other hooks wait, because AWS doesn't ask again for them.

The units say what each hook means:

```ini
# microvm-ready.target: the image build passes once the app is up
[Unit]
Requires=app.service
After=app.service

# app-flush.service: runs before a snapshot
[Service]
Type=oneshot
ExecStart=/usr/local/bin/app flush
[Install]
WantedBy=microvm-suspend.target

# microvm-terminate.target: stops the app and returns; never powers off
[Unit]
Conflicts=app.service
After=app.service
```

Two traps:
- Never make a script `systemctl suspend` or `poweroff`. Those suspend the VM's
  kernel or power it off for real, before tunneld can answer AWS.
- Don't use `suspend.target`, `sleep.target` or `poweroff.target` for the
  hooks. They mean the kernel sleeping or the VM going down, and are not
  extension points for these.

### A plain app as the command

```sh
# /etc/tunneld/hooks.d/50-app
#!/bin/sh
case "$1" in
  ready|validate)
    curl -fsS --max-time 2 http://127.0.0.1:3000/healthz || exit 75 ;;  # not up yet: 503, AWS asks again
  run)
    curl -fsS -X POST http://127.0.0.1:3000/admin/tenant \
      --data-urlencode "id=$TUNNELD_HOOK_MICROVM_ID" \
      --data-urlencode "payload=$TUNNELD_HOOK_RUN_HOOK_PAYLOAD" ;;
  suspend)   exec curl -fsS -X POST http://127.0.0.1:3000/admin/flush ;;
  terminate) exec curl -fsS -X POST http://127.0.0.1:3000/admin/drain ;;
esac
```

- **On `run`,** set up anything unique to the microVM. Whatever the image
  generated before its snapshot, every microVM from that image shares.
- **On `terminate`,** drain the app without making it exit. It is PID 1, and
  its exit takes the whole VM down with tunneld in it, before the `200`.

### Upstart and supervisord

```sh
# Upstart: jobs declare `start on microvm-suspend`; emit waits for them.
exec initctl emit "microvm-$1"

# supervisord: an event listener gets REMOTE_COMMUNICATION; it can't report back.
exec supervisorctl signal USR2 app   # or an XML-RPC sendRemoteCommEvent
```

## In tunneld's code

- **Endpoint:** `v1alpha1/hooks` (`lifecycle.go`, with `lifecycle_unix.go` and
  `lifecycle_windows.go` for sessions and signals), beside `HooksService`.
  - A handler for `<prefix>{hook}` on the hooks listener's mux, for each of
    `hooks.LifecyclePaths` (by provider, `"aws.microvm"` its one today) and the added prefixes, answering as above.
  - `hooks.PathsEnv` names `TUNNELD_HOOKS_PATHS`. It stays in the package
    rather than `v1`, as `hooks.TimeoutEnv` does.
- **Collaborator:** the scripts' runner is the hooks package's own. `HooksImpl`
  gains `WithHooksDir`, defaulting to `TUNNELD_HOOKS_DIR` or
  `/etc/tunneld/hooks.d/`.
- **Shared code:** process groups through `procutil.SignalSession`, the
  environment through `envutil.Environ`.
- **New in `v1`:**
  - `HooksDirEnv` (`TUNNELD_HOOKS_DIR`);
  - the `TUNNELD_HOOKS_<HOOK>_TIMEOUT` pattern, as a function from a hook's
    name to its variable's name.

  Both are public additions and wait on a go-ahead.
- **Startup:** the run reads the `TUNNELD_HOOKS_*_TIMEOUT` variables beside
  `TUNNELD_HOOKS_ADDR`, before the listener opens, and fails on a bad one.
- **Docs:** the finished usage goes in `docs/hooks.md`, the hooks in full:
  - `HooksService` (exec, output, files), moved from `docs/reference.md`'s
    hooks section, which keeps a short pointer;
  - the lifecycle endpoint and `hooks.d`;
  - the settings;
  - the recipes above.

  `README.md` links it beside `docs/reference.md` and `docs/embedding.md`.
  This spec stays the record of why.
- **Hand-off:** `pid.Handoff` drops `TUNNELD_HOOKS_ADDR` from the command's
  environment.

## Tests

- **Which files:** name rules, executables only, symlinks followed, byte-wise
  order, the directory reread per hook.
- **How each runs:** the arguments, `TUNNELD_HOOK`, the environment without the
  secrets or the hooks address, `/` as the working directory, stdin a copy of
  the body for each script, prefixed lines on stderr.
- **The body's fields:**
  - AWS's `run` JSON becomes `TUNNELD_HOOK_MICROVM_ID` and
    `TUNNELD_HOOK_RUN_HOOK_PAYLOAD`.
  - An added string field on any hook becomes a variable.
  - Non-string fields, a body that isn't a JSON object, and names that don't
    convert set nothing.
  - A field can't set a variable outside `TUNNELD_HOOK_`.
- **The body itself:** a copy for each script, `413` over 1 MiB with nothing
  run.
- **The answer:**
  - all succeeding, none present, a missing directory;
  - the first failure stopping the rest with a `500` naming it;
  - on `terminate`, every script running past a failure, the `500` naming the
    first;
  - exit `75` as a `503` that stops the rest;
  - a signalled script;
  - a `405` for another method, a `404` for a bad name, a new name passed
    through.
- **Time:** the ceilings are package variables so a test can shrink them.
  - The request closing ends the running script's group, and the rest never
    run.
  - Reaching the ceiling does the same, answering `503` on `ready` and
    `validate` and `500` elsewhere.
  - A new hook name gets the runtime ceiling.
  - `TUNNELD_HOOKS_<HOOK>_TIMEOUT`:
    - whole seconds and a Go duration;
    - one above the ceiling brought down to it, with a warning;
    - under 1 s, zero, negative or garbage refusing the start;
    - a dashed hook name's variable;
    - the limit ending a hung script with SIGTERM five seconds early, or
      halfway for a limit under 10 s, then
      SIGKILL at it, answered on time.
- **Serialized:** a second hook waits for the first.
- **Gate:** none needed on the router. There, the lifecycle path is the
  origin's like any other path, and only the hooks listener runs scripts.
- **Hand-off:** the command's environment has no `TUNNELD_HOOKS_ADDR`.
- **Paths:**
  - AWS's, one from the variable and one from the option are all answered;
  - a neighbouring path is a `404`;
  - a relative path, a space, `..`, `//`, braces, a comma's split or one
    under `/_tunneld/` refuses the start.
- **Live:** an image with the systemd recipe.
  - `ready` answers `503` until `app.service` is up, then `200`.
  - `run` hands the microVM's id to a unit.
  - `suspend` runs `app-flush.service`.
  - `terminate` stops the app and answers `200` with tunneld still up.
  - **What AWS does on its timeout:** a `suspend` script that sleeps past the
    image's `suspendTimeoutInSeconds`. Does the request close, or does the
    snapshot happen with it open? The docs don't say.

## Decided

- **On a failure:** stop, as `run-parts --exit-on-error`, because AWS acts on
  the answer. `terminate` is the exception and runs every script, as
  systemd-sleep and `dispatcher.d` run all of theirs.
- **Names:**
  - The plural `TUNNELD_HOOKS_*` is tunneld's configuration: `TUNNELD_HOOKS_ADDR`,
    `TUNNELD_HOOKS_DIR`, and `TUNNELD_HOOKS_<HOOK>_TIMEOUT`.
  - The singular `TUNNELD_HOOK*` is the hook being answered: `TUNNELD_HOOK` and
    `TUNNELD_HOOK_<FIELD>`.
- **A limit under 1 second,** the provider's least: refused at startup. It
  was 5 s until the halved grace made room for short limits.
- **SIGTERM's grace:** `min(5 s, limit/2)` before the limit. A 5 s limit gets
  SIGTERM at 2.5 s, not the moment it starts. 10 s or more keeps the full five
  seconds.

[aws-hooks]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-launching.html#microvms-launching-lifecycle-hooks
[aws-payload]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-launching.html#microvms-launching-payload
[aws-build-hooks]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-images.html#microvms-images-build-hooks

## After review

- **Env beats options.** `TUNNELD_HOOKS_DIR` and `TUNNELD_HOOKS_<HOOK>_TIMEOUT`
  win over `WithHooksDir` and `WithTimeout`, as `v1`'s convention has it.
  Paths add up.
- **A script that heeds SIGTERM by exiting 0** before the limit has finished,
  and the hook goes on. A non-zero exit after SIGTERM, or still running at the
  limit, is out of time.
- **No script starts once its SIGTERM would be due.** The hook answers out of
  time, naming the script it didn't start.
- **Names** follow `run-parts --lsbsysinit` in full: LANANA, the LSB's
  hierarchical names, and Debian's cron names, without dpkg's leftovers. An
  executable skipped for its name is logged at info.
- **A body field over 64 KiB** stays on stdin only, with a warning, since
  Linux caps one environment string at 128 KiB.
- **Exit codes:** a script that won't start is 127 or 126, as for `Exec`, and
  both share `status` for signals.
- **The stdin pipe** is closed when a script exits, so a child left holding
  it never pins a goroutine.
- **Windows** answers every lifecycle hook 501, as `Exec` is Unimplemented.
- **The body is read within the hook's limit.** A caller that stalls in it is
  answered out of time, and nothing runs.
- **A script out of time takes its session with it.** Once the limit or a
  closed request has ended it, its session's remaining members (a child that
  ignored SIGTERM, say) are SIGKILLed, found by session id after the leader
  is gone. A script that finished, its exit 0 after SIGTERM included, keeps
  its background children.
- **A relative hooks.d** is settled to an absolute path at startup, since
  scripts run from `/`.
