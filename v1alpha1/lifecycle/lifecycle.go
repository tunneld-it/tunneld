// Package lifecycle is a run as a microVM provider's lifecycle hooks drive
// it: the hooks call it, the run implements it. A microVM image is built from
// a snapshot of the process, so a run whose hooks are served mints nothing
// until Run.
package lifecycle

import (
	"context"
	"sync"

	v1 "github.com/tunnel-pizza/tunneld/v1"
)

// Lifecycle is the run as a provider's lifecycle hooks drive it: each hook
// calls its method, beside the scripts in hooks.d, and answers once it has
// returned.
type Lifecycle interface {
	// Run starts the run's tunnel: the provider's run hook.
	Run(ctx context.Context) error
}

// Option configures a LifecycleImpl at construction.
type Option = v1.Option[*LifecycleImpl]

// LifecycleImpl is the default: Run lets the run's first mint go ahead, and
// the run says when its tunnel is up.
type LifecycleImpl struct {
	started, up       chan struct{}
	startOnce, upOnce sync.Once
}

var _ Lifecycle = (*LifecycleImpl)(nil)

// New returns a LifecycleImpl configured by opts, neither started nor up.
func New(opts ...Option) *LifecycleImpl {
	return v1.Apply(&LifecycleImpl{started: make(chan struct{}), up: make(chan struct{})}, opts...)
}

// Run implements Lifecycle: the first mint may go ahead, once however often
// it is called. It returns once it may, not once the tunnel is up.
func (l *LifecycleImpl) Run(context.Context) error {
	l.startOnce.Do(func() { close(l.started) })
	return nil
}

// Started is closed once Run has been called.
func (l *LifecycleImpl) Started() <-chan struct{} { return l.started }

// TunnelUp says the run's tunnel is up, its address answering; the first
// time counts. up is what a run hook would wait on to answer only once it
// is.
func (l *LifecycleImpl) TunnelUp() { l.upOnce.Do(func() { close(l.up) }) }
