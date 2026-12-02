package calypso

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

func TestW30RAMProbePreservesPartitionMode(t *testing.T) {
	factory := make([]byte, 8<<20)
	const probe = 0x2e
	factory[probe] = 0x3f
	flash, err := NewW30B(factory)
	if err != nil {
		t.Fatal(err)
	}
	bus := system.NewBus()
	if err := bus.MapXIP("W30", 0, flash.Size(), flash); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []uint32{0xaa, 0x55} {
		if err := flash.Write(probe, system.Width16, pattern); err != nil {
			t.Fatal(err)
		}
		if got, err := flash.Read(probe, system.Width16); err != nil || got != 0x3f {
			t.Fatalf("RAM probe %#x changed array output to %#x: %v", pattern, got, err)
		}
	}
	if err := flash.Write(0, system.Width16, 0x90); err != nil {
		t.Fatal(err)
	}
	if err := flash.Write(probe, system.Width16, 0xaa); err != nil {
		t.Fatal(err)
	}
	var word [4]byte
	if err := bus.Read(0, word[:], cpu.PermissionRead); err != nil || word != [4]byte{0x89, 0, 0x55, 0x88} {
		t.Fatalf("identifier output = %x: %v", word, err)
	}
	if err := flash.Write(0, system.Width16, 0xff); err != nil {
		t.Fatal(err)
	}
	var instruction [2]byte
	if err := bus.Read(probe, instruction[:], cpu.PermissionExecute); err != nil || instruction != [2]byte{0x3f, 0x00} {
		t.Fatalf("array fetch after software ID = %x: %v", instruction, err)
	}
}

