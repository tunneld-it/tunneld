// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package cloudflared

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/cloudflare/cloudflared/client"
	"github.com/cloudflare/cloudflared/connection"
	"github.com/cloudflare/cloudflared/features"
	"github.com/cloudflare/cloudflared/ingress"
	"github.com/cloudflare/cloudflared/ingress/origins"
	"github.com/cloudflare/cloudflared/orchestration"
	"github.com/cloudflare/cloudflared/signal"
	"github.com/cloudflare/cloudflared/supervisor"
	"github.com/coder/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
)

// NewSupervisor is cloudflared's supervisor on the provider's answer, answered once a connection is registered. It runs
// until it's stopped (Stop, or ctx ending) or it ends; its relay with it. log is cloudflared's log, the supervisor's and
// the orchestrator's.
//
// cloudflared always speaks TLS to its edge, and a Worker takes only WebSockets, so the supervisor dials a loopback
// forwarder as its edge instead. Its TLS ends there, under a certificate for the server name the answer names, and
// each connection's HTTP/2 goes on, cleartext, inside a WebSocket to the answer's relay with the headers every request carries:
// pinged and given up as it says. The relay's runtime
// answers the pings itself, so they keep the connection without waking it.
func NewSupervisor(ctx context.Context, tunnel *Tunnel, log *zerolog.Logger) (_ *Supervisor, err error) {
	// Stop, or ctx ending, is a graceful shutdown: cloudflared unregisters each connection through the relay, then
	// closes it, so everything below runs on a context of its own, ended once the supervisor has, or after the answer's
	// GracePeriod, and at once if this returns an error.
	gracefulShutdown := make(chan struct{})
	running, cancel := context.WithCancel(context.WithoutCancel(ctx))
	shutDown := sync.OnceFunc(func() {
		close(gracefulShutdown)
		time.AfterFunc(tunnel.Supervisor.Config.GracePeriod, cancel)
	})
	context.AfterFunc(ctx, shutDown)
	ctx = running
	defer func() {
		if err != nil {
			cancel()
		}
	}()

	// A self-signed certificate for the edge's server name: the forwarder presents it, and the supervisor trusts it and
	// nothing else. It never leaves loopback.
	edgeTLS := tunnel.Supervisor.TLS
	privateKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	certificateTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		DNSNames:              []string{edgeTLS.ServerName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(1, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	certificateDER, _ := x509.CreateCertificate(rand.Reader, certificateTemplate, certificateTemplate, &privateKey.PublicKey, privateKey)
	certificate, _ := x509.ParseCertificate(certificateDER)
	rootCAs := x509.NewCertPool()
	rootCAs.AddCert(certificate)

	// The forwarder, ending the supervisor's TLS, until the supervisor's context ends.
	tcpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	forwarder := tls.NewListener(tcpListener, &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{certificateDER}, PrivateKey: privateKey, Leaf: certificate}},
	})
	go func() {
		<-ctx.Done()
		forwarder.Close()
	}()

	// Each connection, on through its own WebSocket to the relay, with the headers every request carries.
	go func() {
		for {
			supervisorConn, err := forwarder.Accept()
			if err != nil {
				return
			}
			go func() {
				// The connection's own context: it ends when either side does, or the supervisor, and closes both.
				connCtx, cancelConn := context.WithCancel(ctx)
				defer cancelConn()
				defer supervisorConn.Close()
				relayWebSocket, response, err := websocket.Dial(connCtx, tunnel.Supervisor.Relay.URL, &websocket.DialOptions{HTTPHeader: tunnel.Headers()})
				// No such tunnel: it was deleted, so the supervisor shuts down, as Stop does, instead of dialing again.
				if response != nil && response.StatusCode == http.StatusNotFound {
					log.Info().Msg("relay: the tunnel is gone")
					shutDown()
					return
				}
				if err != nil {
					log.Warn().Err(err).Msg("relay")
					return
				}
				defer relayWebSocket.CloseNow()

				// A ping every PingInterval, until one isn't answered within PingTimeout: then the connection ends, and the
				// supervisor dials it again.
				if tunnel.Supervisor.Relay.PingInterval > 0 {
					go func() {
						ticker := time.NewTicker(tunnel.Supervisor.Relay.PingInterval)
						defer ticker.Stop()
						for {
							select {
							case <-connCtx.Done():
								return
							case <-ticker.C:
							}
							pingCtx, cancelPing := context.WithTimeout(connCtx, tunnel.Supervisor.Relay.PingTimeout)
							err := relayWebSocket.Ping(pingCtx)
							cancelPing()
							if err != nil {
								cancelConn()
								return
							}
						}
					}()
				}

				relayConn := websocket.NetConn(connCtx, relayWebSocket, websocket.MessageBinary)
				go func() { _, _ = io.Copy(relayConn, supervisorConn); cancelConn() }()
				go func() { _, _ = io.Copy(supervisorConn, relayConn); cancelConn() }()
				<-connCtx.Done()
			}()
		}
	}()

	// Each of the supervisor's connections, one for each relay address the answer named, to the forwarder.
	for i := range tunnel.Supervisor.Config.EdgeAddrs {
		tunnel.Supervisor.Config.EdgeAddrs[i] = forwarder.Addr().String()
	}

	// The supervisor's runtime parts.
	tunnel.Supervisor.Config.Log = log
	tunnel.Supervisor.Config.Observer = connection.NewObserver(log)
	tunnel.Supervisor.Config.CloseConnOnce = &sync.Once{}
	// cloudflared's own feature selector: its defaults, and Cloudflare's remote ones where its DNS lookup answers.
	featureSelector, _ := features.NewFeatureSelector(ctx, tunnel.Supervisor.Config.NamedTunnel.Credentials.AccountTag, nil, tunnel.Supervisor.Config.NeedPQ, log)
	tunnel.Supervisor.Config.ClientConfig, _ = client.NewConfig(tunnel.Supervisor.Client.Version, tunnel.Supervisor.Client.Arch, featureSelector)
	if tunnel.Supervisor.Config.ProtocolSelector, err = connection.NewProtocolSelector(tunnel.Supervisor.Protocol, log); err != nil {
		return nil, err
	}
	// The forwarder's certificate trusted for the answer's protocol, the one its selector picks.
	tunnel.Supervisor.Config.EdgeTLSConfigs = map[connection.Protocol]*tls.Config{
		tunnel.Supervisor.Config.ProtocolSelector.Current(): {
			ServerName: edgeTLS.ServerName,
			NextProtos: edgeTLS.NextProtos,
			RootCAs:    rootCAs,
		},
	}
	tunnel.Supervisor.Config.OriginDialerService = ingress.NewOriginDialer(ingress.OriginConfig{
		DefaultDialer: ingress.NewDialer(tunnel.Orchestrator.Config.WarpRouting),
	}, log)
	tunnel.Supervisor.Config.OriginDNSService = origins.NewStaticDNSResolverService(tunnel.Supervisor.Resolvers, origins.NewDNSDialer(), log, origins.NewMetrics(prometheus.NewRegistry()))

	// The orchestrator, serving the answer's configuration.
	orchestrator, err := orchestration.NewOrchestrator(ctx, &orchestration.Config{
		Ingress:             &tunnel.Orchestrator.Config.Ingress,
		WarpRouting:         tunnel.Orchestrator.Config.WarpRouting,
		OriginDialerService: tunnel.Supervisor.Config.OriginDialerService,
	}, tunnel.Orchestrator.Tags, tunnel.Orchestrator.InternalRules, log)
	if err != nil {
		return nil, err
	}

	// The supervisor, run through the relay until a connection is registered; its context ending when it does. Built
	// with prometheus.DefaultRegisterer a noop (under promMu): it registers its collectors there as it's built, which
	// a second supervisor in the process would collide with, and which would land in the host program's metrics.
	tunnelSupervisor, err := func() (*supervisor.Supervisor, error) {
		promMu.Lock()
		defer promMu.Unlock()
		registerer := prometheus.DefaultRegisterer
		prometheus.DefaultRegisterer = noop()
		defer func() { prometheus.DefaultRegisterer = registerer }()
		return supervisor.NewSupervisor(&tunnel.Supervisor.Config, orchestrator, gracefulShutdown)
	}()
	if err != nil {
		return nil, err
	}
	connected := make(chan struct{})
	started := &Supervisor{shutDown: shutDown, done: make(chan struct{})}
	go func() {
		started.err = tunnelSupervisor.Run(ctx, signal.New(connected))
		cancel()
		close(started.done)
	}()
	select {
	case <-connected:
		return started, nil
	case <-started.done:
		// Its first connection's retries, the answer's Retries, used up.
		return nil, fmt.Errorf("the supervisor ended before it connected: %w", started.err)
	}
}

// A running supervisor, which Stop shuts down, and Done says has ended.
type Supervisor struct {
	shutDown func()
	// Closed once Run has returned, with its error in err.
	done chan struct{}
	err  error
}

// Done is closed once the supervisor has ended: by Stop, by its context ending, or on its own when its relay is told
// the tunnel is gone (DELETE). Stop then answers at once.
func (s *Supervisor) Done() <-chan struct{} {
	return s.done
}

// Stop shuts the supervisor down gracefully, each connection unregistered through the relay before it closes, and
// answers once it has, with its error: nil for a clean end.
func (s *Supervisor) Stop() error {
	s.shutDown()
	<-s.done
	return s.err
}

// promMu serializes the prometheus.DefaultRegisterer swap in NewSupervisor.
var promMu sync.Mutex

// noopImpl is a prometheus.Registerer that registers nothing.
type noopImpl struct {
	prometheus.Registerer
}

var _ prometheus.Registerer = (*noopImpl)(nil)

func noop() *noopImpl {
	return &noopImpl{}
}

func (n *noopImpl) Register(prometheus.Collector) error  { return nil }
func (n *noopImpl) MustRegister(...prometheus.Collector) {}
func (n *noopImpl) Unregister(prometheus.Collector) bool { return true }
