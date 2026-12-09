package ktf

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

// Inotia's quest-reward builder is handed the reward text handle by value:
// its only caller sets the text to "" and passes the handle's current value.
// The builder appends each reward line with the title's concatenation helper,
// which moves the string to a new block of the title's own heap, and frees the
// old block, whenever the old block is too small. The builder keeps the moved
// handle in r8 and never hands it back, so the caller is left holding a freed
// block. The reward box then formats "보상을 받았습니다.&%s" from that block
// every frame into a scratch string.
//
// The text block is only too small when the last dialog before the reward was
// short, which is typical right after loading a save. Once the scratch string
// grows, the title's first-fit allocator can give it the freed text block: the
// formatter then copies a string onto itself and runs until it leaves the heap
// at 0x12000000 (issue #679). A handset runs the same title allocator, so this
// is the title's own use-after-free; the heap layout decides whether it shows.
//
// The repair makes the builder store its final handle through the caller's
// handle variable before returning. The caller keeps that variable's address
// in r4, which the builder saved at [sp, #16]. The epilogue room comes from
// rewriting the trailing '&' check: a byte compare replaces the shifted one,
// the strip call falls through into the new epilogue, and the two early exits
// branch to it.
//
// The builder is found by its instruction shape rather than by the client's
// digest, so a modified or rebuilt client that still carries this builder is
// repaired too. The shape is the builder's SHA-256 with the parts a rebuild or
// a small edit may move masked out: call offsets, literal pool offsets and
// 8-bit immediates. It was taken from package client 390284cd…44fc, where the
// builder starts at client offset 0x47090. Registers, control flow and every
// instruction the repair rewrites must still match exactly, and every call to
// the builder must pass a handle loaded from the variable r4 points at.
const (
	inotiaRewardBuilderSize  = 0x210
	inotiaRewardBuilderShape = "9289ddc3fc5f4b7e51b3c8f6608ad8a6d72ea84c3095fdf950231bfbc7f53fe8"

	inotiaRewardTrailingCheck    = 0xaa   // the '&' check, relative to the builder
	inotiaRewardStripCall        = 0x1a   // bl to the truncate helper, within the tail
	inotiaRewardRepairedStripBL  = 0x0e   // the same call in the repaired tail
	inotiaRewardCallerLoadHandle = 0x6821 // ldr r1, [r4]
	inotiaRewardCallerSetOwner   = 0x1c00 // adds r0, rN, #0
	inotiaRewardCallerOwnerMask  = 0xffc7
)

// inotiaRewardTrailingCheckPrefix finds candidate builders cheaply: the '&'
// compare, its branch to the strip call and the epilogue's first instruction.
var inotiaRewardTrailingCheckPrefix = []byte{0x98, 0x22, 0x00, 0x06, 0x92, 0x05, 0x90, 0x42, 0x04, 0xd0, 0x02, 0xb0}

// inotiaRewardHandleSites are relative to the builder. In the tail, the bytes
// of the strip call are shown for the reference client; they are not compared
// and the repaired call is encoded to the target the original names.
var inotiaRewardHandleSites = [...]struct {
	offset            int
	original, patched []byte
}{
	{
		0x90,
		[]byte{0x10, 0xd0}, // beq epilogue (no text)
		[]byte{0x14, 0xd0}, // beq the new epilogue
	},
	{
		0x9c,
		[]byte{0x0a, 0xdd}, // ble epilogue (empty text)
		[]byte{0x0e, 0xdd}, // ble the new epilogue
	},
	{
		inotiaRewardTrailingCheck,
		[]byte{
			0x98, 0x22, // movs r2, #0x98
			0x00, 0x06, // lsls r0, r0, #24
			0x92, 0x05, // lsls r2, r2, #22: '&' << 24
			0x90, 0x42, // cmp r0, r2
			0x04, 0xd0, // beq strip
			0x02, 0xb0, // add sp, #8
			0x18, 0xbc, // pop {r3, r4}
			0x98, 0x46, // mov r8, r3
			0xa2, 0x46, // mov r10, r4
			0xf0, 0xbd, // pop {r4-r7, pc}
			0x40, 0x46, // strip: mov r0, r8
			0x21, 0x1c, // adds r1, r4, #0
			0x00, 0x22, // movs r2, #0
			0xc5, 0xf7, 0x76, 0xff, // bl truncate: end the text at r1
			0xf4, 0xe7, // b epilogue
		},
		[]byte{
			0x00, 0x06, // lsls r0, r0, #24
			0x00, 0x0e, // lsrs r0, r0, #24
			0x26, 0x28, // cmp r0, #'&'
			0x04, 0xd1, // bne epilogue
			0x40, 0x46, // mov r0, r8
			0x21, 0x1c, // adds r1, r4, #0
			0x00, 0x22, // movs r2, #0
			0xc5, 0xf7, 0x7c, 0xff, // bl truncate: end the text at r1
			0x04, 0x99, // epilogue: ldr r1, [sp, #16]: caller's handle variable
			0x42, 0x46, // mov r2, r8
			0x0a, 0x60, // str r2, [r1]: hand the final handle back
			0x1e, 0xbc, // pop {r1-r4}: drop the two locals, r3/r4 = saved r8/r10
			0x98, 0x46, // mov r8, r3
			0xa2, 0x46, // mov r10, r4
			0xf0, 0xbd, // pop {r4-r7, pc}
		},
	},
}

