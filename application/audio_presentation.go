package application

import (
	"math"
	"time"

	machinecore "github.com/mirusu400/aram-core/core"
	shared "github.com/mirusu400/aram-core/runtime"
)

const publishedAudioRetention = 500 * time.Millisecond

// audioCursorSlack is how far a chunk's guest-time anchor may sit from the
// running output cursor and still count as the same continuous stream.
//
// The mixer decides how many frames an advance produces with a remainder
// accumulator, while the chunk's start index is a truncated guest-time to
// sample conversion. The two answers differ by a sample whenever an advance
// boundary falls between two output frames, which happens constantly once a
// title splits its presentation quantum around a timer. A host that trusts the
// index then sees the stream jump forward or backward by one sample tens of
// times a second and resynchronizes - dropping or re-buffering real audio for
// what is only a rounding difference. Anything inside this window is treated as
// contiguous and given the cursor's index; anything beyond it is a real gap and
// keeps its own anchor.
const audioCursorSlack = time.Millisecond

// DrainPublishedAudio transfers one immutable PCM chunk without taking the
// machine lifecycle lock. The emulation goroutine is the only Media owner; it
// drains Media at a committed service advance and publishes ownership here.
func (m *Machine) DrainPublishedAudio() machinecore.AudioChunk {
	m.audioMu.Lock()
	defer m.audioMu.Unlock()
	if m.publishedAudioHead >= len(m.publishedAudio) {
		if m.audioGenerationPending {
			m.audioGenerationPending = false
			rate, channels := m.audioSampleRate, m.audioChannels
			if rate <= 0 || channels <= 0 {
				limits := shared.DefaultMediaLimits()
				rate, channels = int(limits.OutputSampleRate), int(limits.OutputChannels)
			}
			return machinecore.AudioChunk{SampleRate: rate, Channels: channels,
				StartGuestNS: m.audioEpochGuestNS, Generation: m.audioGeneration}
		}
		return machinecore.AudioChunk{}
	}
	chunk := m.publishedAudio[m.publishedAudioHead]
	m.audioGenerationPending = false
	m.publishedAudio[m.publishedAudioHead] = machinecore.AudioChunk{}
	m.publishedAudioHead++
	m.publishedAudioSamples -= len(chunk.PCM16)
	m.compactPublishedAudioLocked()
	return chunk
}

// compactPublishedAudioLocked removes the consumed prefix once it is large
// enough to matter. Retention can advance publishedAudioHead even when the host
// never drains, so compaction must be shared by both the drain and publish
// paths. Clearing the vacated tail is required as well: reslicing alone would
// leave duplicate PCM slice references alive in the backing array.
func (m *Machine) compactPublishedAudioLocked() {
	if m.publishedAudioHead == 0 {
		return
	}
	if m.publishedAudioHead >= len(m.publishedAudio) {
		clear(m.publishedAudio)
		m.publishedAudio = m.publishedAudio[:0]
		m.publishedAudioHead = 0
		return
	}
	if m.publishedAudioHead < 32 || m.publishedAudioHead*2 < len(m.publishedAudio) {
		return
	}
	active := copy(m.publishedAudio, m.publishedAudio[m.publishedAudioHead:])
	clear(m.publishedAudio[active:])
	m.publishedAudio = m.publishedAudio[:active]
	m.publishedAudioHead = 0
}

// publishAudioFromMedia is called only by the emulation goroutine after a
// successful Services.Advance transaction.
func (m *Machine) publishAudioFromMedia(media *shared.Media, start time.Duration) {
	if media == nil {
		return
	}
	revision := media.OutputRevision()
	audio := media.Drain()
	m.audioMu.Lock()
	defer m.audioMu.Unlock()
	if revision != m.mediaOutputRevision {
		m.nextAudioGenerationLocked(start)
		m.mediaOutputRevision = revision
	}
	m.publishAudioBufferLocked(audio, start)
}

func (m *Machine) publishAudioBuffer(audio shared.AudioBuffer, start time.Duration) {
	m.audioMu.Lock()
	defer m.audioMu.Unlock()
	m.publishAudioBufferLocked(audio, start)
}

func (m *Machine) publishAudioBufferLocked(audio shared.AudioBuffer, start time.Duration) {
	if audio.SampleRate <= 0 || audio.Channels <= 0 ||
		len(audio.PCM16)%audio.Channels != 0 {
		return
	}
	m.audioSampleRate, m.audioChannels = audio.SampleRate, audio.Channels
	if len(audio.PCM16) == 0 {
		return
	}
	if start < 0 {
		start = 0
	}

	m.ensureAudioGenerationLocked()
	startNS := int64(start)
	if startNS < m.audioEpochGuestNS {
		m.nextAudioGenerationLocked(start)
	}
	chunk := machinecore.AudioChunk{
		SampleRate:   audio.SampleRate,
		Channels:     audio.Channels,
		PCM16:        audio.PCM16,
		StartGuestNS: startNS,
		StartSample: m.audioStartSampleLocked(
			time.Duration(startNS-m.audioEpochGuestNS),
			audio.SampleRate,
		),
		Generation: m.audioGeneration,
	}
	m.retainPublishedAudioLocked(&chunk)
	if len(chunk.PCM16) == 0 {
		return
	}
	m.audioCursorSample = chunk.StartSample +
		uint64(len(chunk.PCM16)/chunk.Channels)
	m.audioCursorValid = true
	m.publishedAudio = append(m.publishedAudio, chunk)
	m.publishedAudioSamples += len(chunk.PCM16)
}

