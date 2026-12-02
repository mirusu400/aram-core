package calypso

import "encoding/binary"

// OfflineSIM is a local GSM Phase 2 test card. The file tree and T=0
// instructions follow 3GPP TS 51.011 sections 9 and 10. Its IMSI is in the
// test PLMN 001-01, with no subscription or network authentication algorithm.
type OfflineSIM struct {
	files         map[uint16]*simFile
	dir, selected uint16
	command       []byte
}

const (
	masterFile       uint16 = 0x3f00
	gsmDirectory     uint16 = 0x7f20
	telecomDirectory uint16 = 0x7f10
)

type simFile struct {
	parent                uint16
	data                  []byte
	writable, invalidated bool
}

func NewOfflineSIM() *OfflineSIM {
	card := &OfflineSIM{files: map[uint16]*simFile{
		0x2fe2: {parent: masterFile, data: []byte{0x98, 0x10, 0x10, 0, 0, 0, 0, 0, 0, 0xf1}}, // ICCID
		0x6f07: {parent: gsmDirectory, data: []byte{8, 0x09, 0x10, 0x10, 0, 0, 0, 0, 0x10}},  // IMSI 001010000000001
		0x6f05: {parent: gsmDirectory, data: []byte{1, 0xff}, writable: true},                // language preference
		0x6fae: {parent: gsmDirectory, data: []byte{2}},                                      // Phase 2
		0x6f38: {parent: gsmDirectory, data: make([]byte, 8)},                                // SIM service table
		0x6f78: {parent: gsmDirectory, data: []byte{0, 1}},                                   // access class 0
		0x6f7b: {parent: gsmDirectory, data: []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, writable: true},
		0x6f31: {parent: gsmDirectory, data: []byte{10}},                                                                            // home PLMN search period
		0x6f7e: {parent: gsmDirectory, data: []byte{0xff, 0xff, 0xff, 0xff, 0x00, 0xf1, 0x10, 0xff, 0xfe, 0xff, 1}, writable: true}, // location update required
		0x6f20: {parent: gsmDirectory, data: []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 7}, writable: true},             // no valid ciphering key
		0x6fad: {parent: gsmDirectory, data: []byte{0, 0, 0, 2}},                                                                    // normal operation, two-digit MNC
		0x6f74: {parent: gsmDirectory, data: make([]byte, 16), writable: true},                                                      // broadcast control channels
	}}
	card.reset()
	return card
}

func (c *OfflineSIM) reset() {
	c.dir, c.selected = masterFile, masterFile
	c.command = nil
}

func (c *OfflineSIM) selectFile(id uint16) bool {
	switch id {
	case masterFile, gsmDirectory, telecomDirectory:
		c.dir = id
	default:
		if f := c.files[id]; f == nil || f.parent != c.dir {
			return false
		}
	}
	c.selected = id
	return true
}

func (c *OfflineSIM) fileInfo(id uint16) []byte {
	if file := c.files[id]; file != nil {
		size := len(file.data)
		// Three access-condition bytes, lifecycle status, length of remaining
		// data, transparent EF structure and no fixed record length.
		info := []byte{0, 0, byte(size >> 8), byte(size), byte(id >> 8), byte(id), 4, 0, 0x0f, 0xff, 0xff, 1, 2, 0, 0}
		if file.writable {
			info[8], info[10] = 0, 0
		}
		if file.invalidated {
			info[11] = 0
		}
		return info
	}
	info := []byte{0, 0, 0, 0, byte(id >> 8), byte(id), 2, 0, 0, 0, 0, 0, 9, 0xb1, 0, 0, 4, 0, 0x83, 0x8a, 0x83, 0x8a}
	if id == masterFile {
		info[6] = 1
		info[14] = 2
	}
	for _, f := range c.files {
		if f.parent == id {
			info[15]++
		}
	}
	// Directory file characteristics: 1.8 V, clock stop allowed, CHV1
	// disabled at personalization (TS 51.011 section 9.2.1).
	return info
}

func success(ins byte, data []byte, length int) []byte {
	if length > len(data) {
		return []byte{0x6c, byte(len(data))}
	}
	out := make([]byte, 1, 1+length+2)
	out[0] = ins
	out = append(out, data[:length]...)
	return append(out, 0x90, 0)
}

// exchangeByte handles the T=0 five-byte header followed by the body for an
// outgoing command. The procedure byte requests data or announces a response.
func (c *OfflineSIM) exchangeByte(v byte) []byte {
	c.command = append(c.command, v)
	if len(c.command) < 5 {
		return nil
	}
	m := c.command
	ins, n := m[1], int(m[4])
	if m[0] != 0xa0 {
		c.command = nil
		return []byte{0x6e, 0}
	}
	if ins == 0xa4 || ins == 0xd6 {
		if n == 0 || ins == 0xa4 && n != 2 {
			c.command = nil
			return []byte{0x67, 0}
		}
		if len(m) == 5 {
			return []byte{ins}
		}
		if len(m) < 5+n {
			return nil
		}
	}
	c.command = nil
	file := c.files[c.selected]
	switch ins {
	case 0xa4: // SELECT
		if !c.selectFile(binary.BigEndian.Uint16(m[5:])) {
			return []byte{0x94, 4}
		}
		return []byte{0x9f, byte(len(c.fileInfo(c.selected)))}
	case 0xf2, 0xc0: // STATUS or GET RESPONSE
		id := c.selected
		if ins == 0xf2 {
			id = c.dir
		}
		if n == 0 {
			n = 256
		}
		return success(ins, c.fileInfo(id), n)
	case 0xb0, 0xd6: // READ BINARY or UPDATE BINARY
		if file == nil {
			return []byte{0x94, 0}
		}
		if file.invalidated {
			return []byte{0x98, 0x10}
		}
		offset := int(binary.BigEndian.Uint16(m[2:4]))
		if ins == 0xb0 && n == 0 {
			n = 256
		}
		if offset+n > len(file.data) {
			return []byte{0x94, 2}
		}
		if ins == 0xb0 {
			return success(ins, file.data[offset:], n)
		}
		if !file.writable {
			return []byte{0x98, 4}
		}
		copy(file.data[offset:], m[5:])
		return []byte{0x90, 0}
	case 0x04, 0x44: // INVALIDATE or REHABILITATE
		if file == nil || !file.writable {
			return []byte{0x98, 4}
		}
		file.invalidated = ins == 0x04
		return []byte{0x90, 0}
	default:
		return []byte{0x6d, 0}
	}
}