// inotiaRewardEdit is one repaired span of a located builder, at a client
// offset, as the client holds it and as the repair writes it.
type inotiaRewardEdit struct {
	offset            int
	original, patched []byte
}

func patchInotiaRewardHandle(client []byte) ([]byte, []inotiaRewardEdit) {
	return patchInotiaRewardHandleForShape(inotiaRewardBuilderShape, client)
}

func patchInotiaRewardHandleForShape(shape string, client []byte) ([]byte, []inotiaRewardEdit) {
	edits := inotiaRewardHandleEdits(shape, client)
	if edits == nil {
		return client, nil
	}
	patched := bytes.Clone(client)
	for _, edit := range edits {
		copy(patched[edit.offset:], edit.patched)
	}
	return patched, edits
}

// inotiaRewardHandleEdits returns the repair for the one builder of this shape
// in client, or nil when there is none, more than one, or one whose repaired
// instructions or callers differ from those the repair was written for.
func inotiaRewardHandleEdits(shape string, client []byte) []inotiaRewardEdit {
	builder := -1
	for search := 0; ; {
		index := bytes.Index(client[search:], inotiaRewardTrailingCheckPrefix)
		if index < 0 {
			break
		}
		start := search + index - inotiaRewardTrailingCheck
		search += index + 1
		if start < 0 || start%2 != 0 || start+inotiaRewardBuilderSize > len(client) ||
			thumbShapeDigest(client[start:start+inotiaRewardBuilderSize]) != shape {
			continue
		}
		if builder >= 0 {
			return nil
		}
		builder = start
	}
	if builder < 0 || !inotiaRewardBuilderCalledWithHandleVariable(client, builder) {
		return nil
	}
	edits := make([]inotiaRewardEdit, len(inotiaRewardHandleSites))
	for index, site := range inotiaRewardHandleSites {
		offset := builder + site.offset
		original := client[offset : offset+len(site.original)]
		patched := bytes.Clone(site.patched)
		if site.offset == inotiaRewardTrailingCheck {
			helper, ok := thumbCallTarget(original, inotiaRewardStripCall)
			call := inotiaRewardStripCall + 4
			if !ok || !bytes.Equal(original[:inotiaRewardStripCall], site.original[:inotiaRewardStripCall]) ||
				!bytes.Equal(original[call:], site.original[call:]) ||
				!encodeThumbCall(patched, inotiaRewardRepairedStripBL, helper+inotiaRewardStripCall-inotiaRewardRepairedStripBL) {
				return nil
			}
		} else if !bytes.Equal(original, site.original) {
			return nil
		}
		edits[index] = inotiaRewardEdit{offset: offset, original: bytes.Clone(original), patched: patched}
	}
	return edits
}

