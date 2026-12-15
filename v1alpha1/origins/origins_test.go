// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package origins

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	v1 "github.com/tunneld-it/tunneld/v1"
)

// The contract this implements, asserted where the implementation is.
var _ v1.Origins = (*OriginsImpl)(nil)

// TestMain clears the sessions Key reads, so a suite run inside an agent pins
// the keys a run outside one gets.
func TestMain(m *testing.M) {
	for _, env := range sessionEnv {
		os.Unsetenv(env)
	}
	os.Exit(m.Run())
}

// must parses a URL a test wrote, where a failure is the test's own bug.
func must(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parsing %q: %v", raw, err)
	}
	return u
}

// TestKeyIsTheSetAndWhereItRan pins what makes two runs the same tunnel: the
// same origins in any order, from the same directory. It is the whole of why
// this type exists — the cache files a token under this name.
func TestKeyIsTheSetAndWhereItRan(t *testing.T) {
	const dir = "/work/project"
	a, b := must(t, "http://localhost:3000"), must(t, "exec:///usr/bin/htop")

	same := []struct {
		name string
		opts []Option
	}{
		{"as given", []Option{WithDir(dir), WithOrigins(NewOrigin(a), NewOrigin(b))}},
		{"reversed", []Option{WithDir(dir), WithOrigins(NewOrigin(b), NewOrigin(a))}},
		{"repeated", []Option{WithDir(dir), WithOrigins(NewOrigin(a), NewOrigin(b), NewOrigin(a))}},
		{"appended across calls", []Option{WithDir(dir), WithOrigins(NewOrigin(a)), WithOrigins(NewOrigin(b))}},
	}
	want := New(same[0].opts...).Key()
	for _, tc := range same[1:] {
		if got := New(tc.opts...).Key(); got != want {
			t.Errorf("%s: Key() = %q, want %q — the same tunnel", tc.name, got, want)
		}
	}

	differ := []struct {
		name string
		opts []Option
	}{
		{"another directory", []Option{WithDir("/work/other"), WithOrigins(NewOrigin(a), NewOrigin(b))}},
		{"one origin fewer", []Option{WithDir(dir), WithOrigins(NewOrigin(a))}},
		{"another origin", []Option{WithDir(dir), WithOrigins(NewOrigin(a), NewOrigin(must(t, "http://localhost:3001")))}},
		{"no origins at all", []Option{WithDir(dir)}},
	}
	for _, tc := range differ {
		if got := New(tc.opts...).Key(); got == want {
			t.Errorf("%s: Key() = %q, want a different tunnel", tc.name, got)
		}
	}

	// Safe as a filename and stable in width, because it is one.
	if got := New(same[0].opts...).Key(); len(got) != keyWidth {
		t.Errorf("Key() = %q, %d characters, want %d", got, len(got), keyWidth)
	}
}

// TestNewSeedsTheWorkingDirectory pins that the default identity is where the
// process is, so a run that configures nothing still files its token per
// project.
func TestNewSeedsTheWorkingDirectory(t *testing.T) {
	u := must(t, "http://localhost:3000")

	seeded := New(WithOrigins(NewOrigin(u))).Key()
	if elsewhere := New(WithDir("/somewhere/else"), WithOrigins(NewOrigin(u))).Key(); seeded == elsewhere {
		t.Errorf("Key() = %q from both the working directory and /somewhere/else", seeded)
	}
	if again := New(WithOrigins(NewOrigin(u))).Key(); again != seeded {
		t.Errorf("Key() = %q then %q for the same run", seeded, again)
	}
}

// TestAllCannotBeUsedToReorderTheRun pins the defensive copy. Key sorts, and
// a caller that sorted the slice it was handed would reorder the routing
// parameters as a side effect of asking what they are.
func TestAllCannotBeUsedToReorderTheRun(t *testing.T) {
	a, b := must(t, "http://localhost:3000"), must(t, "http://localhost:3001")
	o := New(WithOrigins(NewOrigin(a), NewOrigin(b)))

	got := o.All()
	got[0], got[1] = got[1], got[0]

	first, second := o.At(0).URL(), o.At(1).URL()
	if *first != *a || *second != *b {
		t.Errorf("At(0), At(1) = %v, %v, want %v, %v — All handed out the list itself", first, second, a, b)
	}
	if o.Len() != 2 {
		t.Errorf("Len() = %d, want 2", o.Len())
	}
}

