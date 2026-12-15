// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package docker attaches to a running container over the Docker Engine API,
// implementing the Target the attach package serves.
//
// It knows nothing about HTTP or websockets: it is handed the four streams and
// a resize channel, and it copies. The split is what keeps a second provider —
// podman, or a local shell over a pty — from having to touch the server.
//
// Two types, because attach names two things: TargetsImpl opens a
// reference — a name, an id, a Compose service — and TargetImpl is the
// container it found. The first is behind attach.Targets; the second is
// behind attach.Target.
package docker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/attach"
)

// Option configures a TargetsImpl at construction. There are none yet; the
// signature exists so a knob added later changes no caller.
type Option = v1.Option[*TargetsImpl]

// TargetsImpl is the default source of targets: the daemon named by the
// environment, $DOCKER_HOST and friends.
type TargetsImpl struct{}

// New returns the default source of targets, configured by opts.
func New(opts ...Option) *TargetsImpl {
	return v1.Apply(&TargetsImpl{}, opts...)
}

// Scheme is v1.AttachScheme and Provider is v1.DockerProvider: this provider
// answers attach://dockerd/ origins and no others, which is the whole of how
// the attacher picks it. A container has one way in today; exec://dockerd/ is
// the same daemon asked for a different thing, and nothing answers it yet.
func (*TargetsImpl) Scheme() v1.Scheme     { return v1.AttachScheme }
func (*TargetsImpl) Provider() v1.Provider { return v1.DockerProvider }

