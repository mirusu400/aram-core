package f3

import (
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// LoCosto's DRP2 wrapper accepts ARM halfword accesses. While its script
// sequencer is stopped the host loads control words, script offsets and SRAM.
// The modeled device is LoCosto revision 1.1 with the eFuse-valid bit clear.
// This selects the nominal calibration tables in the guest's drp_efuse_init.
type drpLoader struct {
	words   map[uint32]uint16
	regOnPC uint32 // entry of an independently dispatched, unresolved script
	regOnIR uint32
}

func (d *drpLoader) Reset() error { clear(d.words); d.regOnPC = 0; d.regOnIR = 0; return nil }
func (d *drpLoader) Read(off uint32, w system.Width) (uint32, error) {
	if w != system.Width16 {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 0x4: // DRP2_ID_1L: TI LoCosto 1.1
		return 3, nil
	case 0x1e04, 0x1e06, 0x1e08, 0x1e0a: // unprogrammed EFUSE0/1
		return 0, nil
	}
	if v, ok := d.words[off]; ok {
		return uint32(v), nil
	}
	return 0, fmt.Errorf("unmodeled DRP2 register read %#x", off)
}
func (d *drpLoader) Write(off uint32, w system.Width, v uint32) error {
	if w != system.Width16 || off&1 != 0 {
		return system.ErrInvalidWidth
	}
	if off == 0x500 && v&0x80 != 0 {
		if v&15 != 0 {
			return fmt.Errorf("unmodeled DRP2 script %d", v&15)
		}
		entry := uint32(d.words[0x508]) | uint32(d.words[0x50a])<<16
		if entry < 0x2000 || entry > 0x2ffc || entry&3 != 0 {
			return fmt.Errorf("invalid DRP2 REG_ON entry %#x", entry)
		}
		d.regOnPC = entry
	}
	if !drpConfigOffset(off) {
		return fmt.Errorf("unmodeled DRP2 configuration register %#x", off)
	}
	d.words[off] = uint16(v)
	return nil
}

func drpConfigOffset(off uint32) bool {
	// Decoded fields of TI T_DRP_REGS_STR used by the F3's cold-start tables.
	switch off {
	case 0x106, 0x110, 0x11e, 0x12a, 0x140, 0x142, 0x16c: // digital oscillator
	case 0x204, 0x210, 0x212, 0x22c, 0x238, 0x250, 0x258, 0x25a, 0x264, 0x266, 0x2b8: // receiver
	case 0x310, 0x312, 0x314, 0x400, 0x408, 0x40c: // transmitter and clock
	case 0x440, 0x450, 0x454, 0x480, 0x484, 0x488, 0x48a: // DCXO configuration
	case 0x500, 0x502, 0x634, 0x636, 0x900, 0x904, 0x906, 0x90a: // script and test mux
	case 0x1e00, 0x1e28, 0x1e44, 0x1e48, 0x1e4c, 0x1e50, 0x1e5c, 0x1e68: // pointers and analog controls
	default:
		return off >= 0x2c0 && off <= 0x308 || // receiver filter taps and DTX controls
			off >= 0x508 && off < 0x548 || // sixteen 32-bit script pointers
			off >= 0x1e18 && off <= 0x1e24 // RX/TX bounds and interrupt configuration
	}
	return true
}

func mapDRPLoader(bus *system.Bus, d *drpLoader) error {
	if err := bus.MapMMIO("drp2", 0xffff0000, 0x2000, d); err != nil {
		return err
	}
	// The sequencer uses its own addresses for these two regions. These are
	// the corresponding physical windows on the MCU side of the wrapper.
	if err := bus.MapRAM("drp2-shared", 0xffff2000, 0x1000); err != nil {
		return err
	}
	return bus.MapRAM("drp2-script", 0xffff4000, 0x1000)
}
