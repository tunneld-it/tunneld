// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package shellutil

import (
	"slices"
	"strings"
	"testing"
)

// TestArgv pins a command line as one program and its arguments, unquoted as
// bash unquotes them, and every piece of shell a line can carry refused,
// naming it, since no shell runs it.
func TestArgv(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    []string
		refused string
	}{
		{in: "npm run dev --port 3000", want: []string{"npm", "run", "dev", "--port", "3000"}},
		{in: "  spaced   out  ", want: []string{"spaced", "out"}},
		{in: "claude", want: []string{"claude"}},
		{in: `bash -c 'clear; tail -f /x | grep a'`, want: []string{"bash", "-c", "clear; tail -f /x | grep a"}},
		{in: `printf "a \"quoted\" word"`, want: []string{"printf", `a "quoted" word`}},
		{in: `printf a\ b`, want: []string{"printf", "a b"}},
		{in: `echo '' ""`, want: []string{"echo", "", ""}},
		{in: `grep 'a|b' "*.go"`, want: []string{"grep", "a|b", "*.go"}},
		{in: `ls \*`, want: []string{"ls", "*"}},
		{in: "go run . --flag={x}", want: []string{"go", "run", ".", "--flag={x}"}},
		{in: "exec:///bin/bash", want: []string{"exec:///bin/bash"}},

		{in: "", refused: "no command"},
		{in: "clear; do-something", refused: "more than one command (;)"},
		{in: "do-something 2>&1", refused: "a redirection (>&)"},
		{in: "tail -f /x > out", refused: "a redirection (>)"},
		{in: "a | b", refused: "more than one command (|)"},
		{in: "a && b", refused: "more than one command (&&)"},
		{in: "sleep 1 &", refused: "in the background (&)"},
		{in: "! false", refused: "negates it (!)"},
		{in: "FOO=1 npm start", refused: "a variable assignment (FOO=)"},
		{in: "echo $!", refused: "a parameter expansion ($)"},
		{in: `echo "$HOME"`, refused: "a parameter expansion ($)"},
		{in: "echo $(date)", refused: "a command substitution"},
		{in: "echo `date`", refused: "a command substitution"},
		{in: "echo $((1+1))", refused: "an arithmetic expansion"},
		{in: "ls *.go", refused: "a glob (*)"},
		{in: "ls ~/x", refused: "a home directory (~)"},
		{in: "touch {a,b}", refused: "a brace expansion"},
		{in: "if true; then x; fi", refused: "a compound command"},
		{in: "echo 'unclosed", refused: "not a command line"},
	} {
		got, err := Argv(tc.in)
		if tc.refused != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("Argv(%q) = %q, %v; want refused naming %q", tc.in, got, err, tc.refused)
			}
			continue
		}
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("Argv(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}
