package f3

import (
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// The register map follows the LoCosto ARM memory map. Only registers with
// implemented power-on behavior are decoded, including the SRAM interface,
// peripheral clock gating, GPIO muxes and idle interrupt/DMA configuration.
// There are no pending external interrupts at power on.
type resetRegisters struct {
	clock   *locoClock
	base    uint32
	latched map[uint32]uint32
}

func (d *resetRegisters) Reset() error {
	clear(d.latched)

	switch d.base {
	case 0xfffef01c:
		d.latched[d.base+2] = 4 // SIM I/O power-down at reset, SWPU092J table 18-3
	case 0xfffe4800, 0xfffe5000, 0xfffe5800:
		d.latched[d.base+0x18] = 0xffff
	}
	return nil
}

// Unimplemented addresses and access widths cause a bus fault.
func resetRegister(addr uint32, width system.Width) bool {
	if width == system.Width8 {
		switch addr {
		case 0xfffe4816, 0xfffe5016, 0xfffe5816, 0xfffffd04, 0xfffef020, 0xfffe926d, 0xfffe921c, 0xfffef184, 0xffff7280:
			return true // DSP reset, debug selector and pad mux
		}
	}
	if width == system.Width32 {
		switch addr {
		case 0x09700010, 0x09900030, 0x09e00010, 0xfffef01c, 0xfffef158, 0xfffef17c, 0xfffffb04, 0xfffffb10, 0xffffb810:
			return true
		}
	}
	if width != system.Width16 {
		return false
	}
	switch {
	case addr >= 0xfffef100 && addr <= 0xfffef1e6 && addr%2 == 0:
		return true // pin multiplexing
	case addr >= 0xfffffaa0 && addr < 0xfffffaaa && addr%2 == 0:
		return true // secure IRQ levels 0..4
	}
	switch addr {
	case 0xfffef01c, 0xfffef01e, 0xffff9800, 0xffffff08, 0xffffa810, 0xfffe0806,
		0xfffffd00, 0xfffffd02, 0xfffffd0c, 0xfffffd0e, 0xfffffd10,
		0xfffffa80, 0xfffffa88, 0xfffffa94,
		0xfffffb00, 0xfffffb02, 0xfffffb0e, 0xfffffb2e, 0xfffff900, 0xfffff902, 0xfffff904,
		0xffffe802, 0xffffec00, 0xffffec04, 0xffffec06, 0xffffec08, 0xffffec0a,
		0xfffe2000, 0xfffe2002, 0xfffe2010, 0xfffe2014, 0xfffe2016,
		0xfffe201c, 0xfffe201e, 0xfffe2020, 0xfffe2022, 0xfffe2024, 0xfffe2026, 0xfffe2028,
		0xfffe3800, 0xfffe6800:
		return true
	}
	for _, bank := range []uint32{0xfffe4800, 0xfffe5000, 0xfffe5800} {
		switch addr - bank {
		case 0, 2, 4, 6, 0x16, 0x18, 0x1e, 0x22:
			return true
		}
	}
	return false
}

func (d *resetRegisters) Read(offset uint32, width system.Width) (uint32, error) {
	a := d.base + offset
	if !resetRegister(a, width) {
		return 0, fmt.Errorf("undefined LoCosto register %#x/%d", a, width)
	}
	switch a {
	case 0xfffef01c:
		if width == system.Width32 {
			return d.latched[a] | d.latched[a+2]<<16, nil
		}
		return d.latched[a], nil
	case 0xfffffd00:
		if d.clock.halt != nil && !d.clock.gated {
			return d.latched[a] | 1, nil
		}
		return d.latched[a], nil
	case 0xffff9800:
		// Bit 0 is read-only lock status. Acquisition is synchronous in the
		// functional model, with bit 4 selecting lock versus bypass.
		v := d.latched[a]
		return v&^1 | ((v >> 4) & 1), nil
	case 0xfffe4800, 0xfffe5000, 0xfffe5800:
		// Output pins follow their latch. The idle board has no externally
		// asserted GPIO input on these banks.
		return d.latched[a+2] &^ d.latched[a+4] & 0xffff, nil
	case 0xffffec08, 0xfffffa94:
		return 0, nil // idle DMA reset requests and interrupt agreements have completed
	}
	return d.latched[a], nil
}

func (d *resetRegisters) Write(offset uint32, width system.Width, v uint32) error {
	a := d.base + offset
	if !resetRegister(a, width) {
		return fmt.Errorf("undefined LoCosto register %#x/%d", a, width)
	}
	switch a {
	case 0xfffe4816, 0xfffe5016, 0xfffe5816:
		if width == system.Width8 {
			v = (d.latched[a] & 0xff00) | (v & 0xff)
		}
	case 0xfffe4822, 0xfffe5022, 0xfffe5822:
		d.latched[a-4] &^= v
		return nil
	case 0xfffe481e, 0xfffe501e, 0xfffe581e:
		return fmt.Errorf("write to GPIO interrupt status")
	case 0xfffef01c:
		if width == system.Width32 {
			d.latched[a+2] = v >> 16 & 7
		}
		v &= 0xffff
	case 0xfffef01e:
		v &= 7
	case 0xfffffb0e:
		// Upper half of EMIF_CS2: BTWST [9:6], MEM_MOD [2:0].
		// Table 11-26 of SWPU092J reserves [5:3], including the bit
		// touched by the guest's DSP driver.
		v &= 0x3c7
	case 0xfffffd00:
		if d.latched[a]&1 != 0 && v&1 == 0 {
			d.clock.gated = true
			d.clock.halt.Request()
		}
	case 0xffffb810:
		// Cold boot sets API_RHEA_CNTL.ADAPT0. An aligned ARM word
		// contains I2C1_SYSC and I2C1_CON as two little-endian halfwords.
		// SRST self-clears; reserved SYSC and CON bits read zero.
		if v>>16&^uint32(i2cEnable) != 0 {
			return fmt.Errorf("unmodeled external I2C transfer %#x", v>>16)
		}
		v &= uint32(i2cEnable) << 16

	case 0xffffec08:
		// Reset each selected idle channel; active transfers are unsupported.
		if v&^0x3f != 0 {
			return fmt.Errorf("undefined DMA reset mask %#x", v)
		}
		if v&1 != 0 {
			d.latched[0xffffe802] = 0
		}
	case 0xffffe802:
		if v != 0 {
			return fmt.Errorf("unmodeled DMA channel control %#x", v)
		}
	case 0xffffff08:
		if v != 0 {
			return fmt.Errorf("unmodeled MPU protection control %#x", v)
		}
	case 0xfffe3800, 0xfffe6800:
		if v&1 != 0 {
			return fmt.Errorf("unmodeled hardware timer start")
		}
	case 0xfffe4800, 0xfffe5000, 0xfffe5800:
		return fmt.Errorf("write to GPIO inputs")
	}
	d.latched[a] = v
	return nil
}

func mapLoCostoResetDevices(bus *system.Bus, clock *locoClock) error {
	for i, base := range []uint32{0xfffff800, 0xfffff880} {
		w := &locoWatchdog{}
		w.Reset()
		if err := bus.MapMMIO(fmt.Sprintf("watchdog%d", i+1), base, 6, w); err != nil {
			return err
		}
		clock.watchdogs[i] = w
	}
	for _, b := range []struct {
		name       string
		base, size uint32
	}{
		{"camera-clock", 0x09700010, 4}, {"des-clock", 0x09900030, 4}, {"spi-clock", 0x09e00010, 4},
		{"ulpd", 0xfffe2000, 0x2a}, {"timer1", 0xfffe3800, 2}, {"timer2", 0xfffe6800, 2},
		{"gpio1", 0xfffe4800, 0x24}, {"gpio2", 0xfffe5000, 0x24}, {"gpio3", 0xfffe5800, 0x24},
		{"io-config", 0xfffef01c, 4}, {"pin-mux", 0xfffef100, 0xe8}, {"dpll", 0xffff9800, 2},
		{"dma", 0xffffe800, 0x40c},
		{"rhea", 0xfffff900, 6}, {"secure-irq", 0xfffffa80, 0x2a},
		{"usim-irq-mask", 0xffffa810, 2}, {"drp-rx-irq-mask", 0xfffe0806, 2},
		{"uart1-switch-config", 0xffff7280, 1},
		{"i2c1-power", 0xffffb810, 4},
		{"chip-debug", 0xfffef020, 1}, {"debug-test-select", 0xfffe921c, 1}, {"debug-view", 0xfffe926d, 1},
		{"memif", 0xfffffb00, 0x30}, {"clock", 0xfffffd00, 0x12}, {"mpu", 0xffffff08, 2},
	} {
		d := &resetRegisters{base: b.base, latched: make(map[uint32]uint32), clock: clock}
		d.Reset()
		if err := bus.MapMMIO(b.name, b.base, b.size, d); err != nil {
			return err
		}
	}
	return nil
}
