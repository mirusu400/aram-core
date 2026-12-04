//go:build (windows && amd64) || ((android || linux) && arm64) || (darwin && arm64 && cgo)

package interpreter

import (
	"context"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// Translating a new code page empties the write half of the TLB, so a store to
// a fixed address misses once after each one. Those misses are warm-up - the
// interpreter reinstalls the page and the block runs natively again - and must
// not add up until the store is retired to the interpreter for good, which
// made a title slower the more of its code it had run (issue #668).
func TestNativeFlushedStoreStaysNative(t *testing.T) {
	b := nativeBackend(t)
	mustMap(t, b, 0x1000, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute)
	mustMap(t, b, 0x2000, 0x1000, cpu.PermissionRead|cpu.PermissionWrite)
	// loop: str r0,[r1]; b loop
	check(t, b.WriteMemory(0x1000, []byte{0x08, 0x60, 0xfd, 0xe7}))
	check(t, b.WriteRegister(cpu.RegisterR1, 0x2000))
	for round := 0; round < 4*nativeSlowThreshold; round++ {
		result := b.Run(context.Background(), 0x1000, cpu.ModeThumb, 64)
		if result.Err != nil || result.Reason != cpu.StopBudget {
			t.Fatalf("round %d: run = %+v", round, result)
		}
		b.tlbClearWrite()
	}
	if b.nativeSlowAt(cpu.ModeThumb, 0x1000) {
		t.Fatal("a store that only missed after TLB flushes was retired to the interpreter")
	}
}