// Open resolves ref — a container name, an id, or a Compose service — against
// the daemon named by the environment ($DOCKER_HOST and friends) and inspects
// it.
//
// Everything that can fail about a container origin fails here, before the
// tunnel is created. A public hostname that answers only errors is a far worse
// way to learn that a name is misspelled, and by the time the tunnel is up the
// operator has already been handed a URL to share.
//
// The three failures are told apart because their levers differ: a daemon that
// cannot be reached is ErrNoDocker (start Docker), and both a missing container
// and a stopped one are ErrInvalidOrigin (fix the origin, or start it).
func (*TargetsImpl) Open(ctx context.Context, origin v1.Origin, log v1.Logger) (attach.Target, error) {
	ref := origin.Ref
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", v1.ErrNoDocker, err)
	}

	res, err := cli.ContainerInspect(ctx, ref, client.ContainerInspectOptions{})
	// Under Compose the name a person knows is not the name the daemon knows:
	// service `web` in project `proj` is a container called `proj-web-1`, so
	// the obvious origin misses every time. Falling back to the labels
	// Compose already writes costs one list call, and only on the path that
	// has failed anyway. Name-or-id stays first: a container literally named
	// `web` must keep winning, or this changes what an existing config means.
	if cerrdefs.IsNotFound(err) {
		// Look ref up as a Compose service name, resolving to the id of the
		// single container that matches, "" when nothing does — leaving the
		// caller's original "no such container" error to stand — or an error
		// when the name is ambiguous.
		//
		// Ambiguity is an error rather than a pick, because the alternative is
		// an origin that quietly points at a different replica after a
		// restart.
		//
		// All is set so a stopped service is found: it then fails the running
		// check with "container %q is not running", which names the lever,
		// instead of degrading to "no container named" for a container that
		// plainly exists.
		f := make(client.Filters).Add("label", composeService+"="+ref)
		// Scoping to tunneld's own project is what keeps `web` from being
		// ambiguous on a machine busy enough to run two of them — which is
		// precisely when it matters. Off the scope, an ambiguous match is
		// still an error rather than a coin flip, so the unscoped case stays
		// safe.
		//
		// project names the Compose project tunneld itself belongs to, or ""
		// if it does not belong to one.
		//
		// The references are guesses, checked by being inspected: one that
		// names no container answers 404 and the next is tried. Nothing found
		// means "", which widens the lookup to the whole host — the wrong
		// project would be a far worse answer than no project, so every
		// uncertain path ends here.
		var project string
		// refs holds what might name this process's own container, cheapest
		// and most portable first.
		//
		// The hostname is the normal case: Compose sets it to the container
		// id. But a service that sets `hostname:` makes it name nothing the
		// daemon knows — and that is not an exotic option, it is what
		// `network_mode: service:<name>` needs, which is the shape this
		// scoping exists to serve. The id is still in mountinfo, in the paths
		// the runtime bind-mounts in, and nothing else inside the container
		// carries it: cgroup reads `0::/` under v2 in a namespace.
		var refs []string
		if host, err := os.Hostname(); err == nil && host != "" {
			refs = append(refs, host)
		}
		mf, merr := os.Open(mountinfo) // not Linux, or not in a container
		if merr == nil {
			defer func() { _ = mf.Close() }()
			// Pull candidate container ids out of mountinfo, most likely
			// first.
			//
			// An id under a .../containers/<id>/... path is the runtime's own
			// per-container directory — the one that bind-mounts /etc/hosts
			// and /etc/hostname — so it leads. Anything else is most likely a
			// layer directory that merely looks the same, kept only as a
			// fallback because the layout of this file is the runtime's
			// business rather than an interface it owes anyone.
			preferred := map[string]bool{}
			seen := map[string]bool{}
			var order []string

			scan := bufio.NewScanner(mf)
			for scan.Scan() {
				line := scan.Text()
				for _, id := range containerID.FindAllString(line, -1) {
					if !seen[id] {
						seen[id] = true
						order = append(order, id)
					}
					if strings.Contains(line, "/containers/"+id) {
						preferred[id] = true
					}
				}
			}
			// A scan that stopped early read part of the file and said so only
			// here: a mount path past bufio.Scanner's 64KiB line limit ends the
			// loop with every id after it unseen. Whatever was found still
			// stands — this whole block is a best-effort guess at our own
			// container, and the ids are checked by being inspected — but a
			// scoping that silently narrowed is worth a line, since the symptom
			// is `web` going ambiguous on a machine where it never used to.
			if err := scan.Err(); err != nil {
				log.Debug("could not read all of mountinfo", "path", mountinfo, "error", err)
			}

			ids := make([]string, 0, len(order))
			for _, want := range []bool{true, false} {
				for _, id := range order {
					if preferred[id] == want && len(ids) < candidateIDsMax {
						ids = append(ids, id)
					}
				}
			}
			refs = append(refs, ids...)
		}
		for _, self := range refs {
			res, err := cli.ContainerInspect(ctx, self, client.ContainerInspectOptions{})
			if err != nil || res.Container.Config == nil {
				continue
			}
			if p := res.Container.Config.Labels[composeProject]; p != "" {
				project = p
				break
			}
		}
		if project != "" {
			f.Add("label", composeProject+"="+project)
		}

		list, lerr := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
		found := list.Items
		var id string
		var serr error
		if lerr != nil || len(found) == 0 {
			id, serr = "", nil
		} else if len(found) == 1 {
			id, serr = found[0].ID, nil
		} else {
			names := make([]string, 0, len(found))
			for _, c := range found {
				name := c.ID
				if len(c.Names) > 0 {
					name = strings.TrimPrefix(c.Names[0], "/")
				}
				if p := c.Labels[composeProject]; p != "" {
					name += " (project " + p + ")"
				}
				names = append(names, name)
			}
			slices.Sort(names)
			id, serr = "", fmt.Errorf("%w: service %q matches %d containers: %s — name one of them instead",
				v1.ErrInvalidOrigin, ref, len(found), strings.Join(names, ", "))
		}

		if serr != nil {
			err = serr
		} else if id != "" {
			res, err = cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		}
	}
	if err != nil {
		_ = cli.Close()
		switch {
		// An ambiguous service already names its candidates and the lever.
		case errors.Is(err, v1.ErrInvalidOrigin):
			return nil, err
		case cerrdefs.IsNotFound(err):
			return nil, fmt.Errorf("%w: no container named %q", v1.ErrInvalidOrigin, ref)
		case client.IsErrConnectionFailed(err):
			return nil, fmt.Errorf("%w: %w", v1.ErrNoDocker, err)
		default:
			// Anything else — a permission denial on the socket, an API
			// version the daemon refuses — is still the daemon's answer, not
			// this container's, so it reads as a daemon problem.
			return nil, fmt.Errorf("%w: inspecting %q: %w", v1.ErrNoDocker, ref, err)
		}
	}
	info := res.Container
	if info.State == nil || !info.State.Running {
		_ = cli.Close()
		return nil, fmt.Errorf("%w: container %q is not running", v1.ErrInvalidOrigin, ref)
	}
	// Config is what says whether the container was started with -t and -i,
	// and both fields are read unconditionally below. The API models it as a
	// pointer, so a daemon that answers without one — an old API version, a
	// shim that is not Docker — would panic here rather than fail. It reads as
	// an origin problem for the same reason a stopped container does: nothing
	// tunneld can do makes this container attachable, and the lever is the
	// origin.
	if info.Config == nil {
		_ = cli.Close()
		return nil, fmt.Errorf("%w: container %q reports no configuration", v1.ErrInvalidOrigin, ref)
	}

	return &TargetImpl{
		cli:   cli,
		log:   log,
		id:    info.ID,
		ref:   ref,
		tty:   info.Config.Tty,
		stdin: info.Config.OpenStdin,
	}, nil
}

