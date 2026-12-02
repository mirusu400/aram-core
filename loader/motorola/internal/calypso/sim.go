package calypso

import (
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// TI CAL207 chapter 25. The synchronous module clock is derived from 13 MHz.
// SIM character timing below is expressed in 52 MHz board cycles.
const (
	simNoATR    = 1 << 0
	simWaitTime = 1 << 1
	simOverflow = 1 << 2
	simTX       = 1 << 3
	simRX       = 1 << 4
)

type simController struct {
	clock                                    *BootClock
	card                                     *OfflineSIM
	cmd, config, timing, flags, mask, lastTX uint16
	txReady, rxReady, noATR, waitUntil       uint64
	wire, fifo                               []byte
}

func mapSIM(bus *system.Bus, c *BootClock) error {
	d := &simController{clock: c}
	d.Reset()
	c.sim = d
	return bus.MapMMIO("sim-reader", 0xfffe0000, 0x12, d)
}

func (d *simController) Reset() error {
	*d = simController{clock: d.clock, card: d.card, config: 0xc, timing: 0x940, mask: 0x3f}
	return nil
}

func (d *simController) signal(event uint16) {
	if d.flags&event == 0 && d.mask&event == 0 {
		d.clock.pending |= 1 << 6
	}
	d.flags |= event
}

func (d *simController) simClockPeriod() uint64 {
	if d.config&0x20 != 0 {
		return 32
	}
	return 16
}

func (d *simController) etu() uint64 {
	etu := uint64(372)
	if d.config&0x80 != 0 {
		etu = 64
	}
	if d.config&0x10 != 0 {
		etu = 4
	}
	return etu * d.simClockPeriod()
}

func (d *simController) characterTime() uint64 { return 12 * d.etu() }

func (d *simController) receiveLevel() {
	threshold := int((d.config>>11)&15) + 1
	if len(d.fifo) >= threshold {
		d.signal(simRX)
	} else {
		d.flags &^= simRX
	}
}

func (d *simController) advance() {
	now := d.clock.elapsed
	if d.txReady != 0 && now >= d.txReady {
		d.txReady = 0
		if d.config&4 != 0 {
			d.signal(simTX)
		}
	}
	if d.noATR != 0 && now >= d.noATR {
		d.noATR = 0
		d.signal(simNoATR)
	}
	if d.waitUntil != 0 && now >= d.waitUntil {
		d.waitUntil = 0
		d.signal(simWaitTime)
	}
	if d.config&4 != 0 || d.rxReady == 0 || now < d.rxReady {
		return
	}
	for len(d.wire) > 0 && now >= d.rxReady {
		if len(d.fifo) < 16 {
			d.fifo = append(d.fifo, d.wire[0])
		} else {
			d.signal(simOverflow)
		}
		// WI in CONF2 is measured in 960 * D ETUs, where D=8
		// for the fast 512/8 mode.
		factor := uint64(1)
		if d.config&0x80 != 0 {
			factor = 8
		}
		d.waitUntil = d.rxReady + uint64(d.timing>>8)*960*factor*d.etu()
		d.wire = d.wire[1:]
		d.rxReady += d.characterTime()
	}
	if len(d.wire) == 0 {
		d.rxReady = 0
	}
	d.receiveLevel()
}

func (d *simController) Read(off uint32, w system.Width) (uint32, error) {
	if w != system.Width16 {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 0:
		return uint32(d.cmd), nil
	case 2:
		// These sockets have no mechanical card-detect switch. Presence is
		// established by receiving an answer to reset through the I/O contact.
		v := uint32(2)
		if len(d.fifo) == 0 {
			v |= 8
		}
		if len(d.fifo) == 16 {
			v |= 4
		}
		return v, nil
	case 4:
		return uint32(d.config), nil
	case 6:
		return uint32(d.timing), nil
	case 8:
		v := d.flags
		d.flags &^= simNoATR | simWaitTime | simOverflow
		return uint32(v), nil
	case 10:
		if len(d.fifo) == 0 {
			return 0, nil
		}
		v := d.fifo[0]
		d.fifo = d.fifo[1:]
		d.receiveLevel()
		return uint32(v) | 0x100, nil // parity OK
	case 12:
		return uint32(d.lastTX), nil
	case 14:
		return uint32(d.mask), nil
	case 16:
		return 0, nil
	}
	return 0, fmt.Errorf("unknown Calypso SIM register %#x", off)
}

func (d *simController) stop() {
	d.txReady, d.rxReady, d.noATR, d.waitUntil = 0, 0, 0, 0
	d.wire, d.fifo = nil, nil
	d.flags = 0
}

func (d *simController) startReset() {
	d.stop()
	if d.cmd&0x10 == 0 {
		return
	}
	now := d.clock.elapsed
	if d.card == nil || !d.clock.iota.simPowered() {
		d.noATR = now + 40_000*d.simClockPeriod()
		return
	}
	d.card.reset()
	d.wire = []byte{0x3b, 0x00} // ISO 7816-3 direct convention, T=0, no historical bytes
	d.rxReady = now + 8_000*d.simClockPeriod()
}

func (d *simController) Write(off uint32, w system.Width, value uint32) error {
	if w != system.Width16 {
		return system.ErrInvalidWidth
	}
	v := uint16(value)
	switch off {
	case 0:
		if v&2 != 0 {
			d.Reset()
		}
		d.cmd = v & 0x10
		if v&4 != 0 || d.cmd == 0 {
			d.stop()
		}
		if v&9 != 0 {
			d.startReset()
		}
	case 4:
		old := d.config
		d.config = v
		if v&4 == 0 {
			d.flags &^= simTX
		} else {
			d.waitUntil = 0
		}
		// The handset selects bypass, activates VCC and CLK, and releases
		// the card's reset pin. Both commands and the physical pin can reset it.
		if old&0x400 == 0 && v&0x500 == 0x500 {
			d.startReset()
		}
		d.receiveLevel()
	case 6:
		d.timing = v
	case 12:
		if d.cmd&0x10 == 0 || d.config&4 == 0 {
			return fmt.Errorf("Calypso SIM transmitter is disabled")
		}
		d.lastTX = v & 0xff
		d.flags &^= simTX
		d.txReady = d.clock.elapsed + d.characterTime()
		if d.card != nil && d.clock.iota.simPowered() {
			reply := d.card.exchangeByte(byte(v))
			if len(reply) > 0 {
				d.wire = append(d.wire, reply...)
				d.rxReady = d.txReady + d.characterTime()
			}
		}
	case 14:
		old := d.mask
		d.mask = v & 0x3f
		if d.flags&old&^d.mask != 0 {
			d.clock.pending |= 1 << 6
		}
	default:
		return fmt.Errorf("unsupported Calypso SIM write %#x", off)
	}
	return nil
}

// ConnectSIM attaches the removable card to the newly powered reader.
func (c *BootClock) ConnectSIM(card *OfflineSIM) { c.sim.card = card }
