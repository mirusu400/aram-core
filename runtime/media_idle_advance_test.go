package runtime

import (
	goruntime "runtime"
	"testing"
	"time"
)

// Advancing with nothing playing must not copy the clips it holds
// (issue #673).
func TestMediaAdvanceWithNothingPlayingCopiesNoClip(t *testing.T) {
	registry := NewRegistry(16)
	media, err := NewMedia(registry, MediaLimits{})
	check(t, err)
	clip, err := media.CreateClip(1, "audio/x-wav", 0)
	check(t, err)
	if _, err := media.Append(1, clip, make([]byte, 4<<20)); err != nil {
		t.Fatal(err)
	}
	bus := NewEventBus(16, 16)
	const rounds = 64
	var before, after goruntime.MemStats
	goruntime.ReadMemStats(&before)
	for round := 0; round < rounds; round++ {
		at := time.Duration(round) * 16 * time.Millisecond
		check(t, media.Advance(at, at+16*time.Millisecond, bus))
	}
	goruntime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		t.Fatalf("%d idle advances allocated %d bytes around one 4 MiB clip", rounds, allocated)
	}
}
