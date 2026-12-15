// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package attach

import "testing"

// TestALineTypedBeforeThePrompt pins a line typed into a program started
// marking its commands before it has marked a prompt: a command from the
// start, running until the first D after its first prompt, the first prompt's
// own D ending nothing, with or without a C, as the POSIX shells mark none.
// The next run starts unknown again.
func TestALineTypedBeforeThePrompt(t *testing.T) {
	for name, marks := range map[string][]string{
		"bash, zsh, fish": {"D;0", "A", "C", "D;7", "A"},
		"sh, dash, ksh":   {"D;0", "A", "D;7", "A"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOutput(outputSize)
			early := o.typed(o.offset(), true)
			if c, ok := o.command(early); !ok || c.Running == nil || !*c.Running {
				t.Fatalf("command(%s) typed before the prompt = %+v, %v; want running", early, c, ok)
			}
			if busy, ok := o.running(); !ok || busy.CommandCursor != early {
				t.Errorf("running() before the prompt = %+v, %v; want the line typed", busy, ok)
			}
			for i, m := range marks {
				o.osc133([]byte(m))
				if c, _ := o.command(early); i < 2 && c.Ended() {
					t.Fatalf("command(%s) ended at the first prompt's %s, want it still running", early, m)
				}
			}
			if c, _ := o.command(early); !c.Ended() || *c.ExitCode != 7 {
				t.Errorf("command(%s) after D;7 = %+v, want ended 7", early, c)
			}
			o.reset()
			if _, ok := o.command(o.typed(o.offset(), false)); ok {
				t.Error("a line typed into the next run, before its prompt, is known without its program marking")
			}
		})
	}
}

// TestCommandMarks pins what the shell's marks (OSC 133) and Run's typing
// add up to: a D before any prompt ends nothing; a line typed runs until the
// first D after it, which is how it exited; a line typed, or a C, since the
// last prompt is a command running; a cursor Run did not answer is unknown,
// and so is everything for a shell that has marked no prompt.
func TestCommandMarks(t *testing.T) {
	o := newOutput(outputSize)
	if _, ok := o.command(o.typed(o.offset(), false)); ok {
		t.Fatal("a shell that marked nothing knows a command")
	}
	if _, busy := o.running(); busy {
		t.Fatal("a shell that marked nothing is running a command")
	}

	o.osc133([]byte("D;0"))
	o.osc133([]byte("A"))
	if _, busy := o.running(); busy {
		t.Fatal("at a prompt, running")
	}

	first := o.typed(o.offset(), false)
	c, ok := o.command(first)
	if !ok || c.Running == nil || !*c.Running || c.ExitCode != nil || c.CommandCursor != first {
		t.Fatalf("command(%s) just typed = %+v, %v; want running, no exit code", first, c, ok)
	}
	if busy, ok := o.running(); !ok || busy.CommandCursor != first {
		t.Errorf("running() after a line typed = %+v, %v; want it, at its cursor", busy, ok)
	}

	o.osc133([]byte("C"))
	if busy, ok := o.running(); !ok || busy.CommandCursor != first {
		t.Errorf("running() once it started = %+v, %v; want the line typed", busy, ok)
	}
	o.osc133([]byte("D;7"))
	o.osc133([]byte("A"))
	if c, _ := o.command(first); !c.Ended() || *c.ExitCode != 7 {
		t.Errorf("command(%s) after D;7 = %+v, want ended 7", first, c)
	}
	if _, busy := o.running(); busy {
		t.Error("back at a prompt, running")
	}

	_, _ = o.Write([]byte("its output\r\n"))
	o.osc133([]byte("C"))
	if busy, ok := o.running(); !ok || busy.CommandCursor == first {
		t.Errorf("running() for a command a person started = %+v, %v; want one, at its own cursor", busy, ok)
	}
	o.osc133([]byte("D;0"))

	if _, ok := o.command("not one Run answered"); ok {
		t.Error("a cursor Run did not answer is known")
	}

	o.reset()
	if _, ok := o.command(first); ok {
		t.Error("after the program started again, before its prompt, a command is known")
	}
	kept := len(o.marks)
	o.osc133([]byte("D;9"))
	if len(o.marks) != kept {
		t.Error("the restarted shell's first D, before its prompt, was kept")
	}
}

// TestALatePromptEndsNothing pins a prompt mark that lands after the next
// line is typed: the scanner hands D and the A behind it over one at a time,
// and D wakes whoever waits on the command, who may type the next line before
// A is handed over. That A ends nothing: the line typed still runs, at its
// cursor, until a D after it, a C after it included.
func TestALatePromptEndsNothing(t *testing.T) {
	o := newOutput(outputSize)
	o.osc133([]byte("D;0"))
	o.osc133([]byte("A"))
	first := o.typed(o.offset(), false)
	_, _ = o.Write([]byte("its output\r\n"))
	o.osc133([]byte("D;7"))

	next := o.typed(o.offset(), false)
	o.osc133([]byte("A"))
	if busy, ok := o.running(); !ok || busy.CommandCursor != next {
		t.Fatalf("running() with the last prompt's A after the line typed = %+v, %v; want %s running", busy, ok, next)
	}
	_, _ = o.Write([]byte("sleep 2\r\n"))
	o.osc133([]byte("C"))
	if busy, ok := o.running(); !ok || busy.CommandCursor != next {
		t.Errorf("running() once it started = %+v, %v; want %s", busy, ok, next)
	}
	if c, _ := o.command(first); !c.Ended() || *c.ExitCode != 7 {
		t.Errorf("command(%s) = %+v, want ended 7", first, c)
	}
	o.osc133([]byte("D;0"))
	o.osc133([]byte("A"))
	if _, busy := o.running(); busy {
		t.Error("back at a prompt, running")
	}
}

// TestARestartEndsWhatRan pins the program starting again: a line typed
// before it that never ended (exec, a shell that went away) is gone with it,
// so the new shell's first prompt is not busy with it, and its cursor is
// unknown.
func TestARestartEndsWhatRan(t *testing.T) {
	o := newOutput(outputSize)
	o.osc133([]byte("D;0"))
	o.osc133([]byte("A"))
	stale := o.typed(o.offset(), false)
	_, _ = o.Write([]byte("exec bash\r\n"))

	o.reset()
	o.osc133([]byte("D;0"))
	o.osc133([]byte("A"))
	if busy, ok := o.running(); ok {
		t.Errorf("running() at the restarted shell's first prompt = %+v, want nothing", busy)
	}
	if c, ok := o.command(stale); ok {
		t.Errorf("command(%s) from before the restart = %+v, want unknown", stale, c)
	}
}

// TestMarksAreBounded pins how many marks a log keeps.
func TestMarksAreBounded(t *testing.T) {
	o := newOutput(outputSize)
	o.osc133([]byte("A"))
	for range 2 * maxMarks {
		o.osc133([]byte("C"))
	}
	if len(o.marks) != maxMarks {
		t.Errorf("kept %d marks, want %d", len(o.marks), maxMarks)
	}
}
