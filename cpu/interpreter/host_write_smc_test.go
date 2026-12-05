package interpreter

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// A host write over code that has already been translated must be what runs
// next. On a bus-attached machine the direct-memory fast path stored the
// bytes without telling the translation cache (issue #675).
func TestHostWriteOverTranslatedCodeOnABusIsExecuted(t *testing.T) {
	for _, tier := range []struct {
		name string
		make func() *Backend
	}{{"interpreter", New}, {"jit", NewJIT}} {
		t.Run(tier.name, func(t *testing.T) {
			bus := &directTestSystemBus{data: make([]byte, 0x2000), base: 0x1000}
			binary.LittleEndian.PutUint32(bus.data[0:], 0xe3a00001) // MOV r0, #1
			binary.LittleEndian.PutUint32(bus.data[4:], 0xeafffffd) // B 0x1000
			backend := tier.make()
			check(t, backend.AttachSystemBus(bus))
			// Long enough for the block to become hot and be translated.
			result := backend.Run(context.Background(), 0x1000, cpu.ModeARM, 4096)
			if result.Err != nil || register(t, backend, cpu.RegisterR0) != 1 {
				t.Fatalf("first run = %+v r0=%d", result, register(t, backend, cpu.RegisterR0))
			}
			var replacement [4]byte
			binary.LittleEndian.PutUint32(replacement[:], 0xe3a00002) // MOV r0, #2
			check(t, backend.WriteMemory(0x1000, replacement[:]))
			result = backend.Run(context.Background(), 0x1000, cpu.ModeARM, 4096)
			if result.Err != nil {
				t.Fatalf("second run = %+v", result)
			}
			if got := register(t, backend, cpu.RegisterR0); got != 2 {
				t.Fatalf("r0 = %d after the host replaced the instruction, want 2", got)
			}
		})
	}
}
