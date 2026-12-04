# tunneld

**Put what's running on your machine on a public URL.** A port, a shell, a
coding agent, a container: one command, no account.

[![npm](https://img.shields.io/npm/v/tunneld)](https://www.npmjs.com/package/tunneld)
[![CI](https://github.com/tunneld-it/tunneld/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/tunneld-it/tunneld/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/tunnel-pizza/tunneld.svg)](https://pkg.go.dev/github.com/tunnel-pizza/tunneld)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/tunneld-it/tunneld/badge)](https://scorecard.dev/viewer/?uri=github.com/tunneld-it/tunneld)
[![License: FSL-1.1-MIT](https://img.shields.io/badge/License-FSL--1.1--MIT-blue.svg)](./LICENSE.md)

```sh
npx tunneld
```

<!-- TODO(#180): a screen recording goes here: the frame coming up in a tab,
     the wheel, ^K r and a phone reading it, a panel with two tiles. -->

## Try it

All you need is Node 20 or later. `npx` fetches tunneld and runs it:

```sh
npx tunneld :3000
```

```
tunneld v0.0.68 (libtunnel v0.1.11, built go1.26.5, cache 99053a798931fe97)
https://0t8qsb6pq3.tunneld.domain/
  -> http://localhost:3000
Press Ctrl+C to stop the tunnel...
```

That address works for anyone, anywhere, over HTTPS. On a desktop a browser tab
opens on it too. Press Ctrl+C and it's gone. Run the same command from the
same directory later and you usually get the same address back.

Start your app before or after: your address comes up either way. Until
something answers on your port, a visitor gets a page asking for it, which loads
your app on its own once it's up. Nothing to share at all? Run `npx tunneld` on
its own to share your shell.

<details>
<summary>Other ways to install</summary>

- **npm, for good:** `npm install -g tunneld`, then drop the `npx` from
  everything below.
- **Go:** `go install github.com/tunnel-pizza/tunneld@latest`
- **A binary:** every [release](https://github.com/tunneld-it/tunneld/releases)
  carries a signed one per platform, and [SECURITY.md](./SECURITY.md) has the
  recipe to verify it.
- **A container:** `ghcr.io/tunneld-it/tunneld`, or `tunneld/tunneld` on
  Docker Hub (`tunneld/debug` for `kubectl debug`). See
  [Running in a container](./docs/reference.md#running-in-a-container), and
  [A microVM's hooks](./docs/hooks.md) for tunneld as a microVM's entrypoint.

</details>

## What you can share

| | Command | What you get |
| --- | --- | --- |
| 🔌 | `npx tunneld :3000` | Whatever is listening on port 3000, on a public URL. |
| 🐚 | `npx tunneld` | Your `$SHELL`, as a terminal in a browser tab. |
| 🤖 | `npx tunneld claude --resume` | A coding agent you can keep working with from your phone or another computer. |
| ✏️ | `npx tunneld nvim` | Your editor, config and plugins included, in a browser tab. |
| 🪟 | `npx tunneld :3000 :4000` | Two apps on one hostname, side by side in one window. |
| 🚇 | `npx tunneld :3000 'npm run dev' claude` | `npm run dev`, your app, and a Claude session beside it. |
| 🐳 | `npx tunneld attach://dockerd/web` | A running container's terminal. Compose service names work too. |

Anything that runs in a terminal works: htop, a REPL, Codex, Gemini CLI,
OpenCode. The words after a program are the program's own, up to the next
`:port` or URL.

### Kubernetes

`kubectl debug` starts tunneld beside whatever you are debugging, with nothing
installed in the cluster beforehand. In a pod, a bare run finds the pod's own
web apps and puts them on the address beside a shell. Press Enter to stop the
tunnel; Ctrl+C only detaches you and leaves it running.

| | Command | What you get |
| --- | --- | --- |
| 📦 | `kubectl debug <pod> --image tunneld/debug -i` | The pod's web apps and a shell on one URL, without touching the pod's own containers. |
| ☸️ | `kubectl debug node/<node> --image tunneld/debug --profile=sysadmin -i` | A root shell on the node. `chroot /host` is the node's own filesystem. |

That address is root on the node: send it only to someone you would hand the
node to.

### Claude Code

The tunneld plugin puts your tunnels in front of Claude as MCP tools: it
lists them, runs commands in a tunnel's terminal, and reads its screen. Add
tunnel.pizza's marketplace once, install it, then sign in to tunnel.pizza:

```sh
claude plugin marketplace add https://tunnel.pizza
claude plugin install tunneld@tunnel-pizza
claude mcp login plugin:tunneld:tunnel-pizza
```

To get new releases automatically, open `/plugin`, choose the tunnel-pizza
marketplace, and turn on auto-update.

## What you see

**One program** (`npx tunneld claude`): the address is printed, then the
terminal takes over your console inside a frame. The same terminal is on the
web, so you, your phone, and anyone you send the address to type into one
session.

```
╭─ exec:///usr/local/bin/claude ─────────────────────────────────── https://0t8qsb6pq3.tunneld.domain/ ╮
│ >                                                                                                    │
│                                                                                                      │
╰─ ^K  commands ─ tunneld v0.0.68 (libtunnel v0.1.11, built go1.26.5) ── my-laptop (2 viewers) [102×2] ╯
```

**Several origins** (`npx tunneld :3000 bash`): the address opens a panel with
one tile per origin, the app in one and the shell's terminal in the other. Each
tile also has an address of its own, `?0`, `?1` and so on, for sending just
that one.

**A phone:** press <kbd>Ctrl</kbd>+<kbd>K</kbd> then <kbd>r</kbd> in any frame
and the address shows up as a QR code. Point the camera at it.

## Keys

Inside a frame, on your console or in a tab, every key goes to the program
except one.

| Key | |
| --- | --- |
| <kbd>Ctrl</kbd>+<kbd>K</kbd> | Opens the frame's commands. The program never sees it. |
| then <kbd>q</kbd> | The ways out, on a row of their own: |
| then <kbd>q</kbd> <kbd>q</kbd> | Quit. Ends the run: the tunnel, every origin, and every program it started. |
| then <kbd>q</kbd> <kbd>r</kbd> | Restart the program for everyone watching. The address stays. |
| then <kbd>q</kbd> <kbd>d</kbd> | Detach. This screen lets go and the session carries on. |
| then <kbd>r</kbd> | Shows the address as a QR code, for a phone. |
| then <kbd>l</kbd> | Shows tunneld's own recent log lines. |
| then <kbd>c</kbd> | Copies everything: the history and the screen. |
| then <kbd>f</kbd> | Follow on or off. Off, the view stays put while output arrives below it; on is the live screen again. |
| then <kbd>esc</kbd> | Never mind. |
| wheel | Scrolls back through what went past. Any key returns to the live screen. |
| drag | Selects, and copies to your clipboard. Double-click a word, triple-click a row, Shift-click to extend. |
| double-click the address | Copies the tunnel's address. <kbd>Cmd</kbd>/<kbd>Ctrl</kbd>+click opens it. |

On a container, Ctrl+C and Ctrl+D ask to be pressed twice, because once its
main process exits there's nothing to come back to. On a program they go
straight through, since a program can always be started again.

## Several things on one address

Every argument is an origin, and they all share one hostname. The first is the
default. Each one after it answers on a bare `?n`, where `n` is its position:

```sh
npx tunneld :3000 :4000
```

A browser sticks with the origin it landed on, so a frontend on `:3000` and
its API on `:4000` both work behind a single address. To get back to the first
one, use `?0` rather than a bare `/`.

A dev server that opens its own WebSocket (live reload, say) needs one more
character. Mark its origin `+ws` and every unrouted handshake goes there:

```sh
npx tunneld :4000 http+ws://localhost:5173
```

The details, and why they are the way they are, are in
[the reference](./docs/reference.md#several-origins-on-one-address).

## Programs and containers

A bare word that names a program on your `$PATH` runs that program on a real
pseudo-terminal, and the page shows its screen. The program starts when
someone first looks at it, on your console or in a tab. When it ends, the page
offers to start it again.

```sh
npx tunneld htop
npx tunneld :3000 htop -d 5     # a service, then htop with its own arguments
npx tunneld 'next dev' bash     # quote a program together with its arguments
```

`attach://dockerd/<name>` attaches to a running container the way
`docker attach` does. `<name>` can be a container name, an id, or a Compose
service name:

```sh
npx tunneld attach://dockerd/web
```

More in the reference: [programs](./docs/reference.md#programs),
[containers](./docs/reference.md#containers),
[the frame](./docs/reference.md#the-frame).

## Before you share

**The address is the only key.** Anyone who has it reaches what's behind it,
and for a terminal that means a shell on your machine. Hostnames are random
and hard to guess, but send one the way you'd send a password, and press
Ctrl+C when you're done.

If you're signed in to the GitHub CLI, the mint says who's asking, and you can
see your tunnels at `https://tunnel.pizza/<your-login>` once you sign in there.
In a Claude Code workspace, it sends the workspace's own credential instead
when there's no GitHub one. `--identity-providers=` sends nothing. See
[Identity](./docs/reference.md#identity).

## Configuration

Flags go before the origins, the way `docker run`'s go before the image. Every
flag has a `TUNNELD_*` environment variable, and the flag wins.

| Flag | Variable | |
| --- | --- | --- |
| `--no-cache` | `TUNNELD_NO_CACHE` | A fresh address every run. |
| `--multiview=false` | `TUNNELD_MULTIVIEW` | No panel; each origin keeps only its own `?n` address. |
| `--identity-providers=` | `TUNNELD_IDENTITY_PROVIDERS` | Mint anonymously. |
| `--qr` | `TUNNELD_QR` | Print your address as a QR code too, and open no tab. Scan it with your phone. |
| `-s` | `TUNNELD_SILENT` | Print only your address, once the tunnel is up, for a script: `read -r url < <(tunneld -s :3000)`. |
| `-d` | `TUNNELD_DETACH` | Run in the background and give the prompt back once the address is out. See [In the background](#in-the-background). |
| `-l` | `TUNNELD_LIST` | List every run on this machine; with `-s`, as JSON. |
| `--log-level debug` | `TUNNELD_LOG` | Log to stderr. Silent by default. |
| `--provider <host>` | `TUNNELD_PROVIDER` | Mint against another provider. Default `tunnel.pizza`. |
| *(the arguments)* | `TUNNELD_ORIGINS` | Origins, comma-separated. |
| — | `TUNNELD_WWW_AUTHENTICATE` | Password-protect the tunnel, or let in only the people it lists (Single Sign-On). Environment only: a command line is readable by every user. See [Protection](./docs/reference.md#protection). |

stdout carries the public addresses and nothing else, one per line, so they're
easy to pipe. Everything meant for a person goes to stderr. `tunneld version`
prints the build.

Every flag and variable in full: [docs/reference.md](./docs/reference.md#flags).

### In the background

`-d` (or `TUNNELD_DETACH=1`) detaches: the addresses print, the prompt comes
back with a summary, and the tunnel stays up; run again, it hands back the
run already going. `-l` lists every run on the machine. With `-s`, `-d`
prints only the address and `-l` prints JSON. `-k` ends every tunneld run on
the machine, detached or not, the way Ctrl+C would, and `-k <pid>` ends just
that one. `-d` and `-k` are not available on Windows yet.

```sh
tunneld -d :3000 claude
addr=$(tunneld -d -s :3000)
tunneld -l
tunneld -k 73146       # end the run with pid 73146
tunneld -k             # end every run
```

The launcher also refuses a line that could mean two things:
`npx tunneld claude "next dev"` is, as written, one program, `claude` with
`next dev` as its argument, since a bare program takes the words after it. It
stops and shows the quoting for each reading: `'next dev' claude` for two
origins, `'claude "next dev"'` for one. See [The npm launcher](./docs/reference.md#the-npm-launcher).

## How it works

tunneld is the command-line client for [tunnel.pizza](https://tunnel.pizza).
It asks tunnel.pizza for a Cloudflare Tunnel and a hostname, then runs the
tunnel in-process through [libtunnel](https://github.com/cnuss/libtunnel), so
there is no `cloudflared` to install. Your traffic goes between Cloudflare's
edge and your machine, not through tunnel.pizza, which is only the control
plane. The one exception is a network that blocks the edge's port 7844: there
the connection goes through tunnel.pizza's relay, which forwards the encrypted
bytes without reading them.

## Use it from Go

The command is a builder, so another Go program can mount it under a verb of
its own, with the same flags, help, and behaviour:

```go
package main

import (
	"context"
	"os"

	"github.com/tunnel-pizza/tunneld/v1alpha1"
)

func main() {
	cmd := v1alpha1.New(
		v1alpha1.WithName("expose"),                  // mount under your own verb
		v1alpha1.WithOrigin("http://localhost:3000"), // a default the user can override
	).Command()

	if err := cmd.ExecuteContext(context.Background()); err != nil {
		os.Exit(1)
	}
}
```

The options, `Run` for a tunnel without a CLI, and runnable examples are in
[docs/embedding.md](./docs/embedding.md).

## Acknowledgements

tunneld is a thin layer over other people's work. Thank you to:

- **[libtunnel](https://github.com/cnuss/libtunnel)** (`github.com/cnuss/libtunnel`):
  the tunnel engine, behind every mint and every connection to the edge.
- **[cloudflared](https://github.com/cloudflare/cloudflared)**
  (`github.com/cloudflare/cloudflared`): Cloudflare's tunnel protocol and edge
  client, linked in through libtunnel.
- **[cri-streaming](https://github.com/kubernetes/cri-streaming)**
  (`k8s.io/cri-streaming`): Kubernetes' streaming library, which every terminal
  tunneld serves, a container's or a program's, is attached through.
- **[coder/websocket](https://github.com/coder/websocket)**
  (`nhooyr.io/websocket`, its former name) and
  **[gorilla/websocket](https://github.com/gorilla/websocket)**
  (`github.com/gorilla/websocket`): the WebSockets. coder's arrives through
  cloudflared. gorilla's is tunneld's own direct dependency, which its tests
  dial a terminal with, and cloudflared links it too.
- **[Charm](https://charm.land)**: [Bubble Tea](https://github.com/charmbracelet/bubbletea)
  (`charm.land/bubbletea/v2`), [Ultraviolet](https://github.com/charmbracelet/ultraviolet)
  (`github.com/charmbracelet/ultraviolet`), [x/ansi](https://github.com/charmbracelet/x/tree/main/ansi)
  (`github.com/charmbracelet/x/ansi`), [x/vt](https://github.com/charmbracelet/x/tree/main/vt)
  (`github.com/charmbracelet/x/vt`) and [colorprofile](https://github.com/charmbracelet/colorprofile)
  (`github.com/charmbracelet/colorprofile`). The whole frame is built on them,
  on your console and in a tab.
- **[Elvish](https://elv.sh)** (`src.elv.sh`): the shell built into tunneld,
  the one a run with no origin serves when this machine has no `$SHELL`,
  `zsh`, `fish`, `bash`, `ksh`, `mksh`, `dash`, `ash` or `sh` of its own.
- **[u-root](https://github.com/u-root/u-root)** (`github.com/u-root/u-root`):
  the commands that shell brings for a machine that has none of its own —
  every one of u-root's that builds there, from `ls`, `cat` and `grep` to
  `wget`, `tar` and `sshd` — rewritten into tunneld by
  [gobusybox](https://github.com/u-root/gobusybox), u-root's busybox builder.
- **[MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk)**
  (`github.com/modelcontextprotocol/go-sdk`): the Model Context Protocol
  server tunneld serves to agents on its control path.
- **[Connect](https://connectrpc.com)** (`connectrpc.com/connect`) and
  **[Protocol Buffers for Go](https://github.com/protocolbuffers/protobuf-go)**
  (`google.golang.org/protobuf`): the hooks a microVM's caller runs commands
  and moves files through, served as gRPC, gRPC-Web and Connect from one
  handler.
- **[OpenTelemetry Go](https://github.com/open-telemetry/opentelemetry-go)**
  (`go.opentelemetry.io/otel`, `go.opentelemetry.io/otel/sdk`,
  `go.opentelemetry.io/otel/trace`): the span each MCP tool call is, sent to
  the client in its progress notifications.
- **[xterm.js](https://xtermjs.org)**: `@xterm/xterm@6.0.0`, with
  `@xterm/addon-fit@0.11.0`, `@xterm/addon-webgl@0.19.0` and
  `@xterm/addon-clipboard@0.2.0`. It is the terminal in a browser tab, loaded
  from jsDelivr when the page opens.
- **ncurses**: the compiled `xterm-256color` terminfo entry the Linux binaries
  carry, for programs served through the terminal shim on machines without one.

And the rest of what tunneld requires directly:

| Module | For |
| --- | --- |
| [`github.com/creack/pty`](https://github.com/creack/pty) | The pseudo-terminal behind every program and the shell fallback. |
| [`github.com/moby/moby/client`](https://github.com/moby/moby), [`github.com/moby/moby/api`](https://github.com/moby/moby), [`github.com/containerd/errdefs`](https://github.com/containerd/errdefs) | `attach://dockerd`. |
| [`github.com/spf13/cobra`](https://github.com/spf13/cobra), [`github.com/spf13/pflag`](https://github.com/spf13/pflag), [`github.com/spf13/viper`](https://github.com/spf13/viper) | The command line and its environment. |
| [`github.com/yuin/goldmark`](https://github.com/yuin/goldmark) | Messages of the day. |
| [`rsc.io/qr`](https://github.com/rsc/qr) | The QR code a phone reads. |
| [`github.com/shirou/gopsutil/v4`](https://github.com/shirou/gopsutil) | How much memory is free, which sizes the terminal's history. |
| [`github.com/go-jose/go-jose/v4`](https://github.com/go-jose/go-jose) | Checking the tokens the provider signs, for Single Sign-On. |
| [`github.com/pkg/browser`](https://github.com/pkg/browser) | Opening the tab. |
| [`github.com/go-logr/logr`](https://github.com/go-logr/logr), [`k8s.io/klog/v2`](https://github.com/kubernetes/klog) | cri-streaming's logs, routed into tunneld's own. |
| [`golang.org/x/sys`](https://pkg.go.dev/golang.org/x/sys), [`golang.org/x/term`](https://pkg.go.dev/golang.org/x/term) | The system calls under a program's terminal, and raw mode on your console. |
| [`github.com/cenkalti/backoff/v4`](https://github.com/cenkalti/backoff), [`github.com/dustin/go-humanize`](https://github.com/dustin/go-humanize), [`github.com/florianl/go-tc`](https://github.com/florianl/go-tc), [`github.com/gliderlabs/ssh`](https://github.com/gliderlabs/ssh), [`github.com/google/go-tpm`](https://github.com/google/go-tpm), [`github.com/google/uuid`](https://github.com/google/uuid), [`github.com/gopacket/gopacket`](https://github.com/gopacket/gopacket), [`github.com/insomniacslk/dhcp`](https://github.com/insomniacslk/dhcp), [`github.com/ishidawataru/sctp`](https://github.com/ishidawataru/sctp), [`github.com/jaypipes/ghw`](https://github.com/jaypipes/ghw), [`github.com/kevinburke/ssh_config`](https://github.com/kevinburke/ssh_config), [`github.com/mdlayher/vsock`](https://github.com/mdlayher/vsock), [`github.com/packetcap/go-pcap`](https://github.com/packetcap/go-pcap), [`github.com/pkg/sftp`](https://github.com/pkg/sftp), [`github.com/ProtonMail/go-crypto`](https://github.com/ProtonMail/go-crypto), [`github.com/rck/unit`](https://github.com/rck/unit), [`github.com/sirupsen/logrus`](https://github.com/sirupsen/logrus), [`github.com/u-root/cpuid`](https://github.com/u-root/cpuid), [`github.com/u-root/gobusybox/src`](https://github.com/u-root/gobusybox), [`github.com/u-root/iscsinl`](https://github.com/u-root/iscsinl), [`github.com/u-root/uio`](https://github.com/u-root/uio), [`github.com/vishvananda/netlink`](https://github.com/vishvananda/netlink), [`github.com/vishvananda/netns`](https://github.com/vishvananda/netns), [`github.com/vtolstov/go-ioctl`](https://github.com/vtolstov/go-ioctl), [`go.bug.st/serial`](https://pkg.go.dev/go.bug.st/serial), [`golang.org/x/crypto`](https://pkg.go.dev/golang.org/x/crypto), [`golang.org/x/exp`](https://pkg.go.dev/golang.org/x/exp), [`golang.org/x/net`](https://pkg.go.dev/golang.org/x/net), [`golang.org/x/text`](https://pkg.go.dev/golang.org/x/text), [`golang.org/x/tools`](https://pkg.go.dev/golang.org/x/tools), [`gopkg.in/yaml.v2`](https://pkg.go.dev/gopkg.in/yaml.v2), [`pack.ag/tftp`](https://pkg.go.dev/pack.ag/tftp) | What u-root's commands in the built-in shell import, carried in with them. |

And Go itself. The license notices for the Go standard library and for every
module a release binary links are in `THIRD_PARTY_LICENSES`, attached to each
[release](https://github.com/tunneld-it/tunneld/releases) and shipped in the
npm package.

## Contributing

[CONTRIBUTING.md](./CONTRIBUTING.md) has the layout, the dev loop, the
conventions, and how a change gets from a branch to a release. Security
reports go through [SECURITY.md](./SECURITY.md).

## License

[FSL-1.1-MIT](./LICENSE.md), the Functional Source License. Use, copy, modify,
and redistribute it for any purpose except a product that competes with
tunneld. Each version becomes plain MIT two years after its release.
