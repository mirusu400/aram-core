package ktf

import (
	"context"
	"strings"
	"testing"

	shared "github.com/mirusu400/aram-core/runtime"
)

// newKTFTestMediaClip creates one MA-3 clip and returns its handle.
func newKTFTestMediaClip(
	t *testing.T,
	runtime *Runtime,
	capacity uint32,
) uint32 {
	t.Helper()
	mediaType, err := runtime.allocateBytes([]byte("Yamaha_MA3"), true)
	check(t, err)
	setKTFWIPICCallArguments(t, runtime, []uint32{mediaType, capacity, 0})
	handle, err := ktfWIPICMediaCreate(context.Background(), runtime)
	if err != nil || handle == 0 {
		t.Fatalf("media create handle=%08x err=%v", handle, err)
	}
	return handle
}

func putKTFTestMediaData(
	t *testing.T,
	runtime *Runtime,
	handle uint32,
	payload []byte,
) uint32 {
	t.Helper()
	input, err := runtime.allocateBytes(payload, false)
	check(t, err)
	setKTFWIPICCallArguments(t, runtime,
		[]uint32{handle, input, uint32(len(payload))})
	result, err := ktfWIPICMediaPutData(context.Background(), runtime)
	check(t, err)
	return result
}

// 에픽크로니클2 reuses one clip for every sound it plays and never calls
// MC_mdaClipClearData: it stops the current track and writes the whole next
// one. Appending there kept the finished track in front of the new one, so
// the battle music never replaced the field music and the effects that
// followed were never heard (issue #85).
func TestKTFWIPICMediaPutDataReplacesAFinishedSound(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	handle := newKTFTestMediaClip(t, runtime, 4096)
	clip := runtime.wipicMediaClips[handle]

	field := []byte("MMMD-field-track")
	if got := putKTFTestMediaData(t, runtime, handle, field); got != uint32(len(field)) {
		t.Fatalf("first put accepted %d bytes, want %d", int32(got), len(field))
	}
	setKTFWIPICCallArguments(t, runtime, []uint32{handle, 1})
	if _, err := ktfWIPICMediaPlay(context.Background(), runtime); err != nil {
		t.Fatal(err)
	}
	setKTFWIPICCallArguments(t, runtime, []uint32{handle})
	if _, err := ktfWIPICMediaStop(context.Background(), runtime); err != nil {
		t.Fatal(err)
	}

	battle := []byte("MMMD-battle")
	if got := putKTFTestMediaData(t, runtime, handle, battle); got != uint32(len(battle)) {
		t.Fatalf("second put accepted %d bytes, want %d", int32(got), len(battle))
	}
	if len(clip.data) != len(battle) || string(clip.data) != string(battle) {
		t.Fatalf("clip holds %q, want only the new sound", clip.data)
	}
	stored, err := runtime.Services.Media.Source(
		runtime.ServiceOwner,
		runtime.wipicMediaServices[handle],
	)
	check(t, err)
	if string(stored) != string(battle) {
		t.Fatalf("media service holds %q, want only the new sound", stored)
	}
}

// A title that loads one sound in several pieces before starting it still
// gets the whole sound: only playback ending opens a new one.
func TestKTFWIPICMediaPutDataStillAppendsBeforeAndDuringPlayback(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	handle := newKTFTestMediaClip(t, runtime, 4096)
	clip := runtime.wipicMediaClips[handle]

	putKTFTestMediaData(t, runtime, handle, []byte("MMMD-head"))
	putKTFTestMediaData(t, runtime, handle, []byte("-tail"))
	if string(clip.data) != "MMMD-head-tail" {
		t.Fatalf("chunked load produced %q", clip.data)
	}
	setKTFWIPICCallArguments(t, runtime, []uint32{handle, 0})
	if _, err := ktfWIPICMediaPlay(context.Background(), runtime); err != nil {
		t.Fatal(err)
	}
	// Streaming more of the same sound while it plays must keep appending.
	putKTFTestMediaData(t, runtime, handle, []byte("-more"))
	if string(clip.data) != "MMMD-head-tail-more" {
		t.Fatalf("streaming append produced %q", clip.data)
	}
}

// MC_mdaClipClearData empties the clip outright, so the write that follows it
// must not drop anything else.
func TestKTFWIPICMediaClearDataCancelsAPendingRewind(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	handle := newKTFTestMediaClip(t, runtime, 4096)
	clip := runtime.wipicMediaClips[handle]

	putKTFTestMediaData(t, runtime, handle, []byte("MMMD-old"))
	setKTFWIPICCallArguments(t, runtime, []uint32{handle})
	if _, err := ktfWIPICMediaStop(context.Background(), runtime); err != nil {
		t.Fatal(err)
	}
	setKTFWIPICCallArguments(t, runtime, []uint32{handle})
	if _, err := ktfWIPICMediaClearData(context.Background(), runtime); err != nil {
		t.Fatal(err)
	}
	if clip.rewindPending {
		t.Fatal("an explicit clear left a rewind pending")
	}
	putKTFTestMediaData(t, runtime, handle, []byte("MMMD-a"))
	putKTFTestMediaData(t, runtime, handle, []byte("-b"))
	if string(clip.data) != "MMMD-a-b" {
		t.Fatalf("after an explicit clear the clip holds %q", clip.data)
	}
}

