package runtime

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

func timelineClip(t *testing.T, m *Media, rate uint32, count int, plays int32) ServiceID {
	t.Helper()
	samples := make([]int16, count)
	for i := range samples {
		samples[i] = int16(1000 * (i%17 - 8))
	}
	clip, err := m.CreateClip(1, "audio/wav", 0)
	check(t, err)
	_, err = m.Append(1, clip, pcmWave(rate, 1, samples))
	check(t, err)
	check(t, m.Play(1, clip, plays))
	return clip
}

func TestMediaSampleAndCompletionTimesAcrossFrameBoundaries(t *testing.T) {
	run := func(t *testing.T, rate uint32, count int, plays int32, end, step time.Duration) (ClipInfo, []int16) {
		t.Helper()
		m, err := NewMedia(NewRegistry(16), DefaultMediaLimits())
		check(t, err)
		bus := NewEventBus(16, 32)
		id := timelineClip(t, m, rate, count, plays)
		for start := time.Duration(0); start < end; start += step {
			check(t, m.Advance(start, min(start+step, end), bus))
		}
		info, err := m.Info(1, id)
		check(t, err)
		event, ready := bus.PopReady(end)
		if plays > 0 && (!ready || event.At != end || event.Kind != EventAudioComplete || event.ServiceID != id || info.State != ClipStopped) {
			t.Fatalf("%d Hz, %d samples, %d plays, step %v: completion at %v, ready=%t state=%v, want %v", rate, count, plays, step, event.At, ready, info.State, end)
		}
		if bus.Len() != 0 || plays < 0 && (ready || info.State != ClipPlaying) {
			t.Fatalf("unexpected completion for %d plays", plays)
		}
		return info, m.Drain().PCM16
	}
	compare := func(t *testing.T, rate uint32, count int, plays int32, end time.Duration) {
		t.Helper()
		one, whole := run(t, rate, count, plays, end, end)
		split, pieces := run(t, rate, count, plays, end, 16*time.Millisecond)
		if !reflect.DeepEqual(one, split) || !slices.Equal(whole, pieces) {
			t.Fatalf("partition changed playback: one=%+v (%d samples), split=%+v (%d samples)", one, len(whole), split, len(pieces))
		}
	}
	compare(t, 44100, 44100, 1, time.Second)
	for _, plays := range []int32{-1, 10} {
		for _, count := range []int{256, 512, 768, 1024} {
			t.Run(fmt.Sprintf("%d_samples_%d_plays", count, plays), func(t *testing.T) {
				compare(t, 8000, count, plays, 10*time.Second*time.Duration(count)/8000)
			})
		}
	}
}

func TestMediaStaggeredVoicesKeepPhaseThroughRestoreAndSeek(t *testing.T) {
	render := func(split bool) ([]int16, []ClipInfo, EventBusState) {
		reg := NewRegistry(16)
		m, err := NewMedia(reg, DefaultMediaLimits())
		check(t, err)
		bus := NewEventBus(16, 32)
		var now time.Duration
		var pcm []int16
		advance := func(duration time.Duration) {
			end := now + duration
			step := duration
			if split {
				step = 7*time.Millisecond + 123*time.Nanosecond
			}
			for now < end {
				next := min(now+step, end)
				check(t, m.Advance(now, next, bus))
				now = next
			}
			pcm = append(pcm, m.Drain().PCM16...)
		}
		bgm := timelineClip(t, m, 44100, 1024, -1)
		advance(13 * time.Millisecond)
		effect := timelineClip(t, m, 8000, 768, 3)
		advance(37*time.Millisecond + 123*time.Nanosecond)
		if split {
			saved := m.Snapshot()
			m, err = NewMedia(reg, saved.Limits)
			check(t, err)
			check(t, m.Restore(saved))
		}
		advance(83 * time.Millisecond)
		check(t, m.Pause(1, bgm))
		advance(9 * time.Millisecond)
		check(t, m.Seek(1, effect, 13*time.Millisecond))
		check(t, m.Resume(1, bgm))
		advance(330 * time.Millisecond)
		a, err := m.Info(1, bgm)
		check(t, err)
		b, err := m.Info(1, effect)
		check(t, err)
		return pcm, []ClipInfo{a, b}, bus.Snapshot()
	}
	whole, a, ea := render(false)
	split, b, eb := render(true)
	if !slices.Equal(whole, split) || !reflect.DeepEqual(a, b) || len(ea.Events) != 1 || !reflect.DeepEqual(ea, eb) {
		t.Fatalf("staggered mix: frames %d/%d, players %+v/%+v, events %+v/%+v", len(whole), len(split), a, b, ea, eb)
	}
}

func TestNativeRateShortLoopsStaySampleAligned(t *testing.T) {
	const rate = 44100
	const end = 4 * time.Second
	for _, step := range []time.Duration{16 * time.Millisecond, end} {
		for _, count := range []int{2, 3, 7} {
			m, err := NewMedia(NewRegistry(16), DefaultMediaLimits())
			check(t, err)
			bus := NewEventBus(16, 32)
			id := timelineClip(t, m, rate, count, int32(4*rate/count))
			for t0 := time.Duration(0); t0 < end; t0 += step {
				check(t, m.Advance(t0, min(t0+step, end), bus))
			}
			pcm := m.Drain().PCM16
			if len(pcm) != 4*rate {
				t.Fatalf("got %d output samples", len(pcm))
			}
			for i, v := range pcm {
				if want := int16(1000 * (i%count - 8)); v != want {
					t.Fatalf("loop=%d step=%v sample %d=%d, want %d", count, step, i, v, want)
				}
			}
			event, ok := bus.PopReady(end)
			if !ok || event.ServiceID != id || event.At != end || bus.Len() != 0 {
				t.Fatalf("completion of %d-sample loop: %+v ready=%t", count, event, ok)
			}
		}
	}
}
