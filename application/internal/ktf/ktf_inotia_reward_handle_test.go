package ktf

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
)

// Addresses inside the repaired builder and the helper its strip call names.
const (
	inotiaBuilderBranchNoText   = ImageBase + 0x47120
	inotiaBuilderBranchEmpty    = ImageBase + 0x4712c
	inotiaBuilderTrailingCheck  = ImageBase + 0x4713a
	inotiaBuilderEpilogue       = ImageBase + 0x4714c
	inotiaBuilderStripResume    = inotiaBuilderEpilogue
	inotiaTextTruncateHelper    = ImageBase + 0xd044
	inotiaSyntheticHandleVar    = uint32(0x00300100)
	inotiaSyntheticStackTop     = uint32(0x00302000)
	inotiaSyntheticReturnTrap   = uint32(0x00300000)
	inotiaSyntheticStaleHandle  = uint32(0x00088994)
	inotiaSyntheticMovedHandle  = uint32(0x0008ab94)
	inotiaSyntheticCallerR8     = uint32(0x11111118)
	inotiaSyntheticCallerR10    = uint32(0x1010101a)
	inotiaSyntheticStripIndex   = uint32(33)
	inotiaSyntheticBuilderFrame = inotiaSyntheticStackTop - 36
)

func syntheticInotiaClient() []byte {
	last := inotiaRewardHandlePatches[len(inotiaRewardHandlePatches)-1]
	client := make([]byte, last.offset+len(last.original))
	for _, patch := range inotiaRewardHandlePatches {
		copy(client[patch.offset:], patch.original)
	}
	return client
}

func TestInotiaRewardHandleRequiresAuthenticatedInstructions(t *testing.T) {
	client := syntheticInotiaClient()
	original := bytes.Clone(client)
	unmatched, enabled, err := patchInotiaRewardHandle(client)
	if err != nil || enabled || !bytes.Equal(unmatched, original) {
		t.Fatalf("unmatched client patched: enabled=%t err=%v", enabled, err)
	}
	patched, enabled, err := patchInotiaRewardHandleForDigest(inotiaClientSHA256, client)
	if err != nil || !enabled {
		t.Fatalf("authenticated client not patched: enabled=%t err=%v", enabled, err)
	}
	if !bytes.Equal(client, original) {
		t.Fatal("patch mutated package client bytes")
	}
	for _, patch := range inotiaRewardHandlePatches {
		if !bytes.Equal(patched[patch.offset:patch.offset+len(patch.patched)], patch.patched) {
			t.Fatalf("reward builder at 0x%x not patched", patch.offset)
		}
	}
	again, enabled, err := patchInotiaRewardHandleForDigest(inotiaPatchedClientSHA256, patched)
	if err != nil || !enabled || !bytes.Equal(again, patched) {
		t.Fatalf("patched client not accepted: enabled=%t err=%v", enabled, err)
	}
	for _, patch := range inotiaRewardHandlePatches {
		bad := bytes.Clone(client)
		bad[patch.offset] ^= 1
		before := bytes.Clone(bad)
		if _, _, err := patchInotiaRewardHandleForDigest(inotiaClientSHA256, bad); err == nil {
			t.Fatalf("changed instructions at 0x%x accepted", patch.offset)
		}
		if !bytes.Equal(bad, before) {
			t.Fatal("failed patch mutated client")
		}
		if _, _, err := patchInotiaRewardHandleForDigest(inotiaClientSHA256, client[:patch.offset]); err == nil {
			t.Fatalf("client truncated at 0x%x accepted", patch.offset)
		}
	}
}