// Replaying what is already buffered stays possible: stopping and starting
// again without writing anything keeps the sound.
func TestKTFWIPICMediaStopKeepsTheSoundForAReplay(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	handle := newKTFTestMediaClip(t, runtime, 4096)
	clip := runtime.wipicMediaClips[handle]

	putKTFTestMediaData(t, runtime, handle, []byte("MMMD-effect"))
	for range 2 {
		setKTFWIPICCallArguments(t, runtime, []uint32{handle, 0})
		if _, err := ktfWIPICMediaPlay(context.Background(), runtime); err != nil {
			t.Fatal(err)
		}
		if string(clip.data) != "MMMD-effect" {
			t.Fatalf("replay lost the sound: %q", clip.data)
		}
		setKTFWIPICCallArguments(t, runtime, []uint32{handle})
		if _, err := ktfWIPICMediaStop(context.Background(), runtime); err != nil {
			t.Fatal(err)
		}
	}
}

// TestKTFWIPICMediaCreateAcceptsAdvertisedWaveType keeps MEDIADEVICES and the
// create call speaking the same language. The capability string advertises
// "audio/WAVE", and a title that feeds an advertised type straight back must not
// get a null handle.
func TestKTFWIPICMediaCreateAcceptsAdvertisedWaveType(t *testing.T) {
	advertised, ok := newScratchKTFRuntime(t).wipicSystemProperty("MEDIADEVICES")
	if !ok {
		t.Fatal("MEDIADEVICES is not advertised")
	}
	for _, mediaType := range strings.Split(advertised, ",") {
		mediaType := strings.TrimSpace(mediaType)
		t.Run(mediaType, func(t *testing.T) {
			runtime := newScratchKTFRuntime(t)
			address, err := runtime.allocateBytes([]byte(mediaType), true)
			check(t, err)
			setKTFWIPICCallArguments(t, runtime, []uint32{address, 4096, 0})
			handle, err := ktfWIPICMediaCreate(context.Background(), runtime)
			check(t, err)
			if handle == 0 {
				t.Fatalf("advertised media type %q was rejected", mediaType)
			}
		})
	}
}

// A title starts a clip again while it plays, and the end of the first
// playback is reported after that. The clip is then marked as run out while
// it is in fact sounding: the stop that answers the END has to silence it,
// and a write must not try to empty a playing clip, which faulted the title.
func TestKTFWIPICMediaLateEndOfARestartedClip(t *testing.T) {
	late := func(t *testing.T) (*Runtime, uint32, *ktfWIPICMediaClip) {
		runtime := newScratchKTFRuntime(t)
		handle := newKTFTestMediaClip(t, runtime, 4096)
		clip := runtime.wipicMediaClips[handle]
		putKTFTestMediaData(t, runtime, handle, []byte("MMMD-sound"))
		setKTFWIPICCallArguments(t, runtime, []uint32{handle, 1})
		if _, err := ktfWIPICMediaPlay(context.Background(), runtime); err != nil {
			t.Fatal(err)
		}
		// What the completion of the earlier playback leaves behind.
		clip.state = 0
		clip.rewindPending = true
		clip.endedUnstopped = true
		return runtime, handle, clip
	}
	state := func(t *testing.T, runtime *Runtime, handle uint32) shared.ClipPlaybackState {
		info, err := runtime.Services.Media.Info(
			runtime.ServiceOwner,
			runtime.wipicMediaServices[handle],
		)
		check(t, err)
		return info.State
	}

	t.Run("stop silences it", func(t *testing.T) {
		runtime, handle, clip := late(t)
		setKTFWIPICCallArguments(t, runtime, []uint32{handle})
		if got, err := ktfWIPICMediaStop(context.Background(), runtime); err != nil || got != 0 {
			t.Fatalf("stop = %d, %v", int32(got), err)
		}
		if got := state(t, runtime, handle); got != shared.ClipStopped {
			t.Fatalf("the clip is still in state %v after the stop", got)
		}
		next := []byte("MMMD-next")
		if got := putKTFTestMediaData(t, runtime, handle, next); got != uint32(len(next)) {
			t.Fatalf("put after the stop accepted %d bytes", int32(got))
		}
		if string(clip.data) != string(next) {
			t.Fatalf("clip holds %q, want only the new sound", clip.data)
		}
	})
	t.Run("write streams into it", func(t *testing.T) {
		runtime, handle, clip := late(t)
		more := []byte("-more")
		if got := putKTFTestMediaData(t, runtime, handle, more); got != uint32(len(more)) {
			t.Fatalf("put into the playing clip accepted %d bytes", int32(got))
		}
		if string(clip.data) != "MMMD-sound-more" || clip.rewindPending {
			t.Fatalf("clip holds %q, rewind pending %t", clip.data, clip.rewindPending)
		}
		if got := state(t, runtime, handle); got != shared.ClipPlaying {
			t.Fatalf("the write left the clip in state %v", got)
		}
	})
}
