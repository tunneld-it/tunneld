package hooks

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunnel-pizza/tunneld/gen/tunneld/hooks/v1"
)

// Exec is not offered on Windows: the hooks are a Linux microVM's.
func (h *HooksImpl) Exec(context.Context, *connect.BidiStream[hooksv1.ExecRequest, hooksv1.ExecResponse]) error {
	return connect.NewError(connect.CodeUnimplemented, errors.New("exec is not offered on Windows"))
}

// Run is not offered on Windows, as Exec is not.
func (h *HooksImpl) Run(context.Context, *connect.Request[hooksv1.RunRequest], *connect.ServerStream[hooksv1.ExecResponse]) error {
	return connect.NewError(connect.CodeUnimplemented, errors.New("run is not offered on Windows"))
}
