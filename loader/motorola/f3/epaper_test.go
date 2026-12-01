package f3

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestEPaperGuestRefresh(t *testing.T) {
	d, err := mapEPaperSPI(system.NewBus())
	if err != nil {
		t.Fatal(err)
	}
	write := func(off, val uint32) {
		t.Helper()
		if err := d.Write(off-0x24, system.Width32, val); err != nil {
			t.Fatal(err)
		}
	}
	read := func(off uint32) uint32 {
		t.Helper()
		v, err := d.Read(off-0x24, system.Width32)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	send := func(word uint32) {
		write(0x34, word)
		write(0x2c, 0x7e)
		if read(0x30) != 2 {
			t.Fatal("incomplete write")
		}
	}
	write(0x24, 0xb)
	write(0x28, 0x8010)
	banks := [...]uint32{0xa0, 0xa2, 0xa4, 0xa6, 0xe0, 0xe2, 0xe4, 0xe6}
	send(0x80400000)
	for _, addr := range banks[:7] {
		send(addr << 24)
	}
	send(0x80400000)
	if d.Snapshot() != nil {
		t.Fatal("missing bank produced frame")
	}
	send(0xe6000000)
	send(0x80800000)
	blank := d.Snapshot()
	if blank == nil || d.Refreshes() != 1 || d.Banks() != [8]uint32{} {
		t.Fatal("full clear did not latch")
	}
	for _, v := range blank.Pix {
		if v != 255 {
			t.Fatal("clear is not uniform white")
		}
	}
	// On the upper-left digit, electrode A is A6 bit 3 and electrode D is
	// A4 bit 16. Updating A must leave D still white until a separate write.
	send(0xa6000008)
	if d.Snapshot().RGBAAt(20, 81).R != 255 {
		t.Fatal("data appeared before refresh")
	}
	send(0x80400000)
	im := d.Snapshot()
	if im.RGBAAt(20, 81).R != 0 || im.RGBAAt(20, 118).R != 255 || d.Unplaced() != [8]uint32{} {
		t.Fatal("upper-left A segment not driven independently")
	}
	send(0xe0008000) // Unplaced icon E0:15 still has a physical drive bit.
	send(0x80400000)
	if got := d.Unplaced(); got != [8]uint32{4: 1 << 15} {
		t.Fatalf("unplaced pins %x", got)
	}
	shown := d.Banks()
	d.Reset()
	if d.Banks() != shown || d.Snapshot().RGBAAt(20, 81).R != 0 {
		t.Fatal("power reset erased bistable image")
	}
}

func TestEPaperTransferConfiguration(t *testing.T) {
	d := epaperSPI{}
	write := func(off, v uint32) error { return d.Write(off-0x24, system.Width32, v) }
	if err := write(0x2c, 0x7e); err == nil {
		t.Fatal("clock-off transfer")
	}
	write(0x24, 0xb)
	write(0x28, 0x8010)
	if err := write(0x2c, 0xfe); err == nil {
		t.Fatal("accepted CS1 transfer")
	}
	if err := write(0x2c, 0x3e); err == nil {
		t.Fatal("accepted short transfer")
	}
	for _, tc := range []struct{ cmd, rx uint32 }{{0x16000000, 0}, {0x56000000, 25 << 18}} {
		write(0x34, tc.cmd)
		if err := write(0x2c, 0x7d); err != nil {
			t.Fatal(err)
		}
		if d.status != 3 {
			t.Fatal("missing RE_ST / WE_ST")
		}
		rx, err := d.Read(0x38-0x24, system.Width32)
		if err != nil || rx != tc.rx || d.status != 2 {
			t.Fatalf("RX %x %v; status %x", rx, err, d.status)
		}
	}
	if err := d.Write(0, system.Width16, 1); err == nil {
		t.Fatal("accepted unsupported access width")
	}
}

func TestEPaperPhoneIconsHaveIndependentElectrodes(t *testing.T) {
	d := &epaperSPI{}
	for _, addr := range []uint32{0xa0, 0xa2, 0xa4, 0xa6, 0xe0, 0xe2, 0xe4, 0xe6} {
		d.panel.write(addr << 24)
	}
	for _, tc := range []struct {
		status, action uint32
		top, bottom    uint8
	}{
		{1 << 7, 0, 0, 255}, {0, 1 << 14, 255, 0},
	} {
		d.panel.write(0xa6000000 | tc.status)
		d.panel.write(0xa2000000 | tc.action)
		d.panel.write(0x80400000)
		frame := d.Snapshot()
		if !d.hasContent() || d.Unplaced() != [8]uint32{} || frame.RGBAAt(12, 40).R != tc.top || frame.RGBAAt(63, 184).R != tc.bottom {
			t.Fatalf("phone electrodes were not independent for %#x/%#x", tc.status, tc.action)
		}
	}
}
