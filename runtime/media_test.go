package runtime

import (
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
	"time"
)

func pcmWave(sampleRate uint32, channels uint16, samples []int16) []byte {
	dataSize := len(samples) * 2
	result := make([]byte, 44+dataSize)
	copy(result[0:4], "RIFF")
	binary.LittleEndian.PutUint32(result[4:8], uint32(len(result)-8))
	copy(result[8:12], "WAVE")
	copy(result[12:16], "fmt ")
	binary.LittleEndian.PutUint32(result[16:20], 16)
	binary.LittleEndian.PutUint16(result[20:22], 1)
	binary.LittleEndian.PutUint16(result[22:24], channels)
	binary.LittleEndian.PutUint32(result[24:28], sampleRate)
	binary.LittleEndian.PutUint32(
		result[28:32],
		sampleRate*uint32(channels)*2,
	)
	binary.LittleEndian.PutUint16(result[32:34], channels*2)
	binary.LittleEndian.PutUint16(result[34:36], 16)
	copy(result[36:40], "data")
	binary.LittleEndian.PutUint32(result[40:44], uint32(dataSize))
	for index, sample := range samples {
		binary.LittleEndian.PutUint16(result[44+index*2:], uint16(sample))
	}
	return result
}

func TestDefaultMediaOutputIsMonoAndStereoRemainsSelectable(t *testing.T) {
	limits := DefaultMediaLimits()
	if limits.OutputChannels != 1 {
		t.Fatalf("default output channels = %d, want mono", limits.OutputChannels)
	}
	limits.OutputChannels = 2
	if err := limits.Validate(); err != nil {
		t.Fatalf("stereo output limits: %v", err)
	}
}

func TestMediaTimelineMixesAndCompletesDeterministically(t *testing.T) {
	limits := DefaultMediaLimits()
	limits.OutputSampleRate = 8_000
	limits.OutputChannels = 1
	registry := NewRegistry(32)
	media, err := NewMedia(registry, limits)
	check(t, err)
	bus := NewEventBus(16, 32)
	clip, err := media.CreateClip(3, "audio/wav", 0)
	check(t, err)
	source := pcmWave(8_000, 1, []int16{1000, -1000, 2000, -2000})
	if _, err := media.Append(3, clip, source); err != nil {
		t.Fatal(err)
	}
	check(t, media.Play(3, clip, 1))
	check(t, media.Advance(0, 500*time.Microsecond, bus))
	audio := media.Drain()
	if audio.SampleRate != 8_000 || audio.Channels != 1 ||
		!reflect.DeepEqual(audio.PCM16, []int16{1000, -1000, 2000, -2000}) {
		t.Fatalf("mixed audio = %+v", audio)
	}
	event, ok := bus.PopReady(time.Millisecond)
	if !ok || event.Kind != EventAudioComplete ||
		event.ServiceID != clip || event.At != 500*time.Microsecond {
		t.Fatalf("completion event = %+v, %v", event, ok)
	}
	info, err := media.Info(3, clip)
	check(t, err)
	if info.State != ClipStopped || info.Position != 500*time.Microsecond {
		t.Fatalf("completed clip = %+v", info)
	}
}

func TestMediaStateRoundTripPreservesQueuedAudio(t *testing.T) {
	services, err := NewServices(Config{})
	check(t, err)
	clip, err := services.Media.CreateClip(1, "audio/wav", 0)
	check(t, err)
	source := pcmWave(44_100, 1, make([]int16, 441))
	if _, err := services.Media.Append(1, clip, source); err != nil {
		t.Fatal(err)
	}
	check(t, services.Media.Play(1, clip, -1))
	check(t, services.Advance(1, time.Millisecond))
	state := services.Snapshot()
	clone, err := NewServices(state.Config)
	check(t, err)
	check(t, clone.Restore(state))
	if !reflect.DeepEqual(clone.Media.Snapshot(), services.Media.Snapshot()) {
		t.Fatal("media state did not round-trip")
	}
}

func TestMutedByZeroGainAdvancesWithoutQueuingAudio(t *testing.T) {
	limits := DefaultMediaLimits()
	limits.OutputSampleRate = 8_000
	limits.OutputChannels = 1
	registry := NewRegistry(4)
	media, err := NewMedia(registry, limits)
	check(t, err)
	clip, err := media.CreateClip(1, "audio/wav", 0)
	check(t, err)
	if _, err := media.Append(
		1,
		clip,
		pcmWave(8_000, 1, []int16{1, 2, 3, 4}),
	); err != nil {
		t.Fatal(err)
	}
	check(t, media.SetClipGain(1, clip, 0, false, 0))
	check(t, media.Play(1, clip, 1))
	bus := NewEventBus(4, 32)
	check(t, media.Advance(0, 500*time.Microsecond, bus))
	if audio := media.Drain(); len(audio.PCM16) != 0 {
		t.Fatalf("zero-gain clip queued %d samples", len(audio.PCM16))
	}
	info, err := media.Info(1, clip)
	check(t, err)
	if info.State != ClipStopped || info.Position != 500*time.Microsecond {
		t.Fatalf("zero-gain clip timeline = %+v", info)
	}
}

