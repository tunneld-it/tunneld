// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package pid

import (
	"fmt"
	"io"
	"os"
	"time"
)

// isInit is whether this process is PID 1, whose exit takes the machine or
// container down with it.
var isInit = func() bool { return os.Getpid() == 1 }

// console is the kernel's console, which PID 1's last line also goes to.
var console = "/dev/console"

// lastWait is how long PID 1 holds its exit after its last line, for whatever
// carries the console and stderr off the machine to read them.
var lastWait = 2 * time.Second

// Ending says a process's last line on stderr, none when line is "". For
// PID 1 it is said on the console as well, when that is another file than
// stderr, and the exit is held lastWait: the kernel ends everything with it,
// and a line still in a pipe is lost.
func Ending(stderr *os.File, line string) {
	if line != "" {
		fmt.Fprintln(stderr, line)
	}
	if !isInit() {
		return
	}
	if line != "" {
		if c, err := os.OpenFile(console, os.O_WRONLY, 0); err == nil {
			ci, cerr := c.Stat()
			si, serr := stderr.Stat()
			if cerr != nil || serr != nil || !os.SameFile(ci, si) {
				_, _ = io.WriteString(c, line+"\n")
			}
			_ = c.Close()
		}
	}
	time.Sleep(lastWait)
}
