//go:build (windows && amd64) || ((android || linux) && arm64) || (darwin && arm64 && cgo)

package interpreter

import "testing"

// The native translator leaves out the same flag writes the Go one does, so it
// owes the same proof: every exit shows the flags of the last retired
// instruction.
func TestNativeThumbDeadFlagsMatchPreciseAtEveryExit(t *testing.T) {
	testThumbDeadFlagsMatchPrecise(t, NewNativeJIT())
}

// A commit is left out only when a later instruction of the same run
// overwrites it before a load could stop the run.
func TestNativeThumbDropsOnlyUnobservableFlagCommits(t *testing.T) {
	size := func(program ...uint16) int {
		t.Helper()
		b := NewNativeJIT()
		t.Cleanup(func() { _ = b.Close() })
		mapCodeAndStack(t, b)
		check(t, b.WriteMemory(0x1000, thumbTestCode(program...)))
		plain := b.emitNativeBody(0x1000, nil)
		if !markDeadThumbFlags(plain.trace) {
			return 0
		}
		return len(plain.body.code()) - len(b.emitNativeBody(0x1000, plain.trace).body.code())
	}
	const add, load, bkpt = 0x3001, 0x6838, 0xbe00 // ADDS r0,#1; LDR r0,[r7]
	if saved := size(add, bkpt); saved != 0 {
		t.Fatalf("the last flags before an exit were dropped: %d bytes", saved)
	}
	if saved := size(add, load, add, bkpt); saved != 0 {
		t.Fatalf("flags a faulting load can show were dropped: %d bytes", saved)
	}
	one := size(add, add, bkpt)
	if one <= 0 {
		t.Fatal("overwritten flags were committed")
	}
	if three := size(add, add, add, add, bkpt); three != 3*one {
		t.Fatalf("three overwritten commits saved %d bytes, want %d", three, 3*one)
	}
}
