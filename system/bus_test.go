package system

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

func TestBusRoutesRAMROMAndTypedMMIO(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("main-ram", 0x1000, 0x100))
	check(t, bus.MapROM("boot-rom", 0x2000, []byte{1, 2, 3, 4}))
	device := &registerDevice{value: 0x11223344}
	check(t, bus.MapMMIO("timer", 0x3000, 0x100, device))

	var value [4]byte
	binary.LittleEndian.PutUint32(value[:], 0xaabbccdd)
	check(t, bus.Write(0x1010, value[:], cpu.PermissionWrite))
	clear(value[:])
	check(t, bus.Read(0x1010, value[:], cpu.PermissionRead))
	if got := binary.LittleEndian.Uint32(value[:]); got != 0xaabbccdd {
		t.Fatalf("RAM value = %#x", got)
	}
	if err := bus.Write(0x2000, []byte{9}, cpu.PermissionWrite); !errors.Is(err, cpu.ErrPermissionDenied) {
		t.Fatalf("ROM write error = %v", err)
	}
	check(t, bus.Read(0x3000, value[:], cpu.PermissionRead))
	if got := binary.LittleEndian.Uint32(value[:]); got != 0x11223344 || device.reads != 1 {
		t.Fatalf("MMIO read = %#x, calls %d", got, device.reads)
	}
	binary.LittleEndian.PutUint16(value[:2], 0x7788)
	check(t, bus.Write(0x3002, value[:2], cpu.PermissionWrite))
	if device.lastOffset != 2 || device.lastWidth != Width16 || device.value != 0x7788 {
		t.Fatalf("MMIO write = offset %#x width %d value %#x", device.lastOffset, device.lastWidth, device.value)
	}
	if err := bus.Read(0x4000, value[:], cpu.PermissionRead); err == nil {
		t.Fatal("unmapped physical read succeeded")
	} else {
		var external cpu.ExternalAbortError
		if !errors.As(err, &external) || !external.ExternalAbort() {
			t.Fatalf("unmapped physical read is not an external abort: %v", err)
		}
	}
}

func TestBusDirectMemoryRegionIsRAMOnlyAndObserverSafe(t *testing.T) {
	bus := NewBus()
	invalidations := 0
	bus.SetDirectMemoryInvalidator(func() { invalidations++ })
	check(t, bus.MapRAM("ram", 0x1000, 0x100))
	if invalidations != 1 {
		t.Fatalf("mapping invalidations = %d, want 1", invalidations)
	}
	region, ok := bus.DirectMemoryRegion(0x1010, 4, cpu.PermissionWrite)
	if !ok || region.Address != 0x1000 || len(region.Data) != 0x100 ||
		region.Permissions&cpu.PermissionWrite == 0 {
		t.Fatalf("direct RAM region = %+v, ok=%v", region, ok)
	}
	copy(region.Data[0x10:0x14], []byte{1, 2, 3, 4})
	var got [4]byte
	if err := bus.Read(0x1010, got[:], cpu.PermissionRead); err != nil || got != [4]byte{1, 2, 3, 4} {
		t.Fatalf("direct RAM write coherence = %v, %v", got, err)
	}
	check(t, bus.MapROM("rom", 0x2000, []byte{1, 2, 3, 4}))
	if _, ok := bus.DirectMemoryRegion(0x2000, 4, cpu.PermissionRead); ok {
		t.Fatal("ROM was exposed as direct RAM")
	}
	check(t, bus.SetMemoryObserver(0x1010, 4, func(MemoryAccess) {}))
	if invalidations != 3 { // RAM map, ROM map, observer install.
		t.Fatalf("mapping/observer invalidations = %d, want 3", invalidations)
	}
	if _, ok := bus.DirectMemoryRegion(0x1010, 4, cpu.PermissionRead); ok {
		t.Fatal("observed RAM was exposed directly")
	}
}

