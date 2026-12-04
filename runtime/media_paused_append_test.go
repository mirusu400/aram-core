package runtime

import (
	"errors"
	"testing"
	"time"
)

// A title that pauses a clip, pushes the next track's first bytes behind it
// and resumes has a playing clip that does not decode yet. That is a stall,
// the same as when the bytes arrive while playing, not a reason to fault the
// machine (issue #673).
func TestMediaAppendWhilePausedDoesNotFaultAfterResume(t *testing.T) {
	media, bus, clip := newRampMedia(t)
	check(t, media.Play(1, clip, 1))
	step := 125 * time.Microsecond
	check(t, media.Advance(0, step, bus))
	check(t, media.Pause(1, clip))
	if _, err := media.Append(1, clip, []byte("MMMD\x00\x00\x00\x01partial")); err != nil {
		t.Fatalf("append to a paused clip = %v", err)
	}
	check(t, media.Resume(1, clip))
	if err := media.Advance(step, 8*step, bus); err != nil {
		t.Fatalf("advance faulted on a stalled stream: %v", err)
	}
}

// A score is decoded lazily, but a state save and load decode it. A seek past
// its end must be refused when it is made, not accepted and then make every
// later save of the machine fail (issue #673).
func TestMediaSeekValidatesUndecodedScore(t *testing.T) {
	limits := DefaultMediaLimits()
	media, err := NewMedia(NewRegistry(32), limits)
	check(t, err)
	clip, err := media.CreateClip(1, "audio/midi", 0)
	check(t, err)
	_, err = media.Append(1, clip, longSMFScore(1, 1))
	check(t, err)
	if info, err := media.Info(1, clip); err != nil || info.Decoded {
		t.Fatalf("score decoded before it was needed: %+v, %v", info, err)
	}
	if err := media.Seek(1, clip, time.Hour); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("seek an hour into a one-second score = %v", err)
	}
	check(t, media.Seek(1, clip, 500*time.Millisecond))

	registry := NewRegistry(32)
	_, err = registry.Create(1, KindClip)
	check(t, err)
	restored, err := NewMedia(registry, limits)
	check(t, err)
	if err := restored.Restore(media.Snapshot()); err != nil {
		t.Fatalf("restore after a valid seek: %v", err)
	}
}
