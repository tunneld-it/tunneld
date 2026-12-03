package pid

import "errors"

// Handoff is not offered on Windows, which has no exec to hand a process to.
func Handoff(string, []string, []string, []string) error { return errors.ErrUnsupported }
