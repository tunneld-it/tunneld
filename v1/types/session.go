// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package types

import "github.com/tunneld-it/tunneld/v1/origin"

// Session is one origin, with the address the other terminal tools take it
// at.
type Session struct {
	origin.Origin
	// ID is Origin.ID, encoded beside the origin's own fields.
	ID      string `json:"id" jsonschema:"the origin's id: a bare ?<id> in a URL picks it"`
	Address string `json:"address,omitempty" jsonschema:"the origin's public address, the url the other terminal tools take: https://<tunnel>/, or https://<tunnel>/?<id> when the run has more than one origin"`
}