func TestBusMMIOObserverReceivesInstructionContext(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("ram", 0x1000, 4))
	device := &registerDevice{value: 0x11223344}
	check(t, bus.MapMMIO("timer", 0x3000, 4, device))
	var accesses []MMIOAccess
	bus.SetMMIOObserver(func(access MMIOAccess) {
		accesses = append(accesses, access)
	})
	context := cpu.MemoryAccessContext{
		InstructionAddress: 0x8004, Mode: cpu.ModeThumb, Attributed: true,
	}
	var value [4]byte
	check(t, bus.ReadContext(context, 0x3000, value[:], cpu.PermissionRead))
	binary.LittleEndian.PutUint32(value[:], 0xaabbccdd)
	check(t, bus.WriteContext(context, 0x3000, value[:], cpu.PermissionWrite))
	check(t, bus.ReadContext(context, 0x1000, value[:], cpu.PermissionRead))
	if len(accesses) != 2 {
		t.Fatalf("observed %d MMIO accesses, want 2", len(accesses))
	}
	if got := accesses[0]; got.Context != context || got.Region != "timer" ||
		got.Address != 0x3000 || got.Offset != 0 || got.Width != Width32 ||
		got.Permission != cpu.PermissionRead || got.Value != 0x11223344 || got.Write || got.Err != nil {
		t.Fatalf("observed read = %+v", got)
	}
	if got := accesses[1]; got.Context != context || got.Permission != cpu.PermissionWrite ||
		got.Value != 0xaabbccdd || !got.Write || got.Err != nil {
		t.Fatalf("observed write = %+v", got)
	}
}

func TestBusMemoryObserverIsBoundedToConfiguredPhysicalRange(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("ram", 0x1000, 0x100))
	var accesses []MemoryAccess
	if err := bus.SetMemoryObserver(0x1010, 4, func(access MemoryAccess) {
		accesses = append(accesses, access)
	}); err != nil {
		t.Fatal(err)
	}
	context := cpu.MemoryAccessContext{
		InstructionAddress: 0x8000, Mode: cpu.ModeARM, Attributed: true,
	}
	var value [4]byte
	binary.LittleEndian.PutUint32(value[:], 0xaabbccdd)
	check(t, bus.WriteContext(context, 0x1010, value[:], cpu.PermissionWrite))
	clear(value[:])
	check(t, bus.ReadContext(context, 0x1010, value[:], cpu.PermissionRead))
	check(t, bus.ReadContext(context, 0x1020, value[:], cpu.PermissionRead))
	if len(accesses) != 2 {
		t.Fatalf("observed %d bounded memory accesses, want 2", len(accesses))
	}
	if got := accesses[0]; got.Context != context || got.Region != "ram" ||
		got.Address != 0x1010 || got.Offset != 0x10 || got.Width != Width32 ||
		got.Permission != cpu.PermissionWrite || got.Value != 0xaabbccdd ||
		!got.Write || got.MMIO || got.Err != nil {
		t.Fatalf("observed RAM write = %+v", got)
	}
	if got := accesses[1]; got.Permission != cpu.PermissionRead || got.Write ||
		got.Value != 0xaabbccdd {
		t.Fatalf("observed RAM read = %+v", got)
	}
	if err := bus.SetMemoryObserver(^uint32(0), 2, func(MemoryAccess) {}); !errors.Is(err, ErrInvalidRegion) {
		t.Fatalf("wrapping observer range error = %v", err)
	}
	if err := bus.SetMemoryObserver(0, 0, nil); err != nil {
		t.Fatalf("disable observer: %v", err)
	}
}

func TestBusInstructionMemoryObserverFiltersByAttributedGuestPC(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("ram", 0x1000, 0x100))
	var accesses []MemoryAccess
	if err := bus.SetInstructionMemoryObserver(0x8000, 4, func(access MemoryAccess) {
		accesses = append(accesses, access)
	}); err != nil {
		t.Fatal(err)
	}
	matching := cpu.MemoryAccessContext{
		InstructionAddress: 0x8002, Mode: cpu.ModeThumb, Attributed: true,
	}
	outside := matching
	outside.InstructionAddress = 0x8004
	var value [4]byte
	binary.LittleEndian.PutUint32(value[:], 0x11223344)
	check(t, bus.WriteContext(matching, 0x1010, value[:], cpu.PermissionWrite))
	check(t, bus.ReadContext(outside, 0x1010, value[:], cpu.PermissionRead))
	check(t, bus.Read(0x1010, value[:], cpu.PermissionRead))
	if len(accesses) != 1 || accesses[0].Context != matching || !accesses[0].Write ||
		accesses[0].Address != 0x1010 || accesses[0].Value != 0x11223344 {
		t.Fatalf("instruction-attributed accesses = %+v", accesses)
	}
	if err := bus.SetInstructionMemoryObserver(^uint32(0), 2, func(MemoryAccess) {}); !errors.Is(err, ErrInvalidRegion) {
		t.Fatalf("wrapping instruction observer range error = %v", err)
	}
	if err := bus.SetInstructionMemoryObserver(0, 0, nil); err != nil {
		t.Fatalf("disable instruction observer: %v", err)
	}
}

