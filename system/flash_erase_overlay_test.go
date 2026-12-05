package system

import (
	"bytes"
	"testing"
)

// Erasing does not leave an overlay behind for a block the factory image
// already holds erased, whether it was never written or was programmed and
// erased again (issue #676).
func TestCOWFlashEraseKeepsNoOverlayForFactoryErasedBlocks(t *testing.T) {
	const blockSize = 0x1000
	base := append(bytes.Repeat([]byte{0xff}, blockSize), bytes.Repeat([]byte{0x5a}, blockSize)...)
	flash, err := NewCOWFlashWithCapacity(byteStorage{data: base}, 8*blockSize, blockSize, "erase-overlay-test")
	check(t, err)

	for cycle := 0; cycle < 3; cycle++ {
		for _, block := range []uint32{0, 5} { // inside the image, and past its end
			check(t, flash.ProgramAt([]byte{0x00, 0x11}, int64(block)*blockSize))
			check(t, flash.EraseBlock(block))
		}
	}
	check(t, flash.EraseBlock(1))
	if dirty := flash.DirtyBlocks(); len(dirty) != 1 || dirty[0] != 1 {
		t.Fatalf("overlay blocks after erasing = %v, want only the block the factory image had data in", dirty)
	}
	all := make([]byte, 8*blockSize)
	if _, err := flash.ReadAt(all, 0); err != nil {
		t.Fatal(err)
	}
	for index, value := range all[:2*blockSize] {
		if value != 0xff {
			t.Fatalf("byte %#x reads %#x after erase", index, value)
		}
	}
	state, err := flash.SaveState()
	check(t, err)
	check(t, flash.ProgramAt([]byte{0x00}, 5*blockSize))
	check(t, flash.LoadState(state))
	value := []byte{0}
	if _, err := flash.ReadAt(value, 5*blockSize); err != nil || value[0] != 0xff {
		t.Fatalf("restored erased byte = %#x, %v", value[0], err)
	}
}
