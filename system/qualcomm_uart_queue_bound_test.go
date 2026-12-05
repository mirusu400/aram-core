package system

import "testing"

// Firmware that transmits on an echoing UART without reading the receiver
// does not grow the receive queue without limit (issue #676).
func TestLegacyUARTEchoQueueIsBounded(t *testing.T) {
	wordOffsets := make([]uint32, 0, len(qualcommLegacyUARTHalfwordRegisterOffsets)+1)
	for _, relative := range qualcommLegacyUARTHalfwordRegisterOffsets {
		wordOffsets = append(wordOffsets, 0x4100+relative)
	}
	wordOffsets = append(wordOffsets, 0x4100+qualcommLegacyUARTFIFOOffset)
	device, err := NewQualcommBootControl(QualcommBootControlConfig{
		HardwareRevision: 0x10000000, NANDInterfaceMode: 2,
		EBIMemoryConfiguration: 0x5680, ClockModeStatus: 1,
		WritableOffsets:       wordOffsets,
		MixedWidthOffsets:     wordOffsets,
		LegacyUARTControllers: []uint32{0x4100},
		LegacyUARTReceiveData: []QualcommLegacyUARTReceiveData{{
			Controller: 0x4100, InterruptSource: 55, EchoTransmit: true,
			Data: []byte{0x3b, 0x00},
		}},
		NANDReady: NewStatusSignal(),
	})
	check(t, err)
	check(t, device.Write(0x4114, Width32, qualcommLegacyUARTInterruptRXStale))
	check(t, device.Write(0x4110, Width32, qualcommLegacyUARTCommandRXEnable))
	for index := 0; index < maxLegacyUARTReceiveQueue+500; index++ {
		check(t, device.Write(0x4100+qualcommLegacyUARTFIFOOffset, Width8, uint32(index&0xff)))
	}
	queue := device.legacyUARTReceiveQueues[0x4100]
	if len(queue) > maxLegacyUARTReceiveQueue {
		t.Fatalf("receive queue holds %d bytes, limit %d", len(queue), maxLegacyUARTReceiveQueue)
	}
	if last := byte((maxLegacyUARTReceiveQueue + 499) & 0xff); len(queue) == 0 || queue[len(queue)-1] != last {
		t.Fatalf("newest echoed byte was not kept")
	}
}
