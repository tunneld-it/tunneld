// Package lifecycle is a run as a microVM provider's lifecycle hooks drive
// it: the hooks call it, the run implements it. A microVM image is built from
// a snapshot of the process, so a run whose hooks are served mints nothing
// until Run.
package lifecycle

import (
	"context"
	"maps"
	"sync"

	v1 "github.com/tunnel-pizza/tunneld/v1"
)

// Lifecycle is the run as a provider's lifecycle hooks drive it: each hook
// calls its method, beside the scripts in hooks.d, and answers once it has
// returned.
type Lifecycle interface {
	// Run starts the run's tunnel: the provider's run hook. env is what the
	// provider handed this microVM for tunneld (its run payload's env), set
	// in the run's environment before the first mint, so the mint is made
	// with it rather than made and thrown away; nil for none.
	Run(ctx context.Context, env map[string]string) error
}

// Option configures a LifecycleImpl at construction.
type Option = v1.Option[*LifecycleImpl]

// LifecycleImpl is the default: Run lets the run's first mint go ahead, and
// the run says when its tunnel is up.
type LifecycleImpl struct {
	started, up       chan struct{}
	startOnce, upOnce sync.Once
	// env is what the first Run was handed, read once started is closed;
	// check is what Run checks it against first.
	env   map[string]string
	check func(map[string]string) error
}

var _ Lifecycle = (*LifecycleImpl)(nil)

// WithCheck sets what the first Run checks its env against: an env it
// refuses is Run's error, and the run is not started.
func WithCheck(check func(map[string]string) error) Option {
	return func(l *LifecycleImpl) { l.check = check }
}

// New returns a LifecycleImpl configured by opts, neither started nor up.
func New(opts ...Option) *LifecycleImpl {
	return v1.Apply(&LifecycleImpl{started: make(chan struct{}), up: make(chan struct{})}, opts...)
}

// Run implements Lifecycle: the first mint may go ahead, once however often
// it is called. It returns once it may, not once the tunnel is up.
func (l *LifecycleImpl) Run(_ context.Context, env map[string]string) error {
	select {
	case <-l.started:
		return nil
	default:
	}
	if l.check != nil {
		if err := l.check(env); err != nil {
			return err
		}
	}
	l.startOnce.Do(func() {
		l.env = maps.Clone(env)
		close(l.started)
	})
	return nil
}

// Env is what the first Run was handed, for the run to set before its first
// mint; nil before Started is closed.
func (l *LifecycleImpl) Env() map[string]string {
	select {
	case <-l.started:
		return l.env
	default:
		return nil
	}
}

// Started is closed once Run has been called.
func (l *LifecycleImpl) Started() <-chan struct{} { return l.started }

// TunnelUp says the run's tunnel is up, its address answering; the first
// time counts.
func (l *LifecycleImpl) TunnelUp() { l.upOnce.Do(func() { close(l.up) }) }
