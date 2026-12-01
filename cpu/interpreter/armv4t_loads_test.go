package interpreter

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

func TestLoadPCInterworking(t *testing.T) {
	for _, tc := range []struct {
		name         string
		inst         uint32
		mode         cpu.Mode
		value        uint32
		source       uint32
		arm7PC, v5PC uint32
		v5Mode       cpu.Mode
	}{
		{"thumb-pop", 0xbd00, cpu.ModeThumb, 0x1042, 0x2000, 0x1042, 0x1040, cpu.ModeARM},
		{"arm-ldr", 0xe590f000, cpu.ModeARM, 0x1043, 0x2000, 0x1040, 0x1042, cpu.ModeThumb},
		{"arm-ldm", 0xe8908000, cpu.ModeARM, 0x1043, 0x2000, 0x1040, 0x1042, cpu.ModeThumb},
	} {
		for _, arm7 := range []bool{false, true} {
			name := tc.name + "-v5"
			factory := New
			wantPC, wantMode := tc.v5PC, tc.v5Mode
			if arm7 {
				name = tc.name + "-v4t"
				factory = NewWithARMv4TLoads
				wantPC, wantMode = tc.arm7PC, tc.mode
			}
			t.Run(name, func(t *testing.T) {
				b := factory()
				defer b.Close()
				mapCodeAndStack(t, b)
				var word [4]byte
				binary.LittleEndian.PutUint32(word[:], tc.inst)
				check(t, b.WriteMemory(0x1000, word[:]))
				binary.LittleEndian.PutUint32(word[:], tc.value)
				check(t, b.WriteMemory(tc.source, word[:]))
				check(t, b.WriteRegister(cpu.RegisterR0, tc.source))
				check(t, b.WriteRegister(cpu.RegisterSP, tc.source))
				result := b.Run(context.Background(), 0x1000, tc.mode, 1)
				if result.Err != nil || result.Instructions != 1 || result.PC != wantPC || b.mode != wantMode {
					t.Fatalf("result %+v mode %v, want PC %#x mode %v", result, b.mode, wantPC, wantMode)
				}
			})
		}
	}
}
