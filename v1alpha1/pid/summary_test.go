// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package pid

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tunneld-it/tunneld/v1alpha1/cache"
	"github.com/tunneld-it/tunneld/v1alpha1/origins"
)

// TestSummary pins what a run left in the background is handed back with,
// as the npm launcher printed it: its directory, pid and log, then what it
// shares, wrapped, and where each origin answers, a file's old
// TUNNELD_MULTIVIEW ignored; less with no cached settings; already for a run
// that was going.
func TestSummary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("paths spelled with / and quoting for a POSIX shell")
	}
	t.Setenv("HOME", "/home/me")
	web := address("https://t.example/", 0, "http://localhost:3000")
	claude := address("https://t.example/", 1, "exec:///usr/bin/claude?arg=--resume")
	for name, tc := range map[string]struct {
		run     Run
		already bool
		want    []string
	}{
		"one program": {
			Run{Pid: 42, LogPath: "/home/me/.cache/tunneld/_3000_bash.log", Env: map[string]string{
				"PWD": "/home/me/project", "TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "exec:///bin/bash?arg=-l",
			}}, false,
			[]string{
				"",
				"🚇 tunneld is now running in the background",
				"",
				"    cwd  ~/project",
				"    pid  42",
				"    log  ~/.cache/tunneld/_3000_bash.log",
				"",
				"  Your application (/bin/bash -l) is now available, tunneled through",
				"  https://t.example/, at the following address:",
				"",
				"  " + address("https://t.example/", 0, "exec:///bin/bash?arg=-l") + "  → /bin/bash -l",
				"",
				"",
			},
		},
		"several, from a file that had the panel": {
			Run{Pid: 42, Env: map[string]string{
				"TUNNELD_HOSTNAME": "t.example", "TUNNELD_MULTIVIEW": "true",
				"TUNNELD_ORIGINS": "http://localhost:3000,exec:///usr/bin/claude?arg=--resume",
			}}, false,
			[]string{
				"",
				"🚇 tunneld is now running in the background",
				"",
				"    pid  42",
				"",
				"  Your applications (http://localhost:3000, /usr/bin/claude --resume) are now",
				"  available, tunneled through https://t.example/, at the following addresses:",
				"",
				"  " + web + "  → http://localhost:3000",
				"  " + claude + "  → /usr/bin/claude --resume",
				"",
				"",
			},
		},
		"no cached settings": {
			Run{Pid: 42, LogPath: "/var/log/__no_cache__3000.log"}, false,
			[]string{
				"",
				"🚇 tunneld is now running in the background",
				"",
				"    pid  42",
				"    log  /var/log/__no_cache__3000.log",
				"",
				"  Your application is now available at the address above.",
				"",
				"",
			},
		},
		"already going": {
			Run{Pid: 42, Env: map[string]string{"TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "http://localhost:3000"}}, true,
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var b strings.Builder
			Summary(&b, tc.run, tc.already, Style{Columns: 78})
			if tc.want == nil {
				if !strings.Contains(b.String(), "🚇 tunneld is already running in the background\n") {
					t.Errorf("summary =\n%s\nwant it to say already", b.String())
				}
				return
			}
			if got, want := b.String(), strings.Join(tc.want, "\n"); got != want {
				t.Errorf("summary =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// TestSummaryNarrow pins the prose wrapped to a narrow terminal, a word never
// split, and color only where asked.
func TestSummaryNarrow(t *testing.T) {
	run := Run{Pid: 42, Env: map[string]string{"TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "http://localhost:3000"}}
	var b strings.Builder
	Summary(&b, run, false, Style{Columns: 30})
	prose := 0
	for _, line := range strings.Split(b.String(), "\n") {
		if !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "    ") || strings.Contains(line, "→") {
			continue
		}
		prose++
		if len(line) > 28 && !strings.Contains(line, "https://") {
			t.Errorf("prose line %q is wider than 28 columns", line)
		}
	}
	if prose < 3 {
		t.Errorf("summary =\n%s\nwant the prose wrapped onto several lines", b.String())
	}
	if strings.Contains(b.String(), "\x1b[") {
		t.Error("painted without being asked to")
	}
	b.Reset()
	Summary(&b, run, false, Style{Color: true, Columns: 78})
	if !strings.Contains(b.String(), "\x1b[36mhttps://t.example/\x1b[0m") {
		t.Errorf("summary with color =\n%q\nwant the address in cyan", b.String())
	}
}

// TestAddresses pins what a run is printed as on stdout: each origin's ?<id>,
// one alone included, nothing without settings; with
// origin_add's, each one's ?<id> once there are several, and a file's old
// TUNNELD_MULTIVIEW ignored.
func TestAddresses(t *testing.T) {
	at := func(i int, raw string) string { return address("https://t.example/", i, raw) }
	for name, tc := range map[string]struct {
		env  map[string]string
		want []string
	}{
		"one":              {map[string]string{"TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "http://localhost:3000"}, []string{at(0, "http://localhost:3000")}},
		"several":          {map[string]string{"TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "a,b"}, []string{at(0, "a"), at(1, "b")}},
		"the panel":        {map[string]string{"TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "a,b", "TUNNELD_MULTIVIEW": "true"}, []string{at(0, "a"), at(1, "b")}},
		"nothing":          {nil, nil},
		"a local stack":    {map[string]string{"TUNNELD_HOSTNAME": "t.localhost", "TUNNELD_PUBLIC_URL": "http://t.localhost:8787/", "TUNNELD_ORIGINS": "a"}, []string{address("http://t.localhost:8787/", 0, "a")}},
		"one, added":       {map[string]string{"TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "exec:///bin/sh", "TUNNELD_ADDED_ORIGINS": "b,c", "TUNNELD_MULTIVIEW": "true"}, []string{at(0, "exec:///bin/sh"), at(1, "b"), at(2, "c")}},
		"the panel, added": {map[string]string{"TUNNELD_HOSTNAME": "t.example", "TUNNELD_ORIGINS": "a,b", "TUNNELD_ADDED_ORIGINS": "c", "TUNNELD_MULTIVIEW": "true"}, []string{at(0, "a"), at(1, "b"), at(2, "c")}},
	} {
		if got := Addresses(Run{Env: tc.env}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: Addresses = %q, want %q", name, got, tc.want)
		}
	}
}

// TestLocalURL pins the saved scheme and port in everything a run is shown
// by: the summary, -l and its JSON, none of them https on the hostname.
func TestLocalURL(t *testing.T) {
	run := Run{Pid: 42, Env: map[string]string{"TUNNELD_HOSTNAME": "t.localhost", "TUNNELD_PUBLIC_URL": "http://t.localhost:8787/", "TUNNELD_ORIGINS": "http://localhost:3000"}}
	var summary, list, asJSON strings.Builder
	Summary(&summary, run, false, Style{Columns: 78})
	List(&list, []Run{run})
	if err := ListJSON(&asJSON, []Run{run}); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"Summary": summary.String(), "List": list.String(), "ListJSON": asJSON.String()} {
		if !strings.Contains(got, "http://t.localhost:8787/") || strings.Contains(got, "https://") {
			t.Errorf("%s =\n%s\nwant every address on http://t.localhost:8787/", name, got)
		}
	}
}

// TestList pins -l's lines: the pid padded to the widest, then the address,
// directory and origins, or the key with no settings.
func TestList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("paths spelled with / and quoting for a POSIX shell")
	}
	t.Setenv("HOME", "/home/me")
	runs := []Run{
		{Pid: 7, Key: "_3000_bash", Env: map[string]string{"TUNNELD_HOSTNAME": "t.example", "PWD": "/home/me/project", "TUNNELD_ORIGINS": "exec:///bin/bash?arg=-l"}},
		{Pid: 12345, Key: "__no_cache__4000"},
	}
	var b strings.Builder
	List(&b, runs)
	if want := "7      https://t.example/  ~/project  /bin/bash -l\n12345  __no_cache__4000\n"; b.String() != want {
		t.Errorf("List =\n%q\nwant\n%q", b.String(), want)
	}
}

// TestListJSON pins -l -s: one JSON array, [] for none, each run its pid and
// key and what its settings and log give, origin_add's origins after its
// own, never its token.
func TestListJSON(t *testing.T) {
	dir := t.TempDir()
	env, log := filepath.Join(dir, "k.env"), filepath.Join(dir, "k.log")
	runs := []Run{
		{Pid: 7, Key: "k", EnvPath: env, LogPath: log, Env: map[string]string{
			"TUNNELD_TOKEN": `{"secret":"s3cret"}`, "TUNNELD_HOSTNAME": "t.example", "PWD": "/work",
			"TUNNELD_ORIGINS": "http://localhost:3000,exec:///bin/bash?arg=-l", "TUNNELD_ADDED_ORIGINS": "http://localhost:8000",
		}},
		{Pid: 12345, Key: "__no_cache__4000"},
	}
	var b strings.Builder
	if err := ListJSON(&b, runs); err != nil {
		t.Fatal(err)
	}
	quoted := func(s string) string { q, _ := json.Marshal(s); return string(q) }
	want := `[{"pid":7,"key":"k","address":"https://t.example/","addresses":["` + address("https://t.example/", 0, "http://localhost:3000") + `","` + address("https://t.example/", 1, "exec:///bin/bash?arg=-l") + `","` + address("https://t.example/", 2, "http://localhost:8000") + `"],"cwd":"/work","origins":["http://localhost:3000","exec:///bin/bash?arg=-l","http://localhost:8000"],"env":` + quoted(env) + `,"log":` + quoted(log) + `},{"pid":12345,"key":"__no_cache__4000"}]` + "\n"
	if b.String() != want {
		t.Errorf("ListJSON =\n%s\nwant\n%s", b.String(), want)
	}
	if strings.Contains(b.String(), "s3cret") {
		t.Errorf("ListJSON carries the token: %s", b.String())
	}
	b.Reset()
	if err := ListJSON(&b, nil); err != nil || b.String() != "[]\n" {
		t.Errorf("ListJSON of none = %q, %v; want []", b.String(), err)
	}
}

// TestLabel pins an origin as a person reads it: a program and its
// arguments, each quoted so it pastes back as itself; anything else as it is.
func TestLabel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cmd.exe quoting")
	}
	for origin, want := range map[string]string{
		"exec:///bin/bash?arg=-l":                "/bin/bash -l",
		"exec:///usr/bin/claude?arg=fix+the+bug": "/usr/bin/claude 'fix the bug'",
		"exec:///bin/sh?arg=it%27s":              `/bin/sh 'it'\''s'`,
		"http://localhost:3000":                  "http://localhost:3000",
		"attach://dockerd/web":                   "attach://dockerd/web",
	} {
		if got := label(origin); got != want {
			t.Errorf("label(%q) = %q, want %q", origin, got, want)
		}
	}
}

// TestListJSONPathsAreAbsolute pins the paths of a run's files as absolute,
// whatever directory the registry was named by.
func TestListJSONPathsAreAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	var b strings.Builder
	if err := ListJSON(&b, []Run{{Pid: 7, Key: "k", EnvPath: "cache/k.env", LogPath: "cache/k.log", Env: map[string]string{"PWD": "/work"}}}); err != nil {
		t.Fatal(err)
	}
	var got []struct{ Env, Log string }
	if err := json.Unmarshal([]byte(b.String()), &got); err != nil || len(got) != 1 {
		t.Fatalf("ListJSON = %s, %v", b.String(), err)
	}
	for name, p := range map[string]string{"env": got[0].Env, "log": got[0].Log} {
		if !filepath.IsAbs(p) {
			t.Errorf("%s = %q, want an absolute path", name, p)
		}
	}
}

// TestAddressesAreTheRunsIDs pins that -l, in another process, names each
// origin by the ID the run gave it, from the run's file: after an origin
// shared before others is unshared, the ones after it keep the IDs the run
// gave them, which their place no longer says.
func TestAddressesAreTheRunsIDs(t *testing.T) {
	list := origins.New(origins.WithOrigins(origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:3000"})))
	gone := list.Append(origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:4000"}))
	list.Append(origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:5000"}))
	if _, err := list.Remove(gone.ID()); err != nil {
		t.Fatal(err)
	}
	list.Append(origins.NewOrigin(&url.URL{Scheme: "http", Host: "localhost:6000"}))
	saved := cache.New(cache.WithDir(t.TempDir()), cache.WithOrigins(list), cache.WithToken(`{"token":{}}`), cache.WithTracking(map[string]string{"TUNNELD_HOSTNAME": "t.example"}))
	saved.Save()
	file, err := os.ReadFile(saved.Path(list))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, o := range list.All() {
		want = append(want, "https://t.example/?"+o.ID())
	}
	if got := Addresses(Run{Env: envFile(string(file))}); !slices.Equal(got, want) {
		t.Errorf("Addresses = %q, want the run's own %q", got, want)
	}
}

// address is origin i's address under base, its ID worked out from its place,
// as -l does for a file with no TUNNELD_ORIGIN_IDS.
func address(base string, i int, raw string) string {
	u, _ := url.Parse(raw)
	o := origins.NewOrigin(u)
	o.Index = i
	return base + "?" + o.ID()
}