// Drift in either package fails here: TargetImpl is what attach serves,
// TargetsImpl what the attacher resolves references through.
var (
	_ attach.Target  = (*TargetImpl)(nil)
	_ attach.Targets = (*TargetsImpl)(nil)
)

// TargetImpl is one container, resolved and inspected.
type TargetImpl struct {
	cli   *client.Client
	log   *slog.Logger
	id    string
	ref   string
	tty   bool
	stdin bool
}

// The labels Compose writes on every container it starts. They are the whole
// mechanism here: nothing has to shell out to the compose plugin or parse a
// compose file.
const (
	composeProject = "com.docker.compose.project"
	composeService = "com.docker.compose.service"
)

// mountinfo is where Open looks for this process's own container id. A
// variable because the platforms this package is tested on mostly have no
// /proc at all, and the parsing is worth pinning anyway.
var mountinfo = "/proc/self/mountinfo"

// containerID matches a 64-hex path component. Both container directories and
// layer directories are named that way, which is why Open orders its
// candidates rather than picking one.
var containerID = regexp.MustCompile(`[0-9a-f]{64}`)

// candidateIDsMax bounds how many candidate ids are tried. Each one costs an
// inspect, and a mountinfo that offers a dozen 64-hex paths is one this is not
// reading correctly — better to widen the lookup than to interrogate the
// daemon about layer directories.
const candidateIDsMax = 4

// Name is the reference the operator typed, not the resolved id: it is what
// they will recognize in a page title and a log line.
func (a *TargetImpl) Name() string { return a.ref }

// Origin is this container's origin as it was typed: the verb, this daemon,
// and the reference the operator gave.
func (a *TargetImpl) Origin() string {
	return string(v1.AttachScheme) + "://" + string(v1.DockerProvider) + "/" + a.ref
}

// TTY reports Config.Tty — whether the container was started with -t. It is
// fixed at docker run time and nothing here can change it.
func (a *TargetImpl) TTY() bool { return a.tty }

// Stdin reports Config.OpenStdin — whether the container was started with -i.
func (a *TargetImpl) Stdin() bool { return a.stdin }

// Close releases the API client.
func (a *TargetImpl) Close() error { return a.cli.Close() }

