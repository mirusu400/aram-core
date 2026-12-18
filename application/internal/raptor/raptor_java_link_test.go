package raptor

import (
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// An imported class claims a range of the virtual method table. The flat
// table has to cover that range even when the last entries in it carry no
// name: it was sized from the last named entry instead, and linking then
// indexed past its end (issue #691).
func TestRaptorJavaLinkCoversAnImportRangeEndingInUnnamedMethods(t *testing.T) {
	runtime, java, public := newJavaTestRuntime(t)

	block, err := public.Heap.Allocate(0x800, true)
	check(t, err)
	if block == 0 {
		t.Fatal("allocate link fixture")
	}
	const className = "org/kwis/msf/io/Socket"
	classNameAddress, err := runtime.allocateJavaCString(className)
	check(t, err)

	importedClasses := block
	virtualMethodDescriptors := block + 0x200
	virtualMethodOffsets := block + 0x500
	// The next table bounds the virtual one: three two-byte offsets.
	staticMethodOffsets := block + 0x506

	check(t, public.WriteU32(importedClasses, 1))
	record := importedClasses + 4
	check(t, public.WriteU32(record, classNameAddress))
	// Word +0x0c is the virtual range: three entries beginning at zero.
	check(t, public.WriteU32(record+0x0c, 3<<16))
	// Only the first of the three has a name; the other two stay zero.
	name, err := runtime.allocateJavaCString("close")
	check(t, err)
	descriptor, err := runtime.allocateJavaCString("()V")
	check(t, err)
	check(t, public.WriteU32(virtualMethodDescriptors, name))
	check(t, public.WriteU32(virtualMethodDescriptors+4, descriptor))

	arguments := []uint32{
		importedClasses,
		block + 0x080, // field descriptors (empty)
		block + 0x088, // static field descriptors (empty)
		virtualMethodDescriptors,
		block + 0x100, // interface method descriptors (empty)
		block + 0x280, // static method descriptors (empty)
		block + 0x400, // field offsets
		block + 0x410, // static field offsets
		virtualMethodOffsets,
		block + 0x300, // interface method offsets
		staticMethodOffsets,
	}
	for index := 0; index < 4; index++ {
		check(t, runtime.CPU.WriteRegister(cpu.RegisterR0+uint32(index), arguments[index]))
	}
	stack, err := runtime.CPU.ReadRegister(cpu.RegisterSP)
	check(t, err)
	for index := 4; index < len(arguments); index++ {
		check(t, public.WriteU32(stack+uint32(index-4)*4, arguments[index]))
	}
	check(t, runtime.linkRaptorJavaClasses(java))

	if len(java.flatVirtual) != 3 {
		t.Fatalf("flat virtual table has %d entries, want the 3 the import claims", len(java.flatVirtual))
	}
	for index, linked := range java.flatVirtual {
		if linked.className != className {
			t.Errorf("flat virtual[%d] belongs to %q, want %q", index, linked.className, className)
		}
		encoded := make([]byte, 2)
		check(t, runtime.CPU.ReadMemory(virtualMethodOffsets+uint32(index)*2, encoded))
		want := raptorJavaFlatVirtualBase + uint32(index)*2
		if offset := uint32(binary.LittleEndian.Uint16(encoded)); offset != want {
			t.Errorf("virtual offset[%d] = %d, want %d", index, offset, want)
		}
	}
	if java.flatVirtual[0].Name != "close" || java.flatVirtual[0].descriptor != "()V" {
		t.Errorf("flat virtual[0] = %+v, want close()V", java.flatVirtual[0])
	}
}