func TestBusRejectsOverlapAlignmentAndCrossRegionAccess(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("ram", 0x1000, 0x101))
	if err := bus.MapRAM("overlap", 0x1080, 0x100); !errors.Is(err, ErrRegionOverlap) {
		t.Fatalf("overlap error = %v", err)
	}
	if err := bus.Read(0x1001, make([]byte, 4), cpu.PermissionRead); !errors.Is(err, ErrUnalignedAccess) {
		t.Fatalf("alignment error = %v", err)
	}
	if err := bus.Read(0x1100, make([]byte, 2), cpu.PermissionRead); !errors.Is(err, ErrRegionBoundary) {
		t.Fatalf("boundary error = %v", err)
	}
	if err := bus.Read(0x4000, make([]byte, 4), cpu.PermissionRead); !errors.Is(err, cpu.ErrInvalidAddress) {
		t.Fatalf("unmapped error = %v", err)
	}
	if err := bus.Read(0x1000, make([]byte, 3), cpu.PermissionRead); !errors.Is(err, ErrInvalidWidth) {
		t.Fatalf("width error = %v", err)
	}
}

func TestBusSparseRAMRoundTripsOnlyTouchedPages(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapSparseRAM("adsp", 0x70000000, 0x08000000))
	var value [4]byte
	for _, address := range []uint32{0x70000000, 0x70001338, 0x77fffffc} {
		for index := range value {
			value[index] = 0xff
		}
		check(t, bus.Read(address, value[:], cpu.PermissionRead))
		if value != [4]byte{} {
			t.Fatalf("untouched sparse RAM at 0x%08x = %x", address, value)
		}
	}
	low := [4]byte{1, 2, 3, 4}
	high := [4]byte{5, 6, 7, 8}
	check(t, bus.Write(0x70001338, low[:], cpu.PermissionWrite))
	check(t, bus.Write(0x77fffffc, high[:], cpu.PermissionWrite))
	state, err := bus.SaveState()
	check(t, err)
	if len(state) >= 3*int(sparseRAMPageSize) {
		t.Fatalf("two touched sparse pages produced %d-byte state", len(state))
	}
	check(t, bus.Write(0x70001338, make([]byte, 4), cpu.PermissionWrite))
	check(t, bus.Write(0x77fffffc, make([]byte, 4), cpu.PermissionWrite))
	check(t, bus.LoadState(state))
	for address, want := range map[uint32][4]byte{
		0x70001338: low,
		0x77fffffc: high,
	} {
		clear(value[:])
		check(t, bus.Read(address, value[:], cpu.PermissionExecute))
		if value != want {
			t.Fatalf("restored sparse RAM at 0x%08x = %x, want %x", address, value, want)
		}
	}
	restoredState, err := bus.SaveState()
	check(t, err)
	if !bytes.Equal(restoredState, state) {
		t.Fatal("sparse RAM state is not deterministic after round trip")
	}
	check(t, bus.Reset())
	check(t, bus.Read(0x70001338, value[:], cpu.PermissionRead))
	if value != [4]byte{} {
		t.Fatalf("reset sparse RAM = %x", value)
	}
}

func TestSparseRAMStateRejectsNonCanonicalZeroPage(t *testing.T) {
	memory := newSparseRAM()
	memory.write(0x1000, []byte{1})
	state, err := memory.saveState(0x3000)
	check(t, err)
	clear(state[20:])
	if _, err := decodeSparseRAMState(0x3000, state); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("zero sparse page state error = %v", err)
	}
}

