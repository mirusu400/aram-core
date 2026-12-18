package runtime

import (
	"slices"
	"testing"
	"time"
)

// idleRenderMedia is a Media holding one clip per score, each a tune of the
// given length in seconds.
func idleRenderMedia(t *testing.T, seconds ...int) (*Media, []ServiceID) {
	t.Helper()
	media, err := NewMedia(NewRegistry(64), DefaultMediaLimits())
	check(t, err)
	clips := make([]ServiceID, len(seconds))
	for index, length := range seconds {
		clips[index], err = media.CreateClip(1, "audio/midi", 0)
		check(t, err)
		_, err = media.Append(1, clips[index], longSMFScore(length, 1+index%3))
		check(t, err)
	}
	return media, clips
}

// playFor plays a clip for the given time and returns what was mixed.
func playFor(t *testing.T, media *Media, clip ServiceID, plays int32, length time.Duration) []int16 {
	t.Helper()
	check(t, media.Play(1, clip, plays))
	return advanceFor(t, media, length)
}

func advanceFor(t *testing.T, media *Media, length time.Duration) []int16 {
	t.Helper()
	check(t, media.Advance(0, length, NewEventBus(64, 64)))
	return media.Drain().PCM16
}

func renderedSamples(media *Media, clip ServiceID) int {
	return len(media.clips[clip].decoded.samples)
}

// A score played to its end keeps nothing a replay needs: the replay starts
// over. Once such renders pass the budget the longest idle one is given up,
// and playing it again is sample for sample what it was (issue #684).
func TestMediaReleasesFinishedScoreRendersPastTheBudget(t *testing.T) {
	media, clips := idleRenderMedia(t, 1, 1, 1)
	first := playFor(t, media, clips[0], 1, 3*time.Second)
	playFor(t, media, clips[1], 1, 3*time.Second)
	playFor(t, media, clips[2], 1, 3*time.Second)
	for index, clip := range clips {
		if info, err := media.Info(1, clip); err != nil || info.State != ClipStopped {
			t.Fatalf("clip %d did not finish: %+v, %v", index, info, err)
		}
		if renderedSamples(media, clip) == 0 {
			t.Fatalf("clip %d kept no render before the budget applied", index)
		}
	}
	// Within the budget nothing is given up.
	media.releaseIdleScoreRenders(1<<30, 1<<30)
	if renderedSamples(media, clips[0]) == 0 {
		t.Fatal("a render within the budget was released")
	}

	// Room for one render: the two that finished first give theirs up.
	one := renderedSamples(media, clips[2])
	duration := media.clips[clips[0]].decoded.duration
	media.releaseIdleScoreRenders(one, 1<<30)
	if got := []int{
		renderedSamples(media, clips[0]),
		renderedSamples(media, clips[1]),
		renderedSamples(media, clips[2]),
	}; got[0] != 0 || got[1] != 0 || got[2] != one {
		t.Fatalf("rendered samples after release = %v, want [0 0 %d]", got, one)
	}
	info, err := media.Info(1, clips[0])
	check(t, err)
	if !info.Decoded || info.Duration != duration || info.Position != duration {
		t.Fatalf("a released clip changed what it reports: %+v", info)
	}

	again := playFor(t, media, clips[0], 1, 3*time.Second)
	if !slices.Equal(first, again) {
		t.Fatal("a released score did not replay sample for sample")
	}
}

// A render something still reads is never given up, whatever the budget:
// not a playing clip's, not a paused one's, not the detached music voice's,
// and not one a playing clip shares with a stopped one.
func TestMediaKeepsRendersInUse(t *testing.T) {
	media, clips := idleRenderMedia(t, 2, 3, 4, 5)
	shared, err := media.CreateClip(1, "audio/midi", 0)
	check(t, err)
	_, err = media.Append(1, shared, longSMFScore(2, 1))
	check(t, err)
	if media.clips[shared].decoded != nil {
		t.Fatal("test setup: a fresh clip is already decoded")
	}

	check(t, media.Play(1, clips[0], -1)) // playing
	check(t, media.Play(1, clips[1], 1))
	check(t, media.Play(1, clips[2], -1))
	check(t, media.Play(1, shared, 1)) // shares clip 0's score
	check(t, media.Play(1, clips[3], 1))
	advanceFor(t, media, 500*time.Millisecond)
	check(t, media.Pause(1, clips[1])) // paused
	media.SetStoppedLoopPreservation(true)
	check(t, media.Stop(1, clips[2])) // handed to the music voice
	check(t, media.Stop(1, shared))   // stopped, but clip 0 still plays it
	check(t, media.Stop(1, clips[3])) // stopped part-way, nothing else reads it
	if !media.MusicVoiceActive() || media.clips[shared].decoded != media.clips[clips[0]].decoded {
		t.Fatal("test setup: no music voice, or the two clips do not share a render")
	}
	if media.clips[clips[3]].decoded == media.clips[clips[0]].decoded {
		t.Fatal("test setup: the idle clip shares a render that is in use")
	}

	media.releaseIdleScoreRenders(0, 0)
	for index, clip := range clips[:3] {
		if renderedSamples(media, clip) == 0 {
			t.Errorf("clip %d lost a render that was in use", index)
		}
	}
	if renderedSamples(media, clips[3]) != 0 {
		t.Error("the one idle render was kept past a budget of nothing")
	}
}

