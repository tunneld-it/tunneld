// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package shell

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	v1 "github.com/tunneld-it/tunneld/v1"
	"github.com/tunneld-it/tunneld/v1alpha1/tunnel"
	"github.com/tunneld-it/tunneld/v1alpha1/util/envutil"
)

// TestIntegrated pins what each shell given no arguments is started with:
// bash an rc file, zsh a ZDOTDIR of files that read the person's own, fish an
// init command, the POSIX shells an ENV file, each the person's own value
// kept to read; a shell given arguments, and any other program, as it is.
func TestIntegrated(t *testing.T) {
	env := []string{"HOME=/home/me", "ZDOTDIR=/home/me/.config/zsh", "ENV=/home/me/.shrc", "TERM=xterm-256color"}
	for name, check := range map[string]func(t *testing.T, dir string, args, env []string){
		"/bin/bash": func(t *testing.T, dir string, args, _ []string) {
			if len(args) != 2 || args[0] != "--rcfile" || !strings.Contains(read(t, args[1]), "[ -f ~/.bashrc ] && . ~/.bashrc") {
				t.Errorf("bash args = %q, want --rcfile to one reading ~/.bashrc", args)
			}
		},
		"/usr/bin/zsh": func(t *testing.T, dir string, args, env []string) {
			if len(args) != 0 || value(env, "ZDOTDIR") != filepath.Join(dir, "zsh") || value(env, "TUNNELD_USER_ZDOTDIR") != "/home/me/.config/zsh" {
				t.Errorf("zsh args %q, env %q; want ZDOTDIR this one, the person's kept", args, env)
			}
			for _, f := range []string{".zshenv", ".zprofile", ".zshrc"} {
				if read(t, filepath.Join(dir, "zsh", f)) == "" {
					t.Errorf("no %s", f)
				}
			}
		},
		"/usr/bin/fish": func(t *testing.T, _ string, args, _ []string) {
			if len(args) != 2 || args[0] != "--init-command" || !strings.Contains(args[1], "fish_prompt") {
				t.Errorf("fish args = %q, want an init command on fish_prompt", args)
			}
		},
		"/bin/dash": func(t *testing.T, dir string, args, env []string) {
			if len(args) != 0 || value(env, "ENV") != filepath.Join(dir, "shrc") || value(env, "TUNNELD_USER_ENV") != "/home/me/.shrc" {
				t.Errorf("dash args %q, env %q; want ENV this one, the person's kept", args, env)
			}
		},
		"/usr/bin/htop": func(t *testing.T, _ string, args, got []string) {
			if len(args) != 0 || !slices.Equal(got, env) {
				t.Errorf("htop = %q, %q; want it as it is", args, got)
			}
		},
	} {
		t.Run(filepath.Base(name), func(t *testing.T) {
			dir := t.TempDir()
			args, got, marks := integrated(dir, name, nil, env)
			check(t, dir, args, got)
			if want := filepath.Base(name) != "htop"; marks != want {
				t.Errorf("%s marks = %v, want %v", name, marks, want)
			}
		})
	}

	if args, got, marks := integrated(t.TempDir(), "/bin/bash", []string{"-l"}, env); !slices.Equal(args, []string{"-l"}) || !slices.Equal(got, env) || marks {
		t.Errorf("bash -l = %q, %q, marks %v; want it as it is, unmarked", args, got, marks)
	}
	if args, _, marks := integrated("", "/bin/bash", nil, env); len(args) != 0 || marks {
		t.Errorf("bash with nowhere to write = %q, marks %v; want it as it is, unmarked", args, marks)
	}
}

// TestIntegratedUnsetsWhatStartupFilesExportBack pins a served shell's
// environment once the person's startup files have run: tunneld's own
// TUNNELD_ and LIBTUNNEL_ names stay out, those files exporting them again
// included, and TUNNELD_ENV, and the list unsetEnv carried, go as they
// should. Each shell this machine has and integrates, started as a served one
// is.
func TestIntegratedUnsetsWhatStartupFilesExportBack(t *testing.T) {
	t.Setenv("TUNNELD_SHELL_FIXTURE", "rec")
	t.Setenv(v1.ProviderEnv, "prov")
	t.Setenv(tunnel.HostnameEnv, "host")
	t.Setenv(v1.CacheFileEnv, "/token.env")
	const exportBack = "export TUNNELD_SHELL_FIXTURE=back TUNNELD_PROVIDER=back\n"
	const script = `printf 'rec=%s prov=%s host=%s token=%s unset=%s' "${TUNNELD_SHELL_FIXTURE-gone}" "${TUNNELD_PROVIDER-gone}" "${TUNNELD_HOSTNAME-gone}" "${TUNNELD_ENV-gone}" "${TUNNELD_UNSET-gone}"`
	for _, name := range []string{"bash", "zsh", "dash", "ksh"} {
		t.Run(name, func(t *testing.T) {
			path, err := exec.LookPath(name)
			if err != nil {
				t.Skipf("no %s here", name)
			}
			home := t.TempDir()
			for _, f := range []string{".bashrc", ".zshrc", ".shrc"} {
				if err := os.WriteFile(filepath.Join(home, f), []byte(exportBack), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := append(envutil.TerminalEnviron(), "HOME="+home, "ENV="+filepath.Join(home, ".shrc"))
			args, env, _ := integrated(t.TempDir(), path, nil, env)
			if _, ok := lookup(env, unsetEnv); !ok {
				t.Skipf("%s is not integrated here", path)
			}
			cmd := exec.Command(path, append(args, "-i", "-c", script)...)
			cmd.Env, cmd.Dir = env, home
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got, want := string(out), "rec=gone prov=gone host=gone token=/token.env unset=gone"; got != want {
				t.Errorf("%s once its startup files ran: %q, want %q; %s=%q", name, got, want, unsetEnv, value(env, unsetEnv))
			}
		})
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func value(env []string, name string) string {
	v, _ := lookup(env, name)
	return v
}