// AttachContainer attaches to PID 1 and copies until the stream ends or ctx is
// canceled, which is what `docker attach` does. The Kubernetes-shaped name,
// uid and container arguments are ignored: this TargetImpl is one container by
// construction.
//
// Logs is on, which is the one place this departs from `docker attach`: the
// backlog replays so that opening the URL shows what the container has been
// printing. An empty terminal on a quiet container is indistinguishable from a
// broken one, and this page is usually opened long after the container started.
func (a *TargetImpl) AttachContainer(ctx context.Context, _, _, _ string, in io.Reader, out, errw io.WriteCloser, tty bool, resize <-chan remotecommand.TerminalSize) error {
	resp, err := a.cli.ContainerAttach(ctx, a.id, client.ContainerAttachOptions{
		Stream: true,
		Stdin:  a.stdin,
		Stdout: true,
		Stderr: true,
		Logs:   true,
	})
	if err != nil {
		return fmt.Errorf("attach %s: %w", a.ref, err)
	}
	defer resp.Close()

	// ctx got the connection dialed and then stopped mattering: once the
	// daemon hands the socket over, resp.Reader is a bare net.Conn with
	// nothing left tying it to a context. Neither shutdown path reaches a copy
	// parked in Read on a quiet container either — net/http.Server.Close
	// deliberately leaves hijacked connections alone, and client.Close only
	// drops *idle* transport connections, which this is not. Closing the
	// socket is the one thing that unblocks that Read, so it is what makes the
	// "or ctx is canceled" half of this function's promise true rather than
	// aspirational; the error it produces is already read as a normal end
	// below. AfterFunc rather than a goroutine parked on ctx.Done(), because
	// stop() on the way out is what keeps the watcher from outliving the
	// attach on a context that is never canceled at all.
	stop := context.AfterFunc(ctx, func() { resp.Close() })
	defer stop()

	// This forwards terminal sizes to the container, and returns when the
	// channel closes or this attach ends, whichever comes first. The channel
	// belongs to the caller and can outlive one attach, so a reader that only
	// stopped when it closed would go on taking sizes meant for whatever came
	// after it.
	//
	// Without a TTY there is nothing to resize, but the channel is still
	// drained: the page sends its size as a heartbeat regardless, and a
	// blocked send would stall the whole stream.
	//
	// Ended and waited for, not just told: a reader that had only been
	// cancelled notices at its next select, and with a size ready on the
	// other arm the pick is a coin toss — the next run's first size, taken
	// by a container that is no longer attached. Nothing is left reading the
	// channel when this returns. The shell target says the same, at length.
	attached, done := context.WithCancel(ctx)
	stopped := make(chan struct{})
	defer func() {
		done()
		<-stopped
	}()
	go func() {
		defer close(stopped)
		for {
			var size remotecommand.TerminalSize
			select {
			case s, ok := <-resize:
				if !ok {
					return
				}
				size = s
			case <-attached.Done():
				return
			}
			if !a.tty || size.Width == 0 || size.Height == 0 {
				continue
			}
			_, err := a.cli.ContainerResize(ctx, a.id, client.ContainerResizeOptions{
				Height: uint(size.Height),
				Width:  uint(size.Width),
			})
			if err != nil && ctx.Err() == nil {
				a.log.Debug("could not resize container", "container", a.ref, "error", err)
			}
		}
	}()

	if a.stdin && in != nil {
		go func() {
			// Bounded from both ends: a write parked on resp.Conn dies with
			// the socket the watcher above closes, and a read parked on in
			// ends when the caller closes it — which ServeAttach does the
			// moment this function returns, since tearing the websocket down
			// closes every channel on it.
			_, _ = io.Copy(resp.Conn, in)
			// Half-close, so a container reading to EOF sees one. Closing the
			// whole connection here would cut its output off mid-sentence.
			_ = resp.CloseWrite()
		}()
	}

	// The daemon's stream is raw with a TTY and multiplexed without one, which
	// is the shape every provider here speaks; CopyOutput is where that is
	// read, and where PID 1 exiting, the visitor leaving and the tunnel
	// shutting down are all recognized as the normal end of an attach.
	return attach.CopyOutput(out, errw, resp.Reader, tty)
}
