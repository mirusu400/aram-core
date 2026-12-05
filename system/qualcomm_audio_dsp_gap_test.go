package system

import "testing"

// A mix that starts a little after the last one ended must not throw away
// audio the host has not been given yet (issue #676).
func TestQualcommAudioDSPKeepsQueuedAudioAcrossAShortGap(t *testing.T) {
	d := &QualcommAudioDSP{profile: QualcommAudioDSPProfile{OutputSampleRate: 8000}}
	d.publish([]int32{100, 100, 200, 200}, 1000)
	d.publish([]int32{300, 300}, 1005)
	if d.queuedStart != 1000 {
		t.Fatalf("queue now starts at frame %d: the first mix was dropped", d.queuedStart)
	}
	want := []int16{100, 100, 200, 200, 0, 0, 0, 0, 0, 0, 300, 300}
	if len(d.queued) != len(want) {
		t.Fatalf("queued %d samples, want %d", len(d.queued), len(want))
	}
	for index, sample := range want {
		if d.queued[index] != sample {
			t.Fatalf("queued = %v, want %v", d.queued, want)
		}
	}

	// A gap longer than is retained, or a mix that arrives out of order,
	// still restarts the queue at the new cursor.
	d.publish([]int32{7, 7}, 1005+8000*qualcommAudioRetainedSeconds+100)
	if len(d.queued) != 2 || d.queued[0] != 7 {
		t.Fatalf("long gap kept %d samples", len(d.queued))
	}
	d.publish([]int32{9, 9}, 10)
	if len(d.queued) != 2 || d.queuedStart != 10 {
		t.Fatalf("out-of-order mix: start %d, %d samples", d.queuedStart, len(d.queued))
	}
}
