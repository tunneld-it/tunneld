# `HooksService`

Whoever holds a tunnel's token runs commands on its machine, reads their
output, and reads and writes files, on the tunnel's own hostname at
`/_tunneld/tunneld.hooks.v1.HooksService/<Method>`. It is defined in
[`proto/tunneld/hooks/v1/hooks.proto`](../proto/tunneld/hooks/v1/hooks.proto),
over Connect, gRPC and gRPC-Web. `Exec`'s two-way stream needs HTTP/2; `Run`
is the same command for a caller that can't stream its request.

For what tunneld does otherwise, see the [README](../README.md) and the
[reference](./reference.md).

## Methods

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
pid first.

**Every event is kept** as an `ExecRecord`, one protojson line under a
`tunneld.exec` key: to stderr, beside tunneld's own lines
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

`HooksService` is for the provider holding the tunnel's token. It needs `Authorization: token <secret>`, the
tunnel's secret base64-encoded, the same token `/_tunneld/mcp` takes; a
request without it is refused with a 401, Connect's `unauthenticated`.

The tunnel sends this path to the router's loopback TLS listener over HTTP/2,
and every other request over HTTP/1.1, so `Exec`'s two-way stream crosses it, for a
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

From JavaScript or TypeScript, `@tunneld-it/tunneld-proto` is the service
generated for `@bufbuild/protobuf` v2 and Connect, published with each release
at tunneld's version:

```ts
import { createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { HooksService } from "@tunneld-it/tunneld-proto";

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
