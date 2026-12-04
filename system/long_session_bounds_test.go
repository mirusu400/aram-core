package system

import "testing"

// A fifth READ of a four-codeword page, with no address write in between, has
// nothing left to return. It must fail the read, not slice past the page and
// take the process down (issue #676).
func TestQualcommNANDReadPastLastCodewordFails(t *testing.T) {
	data := make([]byte, 0x1000)
	device, err := NewQualcommNAND(byteStorage{data: data}, Qualcomm2K8BitNANDConfig(0xecaa, NewStatusSignal()))
	check(t, err)
	check(t, device.Write(qualcommNANDAddressOffset, Width32, 0))
	for chunk := 0; chunk < 4; chunk++ {
		check(t, device.Write(qualcommNANDCommandOffset, Width32, qualcommNANDCommandRead))
	}
	if device.nextChunk != device.pageSize {
		t.Fatalf("after four codewords nextChunk = %#x", device.nextChunk)
	}
	check(t, device.Write(qualcommNANDCommandOffset, Width32, qualcommNANDCommandRead))
	if device.status&qualcommNANDStatusError == 0 {
		t.Fatalf("read past the page reported status %#x", device.status)
	}
	// The next addressed read works again.
	check(t, device.Write(qualcommNANDAddressOffset, Width32, 0))
	check(t, device.Write(qualcommNANDCommandOffset, Width32, qualcommNANDCommandRead))
	if device.status&qualcommNANDStatusError != 0 {
		t.Fatalf("addressed read after the failure reported status %#x", device.status)
	}
}

// The HLE call record is diagnostic; it must stay bounded however long the
// firmware runs, and keep the most recent calls (issue #676).
func TestHLEInvocationRecordIsBounded(t *testing.T) {
	runner := &HLERunner{}
	for address := uint32(0); address < 10*maxHLEInvocations; address++ {
		runner.recordInvocation(HLEInvocation{Address: address})
	}
	recorded := runner.Invocations()
	if len(recorded) > maxHLEInvocations {
		t.Fatalf("record holds %d calls", len(recorded))
	}
	if last := recorded[len(recorded)-1].Address; last != 10*maxHLEInvocations-1 {
		t.Fatalf("most recent call = %#x", last)
	}
	for index := 1; index < len(recorded); index++ {
		if recorded[index].Address != recorded[index-1].Address+1 {
			t.Fatal("record is not the contiguous most recent calls")
		}
	}
}
