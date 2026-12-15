// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package v1_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	v1 "github.com/tunneld-it/tunneld/v1"
)

// TestEnvNamesAreStable pins the operator-facing strings. They are a
// compatibility promise like any exported name — a deployment sets them in a
// unit file or a Dockerfile, where a rename fails silently — so a change here
// has to be a deliberate edit to this table.
func TestEnvNamesAreStable(t *testing.T) {
	cases := []struct{ got, want string }{
		{v1.LogEnv, "TUNNELD_LOG"},
		{v1.CommandName, "tunneld"},
		{v1.DefaultProvider, "tunneld.to"},
		{string(v1.AttachScheme), "attach"},
		{string(v1.ExecScheme), "exec"},
		{string(v1.HttpScheme), "http"},
		{string(v1.DockerProvider), "dockerd"},
		{v1.NotifyPidEnv, "TUNNELD_NOTIFY_PID"},
		{v1.QREnv, "TUNNELD_QR"},
		{v1.PreflightEnv, "TUNNELD_PREFLIGHT"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("constant = %q, want %q", tc.got, tc.want)
		}
	}
}

// TestSentinelsAreDistinct pins that no two sentinels are the same value.
// Callers branch on them with errors.Is, so an accidental aliasing would make
// one condition silently answer for another.
func TestSentinelsAreDistinct(t *testing.T) {
	sentinels := map[string]error{
		"ErrInvalidEnv":      v1.ErrInvalidEnv,
		"ErrInvalidOrigin":   v1.ErrInvalidOrigin,
		"ErrInvalidLogLevel": v1.ErrInvalidLogLevel,
		"ErrNotReady":        v1.ErrNotReady,
		"ErrNoDocker":        v1.ErrNoDocker,
		"ErrRunning":         v1.ErrRunning,
	}
	for name, err := range sentinels {
		if err == nil {
			t.Errorf("%s is nil", name)
			continue
		}
		for otherName, other := range sentinels {
			if name == otherName {
				continue
			}
			if errors.Is(err, other) {
				t.Errorf("%s matches %s, want distinct sentinels", name, otherName)
			}
		}
	}
}

// TestApplyOrder pins the one rule every constructor in the tree relies on:
// options run in the order given, so a later one wins, and Apply hands back
// what it was given so a New can be a return statement.
func TestApplyOrder(t *testing.T) {
	type knobs struct {
		name string
		seen []string
	}
	set := func(v string) v1.Option[*knobs] {
		return func(k *knobs) { k.name = v; k.seen = append(k.seen, v) }
	}

	k := &knobs{}
	if got := v1.Apply(k, set("default"), set("caller")); got != k {
		t.Fatal("Apply returned a different value than it was given")
	}
	if k.name != "caller" {
		t.Errorf("name = %q, want the later option to win", k.name)
	}
	if want := []string{"default", "caller"}; !slices.Equal(k.seen, want) {
		t.Errorf("applied in order %v, want %v", k.seen, want)
	}
	if got := v1.Apply(&knobs{}); got.name != "" || got.seen != nil {
		t.Error("Apply with no options changed its argument")
	}
}

// TestExitError pins what a run that ends with a status says: the error it
// carries when it has one, unwrapped for errors.Is, else that a program
// exited with the status.
func TestExitError(t *testing.T) {
	running := v1.ExitError{Code: v1.RunningCode, Err: fmt.Errorf("%w as pid 42", v1.ErrRunning)}
	if running.Error() != "already running as pid 42" || !errors.Is(running, v1.ErrRunning) {
		t.Errorf("ExitError with an error = %q, Is ErrRunning %v; want the error's words and its sentinel", running, errors.Is(running, v1.ErrRunning))
	}
	if got := (v1.ExitError{Code: 3}).Error(); got != "a program the run started exited with status 3" {
		t.Errorf("ExitError without one = %q", got)
	}
}

// TestDefaultOrigin pins the origin a request naming none reaches: the first
// port, an address the tunnel dials, wherever it is listed; else the first
// origin; none in an empty list.
func TestDefaultOrigin(t *testing.T) {
	program, web := v1.Origin{Scheme: v1.ExecScheme, Ref: "/bin/sh"}, v1.Origin{Scheme: v1.HttpScheme, Ref: "localhost:3000"}
	container := v1.Origin{Scheme: v1.AttachScheme, Provider: v1.DockerProvider, Ref: "web"}
	for name, tc := range map[string]struct {
		list []v1.Origin
		want int
	}{
		"none":                  {nil, -1},
		"a port alone":          {[]v1.Origin{web}, 0},
		"a program then a port": {[]v1.Origin{program, web}, 1},
		"after a container":     {[]v1.Origin{program, container, web, web}, 2},
		"no port":               {[]v1.Origin{container, program}, 0},
	} {
		if got := v1.DefaultOrigin(tc.list); got != tc.want {
			t.Errorf("%s: DefaultOrigin = %d, want %d", name, got, tc.want)
		}
	}
}
