// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// The godoc examples for the tunneld builder. `example_test.go` is an
// established Go idiom that renders as documentation on pkg.go.dev, so it
// keeps its name rather than folding into v1alpha1_test.go — the one
// exception, with e2e, to CONTRIBUTING's one-test-file-per-source rule.
package v1alpha1_test

import (
	"fmt"

	"github.com/tunneld-it/tunneld/v1alpha1"
)

// New returns a Builder configured by its options; finalize with Command,
// which yields a *cobra.Command ready to Execute.
func ExampleNew() {
	cmd := v1alpha1.New(v1alpha1.WithOrigin("http://localhost:3000")).Command()

	fmt.Println(cmd.Name())
	// Output: tunneld
}

// Several origins share one public hostname: the first is the default origin
// and each later one answers on a bare ?n parameter. They are the command's
// arguments, so an embedder seeds them and a command line replaces them.
func ExampleNew_multipleOrigins() {
	cmd := v1alpha1.New(
		v1alpha1.WithOrigin("http://localhost:3000", "http://localhost:4000"),
	).Command()

	fmt.Println(cmd.Use)
	// Output: tunneld [flags] [origin ...]
}

// WithName mounts tunneld under another program's verb, so an embedding CLI
// documents it as its own subcommand.
func ExampleNew_embedded() {
	cmd := v1alpha1.New(
		v1alpha1.WithName("expose"),
		v1alpha1.WithOrigin("http://localhost:3000"),
	).Command()

	fmt.Println(cmd.Name())
	// Output: expose
}