// A clip stopped part-way resumes from there, and bringing its render back
// costs everything before that point at once. It is kept while only the
// first budget is passed, given up past the second, and still resumes with
// the samples it would have had.
func TestMediaReleasesAPartPlayedScoreOnlyPastTheSecondBudget(t *testing.T) {
	run := func(release bool) ([]int16, []int16) {
		media, clips := idleRenderMedia(t, 3)
		head := playFor(t, media, clips[0], 1, time.Second)
		check(t, media.Stop(1, clips[0]))
		media.Drain()
		rendered := renderedSamples(media, clips[0])
		media.releaseIdleScoreRenders(0, rendered)
		if renderedSamples(media, clips[0]) != rendered {
			t.Fatal("a part-played score was released within the second budget")
		}
		if release {
			media.releaseIdleScoreRenders(0, rendered-1)
			if renderedSamples(media, clips[0]) != 0 {
				t.Fatal("a part-played score was kept past the second budget")
			}
		}
		info, err := media.Info(1, clips[0])
		check(t, err)
		if info.Position <= 0 || info.Position >= info.Duration {
			t.Fatalf("test setup: clip stopped at %s of %s", info.Position, info.Duration)
		}
		return head, playFor(t, media, clips[0], 1, time.Second)
	}
	keptHead, keptTail := run(false)
	releasedHead, releasedTail := run(true)
	if !slices.Equal(keptHead, releasedHead) || !slices.Equal(keptTail, releasedTail) {
		t.Fatal("resuming a released score differs from resuming a kept one")
	}
}

// A decode only the cache still names goes before any clip's render does.
func TestMediaDropsUnownedCacheEntriesFirst(t *testing.T) {
	media, clips := idleRenderMedia(t, 1, 1)
	playFor(t, media, clips[0], 1, 3*time.Second)
	playFor(t, media, clips[1], 1, 3*time.Second)
	kept := renderedSamples(media, clips[1])
	check(t, media.DestroyClip(1, clips[0], NewEventBus(64, 64)))
	if len(media.smafCacheFIFO) != 2 {
		t.Fatalf("test setup: cache holds %d entries, want 2", len(media.smafCacheFIFO))
	}

	media.releaseIdleScoreRenders(kept, 1<<30)
	if len(media.smafCacheFIFO) != 1 || len(media.smafCache) != 1 {
		t.Fatalf("cache holds %d entries after release, want the owned one", len(media.smafCacheFIFO))
	}
	if renderedSamples(media, clips[1]) != kept {
		t.Fatal("a clip's render was released while an unowned cache entry could go")
	}
}

// The budget applies by itself as clips start and stop.
func TestMediaAppliesTheIdleRenderBudgetWhenAClipStarts(t *testing.T) {
	const tunes = 6
	lengths := make([]int, tunes)
	for index := range lengths {
		lengths[index] = 44 + index // distinct scores, about 4M samples each
	}
	media, clips := idleRenderMedia(t, lengths...)
	for _, clip := range clips {
		playFor(t, media, clip, 1, 55*time.Second)
	}
	idleSamples := func() int {
		idle := 0
		for _, clip := range clips[1:] {
			idle += renderedSamples(media, clip)
		}
		return idle
	}
	if before := idleSamples(); before <= maxSMAFDecodeCacheSamples {
		t.Fatalf("test setup: five finished scores hold %d samples, within the budget", before)
	}

	check(t, media.Play(1, clips[0], 1))
	if idle := idleSamples(); idle > maxSMAFDecodeCacheSamples {
		t.Fatalf("idle renders hold %d samples, over the budget of %d", idle, maxSMAFDecodeCacheSamples)
	}
	if renderedSamples(media, clips[1]) != 0 {
		t.Fatal("the score idle the longest kept its render")
	}
	if renderedSamples(media, clips[tunes-1]) == 0 {
		t.Fatal("the most recently finished score was released")
	}
}
