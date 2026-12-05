package runtime

import "testing"

// A one-leaf Huffman tree consumes no input per symbol. Its declared length
// must not be honoured beyond what the input could describe (issue #673).
func TestSMAFHuffmanSingleLeafDoesNotInflateUnbounded(t *testing.T) {
	// Declared length 8 MiB; tree = one leaf (bit 0, then the byte 0x41).
	bomb := []byte{0x00, 0x80, 0x00, 0x00, 0x20, 0x80}
	if output := inflateSMAFHuffman(bomb); len(output) != 0 {
		t.Fatalf("six bytes inflated to %d", len(output))
	}
	// A short single-leaf stream within its input's bit count still decodes.
	small := []byte{0x00, 0x00, 0x00, 0x04, 0x20, 0x80}
	if output := inflateSMAFHuffman(small); string(output) != "AAAA" {
		t.Fatalf("small single-leaf stream = %q", output)
	}
}
