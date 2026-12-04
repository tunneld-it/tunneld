package lifecycle

import "testing"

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
		if err := l.Run(t.Context()); err != nil {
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
