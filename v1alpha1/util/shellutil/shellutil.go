// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package shellutil is a command line read as a shell reads one, without a
// shell to run it.
package shellutil

import (
	"errors"
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Argv is line as the words of one simple command, a program and its
// arguments, quotes and backslashes taken off as bash takes them off. Nothing
// runs it, so anything a shell would act on rather than pass to the program is
// an error naming it: more than one command, a pipe or &&, running it in the
// background, a redirection, a variable assignment, a parameter, command or
// arithmetic expansion, and outside quotes a glob, a brace expansion or a ~.
func Argv(line string) ([]string, error) {
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return nil, fmt.Errorf("not a command line: %w", err)
	}
	switch len(file.Stmts) {
	case 0:
		return nil, errors.New("no command")
	case 1:
	default:
		return nil, errors.New("more than one command (;)")
	}
	stmt := file.Stmts[0]
	switch {
	case stmt.Background:
		return nil, errors.New("runs it in the background (&)")
	case stmt.Negated:
		return nil, errors.New("negates it (!)")
	case len(stmt.Redirs) > 0:
		return nil, fmt.Errorf("a redirection (%s)", stmt.Redirs[0].Op)
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok {
		if bin, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
			return nil, fmt.Errorf("more than one command (%s)", bin.Op)
		}
		return nil, errors.New("a compound command, not a program")
	}
	if len(call.Assigns) > 0 {
		return nil, fmt.Errorf("a variable assignment (%s=)", call.Assigns[0].Name.Value)
	}
	argv := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		if err := plain(word); err != nil {
			return nil, err
		}
		arg, err := expand.Literal(nil, word)
		if err != nil {
			return nil, err
		}
		argv = append(argv, arg)
	}
	return argv, nil
}

// plain is nil for a word that is only text: unquoted, single-quoted, or
// double-quoted with nothing in it expanded.
func plain(word *syntax.Word) error {
	for i, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if err := literal(p.Value, i == 0); err != nil {
				return err
			}
		case *syntax.SglQuoted:
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				if _, ok := inner.(*syntax.Lit); !ok {
					return expansion(inner)
				}
			}
		default:
			return expansion(part)
		}
	}
	return nil
}

// literal is nil for unquoted text bash leaves as it is: no glob character
// and no brace expansion outside a backslash, and no ~ starting the word.
func literal(value string, first bool) error {
	if first && strings.HasPrefix(value, "~") {
		return errors.New("a home directory (~)")
	}
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '\\':
			i++
		case '*', '?', '[':
			return fmt.Errorf("a glob (%c)", value[i])
		case '{':
			if end := strings.IndexByte(value[i:], '}'); end > 0 {
				if inner := value[i+1 : i+end]; strings.Contains(inner, ",") || strings.Contains(inner, "..") {
					return errors.New("a brace expansion ({...})")
				}
			}
		}
	}
	return nil
}

// expansion names what a shell would expand in place of part.
func expansion(part syntax.WordPart) error {
	switch part.(type) {
	case *syntax.ParamExp:
		return errors.New("a parameter expansion ($)")
	case *syntax.CmdSubst:
		return errors.New("a command substitution ($(...))")
	case *syntax.ArithmExp:
		return errors.New("an arithmetic expansion ($((...)))")
	case *syntax.ProcSubst:
		return errors.New("a process substitution (<(...))")
	case *syntax.ExtGlob:
		return errors.New("an extended glob")
	}
	return fmt.Errorf("%T, which a shell would expand", part)
}
