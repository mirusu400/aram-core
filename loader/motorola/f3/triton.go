package f3

import "fmt"

// triton models the paged register interface of TWL3031 on the F3's dedicated
// I2C bus. Page 0 contains AUX and interrupts, 1 contains RTC and power, and
// 2 contains the audio registers. Each write transaction starts with an
// address. A repeated-start read uses the existing address pointer.
type triton struct {
	page, pointer byte
	regs          [3][256]byte
}

func (t *triton) reset() {
	*t = triton{}
	// A fresh board starts after the main battery has powered a discharged
	// VBACKUP capacitor. Both date banks reset to January 1.
	t.regs[1][0x03], t.regs[1][0x04] = 1, 1
	t.regs[1][0x0b], t.regs[1][0x0c] = 1, 1
	t.regs[1][0x11] = 0x80                        // RTC_STATUS_REG.POWER_UP
	t.regs[1][0x15] = 0x27                        // RTC_RES_PROG_REG
	t.regs[1][0x1b] = 0x1f                        // P2_CFG_TRANSITION reset bits
	t.regs[1][0x1c] = 0x17                        // P3_CFG_TRANSITION reset bits
	t.regs[1][0x1e] = 0x80                        // VBATOK, charger and power button released
	t.regs[0][0xf6], t.regs[0][0xf7] = 0xff, 0xff // INT2 P1 mask
	t.regs[0][0xfa], t.regs[0][0xfb] = 0xff, 0xff // INT2 P2 mask
}

// These are the register banks addressed by the boot firmware's initial
// shadow-register sweep. Offsets outside the banks remain visible faults.
// Uncharacterized configuration latches are initialized to zero; the model
// does not provide analog samples, oscillator timing, or a running RTC.
func (t *triton) mapped() bool {
	a := t.pointer
	switch t.page {
	case 0:
		return a <= 0x11 || a >= 0x1a && a <= 0x1f || a >= 0x28 && a <= 0x8d || a >= 0xd0 && a <= 0xeb || a >= 0xf4
	case 1:
		return a <= 0x93
	case 2:
		return a <= 0x11 || a >= 0x1a && a <= 0x1f || a >= 0xa0 && a <= 0xd1
	}
	return false
}

func (t *triton) get() (byte, error) {
	a := t.pointer
	if a == 0xff {
		t.pointer++
		return t.page, nil
	}
	if !t.mapped() {
		return 0, fmt.Errorf("unmodeled Triton read on page %d at %#x", t.page, a)
	}
	t.pointer++
	return t.regs[t.page][a], nil
}

func (t *triton) put(v byte) error {
	a := t.pointer
	if a == 0xff {
		if v >= byte(len(t.regs)) {
			return fmt.Errorf("unmodeled Triton page %d", v)
		}
		t.page = v
	} else {
		if !t.mapped() {
			return fmt.Errorf("unmodeled Triton write on page %d at %#x", t.page, a)
		}
		switch {
		case t.page == 1 && a == 0x11:
			// Only the POWER_UP and ALARM flags are writable (W1C).
			t.regs[1][a] &^= v & 0xc0
		case t.page == 1 && a == 0x1e:
			// STS_HW_CONDITIONS is driven by pins.
		case t.page == 0 && (a == 0xf4 || a == 0xf5):
			// Any write to either P1 status register acknowledges both.
			t.regs[0][0xf4], t.regs[0][0xf5] = 0, 0
		case t.page == 0 && (a == 0xf8 || a == 0xf9):
			t.regs[t.page][a] &^= v
		default:
			t.regs[t.page][a] = v
		}
	}
	t.pointer++
	return nil
}