// audioStartSampleLocked places a chunk on the published sample timeline. It
// keeps the running cursor whenever the guest-time anchor agrees with it to
// within audioCursorSlack, so mixer rounding cannot punch a hole in an
// otherwise unbroken stream.
func (m *Machine) audioStartSampleLocked(
	elapsed time.Duration,
	sampleRate int,
) uint64 {
	anchor := sampleCursor(elapsed, sampleRate)
	if !m.audioCursorValid {
		return anchor
	}
	slack := sampleCursor(audioCursorSlack, sampleRate)
	if anchor >= m.audioCursorSample {
		if anchor-m.audioCursorSample <= slack {
			return m.audioCursorSample
		}
		return anchor
	}
	if m.audioCursorSample-anchor <= slack {
		return m.audioCursorSample
	}
	return anchor
}

func (m *Machine) retainPublishedAudioLocked(chunk *machinecore.AudioChunk) {
	limitFrames := int64(chunk.SampleRate) * int64(publishedAudioRetention) / int64(time.Second)
	if limitFrames < 1 {
		limitFrames = 1
	}
	limitSamples64 := limitFrames * int64(chunk.Channels)
	if limitSamples64 > int64(math.MaxInt) {
		limitSamples64 = int64(math.MaxInt)
	}
	limitSamples := int(limitSamples64)
	if len(chunk.PCM16) > limitSamples {
		dropSamples := len(chunk.PCM16) - limitSamples
		dropSamples -= dropSamples % chunk.Channels
		if dropSamples > 0 {
			m.advanceChunkStart(chunk, dropSamples)
			chunk.PCM16 = chunk.PCM16[dropSamples:]
			m.publishedAudioDropped += uint64(dropSamples)
		}
	}
	for m.publishedAudioHead < len(m.publishedAudio) &&
		m.publishedAudioSamples+len(chunk.PCM16) > limitSamples {
		dropped := m.publishedAudio[m.publishedAudioHead]
		m.publishedAudio[m.publishedAudioHead] = machinecore.AudioChunk{}
		m.publishedAudioHead++
		m.publishedAudioSamples -= len(dropped.PCM16)
		m.publishedAudioDropped += uint64(len(dropped.PCM16))
	}
	m.compactPublishedAudioLocked()
}

func (m *Machine) advanceChunkStart(chunk *machinecore.AudioChunk, samples int) {
	frames := samples / chunk.Channels
	chunk.StartSample += uint64(frames)
	chunk.StartGuestNS += int64(time.Duration(int64(frames) * int64(time.Second) / int64(chunk.SampleRate)))
}

func (m *Machine) beginAudioGeneration(epoch time.Duration) {
	if epoch < 0 {
		epoch = 0
	}
	m.audioMu.Lock()
	defer m.audioMu.Unlock()
	m.nextAudioGenerationLocked(epoch)
}

// A restore already started a new generation. Acknowledge the matching
// media revision here so the next publish does not start another one.
func (m *Machine) restoreAudioEpochLocked() {
	epoch := m.guestTimeLocked()
	services := m.guestServicesLocked()
	if epoch < 0 {
		epoch = 0
	}
	m.audioMu.Lock()
	defer m.audioMu.Unlock()
	m.ensureAudioGenerationLocked()
	if services != nil && services.Media != nil {
		m.mediaOutputRevision = services.Media.OutputRevision()
	}
	m.audioEpochGuestNS = int64(epoch)
	m.audioCursorSample = 0
	m.audioCursorValid = false
}

func (m *Machine) nextAudioGenerationLocked(epoch time.Duration) {
	if m.audioGeneration == 0 || m.audioGeneration == math.MaxUint64 {
		m.audioGeneration = 1
	} else {
		m.audioGeneration++
	}
	m.audioGenerationPending = true
	m.audioEpochGuestNS = int64(epoch)
	m.audioCursorSample = 0
	m.audioCursorValid = false
	for index := m.publishedAudioHead; index < len(m.publishedAudio); index++ {
		m.publishedAudio[index] = machinecore.AudioChunk{}
	}
	m.publishedAudio = m.publishedAudio[:0]
	m.publishedAudioHead = 0
	m.publishedAudioSamples = 0
}

func (m *Machine) ensureAudioGenerationLocked() {
	if m.audioGeneration == 0 {
		m.audioGeneration = 1
	}
}

func (m *Machine) audioGenerationValue() uint64 {
	m.audioMu.Lock()
	defer m.audioMu.Unlock()
	m.ensureAudioGenerationLocked()
	return m.audioGeneration
}

func sampleCursor(elapsed time.Duration, sampleRate int) uint64 {
	if elapsed <= 0 || sampleRate <= 0 {
		return 0
	}
	seconds := uint64(elapsed / time.Second)
	remainder := uint64(elapsed % time.Second)
	return seconds*uint64(sampleRate) +
		remainder*uint64(sampleRate)/uint64(time.Second)
}

// GuestTime reports the guest clock used for input scheduling.
func (m *Machine) GuestTime() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.execution.active {
		return m.execution.startedAt
	}
	return m.guestTimeLocked()
}

// guestTimeLocked returns the current deterministic guest clock. Callers hold
// m.mu; the audio publication lock is independent.
func (m *Machine) guestTimeLocked() time.Duration {
	switch {
	case m.ktf != nil && m.ktf.Services != nil:
		return m.ktf.Services.Clock.Monotonic()
	case m.wipi != nil && m.wipi.Services != nil:
		return m.wipi.Services.Clock.Monotonic()
	default:
		return 0
	}
}