// TestKeyIncludesAProgramsArguments pins #182: claude --resume ABC and claude
// --resume DEF are two sessions, so they are two tunnels. The arguments ride
// the origin as a query, in order, and the whole of it is in the key — the
// same as an http origin's query, which was never set aside.
func TestKeyIncludesAProgramsArguments(t *testing.T) {
	const dir = "/work/project"
	key := func(raw string) string { return New(WithDir(dir), WithOrigins(NewOrigin(must(t, raw)))).Key() }

	bare := key("exec:///usr/bin/claude")
	resume := key("exec:///usr/bin/claude?arg=--resume")
	abc := key("exec:///usr/bin/claude?arg=--resume&arg=ABC")
	def := key("exec:///usr/bin/claude?arg=--resume&arg=DEF")
	if bare == resume {
		t.Errorf("Key() = %q with and without --resume, want two tunnels", bare)
	}
	if abc == def {
		t.Errorf("Key() = %q for --resume ABC and --resume DEF, want two tunnels", abc)
	}
	if again := key("exec:///usr/bin/claude?arg=--resume&arg=ABC"); again != abc {
		t.Errorf("Key() = %q then %q for the same invocation", abc, again)
	}

	plain := key("http://localhost:3000")
	queried := key("http://localhost:3000?arg=x")
	if plain == queried {
		t.Errorf("Key() = %q for an http origin with and without a query, want two", plain)
	}
}

// TestKeyIsScopedToTheSession pins that a run an agent host started is scoped
// to its session: two sessions in one directory are two tunnels, the same
// session again is the same one, and none is the key a run outside one gets.
func TestKeyIsScopedToTheSession(t *testing.T) {
	o := New(WithDir("/work"), WithOrigins(NewOrigin(must(t, "http://localhost:3000"))))
	outside := o.Key()

	for _, env := range sessionEnv {
		t.Run(env, func(t *testing.T) {
			t.Setenv(env, "3f2c")
			first := o.Key()
			if first == outside {
				t.Errorf("Key() = %q in session 3f2c and outside any", first)
			}
			if again := o.Key(); again != first {
				t.Errorf("Key() = %q then %q for the same session", first, again)
			}
			t.Setenv(env, "9a71")
			if other := o.Key(); other == first {
				t.Errorf("Key() = %q in sessions 3f2c and 9a71", other)
			}
			t.Setenv(env, "")
			if none := o.Key(); none != outside {
				t.Errorf("Key() = %q with %s empty, want %q", none, env, outside)
			}
		})
	}
}

// TestKeyIsPinned pins Key to the values it had before origins became
// v1.Origin: the key names a run's cache file, so a change here silently
// starts every tunnel over on a new hostname.
func TestKeyIsPinned(t *testing.T) {
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	for _, tc := range []struct {
		urls []string
		want string
	}{
		{[]string{"http://localhost:3000"}, "bf28bd8b3e4167f2"},
		{[]string{"exec:///bin/zsh"}, "986d9abba66a86e9"},
		{[]string{"http://localhost:3000", "exec:///usr/bin/claude?arg=--resume&arg=b2e1"}, "4303f5452b48b7f8"},
		{[]string{"attach://dockerd/web", "https://example.test/app"}, "5a72d67e085224bb"},
		{nil, "5d289ab3ce202563"},
	} {
		var opts []Option
		for _, raw := range tc.urls {
			opts = append(opts, WithOrigins(NewOrigin(parse(raw))))
		}
		if got := New(append(opts, WithDir("/srv/project"))...).Key(); got != tc.want {
			t.Errorf("Key(%v) = %q, want %q", tc.urls, got, tc.want)
		}
	}
}

// TestOriginsAreParsedOnce pins what an origin is, worked out once from the
// URL it was settled as: its index, the URL itself, the scheme it counts as
// (https is http), its provider, its reference and an exec origin's
// arguments. All is a copy: changing it changes nothing in the run.
func TestOriginsAreParsedOnce(t *testing.T) {
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	raws := []string{
		"http://localhost:3000",
		"exec:///usr/bin/claude?arg=--resume&arg=b2e1",
		"attach://dockerd/web",
		"https://example.test/app",
		"exec://dockerd/api",
	}
	var opts []Option
	for _, raw := range raws {
		opts = append(opts, WithOrigins(NewOrigin(parse(raw))))
	}
	o := New(opts...)
	want := []v1.Origin{
		{Index: 0, URI: *parse(raws[0]), Scheme: v1.HttpScheme, Ref: "localhost:3000"},
		{Index: 1, URI: *parse(raws[1]), Scheme: v1.ExecScheme, Ref: "/usr/bin/claude", Args: []string{"--resume", "b2e1"}},
		{Index: 2, URI: *parse(raws[2]), Scheme: v1.AttachScheme, Provider: v1.DockerProvider, Ref: "web"},
		{Index: 3, URI: *parse(raws[3]), Scheme: v1.HttpScheme, Ref: "example.test/app"},
		{Index: 4, URI: *parse(raws[4]), Scheme: v1.ExecScheme, Provider: v1.DockerProvider, Ref: "api"},
	}
	got := o.All()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("All() =\n%+v\nwant\n%+v", got, want)
	}
	for i := range want {
		if !reflect.DeepEqual(o.At(i), want[i]) {
			t.Errorf("At(%d) = %+v, want %+v", i, o.At(i), want[i])
		}
	}
	got[1].Args[0] = "changed"
	got[0].URI.Host = "changed"
	if again := o.All(); again[1].Args[0] != "--resume" || again[0].URL().Host != "localhost:3000" {
		t.Errorf("All() handed out the run's own origins: %+v", again)
	}
}

