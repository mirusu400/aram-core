package f3

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"github.com/mirusu400/aram-core/system"
)

const dspBase uint32 = 0xffd00000
const dspMailbox = 0xffe
const dspReady = 1
const dspBlock = 2
const dspSelect = 4

// DSPStatus uses C54x word addresses. Blocks and words count acknowledged
// payload transfers. PC is the current program address after launch.
type DSPStatus struct {
	DownloadedWords uint32
	Blocks          uint32
	PC              uint32
	NeedsProgramROM bool
}

type leadDSP struct {
	DSPStatus
	ram           [32 * 1024]byte
	program, data map[uint32]uint16
	held, loader  bool
	space         uint16
}

func (d *leadDSP) Reset() error {
	*d = leadDSP{}
	return nil
}

func (d *leadDSP) resetLine(asserted bool) error {
	if asserted {
		d.held = true
		d.loader = false
		d.DSPStatus = DSPStatus{}
		return nil // DSP reset does not erase the dual-access RAM
	}
	if !d.held {
		return nil
	}
	d.held = false
	// The MCU-installed C54x helper has three COFF sections. Only this
	// identified program is serviced via TI's LEAD download protocol.
	h := sha256.New()
	for _, span := range [][2]int{{0, 0x62}, {0xc00, 0xc52}, {0xf00, 0xf08}} {
		h.Write(d.ram[span[0]:span[1]])
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != "ab41211eedc8646e03e10918ac4dea42c6f76e422bd55176720bf16f06952835" {
		return fmt.Errorf("unrecognized F3 DSP download helper")
	}
	d.program = make(map[uint32]uint16)
	d.data = make(map[uint32]uint16)
	d.space = 0
	d.loader = true
	d.setWord(dspMailbox, dspReady)
	return nil
}

func (d *leadDSP) word(off int) uint16       { return binary.LittleEndian.Uint16(d.ram[off:]) }
func (d *leadDSP) setWord(off int, v uint16) { binary.LittleEndian.PutUint16(d.ram[off:], v) }

func (d *leadDSP) Read(off uint32, w system.Width) (uint32, error) {
	// TI Layer 1 initializes these host control/parameter words in the NDB
	// and parameter block. Other words may already depend on on-chip code.
	hostControl := false
	if w == system.Width16 {
		switch off {
		case 0x1ae, 0x20c: // d_tch_mode, d_audio_init
			hostControl = true
		case 0x314, 0x316, 0x31a: // d_background_enable, abort, max_background
			hostControl = true
		case 0x8fe: // d_gsm_bgd_mgt
			hostControl = true
		}
	}
	if d.NeedsProgramROM && !hostControl {
		return 0, fmt.Errorf("DSP at unavailable PROM0 word %#06x after %d blocks (%d words)", d.PC, d.Blocks, d.DownloadedWords)
	}
	if uint64(off)+uint64(w) > uint64(len(d.ram)) {
		return 0, system.ErrInvalidWidth
	}
	switch w {
	case system.Width8:
		return uint32(d.ram[off]), nil
	case system.Width16:
		return uint32(d.word(int(off))), nil
	case system.Width32:
		return binary.LittleEndian.Uint32(d.ram[off:]), nil
	}
	return 0, system.ErrInvalidWidth
}

func (d *leadDSP) Write(off uint32, w system.Width, v uint32) error {
	if uint64(off)+uint64(w) > uint64(len(d.ram)) {
		return system.ErrInvalidWidth
	}
	switch w {
	case system.Width8:
		d.ram[off] = byte(v)
	case system.Width16:
		d.setWord(int(off), uint16(v))
	case system.Width32:
		binary.LittleEndian.PutUint32(d.ram[off:], v)
	default:
		return system.ErrInvalidWidth
	}
	if !d.loader || off > dspMailbox || off+uint32(w) < dspMailbox+2 {
		return nil
	}
	switch v := d.word(dspMailbox); v {
	case dspSelect:
		space := d.word(0)
		if space > 1 {
			return fmt.Errorf("unknown LEAD download space %d", space)
		}
		d.space = space
	case dspBlock:
		n := uint32(d.word(0xffa))
		lo := uint32(d.word(0xffc))
		if n == 0 {
			// The loader branches through the low 16 bits. The host leaves the
			// extended page of the previous section in the mailbox.
			d.loader = false
			d.PC = lo
			return d.runPatch()
		}
		if n > 0x7f0 || lo+n > 0x10000 {
			return fmt.Errorf("invalid LEAD block at %#04x (%d words)", lo, n)
		}
		base := uint32(d.word(0xff8))<<16 | lo
		dst := d.program
		if d.space != 0 {
			dst = d.data
		}
		for i := uint32(0); i < n; i++ {
			dst[base+i] = d.word(int(2 * i))
		}
		d.DownloadedWords += n
		d.Blocks++
	default:
		return fmt.Errorf("unknown LEAD download command %d", v)
	}
	d.setWord(dspMailbox, dspReady)
	return nil
}

// SPRU172C: ST #lk,*(#abs) followed by an absolute B in the production
// patch. Execute only decoded instructions in downloaded program memory.
func (d *leadDSP) runPatch() error {
	for step := 0; step < 1024; step++ {
		op, ok := d.program[d.PC]
		if !ok {
			if d.PC >= 0x7000 && d.PC <= 0xdfff {
				d.NeedsProgramROM = true
				return nil
			}
			return fmt.Errorf("unmapped DSP program word %#06x", d.PC)
		}
		arg, ok := d.program[d.PC+1]
		if !ok {
			return fmt.Errorf("missing DSP operand at %#x", d.PC+1)
		}
		switch op {
		case 0x76f8:
			val, ok := d.program[d.PC+2]
			if !ok {
				return fmt.Errorf("missing DSP immediate at %#x", d.PC+2)
			}
			switch {
			case arg >= 0x0800 && arg < 0x4800:
				d.setWord(int(arg-0x0800)*2, val)
			case arg >= 0x60 && arg < 0x0800 || arg >= 0x4800 && arg < 0x7000:
				d.data[uint32(arg)] = val
			default:
				return fmt.Errorf("unmodeled DSP data target %#x at PC %#x", arg, d.PC)
			}
			d.PC += 3
		case 0xf073:
			d.PC = uint32(arg)
		default:
			return fmt.Errorf("unmodeled DSP instruction %#04x at word %#06x", op, d.PC)
		}
	}
	return fmt.Errorf("DSP patch exceeded its startup instruction budget")
}
