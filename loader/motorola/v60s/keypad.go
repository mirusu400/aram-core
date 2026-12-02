package v60s

import "fmt"

const keySenseIRQ = 1 << 13

// Starting the board holds the handset's active-low power switch for three
// seconds on its 9.6 MHz instruction timeline. The other contacts idle high.
const powerOnHold = 3 * 9_600_000

// The DL keypad's contact table at 0x003ba858 contains 30 scan words. A
// connected key grounds two of the nine pins spread across GPIO728/72c.
var keyContacts = [...]struct {
	name string
	scan uint16
}{
	{"digit-1", 0xfffc}, {"digit-2", 0xfffa}, {"digit-3", 0xfff6},
	{"digit-4", 0xffee}, {"digit-5", 0xffde}, {"digit-6", 0xffbe},
	{"digit-7", 0xfff9}, {"digit-8", 0xfff5}, {"digit-9", 0xffed},
	{"star", 0xffdd}, {"digit-0", 0xffbd}, {"pound", 0xfff3},
	{"menu", 0xffb7}, {"send", 0xffeb}, {"end", 0xffdb},
	{"soft-left", 0xffe7}, {"soft-right", 0xffbb},
	{"up", 0xffd7}, {"down", 0xffcf}, {"ok", 0xff7b},
	{"volume-up", 0xffaf}, {"volume-down", 0xff7e},
}

type keypad struct {
	held        uint32
	bootElapsed uint64
}

func (k *keypad) gpio(offset, pins uint32) uint32 {
	scan := uint16(0xffff)
	for index, contact := range keyContacts {
		if k.held&(1<<index) != 0 {
			scan &= contact.scan
		}
	}
	if offset == 0x72c {
		return pins&^0x1f | uint32(scan&0x1f)
	}
	value := pins&^0x1f | uint32(scan>>4&0x1e)
	if k.bootElapsed >= powerOnHold {
		value |= 1
	}
	return value
}

func (b *Board) Controls() []string {
	keys := make([]string, 0, len(keyContacts))
	for _, contact := range keyContacts {
		keys = append(keys, contact.name)
	}
	return keys
}

// SetKey drives the physical inputs. The DL ISR acknowledges the first
// contact and schedules the firmware's own three-sample debounce timer.
func (b *Board) SetKey(name string, pressed bool) error {
	for index, contact := range keyContacts {
		if name != contact.name {
			continue
		}
		mask := uint32(1) << index
		held := b.msm.keys.held
		if pressed {
			b.msm.keys.held |= mask
			if held == 0 {
				b.msm.values[0xc80] |= keySenseIRQ
				return b.msm.signalIRQ()
			}
		} else {
			b.msm.keys.held &^= mask
		}
		return nil
	}
	return fmt.Errorf("unsupported V60s key %q", name)
}