// inotiaRewardBuilderCalledWithHandleVariable accepts a builder only when it
// is called, every call passes r1 loaded from [r4] with r4 left intact, and no
// word in the client holds its address for an indirect call.
func inotiaRewardBuilderCalledWithHandleVariable(client []byte, builder int) bool {
	address := ImageBase + uint32(builder)
	calls := 0
	for at := 0; at+4 <= len(client); at += 2 {
		if binary.LittleEndian.Uint32(client[at:])|1 == address|1 {
			return false
		}
		target, ok := thumbCallTarget(client, at)
		if !ok || at+target != builder {
			continue
		}
		if at < 4 || binary.LittleEndian.Uint16(client[at-4:]) != inotiaRewardCallerLoadHandle ||
			binary.LittleEndian.Uint16(client[at-2:])&inotiaRewardCallerOwnerMask != inotiaRewardCallerSetOwner {
			return false
		}
		calls++
	}
	return calls > 0
}

// thumbCallTarget decodes the Thumb BL pair at code[at:] and returns its
// target relative to at.
func thumbCallTarget(code []byte, at int) (int, bool) {
	if at < 0 || at+4 > len(code) {
		return 0, false
	}
	high := binary.LittleEndian.Uint16(code[at:])
	low := binary.LittleEndian.Uint16(code[at+2:])
	if high&0xf800 != 0xf000 || low&0xf800 != 0xf800 {
		return 0, false
	}
	offset := int32(uint32(high&0x7ff)<<21|uint32(low&0x7ff)<<10) >> 9
	return 4 + int(offset), true
}

// encodeThumbCall writes a Thumb BL pair at code[at:] to the target relative
// to at.
func encodeThumbCall(code []byte, at, target int) bool {
	offset := target - 4
	if at < 0 || at+4 > len(code) || offset%2 != 0 || offset < -(1<<22) || offset >= 1<<22 {
		return false
	}
	binary.LittleEndian.PutUint16(code[at:], 0xf000|uint16(offset>>12)&0x7ff)
	binary.LittleEndian.PutUint16(code[at+2:], 0xf800|uint16(offset>>1)&0x7ff)
	return true
}

// thumbShapeDigest hashes Thumb code with call offsets, literal pool offsets
// and 8-bit immediates cleared.
func thumbShapeDigest(code []byte) string {
	masked := bytes.Clone(code)
	for at := 0; at+2 <= len(masked); at += 2 {
		half := binary.LittleEndian.Uint16(masked[at:])
		switch {
		case half&0xf800 == 0xf000 && at+4 <= len(masked) &&
			binary.LittleEndian.Uint16(masked[at+2:])&0xe800 == 0xe800:
			binary.LittleEndian.PutUint16(masked[at:], half&0xf800)
			binary.LittleEndian.PutUint16(masked[at+2:], binary.LittleEndian.Uint16(masked[at+2:])&0xf800)
			at += 2
		case half&0xe000 == 0x2000, half&0xf800 == 0x4800:
			binary.LittleEndian.PutUint16(masked[at:], half&0xff00)
		}
	}
	digest := sha256.Sum256(masked)
	return hex.EncodeToString(digest[:])
}

// restoreInotiaRewardHandle upgrades a snapshot saved before the repair. All
// sites are validated before any of them is written, so a snapshot of a
// different build is rejected unchanged.
func (r *Runtime) restoreInotiaRewardHandle() error {
	restore := make([]bool, len(r.inotiaRewardHandle))
	for index, edit := range r.inotiaRewardHandle {
		observed := make([]byte, len(edit.original))
		if err := r.CPU.ReadMemory(ImageBase+uint32(edit.offset), observed); err != nil {
			return fmt.Errorf("read KTF Inotia reward handle: %w", err)
		}
		if bytes.Equal(observed, edit.patched) {
			continue
		}
		if !bytes.Equal(observed, edit.original) {
			return fmt.Errorf("KTF saved Inotia reward handle instructions at 0x%x changed", edit.offset)
		}
		restore[index] = true
	}
	for index, edit := range r.inotiaRewardHandle {
		if restore[index] {
			if err := r.CPU.WriteMemory(ImageBase+uint32(edit.offset), edit.patched); err != nil {
				return fmt.Errorf("restore KTF Inotia reward handle: %w", err)
			}
		}
	}
	return nil
}
