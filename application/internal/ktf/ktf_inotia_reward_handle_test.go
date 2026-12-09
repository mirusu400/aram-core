package ktf

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
)

// Addresses inside the repaired builder of the reference layout and the
// helper its strip call names.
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

// inotiaLayout places a synthetic builder, the helper its strip call names
// and its caller's bl at client offsets.
type inotiaLayout struct {
	builder, helper, caller, size int
}

var (
	inotiaReferenceLayout = inotiaLayout{builder: 0x47090, helper: 0xd044, caller: 0x474cc, size: 0x47600}
	inotiaRelocatedLayout = inotiaLayout{builder: 0x2000, helper: 0x1000, caller: 0x3000, size: 0x4000}
)

// Offsets inside the synthetic builder of parts a rebuild may change.
const (
	inotiaSyntheticConstant    = 0x20 // movs r3, #1
	inotiaSyntheticLiteralLoad = 0x24 // ldr r2, [pc, #16]
	inotiaSyntheticCall        = 0x28 // bl helper
	inotiaSyntheticRegister    = 0x40 // mov r8, r8
)

// syntheticInotiaClient lays out a builder holding the instructions the repair
// rewrites, called the way the title calls it, and returns the builder's shape.
func syntheticInotiaClient(t testing.TB, layout inotiaLayout) ([]byte, string) {
	t.Helper()
	client := make([]byte, layout.size)
	for at := layout.builder; at < layout.builder+inotiaRewardBuilderSize; at += 2 {
		binary.LittleEndian.PutUint16(client[at:], 0x46c0) // mov r8, r8
	}
	binary.LittleEndian.PutUint16(client[layout.builder+inotiaSyntheticConstant:], 0x2301)
	binary.LittleEndian.PutUint16(client[layout.builder+inotiaSyntheticLiteralLoad:], 0x4a04)
	call := layout.builder + inotiaSyntheticCall
	if !encodeThumbCall(client, call, layout.helper-call) {
		t.Fatal("encode builder call")
	}
	for _, site := range inotiaRewardHandleSites {
		copy(client[layout.builder+site.offset:], site.original)
	}
	strip := layout.builder + inotiaRewardTrailingCheck + inotiaRewardStripCall
	if !encodeThumbCall(client, strip, layout.helper-strip) {
		t.Fatal("encode strip call")
	}
	copy(client[layout.caller-4:], []byte{0x21, 0x68, 0x30, 0x1c}) // ldr r1, [r4]; adds r0, r6, #0
	if !encodeThumbCall(client, layout.caller, layout.builder-layout.caller) {
		t.Fatal("encode caller")
	}
	return client, thumbShapeDigest(client[layout.builder : layout.builder+inotiaRewardBuilderSize])
}