func TestBusMemoryWriteResponseAcknowledgesExactSharedMemoryRequest(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapSparseRAM("adsp", 0x70000000, 0x10000))
	check(t, bus.configureMemoryWriteResponses("adsp", []MemoryWriteResponseProfile{
		{
			MemoryID: "adsp", Offset: 0x2f3a, Width: Width16,
			Request: 2,
			Writes: []MemoryResponseWriteProfile{{
				Offset: 0x2f3a, Width: Width16, Value: 0,
			}},
		},
		{
			MemoryID: "adsp", Offset: 0x2f30, Width: Width16,
			Request: 0x0100,
			Writes: []MemoryResponseWriteProfile{
				{Offset: 0x2f30, Width: Width16, Value: 0},
				{Offset: 0x2f3a, Width: Width16, Value: 1},
			},
		},
	}))

	request := []byte{2, 0}
	check(t, bus.Write(0x70002f3a, request, cpu.PermissionWrite))
	response := []byte{0xff, 0xff}
	check(t, bus.Read(0x70002f3a, response, cpu.PermissionRead))
	if !bytes.Equal(response, []byte{0, 0}) {
		t.Fatalf("shared-memory response = %x, want 0000", response)
	}
	check(t, bus.Write(0x70002f30, []byte{0, 1}, cpu.PermissionWrite))
	check(t, bus.Read(0x70002f30, response, cpu.PermissionRead))
	if !bytes.Equal(response, []byte{0, 0}) {
		t.Fatalf("shared-memory command response = %x, want 0000", response)
	}
	check(t, bus.Read(0x70002f3a, response, cpu.PermissionRead))
	if !bytes.Equal(response, []byte{1, 0}) {
		t.Fatalf("shared-memory ready response = %x, want 0100", response)
	}

	unmatched := []byte{3, 0}
	check(t, bus.Write(0x70002f3a, unmatched, cpu.PermissionWrite))
	clear(response)
	check(t, bus.Read(0x70002f3a, response, cpu.PermissionRead))
	if !bytes.Equal(response, unmatched) {
		t.Fatalf("unmatched shared-memory write = %x, want %x", response, unmatched)
	}
}

func TestBusResetAndStateRoundTripAreDeterministic(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("ram", 0x1000, 0x10))
	device := &registerDevice{value: 5}
	check(t, bus.MapMMIO("device", 0x2000, 4, device))
	check(t, bus.Write(0x1000, []byte{1, 2, 3, 4}, cpu.PermissionWrite))
	state, err := bus.SaveState()
	check(t, err)
	check(t, bus.Write(0x1000, []byte{9, 9, 9, 9}, cpu.PermissionWrite))
	device.value = 7
	check(t, bus.LoadState(state))
	got := make([]byte, 4)
	check(t, bus.Read(0x1000, got, cpu.PermissionRead))
	if got[0] != 1 || device.value != 5 {
		t.Fatalf("restored RAM/device = %v/%d", got, device.value)
	}
	check(t, bus.Reset())
	check(t, bus.Read(0x1000, got, cpu.PermissionRead))
	if got[0] != 0 || device.value != 0 {
		t.Fatalf("reset RAM/device = %v/%d", got, device.value)
	}
}

func TestBusLoadStateIsAtomicWhenDeviceRejectsState(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("ram", 0x1000, 4))
	device := &registerDevice{value: 5, rejectValue: 9}
	check(t, bus.MapMMIO("device", 0x2000, 4, device))
	check(t, bus.Write(0x1000, []byte{1, 1, 1, 1}, cpu.PermissionWrite))
	state, err := bus.SaveState()
	check(t, err)
	binary.LittleEndian.PutUint32(state[len(state)-4:], 9)
	check(t, bus.Write(0x1000, []byte{7, 7, 7, 7}, cpu.PermissionWrite))
	device.value = 7
	if err := bus.LoadState(state); err == nil {
		t.Fatal("LoadState accepted rejected device state")
	}
	got := make([]byte, 4)
	check(t, bus.Read(0x1000, got, cpu.PermissionRead))
	if got[0] != 7 || device.value != 7 {
		t.Fatalf("failed load changed RAM/device = %v/%d", got, device.value)
	}
}

func TestBusLoadStateSubsetLeavesNewRegionsUntouched(t *testing.T) {
	source := NewBus()
	check(t, source.MapRAM("ram", 0x1000, 4))
	check(t, source.Write(0x1000, []byte{1, 2, 3, 4}, cpu.PermissionWrite))
	state, err := source.SaveState()
	check(t, err)

	destination := NewBus()
	check(t, destination.MapRAM("ram", 0x1000, 4))
	check(t, destination.MapRAMImage("new", 0x2000, 4, []byte{9, 8, 7, 6}))
	if err := destination.LoadState(state); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("exact load with added region error = %v", err)
	}
	check(t, destination.LoadStateSubset(state))
	var data [4]byte
	if err := destination.Read(0x1000, data[:], cpu.PermissionRead); err != nil ||
		!bytes.Equal(data[:], []byte{1, 2, 3, 4}) {
		t.Fatalf("restored existing RAM = %v error %v", data, err)
	}
	if err := destination.Read(0x2000, data[:], cpu.PermissionRead); err != nil ||
		!bytes.Equal(data[:], []byte{9, 8, 7, 6}) {
		t.Fatalf("new RAM after subset restore = %v error %v", data, err)
	}

	missing := NewBus()
	check(t, missing.MapRAM("different", 0x1000, 4))
	if err := missing.LoadStateSubset(state); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("subset load with missing serialized region error = %v", err)
	}
}