// newInotiaBuilderFrame maps the repaired builder at its client address and
// gives it the frame it has at the trailing '&' check: two locals, the saved
// r8/r10 pair, then the caller's r4-r7 and return address. The caller's r4 is
// the address of its reward text handle, which still holds the stale handle.
func newInotiaBuilderFrame(t *testing.T) *interpreter.Backend {
	t.Helper()
	client, enabled, err := patchInotiaRewardHandleForDigest(inotiaClientSHA256, syntheticInotiaClient())
	if err != nil || !enabled {
		t.Fatalf("patch synthetic client: enabled=%t err=%v", enabled, err)
	}
	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	check(t, backend.Map(ImageBase, uint32(len(client)+0x1000), cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
	check(t, backend.WriteMemory(ImageBase, client))
	check(t, backend.WriteMemory(inotiaTextTruncateHelper, []byte{0x00, 0xbe})) // bkpt
	check(t, backend.Map(inotiaSyntheticReturnTrap, inotiaSyntheticStackTop-inotiaSyntheticReturnTrap, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
	check(t, backend.WriteMemory(inotiaSyntheticReturnTrap, []byte{0x00, 0xbe}))
	frame := []uint32{
		0x0000aaaa, 0x0000bbbb, // locals
		inotiaSyntheticCallerR8, inotiaSyntheticCallerR10,
		inotiaSyntheticHandleVar, 0x55555555, 0x66666666, 0x77777777, // caller r4-r7
		inotiaSyntheticReturnTrap | 1,
	}
	encoded := make([]byte, 4*len(frame))
	for index, word := range frame {
		binary.LittleEndian.PutUint32(encoded[4*index:], word)
	}
	check(t, backend.WriteMemory(inotiaSyntheticBuilderFrame, encoded))
	var stale [4]byte
	binary.LittleEndian.PutUint32(stale[:], inotiaSyntheticStaleHandle)
	check(t, backend.WriteMemory(inotiaSyntheticHandleVar, stale[:]))
	for register, value := range map[uint32]uint32{
		cpu.RegisterR4:  inotiaSyntheticStripIndex,
		cpu.RegisterR8:  inotiaSyntheticMovedHandle,
		cpu.RegisterR10: 0x0016883c,
		cpu.RegisterSP:  inotiaSyntheticBuilderFrame,
	} {
		check(t, backend.WriteRegister(register, value))
	}
	return backend
}

func runInotiaBuilder(t *testing.T, backend *interpreter.Backend, pc uint32, wantStop uint32) {
	t.Helper()
	result := backend.Run(context.Background(), pc, cpu.ModeThumb, 64)
	if result.Err != nil || result.Reason != cpu.StopBreakpoint || result.PC != wantStop+2 {
		t.Fatalf("builder from 0x%08x = %+v, want breakpoint at 0x%08x", pc, result, wantStop)
	}
}

// assertInotiaBuilderReturned checks that the builder handed its final handle
// back through the caller's variable and returned with the caller's registers.
func assertInotiaBuilderReturned(t *testing.T, backend *interpreter.Backend, wantHandle uint32) {
	t.Helper()
	var handle [4]byte
	check(t, backend.ReadMemory(inotiaSyntheticHandleVar, handle[:]))
	if got := binary.LittleEndian.Uint32(handle[:]); got != wantHandle {
		t.Fatalf("caller handle = 0x%08x, want 0x%08x", got, wantHandle)
	}
	for register, want := range map[uint32]uint32{
		cpu.RegisterR4:  inotiaSyntheticHandleVar,
		cpu.RegisterR5:  0x55555555,
		cpu.RegisterR6:  0x66666666,
		cpu.RegisterR7:  0x77777777,
		cpu.RegisterR8:  inotiaSyntheticCallerR8,
		cpu.RegisterR10: inotiaSyntheticCallerR10,
		cpu.RegisterSP:  inotiaSyntheticStackTop,
	} {
		got, err := backend.ReadRegister(register)
		check(t, err)
		if got != want {
			t.Fatalf("register %d = 0x%08x, want 0x%08x", register, got, want)
		}
	}
}

func TestInotiaRewardBuilderHandsBackMovedHandle(t *testing.T) {
	t.Run("text without trailing separator", func(t *testing.T) {
		backend := newInotiaBuilderFrame(t)
		check(t, backend.WriteRegister(cpu.RegisterR0, 0x00000130)) // '0' with a stray high byte
		runInotiaBuilder(t, backend, inotiaBuilderTrailingCheck, inotiaSyntheticReturnTrap)
		assertInotiaBuilderReturned(t, backend, inotiaSyntheticMovedHandle)
	})
	t.Run("trailing separator is stripped first", func(t *testing.T) {
		backend := newInotiaBuilderFrame(t)
		check(t, backend.WriteRegister(cpu.RegisterR0, 0xffffff26)) // '&' read sign-extended
		runInotiaBuilder(t, backend, inotiaBuilderTrailingCheck, inotiaTextTruncateHelper)
		for register, want := range map[uint32]uint32{
			cpu.RegisterR0: inotiaSyntheticMovedHandle,
			cpu.RegisterR1: inotiaSyntheticStripIndex,
			cpu.RegisterR2: 0,
			cpu.RegisterLR: inotiaBuilderStripResume | 1,
		} {
			got, err := backend.ReadRegister(register)
			check(t, err)
			if got != want {
				t.Fatalf("strip call register %d = 0x%08x, want 0x%08x", register, got, want)
			}
		}
		check(t, backend.WriteRegister(cpu.RegisterR0, 0xdeadbeef)) // helper result is ignored
		runInotiaBuilder(t, backend, inotiaBuilderStripResume, inotiaSyntheticReturnTrap)
		assertInotiaBuilderReturned(t, backend, inotiaSyntheticMovedHandle)
	})
	for _, exit := range []struct {
		name string
		pc   uint32
	}{
		{"no text exit", inotiaBuilderBranchNoText},
		{"empty text exit", inotiaBuilderBranchEmpty},
	} {
		t.Run(exit.name, func(t *testing.T) {
			backend := newInotiaBuilderFrame(t)
			status, err := backend.ReadRegister(cpu.RegisterCPSR)
			check(t, err)
			const zero, negative, overflow = uint32(1) << 30, uint32(1) << 31, uint32(1) << 28
			// beq and ble both take Z set with N equal to V.
			check(t, backend.WriteRegister(cpu.RegisterCPSR, status&^(negative|overflow)|zero))
			result := backend.Run(context.Background(), exit.pc, cpu.ModeThumb, 1)
			if result.Err != nil {
				t.Fatalf("early exit branch: %+v", result)
			}
			pc, err := backend.ReadRegister(cpu.RegisterPC)
			check(t, err)
			if pc != inotiaBuilderEpilogue {
				t.Fatalf("early exit at 0x%08x branched to 0x%08x, want 0x%08x", exit.pc, pc, inotiaBuilderEpilogue)
			}
			runInotiaBuilder(t, backend, inotiaBuilderEpilogue, inotiaSyntheticReturnTrap)
			assertInotiaBuilderReturned(t, backend, inotiaSyntheticMovedHandle)
		})
	}
}

func TestRestoreInotiaRewardHandleValidatesEverySite(t *testing.T) {
	for _, test := range []struct {
		name    string
		enabled bool
		patched []bool
		corrupt int
	}{
		{"old snapshot", true, []bool{false, false, false}, -1},
		{"current snapshot", true, []bool{true, true, true}, -1},
		{"mixed snapshot", true, []bool{true, false, true}, -1},
		{"other title", false, []bool{false, false, false}, -1},
		{"first site changed", true, []bool{false, false, false}, 0},
		{"second site changed", true, []bool{false, false, false}, 1},
		{"tail changed", true, []bool{false, false, false}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := interpreter.New()
			defer backend.Close()
			client := syntheticInotiaClient()
			for index, patched := range test.patched {
				if patched {
					patch := inotiaRewardHandlePatches[index]
					copy(client[patch.offset:], patch.patched)
				}
			}
			if test.corrupt >= 0 {
				client[inotiaRewardHandlePatches[test.corrupt].offset] ^= 1
			}
			check(t, backend.Map(ImageBase, uint32(len(client)), cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
			check(t, backend.WriteMemory(ImageBase, client))
			runtime := &Runtime{CPU: backend, inotiaRewardHandle: test.enabled}
			err := runtime.RestoreKnownClientPatches()
			if (err != nil) != (test.corrupt >= 0) {
				t.Fatalf("restore error=%v", err)
			}
			got := make([]byte, len(client))
			check(t, backend.ReadMemory(ImageBase, got))
			if !test.enabled || test.corrupt >= 0 {
				if !bytes.Equal(got, client) {
					t.Fatal("disabled or rejected restore mutated instructions")
				}
				return
			}
			for _, patch := range inotiaRewardHandlePatches {
				if !bytes.Equal(got[patch.offset:patch.offset+len(patch.patched)], patch.patched) {
					t.Fatalf("snapshot reward builder at 0x%x not upgraded", patch.offset)
				}
			}
			check(t, runtime.RestoreKnownClientPatches())
		})
	}
}