func TestInotiaRewardHandleFindsBuilderByShape(t *testing.T) {
	for _, test := range []struct {
		name   string
		layout inotiaLayout
		edit   func([]byte, inotiaLayout)
	}{
		{"reference layout", inotiaReferenceLayout, nil},
		{"relocated builder", inotiaRelocatedLayout, nil},
		{"rebuilt constants and calls", inotiaRelocatedLayout, func(client []byte, layout inotiaLayout) {
			client[layout.builder+inotiaSyntheticConstant] = 0x07
			client[layout.builder+inotiaSyntheticLiteralLoad] = 0x09
			call := layout.builder + inotiaSyntheticCall
			if !encodeThumbCall(client, call, 0x10) {
				t.Fatal("move builder call")
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, shape := syntheticInotiaClient(t, test.layout)
			if test.edit != nil {
				test.edit(client, test.layout)
			}
			original := bytes.Clone(client)
			patched, edits := patchInotiaRewardHandleForShape(shape, client)
			if !bytes.Equal(client, original) {
				t.Fatal("patch mutated package client bytes")
			}
			if len(edits) != len(inotiaRewardHandleSites) {
				t.Fatalf("edits = %d, want %d", len(edits), len(inotiaRewardHandleSites))
			}
			repairedCall := inotiaRewardRepairedStripBL
			for index, site := range inotiaRewardHandleSites {
				at := test.layout.builder + site.offset
				edit := edits[index]
				if edit.offset != at || !bytes.Equal(edit.original, original[at:at+len(site.original)]) ||
					!bytes.Equal(patched[at:at+len(site.patched)], edit.patched) {
					t.Fatalf("site 0x%x: edit %+v does not describe the patched client", site.offset, edit)
				}
				want := bytes.Clone(site.patched)
				if site.offset == inotiaRewardTrailingCheck && test.layout != inotiaReferenceLayout {
					copy(want[repairedCall:repairedCall+4], edit.patched[repairedCall:repairedCall+4])
				}
				if !bytes.Equal(edit.patched, want) {
					t.Fatalf("site 0x%x patched to % x, want % x", site.offset, edit.patched, want)
				}
			}
			call := test.layout.builder + inotiaRewardTrailingCheck + repairedCall
			target, ok := thumbCallTarget(patched, call)
			if !ok || call+target != test.layout.helper {
				t.Fatalf("repaired strip call targets 0x%x, want 0x%x", call+target, test.layout.helper)
			}
			for at := range patched {
				if patched[at] != original[at] && (at < test.layout.builder || at >= test.layout.builder+inotiaRewardBuilderSize) {
					t.Fatalf("patch changed client offset 0x%x outside the builder", at)
				}
			}
		})
	}
}

func TestInotiaRewardHandleLeavesOtherBuildersAlone(t *testing.T) {
	layout := inotiaRelocatedLayout
	builder := layout.builder
	for _, test := range []struct {
		name string
		edit func([]byte) []byte
	}{
		{"other register use", func(client []byte) []byte {
			client[builder+inotiaSyntheticRegister] = 0xc9 // mov r9, r9
			return client
		}},
		{"other trailing character", func(client []byte) []byte {
			client[builder+inotiaRewardTrailingCheck] = 0x99 // movs r2, #0x99
			return client
		}},
		{"other strip argument", func(client []byte) []byte {
			client[builder+inotiaRewardTrailingCheck+0x18] = 0x01 // movs r2, #1
			return client
		}},
		{"strip call cleared", func(client []byte) []byte {
			copy(client[builder+inotiaRewardTrailingCheck+inotiaRewardStripCall:], []byte{0xc0, 0x46, 0xc0, 0x46})
			return client
		}},
		{"caller passes another variable", func(client []byte) []byte {
			client[layout.caller-4] = 0x29 // ldr r1, [r5]
			return client
		}},
		{"caller replaces r4", func(client []byte) []byte {
			client[layout.caller-2] = 0x34 // adds r4, r6, #0
			return client
		}},
		{"no caller", func(client []byte) []byte {
			copy(client[layout.caller:], []byte{0xc0, 0x46, 0xc0, 0x46})
			return client
		}},
		{"address taken", func(client []byte) []byte {
			binary.LittleEndian.PutUint32(client[layout.size-8:], ImageBase+uint32(builder)|1)
			return client
		}},
		{"two builders", func(client []byte) []byte {
			copy(client[0x3800:], client[builder:builder+inotiaRewardBuilderSize])
			copy(client[0x3c00-4:], client[layout.caller-4:layout.caller])
			if !encodeThumbCall(client, 0x3c00, 0x3800-0x3c00) {
				t.Fatal("encode second caller")
			}
			return client
		}},
		{"truncated builder", func(client []byte) []byte {
			return client[:builder+inotiaRewardBuilderSize-2]
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, shape := syntheticInotiaClient(t, layout)
			client = test.edit(client)
			before := bytes.Clone(client)
			patched, edits := patchInotiaRewardHandleForShape(shape, client)
			if edits != nil || !bytes.Equal(patched, before) || !bytes.Equal(client, before) {
				t.Fatalf("builder repaired: %d edits", len(edits))
			}
		})
	}
	client, _ := syntheticInotiaClient(t, layout)
	if patched, edits := patchInotiaRewardHandle(client); edits != nil || !bytes.Equal(patched, client) {
		t.Fatal("synthetic builder matched the reference shape")
	}
}

func TestThumbCallEncodingRoundTrips(t *testing.T) {
	// The reference builder's strip call, before and after the repair.
	for _, test := range []struct {
		at    int
		bytes []byte
	}{
		{0x47154, []byte{0xc5, 0xf7, 0x76, 0xff}},
		{0x47148, []byte{0xc5, 0xf7, 0x7c, 0xff}},
	} {
		target, ok := thumbCallTarget(test.bytes, 0)
		if !ok || test.at+target != 0xd044 {
			t.Fatalf("bl at 0x%x targets 0x%x", test.at, test.at+target)
		}
		encoded := make([]byte, 4)
		if !encodeThumbCall(encoded, 0, target) || !bytes.Equal(encoded, test.bytes) {
			t.Fatalf("bl at 0x%x encodes as % x", test.at, encoded)
		}
	}
	for _, target := range []int{4, 4 - 1<<22, 2 + 1<<22} {
		encoded := make([]byte, 4)
		if !encodeThumbCall(encoded, 0, target) {
			t.Fatalf("encode target %d", target)
		}
		if got, ok := thumbCallTarget(encoded, 0); !ok || got != target {
			t.Fatalf("target %d decodes as %d", target, got)
		}
	}
	for _, target := range []int{3, 4 + 1<<22, 2 - 1<<22} {
		if encodeThumbCall(make([]byte, 4), 0, target) {
			t.Fatalf("target %d encoded", target)
		}
	}
}

func inotiaReferenceRepair(t *testing.T) ([]byte, []byte, []inotiaRewardEdit) {
	t.Helper()
	client, shape := syntheticInotiaClient(t, inotiaReferenceLayout)
	patched, edits := patchInotiaRewardHandleForShape(shape, client)
	if edits == nil {
		t.Fatal("reference builder not repaired")
	}
	return client, patched, edits
}

// newInotiaBuilderFrame maps the repaired builder at its client address and
// gives it the frame it has at the trailing '&' check: two locals, the saved
// r8/r10 pair, then the caller's r4-r7 and return address. The caller's r4 is
// the address of its reward text handle, which still holds the stale handle.
func newInotiaBuilderFrame(t *testing.T) *interpreter.Backend {
	t.Helper()
	_, client, _ := inotiaReferenceRepair(t)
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
			client, _, edits := inotiaReferenceRepair(t)
			for index, patched := range test.patched {
				if patched {
					copy(client[edits[index].offset:], edits[index].patched)
				}
			}
			if test.corrupt >= 0 {
				client[edits[test.corrupt].offset] ^= 1
			}
			check(t, backend.Map(ImageBase, uint32(len(client)), cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
			check(t, backend.WriteMemory(ImageBase, client))
			runtime := &Runtime{CPU: backend}
			if test.enabled {
				runtime.inotiaRewardHandle = edits
			}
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
			for _, edit := range edits {
				if !bytes.Equal(got[edit.offset:edit.offset+len(edit.patched)], edit.patched) {
					t.Fatalf("snapshot reward builder at 0x%x not upgraded", edit.offset)
				}
			}
			check(t, runtime.RestoreKnownClientPatches())
		})
	}
}
