package ktf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

const (
	inotiaClientSHA256        = "390284cd703b23cd3fddd25991a290fe2a8d9f2104a61db4437fcb39cfec44fc"
	inotiaPatchedClientSHA256 = "2b818c2d96880766f8ea8a675f3c8fcb5d78fa22623fb683b6a1ff8a15d2b96f"
)

// Inotia's quest-reward builder (client offset 0x47090) is handed the reward
// text handle by value: its only caller sets the text to "" and passes the
// handle's current value. The builder appends each reward line with
// the title's concatenation helper, which moves the string to a new block of
// the title's own heap, and frees the old block, whenever the old block is too
// small. The builder keeps the moved handle in r8 and never hands it back, so
// the caller is left holding a freed block. The reward box then formats
// "보상을 받았습니다.&%s" from that block every frame into a scratch string.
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
var inotiaRewardHandlePatches = [...]struct {
	offset            int
	original, patched []byte
}{
	{
		0x47120,
		[]byte{0x10, 0xd0}, // beq epilogue (no text)
		[]byte{0x14, 0xd0}, // beq the new epilogue
	},
	{
		0x4712c,
		[]byte{0x0a, 0xdd}, // ble epilogue (empty text)
		[]byte{0x0e, 0xdd}, // ble the new epilogue
	},
	{
		0x4713a,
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
			0xc5, 0xf7, 0x76, 0xff, // bl 0x10d044: end the text at r1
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
			0xc5, 0xf7, 0x7c, 0xff, // bl 0x10d044: end the text at r1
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

func patchInotiaRewardHandle(client []byte) ([]byte, bool, error) {
	digest := sha256.Sum256(client)
	return patchInotiaRewardHandleForDigest(hex.EncodeToString(digest[:]), client)
}

func patchInotiaRewardHandleForDigest(signature string, client []byte) ([]byte, bool, error) {
	if signature != inotiaClientSHA256 && signature != inotiaPatchedClientSHA256 {
		return client, false, nil
	}
	changed := false
	for _, patch := range inotiaRewardHandlePatches {
		if len(client) < patch.offset+len(patch.original) {
			return nil, false, fmt.Errorf("KTF Inotia reward handle client is truncated")
		}
		observed := client[patch.offset : patch.offset+len(patch.original)]
		if bytes.Equal(observed, patch.patched) {
			continue
		}
		if !bytes.Equal(observed, patch.original) {
			return nil, false, fmt.Errorf("KTF Inotia reward handle instructions at 0x%x changed", patch.offset)
		}
		changed = true
	}
	if !changed {
		return client, true, nil
	}
	patched := bytes.Clone(client)
	for _, patch := range inotiaRewardHandlePatches {
		copy(patched[patch.offset:], patch.patched)
	}
	return patched, true, nil
}

// restoreInotiaRewardHandle upgrades a snapshot saved before the repair. All
// three sites are validated before any of them is written, so a snapshot of a
// different build is rejected unchanged.
func (r *Runtime) restoreInotiaRewardHandle() error {
	if !r.inotiaRewardHandle {
		return nil
	}
	var restore [len(inotiaRewardHandlePatches)]bool
	for index, patch := range inotiaRewardHandlePatches {
		observed := make([]byte, len(patch.original))
		address := ImageBase + uint32(patch.offset)
		if err := r.CPU.ReadMemory(address, observed); err != nil {
			return fmt.Errorf("read KTF Inotia reward handle: %w", err)
		}
		if bytes.Equal(observed, patch.patched) {
			continue
		}
		if !bytes.Equal(observed, patch.original) {
			return fmt.Errorf("KTF saved Inotia reward handle instructions at 0x%x changed", patch.offset)
		}
		restore[index] = true
	}
	for index, patch := range inotiaRewardHandlePatches {
		if restore[index] {
			if err := r.CPU.WriteMemory(ImageBase+uint32(patch.offset), patch.patched); err != nil {
				return fmt.Errorf("restore KTF Inotia reward handle: %w", err)
			}
		}
	}
	return nil
}
