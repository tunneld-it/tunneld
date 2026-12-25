// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package hooks

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	hooksv1 "github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1"
	"github.com/tunneld-it/tunneld/gen/tunneld/hooks/v1/hooksv1connect"
	v1 "github.com/tunneld-it/tunneld/v1"
)

// lockedBuffer is a bytes.Buffer safe to write from several goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// served is a HooksImpl's Handler served on loopback for the test, its
// records in a directory of its own and the stream it logs them to kept, with
// a client over HTTP/2 without TLS and one over HTTP/1.1.
type served struct {
	h      *HooksImpl
	dir    string
	logged *lockedBuffer
	h2     hooksv1connect.HooksServiceClient
	h1     hooksv1connect.HooksServiceClient
}

func serve(t *testing.T, opts ...Option) served {
	t.Helper()
	s := served{dir: t.TempDir(), logged: &lockedBuffer{}}
	s.h = New(append([]Option{WithDir(s.dir), WithRecordsTo(s.logged)}, opts...)...)
	srv := httptest.NewUnstartedServer(s.h.Handler())
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	base := srv.URL + strings.TrimSuffix(v1.ControlPath, "/")
	h2 := new(http.Protocols)
	h2.SetUnencryptedHTTP2(true)
	s.h2 = hooksv1connect.NewHooksServiceClient(&http.Client{Transport: &http.Transport{Protocols: h2}}, base)
	s.h1 = hooksv1connect.NewHooksServiceClient(http.DefaultClient, base)
	return s
}

// TestHandler pins HooksService under the control path, over HTTP/2 and,
// for a unary call, HTTP/1.1.
func TestHandler(t *testing.T) {
	s := serve(t)
	for _, client := range []hooksv1connect.HooksServiceClient{s.h1, s.h2} {
		_, err := client.Output(t.Context(), connect.NewRequest(&hooksv1.OutputRequest{CmdId: strings.Repeat("ab", 16)}))
		if connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("Output of no command = %v, want NotFound: the service answered", err)
		}
	}
}