// TestFrom pins From: an address on the tunnel names an origin the way the
// router routes it, by a bare parameter naming its ID, none meaning the
// first; a bare parameter naming no origin, and anything that is no address,
// is an error.
func TestFrom(t *testing.T) {
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	two := New(WithOrigins(NewOrigin(parse("http://localhost:3000")), NewOrigin(parse("exec:///bin/zsh"))))
	one := New(WithOrigins(NewOrigin(parse("exec:///bin/zsh"))))
	zsh := two.At(1).ID()
	for _, tc := range []struct {
		name   string
		of     *OriginsImpl
		url    string
		index  int
		failed bool
	}{
		{"no parameter is the first", two, "https://0tabc.tunneld.domain/", 0, false},
		{"a bare id", two, "https://0tabc.tunneld.domain/?" + zsh, 1, false},
		{"a valued parameter names none", two, "https://0tabc.tunneld.domain/app?x=1&" + zsh, 1, false},
		{"a valued id is not one", two, "https://0tabc.tunneld.domain/?" + zsh + "=x", 0, false},
		{"a single origin needs none", one, "https://0tabc.tunneld.domain", 0, false},
		{"an id of no origin", two, "https://0tabc.tunneld.domain/?00000000", 0, true},
		{"an index is no id", two, "https://0tabc.tunneld.domain/?1", 0, true},
		{"no origins", New(), "https://0tabc.tunneld.domain/", 0, true},
		{"not a URL", two, "https://%zz", 0, true},
		{"not an address", two, "exec:///bin/zsh", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.of.From(tc.url)
			if (err != nil) != tc.failed {
				t.Fatalf("From(%q) = %+v, %v; want failed=%v", tc.url, got, err, tc.failed)
			}
			if !tc.failed && !reflect.DeepEqual(got, tc.of.At(tc.index)) {
				t.Errorf("From(%q) = %+v, want origin %d", tc.url, got, tc.index)
			}
		})
	}
}

// TestAdd pins that what Add appends lands after what is there, each renumbered
// to its place, and that the caller's copy is left as it was.
func TestAdd(t *testing.T) {
	o := New(WithOrigins(NewOrigin(must(t, "http://localhost:3000"))))
	shell := New(WithOrigins(NewOrigin(must(t, "exec:///bin/sh")))).All()
	o.Add(shell...)
	all := o.All()
	if len(all) != 2 || all[1].URL().String() != "exec:///bin/sh" || all[1].Index != 1 || all[1].Scheme != v1.ExecScheme {
		t.Fatalf("All() = %+v, want :3000 then /bin/sh at index 1", all)
	}
	if shell[0].Index != 0 {
		t.Errorf("Add renumbered the caller's origin: index %d", shell[0].Index)
	}
	empty := New()
	empty.Add(shell...)
	if empty.Len() != 1 || empty.At(0).Index != 0 {
		t.Errorf("Add to an empty list = %+v, want /bin/sh at index 0", empty.All())
	}
}

// TestAppend pins an origin added while the run lasts: numbered next and
// marked added, served at an address when AppendServed gives one, the
// caller's copy untouched, and never in the key.
func TestAppend(t *testing.T) {
	o := New(WithDir("/work"), WithOrigins(NewOrigin(must(t, "http://localhost:3000"))))
	key := o.Key()
	api := NewOrigin(must(t, "https://api.example.com"))
	if got := o.Append(api); got.Index != 1 || !got.Added || api.Added {
		t.Errorf("Append = %+v (caller's %+v), want index 1, added, the caller's left alone", got, api)
	}
	at := must(t, "http://127.0.0.1:5000")
	shell := NewOrigin(must(t, "exec:///bin/sh"))
	if got := o.AppendServed(shell, at); got.Index != 2 || !got.Added {
		t.Errorf("AppendServed = %+v, want index 2, added", got)
	}
	if dialed := dialable(o); len(dialed) != 3 || dialed[1].String() != "https://api.example.com" || dialed[2].String() != at.String() {
		t.Errorf("Dialable() = %v, want the address as given, then the program where it is served", dialed)
	}
	if o.Key() != key {
		t.Errorf("Key() = %s after adding, want %s, the run's", o.Key(), key)
	}
}

