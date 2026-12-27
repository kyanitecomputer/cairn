package ast2500

import (
	"bytes"
	"testing"
)

type lines struct{ got []string }

func (l *lines) Write(p []byte) (int, error) {
	l.got = append(l.got, string(p))
	return len(p), nil
}

func feed(t *Tee, s string) {
	for i := range len(s) {
		t.Put(s[i])
	}
}

func TestTeeWritesWholeLines(t *testing.T) {
	var w lines
	tee := NewTee(&w)
	feed(tee, "fatal error: x\ngoroutine 1")
	if len(w.got) != 1 || w.got[0] != "fatal error: x\n" {
		t.Fatalf("after one line: %q", w.got)
	}
	tee.Flush()
	if len(w.got) != 2 || w.got[1] != "goroutine 1" {
		t.Errorf("after the flush: %q", w.got)
	}
	tee.Flush()
	if len(w.got) != 2 {
		t.Error("an empty flush wrote")
	}
}

func TestTeeSplitsLongLines(t *testing.T) {
	var w lines
	tee := NewTee(&w)
	long := string(bytes.Repeat([]byte("x"), 600))
	feed(tee, long+"\n")
	var all string
	for _, l := range w.got {
		if len(l) > 256 {
			t.Errorf("a write of %d bytes", len(l))
		}
		all += l
	}
	if all != long+"\n" {
		t.Errorf("the output changed: %d bytes", len(all))
	}
}

func TestTeeDoesNotAllocate(t *testing.T) {
	tee := NewTee(&bytes.Buffer{})
	if n := testing.AllocsPerRun(100, func() { feed(tee, "goroutine 1 [running]:\n") }); n != 0 {
		t.Errorf("Put allocates %v times", n)
	}
}