type registerDevice struct {
	value       uint32
	rejectValue uint32
	reads       int
	lastOffset  uint32
	lastWidth   Width
}

func (d *registerDevice) Reset() error {
	d.value = 0
	return nil
}

func (d *registerDevice) Read(offset uint32, width Width) (uint32, error) {
	d.reads++
	d.lastOffset = offset
	d.lastWidth = width
	return d.value, nil
}

func (d *registerDevice) Write(offset uint32, width Width, value uint32) error {
	d.lastOffset = offset
	d.lastWidth = width
	d.value = value
	return nil
}

func (d *registerDevice) SaveState() ([]byte, error) {
	state := make([]byte, 4)
	binary.LittleEndian.PutUint32(state, d.value)
	return state, nil
}

func (d *registerDevice) LoadState(state []byte) error {
	if len(state) != 4 {
		return errors.New("invalid register-device state")
	}
	value := binary.LittleEndian.Uint32(state)
	if d.rejectValue != 0 && value == d.rejectValue {
		return errors.New("rejected register-device state")
	}
	d.value = value
	return nil
}

func TestBusReadMemoryKeepsHostInspectionOffDevicesAndObservers(t *testing.T) {
	bus := NewBus()
	device := &registerDevice{value: 0x11223344}
	check(t, bus.MapRAM("low", 0x1000, 0x1000))
	check(t, bus.MapRAM("high", 0x2000, 0x1000))
	check(t, bus.MapMMIO("registers", 0x3000, 0x1000, device))
	check(t, bus.Write(0x1ffc, []byte{1, 2, 3, 4}, cpu.PermissionWrite))
	check(t, bus.Write(0x2000, []byte{5, 6, 7, 8}, cpu.PermissionWrite))

	// An armed observer sends guest traffic down the per-width path. A host
	// inspection must still transfer, and must stay out of the trace.
	observed := 0
	check(t, bus.SetMemoryObserver(0x1000, 0x2000, func(MemoryAccess) { observed++ }))
	span := make([]byte, 8)
	check(t, bus.ReadMemory(0x1ffc, span, cpu.PermissionRead))
	if want := []byte{1, 2, 3, 4, 5, 6, 7, 8}; !bytes.Equal(span, want) {
		t.Fatalf("region-crossing host read = %v, want %v", span, want)
	}
	if observed != 0 {
		t.Fatalf("host read notified the memory observer %d times", observed)
	}
	check(t, bus.WriteMemory(0x1ffc, []byte{8, 7, 6, 5, 4, 3, 2, 1}, cpu.PermissionWrite))
	check(t, bus.ReadMemory(0x1ffc, span, cpu.PermissionRead))
	if want := []byte{8, 7, 6, 5, 4, 3, 2, 1}; !bytes.Equal(span, want) {
		t.Fatalf("region-crossing host write = %v, want %v", span, want)
	}
	if observed != 0 {
		t.Fatalf("host write notified the memory observer %d times", observed)
	}

	for _, test := range []struct {
		name    string
		address uint32
		size    int
	}{
		{name: "mmio", address: 0x3000, size: 4},
		{name: "memory-into-mmio", address: 0x2ffc, size: 8},
		{name: "unmapped", address: 0x9000, size: 4},
		{name: "wraparound", address: 0xfffffffc, size: 8},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := bus.ReadMemory(
				test.address,
				make([]byte, test.size),
				cpu.PermissionRead,
			); !errors.Is(err, cpu.ErrInvalidAddress) {
				t.Fatalf("host read error = %v", err)
			}
		})
	}
	if err := bus.WriteMemory(0x3000, make([]byte, 4), cpu.PermissionWrite); !errors.Is(err, cpu.ErrInvalidAddress) {
		t.Fatalf("host write to MMIO error = %v", err)
	}
	if device.reads != 0 {
		t.Fatalf("host read reached the device %d times", device.reads)
	}
}

