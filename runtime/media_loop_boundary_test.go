package runtime

import (
	"testing"
	"time"
)

// A looping clip read one output frame at a time must never produce a silent
// frame at the loop point. The frame's start time is a whole nanosecond, so it
// can fall just short of the clip's duration while rounding to the frame past
// its end (issue #673).
func TestLoopingClipHasNoSilentFrameAtTheLoopPoint(t *testing.T) {
	const rate = 44100
	media := &Media{limits: MediaLimits{OutputSampleRate: rate}}
	samples := make([]int16, rate)
	for index := range samples {
		samples[index] = int16(index%1000 + 1) // never zero
	}
	clip := &mediaClip{
		remainingPlays: -1,
		decoded:        &decodedPCM{sampleRate: rate, channels: 1, samples: samples, duration: time.Second},
	}
	// The mixer advances the clip by whole ticks and reads frames at offsets
	// within the tick. Both are rounded down to a nanosecond, so their sum can
	// be one short of the frame it names.
	silent := 0
	for start := uint64(0); start < rate; start += 706 { // 16 ms of frames
		clip.position = durationForFrame(start, rate)
		for ahead := uint64(0); ahead < 2*rate; ahead += 441 {
			frame := start + ahead
			left, _, ok := media.clipSampleAt(clip, durationForFrame(ahead, rate))
			if !ok || left != samples[frame%rate] {
				silent++
			}
		}
		left, _, ok := media.clipSampleAt(clip, durationForFrame(rate-start, rate))
		if !ok || left != samples[0] {
			silent++
		}
	}
	if silent != 0 {
		t.Fatalf("%d reads at or across the loop point were wrong or silent", silent)
	}
	clip.position = 0
	// A clip on its last pass still ends.
	clip.remainingPlays = 1
	if _, _, ok := media.clipSampleAt(clip, time.Second-1); ok {
		t.Fatal("a clip on its last pass wrapped to its first frame")
	}
}
