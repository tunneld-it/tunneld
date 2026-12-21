// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package unshare is the unshare tool: something share shared, taken off the
// running tunnel.
package unshare

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/tunneld-it/tunneld/v1"
	v1types "github.com/tunneld-it/tunneld/v1/types"
	"github.com/tunneld-it/tunneld/v1alpha1/auth"
	mcperrors "github.com/tunneld-it/tunneld/v1alpha1/mcp/errors"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/errors/refusals"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/types"
	"go.opentelemetry.io/otel/attribute"
)

// Tool is unshare.
var Tool = tool.New(sdk.Tool{
	Name:        "unshare",
	Title:       "Unshare",
	Description: "Stops sharing something share shared, by its id. A program is ended. Answers what was unshared.",
	// Ends a program share started, and takes its address away.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
}, run(), tool.Attributes[In, types.Shared]{Args: In.attributes, Result: types.Shared.Attributes})

// In is what unshare takes.
type In struct {
	ID string `json:"id" jsonschema:"its id, as share or shared answered it, or its address"`
}

// run takes the origin off the run, then ends what served it, so no request
// reaches a server already closing.
func run() tool.RunFunc[In, types.Shared] {
	return func(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, types.Shared, error) {
		start := time.Now()
		if err := c.ChangesOrigins(ctx, req, "unshare", start); err != nil {
			return mcperrors.ErrShare(err)
		}
		refuse := func(err error) (*sdk.CallToolResult, types.Shared, error) {
			c.Logged(ctx, "unshare", "refused", start)
			return mcperrors.ErrShare(err)
		}
		if c.Origins == nil {
			return refuse(refusals.Fixed("unshare"))
		}
		origin, err := find(c.Origins, strings.TrimSpace(in.ID))
		if err != nil {
			return refuse(refusals.Unlisted(in.ID, err))
		}
		if !origin.Added {
			return refuse(refusals.NotShared(origin))
		}
		if origin.Scheme != v1.HttpScheme && !tool.Stdio(req) {
			if _, byToken := auth.AccessOf(ctx); byToken {
				return refuse(refusals.PortsOnly("unshare", origin))
			}
		}
		// Its address before it leaves the run, which names it by its ?<id>.
		address := c.Address(origin)
		removed, err := c.Origins.Remove(origin.ID())
		if err != nil {
			return refuse(refusals.Unlisted(in.ID, err))
		}
		if c.Attached != nil {
			tool.Event(ctx, "Ending what it served")
			if err := c.Attached.Remove(removed); err != nil {
				c.Log.Warn("unshare: closing what served it", "origin", removed.ID(), "err", err)
			}
		}
		out := types.Shared{Machine: c.Changed(), Sessions: []v1types.Session{{Origin: removed, ID: removed.ID(), Address: address}}}
		c.Logged(ctx, "unshare", "ok", start)
		return nil, out, nil
	}
}

// find is the origin id names: its ID, or an address on the tunnel that
// reaches it by one.
func find(list v1.Origins, id string) (v1.Origin, error) {
	if id == "" {
		return v1.Origin{}, errors.New("give the id share or shared answered")
	}
	if strings.HasPrefix(id, "https://") || strings.HasPrefix(id, "http://") {
		return list.From(id)
	}
	for _, o := range list.All() {
		if o.ID() == id {
			return o, nil
		}
	}
	return v1.Origin{}, fmt.Errorf("%w: %q names nothing this tunnel shares", v1.ErrInvalidOrigin, id)
}

// attributes is what an unshare span says of in: nothing, its id answering
// for it.
func (in In) attributes() []attribute.KeyValue { return nil }
