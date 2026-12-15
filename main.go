// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Command tunneld exposes one or more already-running local origins to the
// public internet through a quick tunnel, in-process — no `cloudflared`
// binary, no account, no DNS to configure.
//
//	tunneld http://localhost:3000 http://localhost:4000
//
// It is a lite `cloudflared tunnel --url` with the multi-origin extension:
// every origin after the first is reachable under the same public hostname via
// a bare ?n query parameter, n being that argument's 0-based position.
//
// This package is the process shell and nothing more: it turns signals into a
// context and hands that to the command the builder assembles. The command
// itself — flags, help, the tunnel it runs — comes from
// [github.com/tunneld-it/tunneld/v1alpha1], which is also how another
// program embeds tunneld as a subcommand of its own.
package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1"
	"github.com/tunneld-it/tunneld/v1alpha1/pid"
)

func main() {
	// The signal context is the tunnel's shutdown handle, so Ctrl-C tears the
	// tunnel down whether it arrives during startup or after the URL is live.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// SilenceErrors is set on the built command, so the error surfaces here
	// exactly once, prefixed with the program name. Being found and handed
	// back by the npm launcher is this binary's, not every program's that
	// embeds the builder: it is how npx tunneld -k and -d reach a run.
	if err := v1alpha1.New(v1alpha1.WithPid(pid.New())).Command().ExecuteContext(ctx); err != nil {
		// An ExitError exits with its Code: a refused run, or the status the
		// programs a run started ended with.
		exit := v1.ExitError{Code: 1}
		errors.As(err, &exit)
		line := ""
		if !exit.Quiet {
			line = "tunneld: " + err.Error()
		}
		pid.Ending(os.Stderr, line)
		os.Exit(exit.Code)
	}
}