type recordingCoprocessor struct {
	writes  [][3]uint32
	payload []byte
	denied  bool
}

func (c *recordingCoprocessor) MemoryWritten(memory CoprocessorMemory, offset uint32, width Width, value uint32) {
	c.writes = append(c.writes, [3]uint32{offset, uint32(width), value})
	if offset != 0x100 {
		return
	}
	// A bus master reads ordinary RAM the host named and answers into both
	// that RAM and its own shared region; device and ROM regions decline.
	c.payload = make([]byte, 4)
	memory.ReadMemory(value, c.payload)
	memory.WriteMemory(value+4, []byte{0xaa, 0xbb})
	memory.WriteMemory(0x70000200, []byte{0x55})
	c.denied = !memory.ReadMemory(0x90000000, make([]byte, 4)) &&
		!memory.WriteMemory(0x20000000, []byte{1}) &&
		!memory.ReadMemory(0x0000fffe, make([]byte, 4))
}

func TestBusMemoryCoprocessorObservesStoresAndMastersGuestMemory(t *testing.T) {
	bus := NewBus()
	check(t, bus.MapRAM("ram", 0x00000000, 0x10000))
	check(t, bus.MapROM("rom", 0x20000000, []byte{1, 2, 3, 4}))
	check(t, bus.MapSparseRAM("dsp", 0x70000000, 0x10000))
	check(t, bus.MapMMIO("device", 0x90000000, 0x100, &registerDevice{}))
	coprocessor := &recordingCoprocessor{}
	check(t, bus.AttachMemoryCoprocessor("dsp", coprocessor))
	for _, name := range []string{"dsp", "rom", "device", "missing"} {
		if err := bus.AttachMemoryCoprocessor(name, coprocessor); !errors.Is(err, ErrInvalidRegion) {
			t.Fatalf("second attachment to %q error = %v", name, err)
		}
	}
	if _, direct := bus.DirectMemoryRegion(0x70000000, 4, cpu.PermissionRead); direct {
		t.Fatal("coprocessor region was offered as direct memory")
	}

	check(t, bus.Write(0x00000040, []byte{1, 2, 3, 4}, cpu.PermissionWrite))
	check(t, bus.Write(0x70000010, []byte{0x34, 0x12}, cpu.PermissionWrite))
	check(t, bus.Write(0x70000100, []byte{0x40, 0, 0, 0}, cpu.PermissionWrite))
	if want := [][3]uint32{{0x10, 2, 0x1234}, {0x100, 4, 0x40}}; !reflect.DeepEqual(coprocessor.writes, want) {
		t.Fatalf("observed stores = %v, want %v", coprocessor.writes, want)
	}
	if !bytes.Equal(coprocessor.payload, []byte{1, 2, 3, 4}) || !coprocessor.denied {
		t.Fatalf("bus-master read = %x, declined = %t", coprocessor.payload, coprocessor.denied)
	}
	answer := make([]byte, 2)
	check(t, bus.Read(0x00000044, answer, cpu.PermissionRead))
	shared := make([]byte, 1)
	check(t, bus.Read(0x70000200, shared, cpu.PermissionRead))
	if !bytes.Equal(answer, []byte{0xaa, 0xbb}) || shared[0] != 0x55 {
		t.Fatalf("bus-master stores = %x / %x", answer, shared)
	}
}

func TestRAMImageResetRestoresPrefixAndClearsTail(t *testing.T) {
	for _, initial := range [][]byte{nil, {1, 2, 3}, bytes.Repeat([]byte{4}, 4096)} {
		bus := NewBus()
		check(t, bus.MapRAMImage("ram", 0x1000, 4096, initial))
		want := make([]byte, 4096)
		copy(want, initial)
		clear(initial)
		check(t, bus.Write(0x1000, []byte{7, 7, 7, 7}, cpu.PermissionWrite))
		check(t, bus.Write(0x1ffc, []byte{7, 7, 7, 7}, cpu.PermissionWrite))
		check(t, bus.Reset())
		got := make([]byte, len(want))
		ok, err := bus.ReadBlock(0x1000, got, cpu.PermissionRead)
		check(t, err)
		if !ok || !bytes.Equal(got, want) {
			t.Fatalf("RAM after reset differs for %d-byte image", len(initial))
		}
	}
}