func TestDirectMediaAdvanceQueueFailureIsAtomic(t *testing.T) {
	limits := DefaultMediaLimits()
	limits.OutputSampleRate = 8_000
	limits.OutputChannels = 1
	registry := NewRegistry(4)
	media, err := NewMedia(registry, limits)
	check(t, err)
	clip, err := media.CreateClip(1, "audio/wav", 0)
	check(t, err)
	if _, err := media.Append(
		1,
		clip,
		pcmWave(8_000, 1, []int16{1, 2, 3, 4}),
	); err != nil {
		t.Fatal(err)
	}
	check(t, media.Play(1, clip, 1))
	bus := NewEventBus(1, 32)
	if _, err := bus.Enqueue(Event{Kind: EventApplication}); err != nil {
		t.Fatal(err)
	}
	mediaBefore, busBefore := media.Snapshot(), bus.Snapshot()
	revision, dropped := media.OutputRevision(), media.DroppedSamples()
	originalClip := media.clips[clip]
	if err := media.Advance(
		0,
		500*time.Microsecond,
		bus,
	); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Media.Advance with full queue error = %v", err)
	}
	if !reflect.DeepEqual(media.Snapshot(), mediaBefore) ||
		!reflect.DeepEqual(bus.Snapshot(), busBefore) {
		t.Fatal("failed direct media advance was not atomic")
	}
	if media.OutputRevision() != revision || media.DroppedSamples() != dropped || media.clips[clip] != originalClip {
		t.Fatal("rollback changed host output state or replaced a live clip")
	}
	if len(media.queuedAudioSpans) != 0 || media.untimedSamples != 0 {
		t.Fatal("rolled-back audio retained timing data")
	}
}

func TestMediaRetainsNewestSamplesWhenTheHostNeverDrains(t *testing.T) {
	limits := DefaultMediaLimits()
	limits.OutputSampleRate = 8_000
	limits.OutputChannels = 1
	limits.MaxQueuedSamples = 8
	registry := NewRegistry(32)
	media, err := NewMedia(registry, limits)
	check(t, err)
	bus := NewEventBus(16, 32)
	clip, err := media.CreateClip(3, "audio/wav", 0)
	check(t, err)
	if _, err := media.Append(
		3,
		clip,
		pcmWave(8_000, 1, []int16{2, 4, 6, 8, 10, 12}),
	); err != nil {
		t.Fatal(err)
	}
	check(t, media.Play(3, clip, -1))
	// Six one-sample advances produce twelve samples into an eight-sample
	// window without the host ever draining. The guest must keep running.
	for step := range 6 {
		start := time.Duration(step) * 250 * time.Microsecond
		if err := media.Advance(start, start+250*time.Microsecond, bus); err != nil {
			t.Fatalf("advance %d: %v", step, err)
		}
	}
	audio := media.Drain()
	if !reflect.DeepEqual(audio.PCM16, []int16{10, 12, 2, 4, 6, 8, 10, 12}) {
		t.Fatalf("retained audio = %v", audio.PCM16)
	}
	if media.DroppedSamples() != 4 {
		t.Fatalf("dropped samples = %d, want 4", media.DroppedSamples())
	}
}

func TestMediaAdvanceLongerThanRetentionKeepsOnlyTheTail(t *testing.T) {
	limits := DefaultMediaLimits()
	limits.OutputSampleRate = 8_000
	limits.OutputChannels = 1
	limits.MaxQueuedSamples = 4
	registry := NewRegistry(32)
	media, err := NewMedia(registry, limits)
	check(t, err)
	bus := NewEventBus(16, 32)
	clip, err := media.CreateClip(3, "audio/wav", 0)
	check(t, err)
	if _, err := media.Append(
		3,
		clip,
		pcmWave(8_000, 1, []int16{2, 4, 6, 8, 10, 12, 14, 16}),
	); err != nil {
		t.Fatal(err)
	}
	check(t, media.Play(3, clip, -1))
	check(t, media.Advance(0, time.Millisecond, bus))
	audio := media.Drain()
	if !reflect.DeepEqual(audio.PCM16, []int16{10, 12, 14, 16}) {
		t.Fatalf("tail audio = %v", audio.PCM16)
	}
	if media.DroppedSamples() != 4 {
		t.Fatalf("dropped samples = %d, want 4", media.DroppedSamples())
	}
}

func TestMediaAdvanceReleasesTemporaryClipReferences(t *testing.T) {
	services, err := NewServices(DefaultConfig())
	check(t, err)
	media := services.Media
	var ids []ServiceID
	for range 8 {
		id, err := media.CreateClip(3, "audio/wav", 0)
		check(t, err)
		_, err = media.Append(3, id, pcmWave(44100, 1, []int16{1, 2, 3, 4}))
		check(t, err)
		check(t, media.Play(3, id, 1))
		ids = append(ids, id)
	}
	check(t, services.Advance(3, 16*time.Millisecond))
	for _, id := range ids {
		check(t, media.DestroyClip(3, id, services.Events))
	}
	// There may never be another tick after shutdown.
	for _, clip := range media.voiceScratch[:cap(media.voiceScratch)] {
		if clip != nil {
			t.Fatal("mixer retained a destroyed clip")
		}
	}
	rollback := services.rbMedia.clips
	for _, record := range rollback[:cap(rollback)] {
		if record.clip != nil {
			t.Fatal("rollback retained a destroyed clip")
		}
	}
}
