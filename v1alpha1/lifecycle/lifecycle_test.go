package lifecycle

import (
	"errors"
	"testing"
)

// TestLifecycleImpl pins the run as its hooks drive it: Run lets the first
// mint go ahead, once however often it is called, and TunnelUp says so once
// however many tunnels come up; neither before.
func TestLifecycleImpl(t *testing.T) {
	l := New()
	for name, ch := range map[string]<-chan struct{}{"Started": l.Started(), "up": l.up} {
		select {
		case <-ch:
			t.Errorf("%s is closed before anything happened", name)
		default:
		}
	}
	for range 2 {
		if err := l.Run(t.Context(), nil); err != nil {
			t.Fatalf("Run = %v", err)
		}
		l.TunnelUp()
	}
	for name, ch := range map[string]<-chan struct{}{"Started": l.Started(), "up": l.up} {
		select {
		case <-ch:
		default:
			t.Errorf("%s is not closed", name)
		}
	}
}

// TestLifecycleImplEnv pins the env Run is handed: nothing before it, the
// first Run's after, a copy of it, and a later Run's never.
func TestLifecycleImplEnv(t *testing.T) {
	l := New()
	if got := l.Env(); got != nil {
		t.Errorf("Env before Run = %v, want nil", got)
	}
	env := map[string]string{"LIBTUNNEL__CLOUDFLARE_RECORD_ID": "abc"}
	_ = l.Run(t.Context(), env)
	env["LIBTUNNEL__CLOUDFLARE_RECORD_ID"] = "changed"
	_ = l.Run(t.Context(), map[string]string{"SECOND": "x"})
	if got := l.Env(); len(got) != 1 || got["LIBTUNNEL__CLOUDFLARE_RECORD_ID"] != "abc" {
		t.Errorf("Env = %v, want the first Run's, as it was handed", got)
	}
}

// TestWithCheck pins an env the check refuses: Run's error, and the run not
// started; once started, a later Run's env isn't checked.
func TestWithCheck(t *testing.T) {
	refused := errors.New("no")
	l := New(WithCheck(func(env map[string]string) error {
		if env["BAD"] != "" {
			return refused
		}
		return nil
	}))
	if err := l.Run(t.Context(), map[string]string{"BAD": "1"}); !errors.Is(err, refused) {
		t.Errorf("Run with a refused env = %v, want the check's error", err)
	}
	select {
	case <-l.Started():
		t.Fatal("started on a refused env")
	default:
	}
	if err := l.Run(t.Context(), nil); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if err := l.Run(t.Context(), map[string]string{"BAD": "1"}); err != nil {
		t.Errorf("a later Run = %v, want its env passed over", err)
	}
}