// TestResolve pins what turns a bare argument into a program origin, and what
// the origin then carries. The rules belong to the host — the $PATH search,
// the executable bit, the Windows extensions — so the fixture is a directory
// made the whole of $PATH and the cases are what an operator can type at it.
func TestResolve(t *testing.T) {
	dir := t.TempDir()
	prog := write(t, dir, runnable("tunneld-fixture"), 0o755)
	write(t, dir, "tunneld-plain", 0o644)
	t.Setenv("PATH", dir)

	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"a command on PATH", runnable("tunneld-fixture"), true},
		{"the same command by path", prog, true},
		// Not runnable for a different reason on each platform — no executable
		// bit on Unix, no PATHEXT extension on Windows — and the answer is the
		// one that matters either way.
		{"a file on PATH that is not runnable", "tunneld-plain", false},
		{"a name that is not there", "tunneld-absent-fixture", false},
		// The parser asks this before the http:// default, so anything already
		// carrying a scheme has to answer no: LookPath stats it as a path.
		{"a URL", "http://localhost:3000", false},
		{"a host and port", "localhost:3000", false},
		{"a bare port", ":8000", false},
		{"a container reference", "attach://dockerd/api", false},
		{"nothing at all", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, got := Resolve(tc.in)
			if got != tc.want {
				t.Errorf("Resolve(%q) = %v, want %v", tc.in, got, tc.want)
			}
			// What resolves resolves to the one absolute path that will run,
			// whichever spelling was typed at it.
			if got && path != prog {
				t.Errorf("Resolve(%q) = %q, want the resolved path %q", tc.in, path, prog)
			}
			if !got && path != "" {
				t.Errorf("Resolve(%q) = %q alongside false, want no path", tc.in, path)
			}
		})
	}
}

// runnable is base as a program file's name on this platform.
func runnable(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".bat"
	}
	return base
}

// write drops a fixture program into dir and returns its path.
func write(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho TUNNELD_FIXTURE_OK\n"), mode); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

// dialable is where each of list's origins is dialed, in order.
func dialable(list v1.Origins) []*url.URL {
	all := list.All()
	out := make([]*url.URL, len(all))
	for i, o := range all {
		out[i] = list.Dial(o)
	}
	return out
}

// TestRemove pins Remove: an added origin leaves the run and where it was
// served with it; one the run was started with, or an ID of none, is refused;
// the rest keep their Index and ID; and the next origin never gets a removed
// one's Index.
func TestRemove(t *testing.T) {
	o := New(WithOrigins(NewOrigin(must(t, "http://localhost:3000"))))
	api := o.Append(NewOrigin(must(t, "https://api.example.com")))
	shell := o.AppendServed(NewOrigin(must(t, "exec:///bin/sh")), must(t, "http://127.0.0.1:5000"))

	if _, err := o.Remove(o.At(0).ID()); !errors.Is(err, v1.ErrInvalidOrigin) {
		t.Errorf("Remove(the run's own) = %v, want it refused", err)
	}
	if _, err := o.Remove("00000000"); !errors.Is(err, v1.ErrInvalidOrigin) {
		t.Errorf("Remove(no origin's) = %v, want it refused", err)
	}
	got, err := o.Remove(api.ID())
	if err != nil || got.ID() != api.ID() {
		t.Fatalf("Remove(api) = %+v, %v; want api", got, err)
	}
	if o.Len() != 2 || o.At(1).ID() != shell.ID() || o.At(1).Index != shell.Index {
		t.Errorf("after Remove: %+v, want the first and the shell, the shell's Index and ID unchanged", o.All())
	}
	if _, err := o.Remove(api.ID()); !errors.Is(err, v1.ErrInvalidOrigin) {
		t.Errorf("Remove(api) again = %v, want it refused", err)
	}
	if next := o.Append(NewOrigin(must(t, "http://localhost:4000"))); next.Index == api.Index || next.Index <= shell.Index {
		t.Errorf("the next origin's Index = %d, want past %d, never %d again", next.Index, shell.Index, api.Index)
	}
	if _, err := o.Remove(shell.ID()); err != nil {
		t.Fatal(err)
	}
	if at := o.Dial(shell); at.String() != "exec:///bin/sh" {
		t.Errorf("Dial(a removed served origin) = %s, want its URI, the server forgotten", at)
	}
}

// TestFromTheBareAddress pins From reading an address with no ?<id> as the
// router does: the default origin, the first port over a program before it.
func TestFromTheBareAddress(t *testing.T) {
	list := New(WithOrigins(NewOrigin(must(t, "exec:///bin/sh")), NewOrigin(must(t, "http://localhost:3000"))))
	if got, err := list.From("https://0tabc.tunneld.domain/"); err != nil || got.Ref != "localhost:3000" {
		t.Errorf("From(the bare address) = %+v, %v; want the first port", got, err)
	}
}