func TestC155FlashPartitions(t *testing.T) {
	source := bytes.Repeat([]byte{0xff}, 8<<20)
	source[0], source[1] = 0x71, 0x47
	n, err := NewW30B(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []uint32{0x60, 0xd0, 0x50, 0x40, 0x0210} {
		if err := n.Write(0x7e0000, system.Width16, c); err != nil {
			t.Fatal(err)
		}
	}
	for at, want := range map[uint32]uint32{0: 0x4771, 0x7e0000: 0x80} {
		got, err := n.Read(at, system.Width16)
		if err != nil || got != want {
			t.Fatalf("at %#x got %#x %v", at, got, err)
		}
	}
	for at, want := range map[uint32]uint32{0x3fff: 0x2000, 0xffff: 0x2000, 0x10000: 0x10000, 0x7fe000: 0x10000} {
		_, sz := n.block(at)
		if sz != want {
			t.Fatalf("wrong block size %#x for %#x", sz, at)
		}
	}
}

func TestW30MaskedWordProgram(t *testing.T) {
	const at = 0x70fa74
	n, err := NewW30B(bytes.Repeat([]byte{0xff}, 8<<20))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []uint32{0x60, 0xd0, 0x40, 0xfff0, 0x40, 0xfcff} {
		if err := n.Write(at, system.Width16, value); err != nil {
			t.Fatal(err)
		}
	}
	if status, err := n.Read(at, system.Width16); err != nil || status != norReady {
		t.Fatalf("status %#x, %v", status, err)
	}
	if err := n.Write(at, system.Width16, 0xff); err != nil {
		t.Fatal(err)
	}
	if got, err := n.Read(at, system.Width16); err != nil || got != 0xfcf0 {
		t.Fatalf("programmed word %#x, %v", got, err)
	}
}

func TestC139NORBootProgram(t *testing.T) {
	const addr = 0x370004
	source := bytes.Repeat([]byte{0xff}, 4<<20)
	n, err := NewNOR(source)
	if err != nil {
		t.Fatal(err)
	}
	bus := system.NewBus()
	if err := bus.MapXIP("boot", 0, uint32(len(source)), n); err != nil {
		t.Fatal(err)
	}
	if err := bus.MapXIP("mirror", 0x3000000, uint32(len(source)), n); err != nil {
		t.Fatal(err)
	}
	write := func(at, v uint32) {
		t.Helper()
		if err := bus.Write(at, []byte{byte(v), byte(v >> 8)}, cpu.PermissionWrite); err != nil {
			t.Fatal(err)
		}
	}
	read := func(at uint32, want uint16) {
		t.Helper()
		var word [2]byte
		if err := bus.Read(at, word[:], cpu.PermissionExecute); err != nil || word != [2]byte{byte(want), byte(want >> 8)} {
			t.Fatalf("at %#x got %x, %v; want %#x", at, word, err, want)
		}
	}
	write(addr, 0x40)
	write(addr, 0)
	read(addr, 0x92)
	write(addr, 0x60)
	write(addr, 0xd0)
	write(addr, 0x50)
	write(addr, 0x40)
	write(addr, 0x0210)
	read(addr, 0x80)
	write(addr, 0xff)
	read(0x3000000+addr, 0x0210)
	if source[addr] != 0xff {
		t.Fatal("guest changed firmware input")
	}
	if err := bus.Reset(); err != nil {
		t.Fatal(err)
	}
	read(addr, 0x0210)
	write(addr, 0x20)
	write(addr, 0xd0)
	read(addr, 0xa2)
	write(addr, 0x60)
	write(addr, 0xd0)
	write(addr, 0x50)
	write(addr, 0x40)
	write(addr, 0xffff)
	read(addr, 0x90)
	write(addr, 0x50)
	write(addr, 0x20)
	write(addr, 0xd0)
	write(addr, 0xff)
	read(addr, 0xffff)
	if _, err := NewNOR(make([]byte, 8<<20)); err == nil {
		t.Fatal("unidentified chip accepted")
	}
	if err := n.Write(0x3fc000, system.Width8, 0x60); err != nil {
		t.Fatal(err)
	}
	if err := n.Write(0x3fc000, system.Width8, 0xd0); err != nil {
		t.Fatal(err)
	}
	if !n.unlocked[0x3fc000] {
		t.Fatal("byte unlock did not select parameter block")
	}
	if err := n.Write(addr+1, system.Width8, 0xff); err == nil {
		t.Fatal("high-lane command accepted")
	}
}

func TestC3ReadIdentifier(t *testing.T) {
	n, err := NewNOR(make([]byte, 4<<20))
	if err != nil {
		t.Fatal(err)
	}
	if err = n.Write(0x100, system.Width8, 0x90); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		offset uint32
		width  system.Width
		want   uint32
	}{
		{0, system.Width32, 0x88c40089}, {3, system.Width8, 0x88}, {0x370004, system.Width16, 1},
		{0x100, system.Width16, 0xfffe}, {0x10a, system.Width16, 0xffff},
	} {
		got, err := n.Read(test.offset, test.width)
		if err != nil || got != test.want {
			t.Fatalf("at %#x, got %#x, %v", test.offset, got, err)
		}
	}
	if _, err = n.Read(0x102, system.Width16); err == nil {
		t.Fatal("invented a factory serial number")
	}
	for _, v := range []uint32{0x60, 0xd0, 0x90} {
		if err = n.Write(0x370000, system.Width16, v); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := n.Read(0x370004, system.Width16); err != nil || got != 0 {
		t.Fatalf("unlocked: %#x, %v", got, err)
	}
	if err = n.Reset(); err != nil {
		t.Fatal(err)
	}
	if got, err := n.Read(0, system.Width32); err != nil || got != 0 {
		t.Fatalf("array mode after reset: %#x, %v", got, err)
	}
}

func TestW30PartitionIdentifiers(t *testing.T) {
	n, err := NewW30B(make([]byte, 8<<20))
	if err != nil {
		t.Fatal(err)
	}
	const partition = 0x80000
	if err = n.Write(partition+0x100, system.Width16, 0x90); err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct{ offset, value uint32 }{{0, 0}, {partition, 0x89}, {partition + 2, 0x8855}, {partition + 0x100, 0xfffe}, {partition + 0x10a, 0xffff}, {partition + 0x10004, 1}} {
		got, err := n.Read(sample.offset, system.Width16)
		if err != nil || got != sample.value {
			t.Fatalf("identifier at %#x: %#x, %v", sample.offset, got, err)
		}
	}
	if _, err = n.Read(partition+0x10000, system.Width16); err == nil {
		t.Fatal("partition identifier aliased at a block offset")
	}
	if err = n.Write(partition, system.Width16, 0xff); err != nil {
		t.Fatal(err)
	}
	if got, err := n.Read(partition, system.Width16); err != nil || got != 0 {
		t.Fatalf("array mode: %#x, %v", got, err)
	}
}

func TestNORPersistentOverlay(t *testing.T) {
	factory := bytes.Repeat([]byte{0xff}, 4<<20)
	chip, err := NewNOR(factory)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := chip.SaveMedia()
	if err != nil || len(fresh) > 1024 {
		t.Fatalf("unmodified NOR state %d: %v", len(fresh), err)
	}
	const at = 0x370004
	for _, cmd := range []uint32{0x60, 0xd0, 0x40, 0x1234} {
		if err := chip.Write(at, system.Width16, cmd); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := chip.SaveMedia()
	if err != nil || len(saved) > 2*mediaBlockSize {
		t.Fatalf("changed NOR state %d: %v", len(saved), err)
	}
	restored, err := chip.WithMedia(saved)
	if err != nil {
		t.Fatal(err)
	}
	word, err := restored.Read(at, system.Width16)
	if err != nil || word != 0x1234 {
		t.Fatalf("restored word %#x: %v", word, err)
	}
	if _, err := chip.WithMedia(saved[:len(saved)-1]); err == nil {
		t.Fatal("accepted truncated media")
	}
	factory[0] = 0
	other, err := NewNOR(factory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.WithMedia(saved); err == nil {
		t.Fatal("accepted media based on different firmware")
	}
}

func TestV60sIdentifierAliasPreservesArrayAddressAndMedia(t *testing.T) {
	source := make([]byte, 8<<20)
	source[0x500000], source[0x540000] = 0x12, 0x34
	n, err := NewV60sNOR(source)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := n.SaveMedia()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := n.WithMedia(saved)
	if err != nil {
		t.Fatal(err)
	}
	for _, dev := range []*NOR{n, restored} {
		if err := dev.Write(0x540000, system.Width16, 0x90); err != nil {
			t.Fatal(err)
		}
		for _, addr := range []uint32{0x500000, 0x540000} {
			if got, err := dev.Read(addr, system.Width16); err != nil || got != 0x89 {
				t.Fatalf("identifier at %#x: %#x, %v", addr, got, err)
			}
		}
		if err := dev.Write(0x540000, system.Width16, 0xff); err != nil {
			t.Fatal(err)
		}
		for addr, want := range map[uint32]uint32{0x500000: 0x12, 0x540000: 0x34} {
			if got, err := dev.Read(addr, system.Width16); err != nil || got != want {
				t.Fatalf("array at %#x: %#x, %v", addr, got, err)
			}
		}
	}
}
