package runtime

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"time"
)

type MediaLimits struct {
	MaxClips         uint32
	MaxSourceBytes   uint64
	MaxQueuedSamples uint32
	OutputSampleRate uint32
	OutputChannels   uint8
}

func DefaultMediaLimits() MediaLimits {
	return MediaLimits{
		MaxClips:         256,
		MaxSourceBytes:   64 << 20,
		MaxQueuedSamples: 2_000_000,
		OutputSampleRate: 44_100,
		OutputChannels:   1,
	}
}

func (l MediaLimits) Validate() error {
	if l.MaxClips == 0 || l.MaxSourceBytes == 0 ||
		l.MaxQueuedSamples == 0 || l.OutputSampleRate < 8_000 ||
		l.OutputSampleRate > 192_000 ||
		(l.OutputChannels != 1 && l.OutputChannels != 2) {
		return fmt.Errorf("%w: invalid media limits", ErrInvalidArgument)
	}
	return nil
}

type ClipPlaybackState uint8

const (
	ClipStopped ClipPlaybackState = iota
	ClipPlaying
	ClipPaused
	ClipRecording
)

func (s ClipPlaybackState) Valid() bool {
	return s <= ClipRecording
}

type ClipInfo struct {
	ID             ServiceID
	Owner          OwnerID
	MediaType      string
	Capacity       uint64
	Position       time.Duration
	Duration       time.Duration
	State          ClipPlaybackState
	Volume         uint8
	Muted          bool
	Pan            int8
	RemainingPlays int32
	Decoded        bool
	WaitingForData bool
}

type ClipState struct {
	ID             ServiceID
	Owner          OwnerID
	MediaType      string
	Capacity       uint64
	Source         []byte
	PositionNS     int64
	State          ClipPlaybackState
	Volume         uint8
	Muted          bool
	Pan            int8
	RemainingPlays int32
}

type MediaState struct {
	Limits               MediaLimits
	GlobalVolume         uint8
	GlobalMute           bool
	OutputRemainder      uint64
	QueuedPCM16          []int16
	Clips                []ClipState
	AudioMixMode         bool
	PreserveStoppedLoops bool
	BGMVoice             *BGMVoiceState
	BGMVoiceSig          uint64

	// BGMVoice carries the opt-in stopped-loop compatibility voice. It remains
	// detached from the guest-visible registry so a title may reuse its only
	// clip for an effect without cutting off the loop it just stopped.
	// BGMVoiceSig and the ended markers are legacy schema-v3 fields retained so
	// older save states can still be decoded and validated.
	BGMEndedSig       uint64
	BGMEndedElapsedNS int64
	BGMEndedValid     bool
}

// BGMVoiceState preserves the detached music voice used by the title-specific
// stopped-loop policy.
type BGMVoiceState struct {
	MediaType  string
	Source     []byte
	PositionNS int64
	Volume     uint8
	Muted      bool
	Pan        int8
}

type AudioBuffer struct {
	SampleRate int
	Channels   int
	PCM16      []int16
}

type decodedPCM struct {
	sampleRate         uint32
	channels           uint8
	samples            []int16
	duration           time.Duration
	smaf               *smafRenderStream
	resampleOutputRate uint32
	resampleKernel     *resampleKernel
}

type smafDecodeCacheKey struct {
	digest     [sha256.Size]byte
	sampleRate uint32
}

type smafDecodeCacheEntry struct {
	decoded *decodedPCM
}

const maxSMAFDecodeCacheEntries = 64

// maxSMAFDecodeCacheSamples bounds the PCM the cache may retain. An entry count
// is not a bound on its own: a lazy score renders on demand up to
// maxSMAFSeconds of stereo int16, so 64 fully played tracks would hold
// gigabytes resident on a handset. Retention is re-checked on every insert
// because an entry keeps growing after it is cached.
const maxSMAFDecodeCacheSamples = 16 << 20

// maxResumableScoreSamples bounds the rendered PCM kept for scores that were
// stopped part-way and would resume from there. Such a score costs a burst of
// synthesis to bring back, so it is given four times what a score that
// starts over is.
const maxResumableScoreSamples = 4 * maxSMAFDecodeCacheSamples

type mediaClip struct {
	id             ServiceID
	owner          OwnerID
	mediaType      string
	capacity       uint64
	source         []byte
	decoded        *decodedPCM
	position       time.Duration
	state          ClipPlaybackState
	volume         uint8
	muted          bool
	pan            int8
	remainingPlays int32
	waitingForData bool
	// idleSince orders clips by when they last stopped, by request or by
	// reaching their end. It only decides which idle score gives up its
	// rendered PCM first, so it is not part of the saved state.
	idleSince uint64
}

// Media is a deterministic, headless clip timeline and bounded PCM16 mixer.
// It never opens a host audio device.
type Media struct {
	registry         *Registry
	limits           MediaLimits
	clips            map[ServiceID]*mediaClip
	globalVolume     uint8
	globalMute       bool
	outputRemainder  uint64
	queuedPCM16      []int16
	queuedAudioSpans []mediaAudioSpan
	untimedSamples   int
	dropped          uint64
	outputRevision   uint64

	// mixMode records the user-facing compatibility setting. Registered clips
	// mix in either mode.
	mixMode bool
	// preserveStoppedLoops is an exact-title compatibility policy for games
	// which stop and reuse their sole clip for one-shot effects. bgmVoice is the
	// captured infinite loop that continues while the registered clip is reused.
	preserveStoppedLoops bool
	bgmVoice             *mediaClip

	voiceIDs      []ServiceID
	voiceScratch  []*mediaClip
	mixScratch    []int64
	smafCache     map[smafDecodeCacheKey]smafDecodeCacheEntry
	smafCacheFIFO []smafDecodeCacheKey
	idleSequence  uint64
}

func NewMedia(registry *Registry, limits MediaLimits) (*Media, error) {
	if registry == nil {
		return nil, fmt.Errorf("%w: media registry is nil", ErrInvalidArgument)
	}
	if limits == (MediaLimits{}) {
		limits = DefaultMediaLimits()
	}
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	return &Media{
		registry:     registry,
		limits:       limits,
		clips:        make(map[ServiceID]*mediaClip),
		globalVolume: 100,
	}, nil
}

// SetAudioMixMode records the audio playback policy. The two policies no longer
// differ: the detached music voice the mixing policy used to create violated
// clip lifetime and stop semantics and has been removed, and concurrent clips
// mix in both settings. The flag is kept so existing settings and save states
// still load, and because a title-specific compatibility quirk is the right
// home for any future "ignore the guest's stop" behaviour.
func (m *Media) SetAudioMixMode(on bool) {
	if m.mixMode == on {
		return
	}
	m.mixMode = on
}

// AudioMixMode reports the compatibility policy selection. Both policies keep
// voices attached to registered clips.
func (m *Media) AudioMixMode() bool { return m.mixMode }

// SetStoppedLoopPreservation enables the exact-title compatibility policy for
// games which stop and reuse their only audio clip for effects. It is not a
// general mixer setting: callers must select it from verified package identity.
func (m *Media) SetStoppedLoopPreservation(on bool) {
	if m.preserveStoppedLoops == on {
		return
	}
	m.preserveStoppedLoops = on
	if !on && m.bgmVoice != nil {
		m.bgmVoice = nil
		m.invalidateOutput()
	}
}

// StoppedLoopPreservation reports the title-specific playback policy that must
// be reapplied before restoring a media snapshot.
func (m *Media) StoppedLoopPreservation() bool { return m.preserveStoppedLoops }

// MusicVoiceActive reports whether the title-specific stopped-loop policy is
// currently preserving a background voice.
func (m *Media) MusicVoiceActive() bool { return m.bgmVoice != nil }

// playbackVoices lists every sounding registered source in deterministic order.
func (m *Media) playbackVoices() []*mediaClip {
	m.voiceIDs = m.voiceIDs[:0]
	for id := range m.clips {
		m.voiceIDs = append(m.voiceIDs, id)
	}
	slices.Sort(m.voiceIDs)
	m.voiceScratch = m.voiceScratch[:0]
	for _, id := range m.voiceIDs {
		m.voiceScratch = append(m.voiceScratch, m.clips[id])
	}
	if m.bgmVoice != nil {
		m.voiceScratch = append(m.voiceScratch, m.bgmVoice)
	}
	return m.voiceScratch
}

func (m *Media) CreateClip(
	owner OwnerID,
	mediaType string,
	capacity uint64,
) (ServiceID, error) {
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if len(mediaType) > 127 || strings.IndexByte(mediaType, 0) >= 0 ||
		capacity > m.limits.MaxSourceBytes {
		return 0, fmt.Errorf("%w: invalid media clip definition", ErrInvalidArgument)
	}
	if uint32(len(m.clips)) >= m.limits.MaxClips {
		return 0, fmt.Errorf("%w: media clip count reached %d", ErrLimitExceeded, m.limits.MaxClips)
	}
	id, err := m.registry.Create(owner, KindClip)
	if err != nil {
		return 0, err
	}
	m.clips[id] = &mediaClip{
		id:        id,
		owner:     owner,
		mediaType: mediaType,
		capacity:  capacity,
		volume:    100,
	}
	return id, nil
}

func (m *Media) DestroyClip(owner OwnerID, id ServiceID, bus *EventBus) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if clip.state != ClipStopped {
		return fmt.Errorf("%w: destroy media clip while %v", ErrInvalidState, clip.state)
	}
	if err := m.registry.Destroy(id, owner, KindClip); err != nil {
		return err
	}
	delete(m.clips, id)
	// A stopped clip contributes no future samples. Its removal must not
	// discard already queued output from other clips (or completed playback).
	if bus != nil {
		bus.RemoveService(id)
	}
	return nil
}

func (m *Media) Append(owner OwnerID, id ServiceID, data []byte) (int, error) {
	clip, err := m.get(owner, id)
	if err != nil {
		return 0, err
	}
	size := uint64(len(clip.source)) + uint64(len(data))
	limit := m.limits.MaxSourceBytes
	if clip.capacity != 0 {
		limit = min(limit, clip.capacity)
	}
	if size < uint64(len(clip.source)) || size > limit {
		return 0, fmt.Errorf("%w: media source exceeds %d bytes", ErrLimitExceeded, limit)
	}
	hadDecoded := clip.decoded != nil
	clip.source = append(clip.source, data...)
	decoded := decodeWavePCM16(clip.source)
	if decoded == nil && (hadDecoded || clip.waitingForData) &&
		looksLikeSequencedScore(clip.source) {
		decoded = m.decodeScore(clip.source)
	}
	clip.decoded = decoded
	if decoded != nil {
		clip.waitingForData = false
	} else if clip.state == ClipPlaying || clip.state == ClipPaused {
		// A paused clip stalls the same way and is resumed straight into
		// ClipPlaying, so it needs the flag just as much.
		//
		// Streaming titles reuse one handle and push the next track behind the
		// sound still playing, so an appended buffer routinely leaves the clip
		// undecodable part-way through. That is a stall waiting for the rest of
		// the data, not a fault: advanceLocked treats a playing clip with no
		// decoder and no wait flag as a broken invariant and fails the whole
		// tick, which the machines turn into StateFaulted. The prefix test is
		// deliberately not applied here - a WAV clip that receives SMAF bytes
		// keeps a "RIFF" prefix and would otherwise kill the title.
		clip.waitingForData = true
	}
	if clip.decoded != nil && clip.position > clip.decoded.duration {
		clip.position = clip.decoded.duration
	}
	return len(data), nil
}

func (m *Media) Source(owner OwnerID, id ServiceID) ([]byte, error) {
	clip, err := m.get(owner, id)
	if err != nil {
		return nil, err
	}
	return cloneBytes(clip.source), nil
}

// ReplaceSource atomically installs a stopped clip's encoded buffer.
func (m *Media) ReplaceSource(owner OwnerID, id ServiceID, data []byte) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if clip.state != ClipStopped {
		return fmt.Errorf("%w: replace media buffer while %v", ErrInvalidState, clip.state)
	}
	limit := m.limits.MaxSourceBytes
	if clip.capacity != 0 {
		limit = min(limit, clip.capacity)
	}
	if uint64(len(data)) > limit {
		return fmt.Errorf("%w: media source exceeds %d bytes", ErrLimitExceeded, limit)
	}
	clip.source = cloneBytes(data)
	clip.decoded = decodeWavePCM16(clip.source)
	clip.position = 0
	clip.remainingPlays = 0
	clip.waitingForData = false
	// The clip is stopped, so replacing its source cannot change samples
	// already mixed from other clips (or from a preserved background voice).
	return nil
}

// AvailableBytes reports the consumable encoded bytes remaining at the
// playback cursor. The encoded source is retained for deterministic decode and
// replay, while this view supplies WIPI's decreasing buffer watermark.
func (m *Media) AvailableBytes(owner OwnerID, id ServiceID) (uint64, error) {
	clip, err := m.get(owner, id)
	if err != nil {
		return 0, err
	}
	return uint64(len(m.bufferedSource(clip))), nil
}

func (m *Media) bufferedSource(clip *mediaClip) []byte {
	if clip == nil || len(clip.source) == 0 || clip.decoded == nil ||
		clip.decoded.duration <= 0 || clip.position <= 0 {
		if clip == nil {
			return nil
		}
		return clip.source
	}
	if clip.position >= clip.decoded.duration {
		return clip.source[len(clip.source):]
	}
	// A 64 MB source (MaxSourceBytes) longer than about 275 seconds overflows
	// a plain uint64 product, so the watermark is computed in 128 bits. The
	// quotient always fits: position is below duration, so it stays under
	// len(source).
	high, low := bits.Mul64(uint64(len(clip.source)), uint64(clip.position))
	consumed, _ := bits.Div64(high, low, uint64(clip.decoded.duration))
	return clip.source[min(consumed, uint64(len(clip.source))):]
}

// TakeBuffered removes and returns bytes from the current consumable buffer.
// Reading encoded data while playback owns the cursor is invalid.
func (m *Media) TakeBuffered(owner OwnerID, id ServiceID, count uint64) ([]byte, error) {
	clip, err := m.get(owner, id)
	if err != nil {
		return nil, err
	}
	if clip.state != ClipStopped {
		return nil, fmt.Errorf("%w: read media buffer while %v", ErrInvalidState, clip.state)
	}
	available := m.bufferedSource(clip)
	count = min(count, uint64(len(available)))
	if count == 0 {
		// A zero-length read is the size probe titles make before allocating
		// their own buffer. It must not consume the clip: rewriting the source
		// to the tail here would strip a WAV's header and leave the clip
		// undecodable for its next Play.
		return nil, nil
	}
	result := cloneBytes(available[:count])
	clip.source = cloneBytes(available[count:])
	clip.position = 0
	clip.decoded = decodeWavePCM16(clip.source)
	clip.waitingForData = false
	m.invalidateOutput()
	return result, nil
}

func (m *Media) Clear(owner OwnerID, id ServiceID) error {
	return m.ReplaceSource(owner, id, nil)
}

// ResetForReconcile returns a clip to the empty stopped state whatever it is
// doing now. It exists for the adapters' save/restore reconcilers, which
// rebuild each shared clip from their own mirror and therefore own the state
// they are overwriting. Guest-facing clears must keep using Clear, which
// enforces WIPI's precondition that a sounding clip cannot be cleared.
func (m *Media) ResetForReconcile(owner OwnerID, id ServiceID) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	clip.source = nil
	clip.decoded = nil
	clip.position = 0
	clip.state = ClipStopped
	clip.remainingPlays = 0
	clip.waitingForData = false
	return nil
}

// Prepare decodes a complete stopped clip without starting playback or
// invalidating queued output. Unsupported or partial sources remain stopped.
// Unlike Play, Prepare never enters the streaming wait-for-data state.
func (m *Media) Prepare(owner OwnerID, id ServiceID) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if clip.state != ClipStopped {
		return fmt.Errorf("%w: prepare media clip while %v", ErrInvalidState, clip.state)
	}
	if clip.decoded == nil && looksLikeSequencedScore(clip.source) {
		clip.decoded = m.decodeScore(clip.source)
	}
	if clip.decoded == nil || clip.decoded.duration <= 0 {
		return fmt.Errorf("%w: %q clip cannot be decoded", ErrMediaUnsupported, clip.mediaType)
	}
	return nil
}

func (m *Media) Play(owner OwnerID, id ServiceID, plays int32) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if plays == 0 || plays < -1 {
		return fmt.Errorf("%w: invalid media play count %d", ErrInvalidArgument, plays)
	}
	if clip.state != ClipStopped {
		return fmt.Errorf("%w: play media clip while %v", ErrInvalidState, clip.state)
	}
	if clip.decoded == nil && looksLikeSequencedScore(clip.source) {
		clip.decoded = m.decodeScore(clip.source)
	}
	if clip.decoded == nil && looksLikeSequencedPrefix(clip.source) {
		clip.waitingForData = true
	} else if clip.decoded == nil || clip.decoded.duration <= 0 {
		return fmt.Errorf("%w: %q clip cannot be decoded", ErrMediaUnsupported, clip.mediaType)
	}
	if clip.decoded != nil && clip.position >= clip.decoded.duration {
		clip.position = 0
	}
	// A new loop is a deliberate BGM selection. Retire any voice captured from
	// the previous loop before the registered clip begins sounding.
	if plays == -1 && m.bgmVoice != nil {
		m.bgmVoice = nil
		m.invalidateOutput()
	}
	clip.remainingPlays = plays
	clip.state = ClipPlaying
	m.releaseIdleScoreRenders(maxSMAFDecodeCacheSamples, maxResumableScoreSamples)
	return nil
}

func (m *Media) Pause(owner OwnerID, id ServiceID) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if clip.state != ClipPlaying {
		return fmt.Errorf("%w: pause media clip while %v", ErrInvalidState, clip.state)
	}
	clip.state = ClipPaused
	m.invalidateOutput()
	return nil
}

func (m *Media) Resume(owner OwnerID, id ServiceID) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if clip.state != ClipPaused {
		return fmt.Errorf("%w: resume media clip while %v", ErrInvalidState, clip.state)
	}
	clip.state = ClipPlaying
	return nil
}

func (m *Media) Stop(owner OwnerID, id ServiceID) error {
	return m.stop(owner, id, m.preserveStoppedLoops, true)
}

// StopOnTimeline stops future mixing without retracting samples rendered before
// the current guest time. Use this for per-clip guest stops: clearing the mixed
// output would also erase other voices and short effects waiting in host buffers.
// Playback retains the configured loop compatibility policy.
func (m *Media) StopOnTimeline(owner OwnerID, id ServiceID) error {
	return m.stop(owner, id, m.preserveStoppedLoops, false)
}

// StopForRelease stops future mixing before releasing a clip. It keeps already
// rendered output, but never captures a freed loop as a background voice.
func (m *Media) StopForRelease(owner OwnerID, id ServiceID) error {
	return m.stop(owner, id, false, false)
}

// StopWithoutPreservation stops a loop being freed rather than retaining it as
// a detached background voice. The title's compatibility policy remains enabled
// for subsequent stop-and-reuse operations.
func (m *Media) StopWithoutPreservation(owner OwnerID, id ServiceID) error {
	return m.stop(owner, id, false, true)
}

func (m *Media) stop(owner OwnerID, id ServiceID, preserveStoppedLoop, discardOutput bool) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if clip.state != ClipPlaying && clip.state != ClipPaused && clip.state != ClipRecording {
		return fmt.Errorf("%w: stop media clip while %v", ErrInvalidState, clip.state)
	}
	preservedOutput := false
	if preserveStoppedLoop && clip.state == ClipPlaying && clip.remainingPlays == -1 &&
		clip.decoded != nil && clip.decoded.duration > 0 {
		// Transferring the same loop at the same position leaves the mix
		// continuous unless it replaces an older detached background voice.
		preservedOutput = m.bgmVoice == nil && clip.state == ClipPlaying
		m.bgmVoice = &mediaClip{
			mediaType:      clip.mediaType,
			source:         cloneBytes(clip.source),
			decoded:        clip.decoded,
			position:       clip.position,
			state:          ClipPlaying,
			volume:         clip.volume,
			muted:          clip.muted,
			pan:            clip.pan,
			remainingPlays: -1,
		}
	}
	clip.state = ClipStopped
	clip.remainingPlays = 0
	clip.waitingForData = false
	m.noteIdle(clip)
	if discardOutput && !preservedOutput {
		m.invalidateOutput()
	}
	m.releaseIdleScoreRenders(maxSMAFDecodeCacheSamples, maxResumableScoreSamples)
	return nil
}

func (m *Media) Seek(owner OwnerID, id ServiceID, position time.Duration) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if clip.decoded == nil && position != 0 && looksLikeSequencedScore(clip.source) {
		// A score is decoded when it is first prepared or played. Decode it
		// here too, or a position past its end is accepted now and refused by
		// the next state save or load, which do decode it.
		clip.decoded = m.decodeScore(clip.source)
	}
	if position < 0 || (clip.decoded != nil && position > clip.decoded.duration) {
		return fmt.Errorf("%w: invalid clip position %s", ErrInvalidArgument, position)
	}
	if clip.position == position {
		// Seeking to where the cursor already sits is not a discontinuity, and
		// the state reconcilers re-seek every clip to its current position on
		// every save. Invalidating here would drop buffered PCM and start a new
		// audio generation each time a title is saved.
		return nil
	}
	clip.position = position
	m.invalidateOutput()
	return nil
}

// OutputRevision changes whenever buffered audio becomes stale because of a
// guest-visible discontinuity. Frontends use it to discard already-published
// chunks before accepting newly mixed samples.
func (m *Media) OutputRevision() uint64 { return m.outputRevision }

func (m *Media) invalidateOutput() {
	m.queuedPCM16 = m.queuedPCM16[:0]
	m.queuedAudioSpans = m.queuedAudioSpans[:0]
	m.untimedSamples = 0
	m.outputRemainder = 0
	m.outputRevision++
}

func (m *Media) SetClipGain(
	owner OwnerID,
	id ServiceID,
	volume uint8,
	muted bool,
	pan int8,
) error {
	clip, err := m.get(owner, id)
	if err != nil {
		return err
	}
	if volume > 100 || pan < -100 || pan > 100 {
		return fmt.Errorf("%w: invalid clip gain", ErrInvalidArgument)
	}
	if clip.volume == volume && clip.muted == muted && clip.pan == pan {
		return nil
	}
	changesAudibleOutput := clip.state == ClipPlaying && clip.decoded != nil &&
		clip.decoded.duration > 0 && !m.globalMute && m.globalVolume != 0 &&
		((!clip.muted && clip.volume != 0) || (!muted && volume != 0))
	clip.volume, clip.muted, clip.pan = volume, muted, pan
	// Setting up a stopped effect does not change the current mix, including
	// an exact-title background loop detached from this same clip.
	if changesAudibleOutput {
		m.invalidateOutput()
	}
	return nil
}

func (m *Media) SetGlobalGain(volume uint8, muted bool) error {
	if volume > 100 {
		return fmt.Errorf("%w: invalid global volume %d", ErrInvalidArgument, volume)
	}
	if m.globalVolume == volume && m.globalMute == muted {
		return nil
	}
	m.globalVolume, m.globalMute = volume, muted
	m.invalidateOutput()
	return nil
}

func (m *Media) Info(owner OwnerID, id ServiceID) (ClipInfo, error) {
	clip, err := m.get(owner, id)
	if err != nil {
		return ClipInfo{}, err
	}
	info := ClipInfo{
		ID:             clip.id,
		Owner:          clip.owner,
		MediaType:      clip.mediaType,
		Capacity:       clip.capacity,
		Position:       clip.position,
		State:          clip.state,
		Volume:         clip.volume,
		Muted:          clip.muted,
		Pan:            clip.pan,
		RemainingPlays: clip.remainingPlays,
		Decoded:        clip.decoded != nil,
		WaitingForData: clip.waitingForData,
	}
	if clip.decoded != nil {
		info.Duration = clip.decoded.duration
	}
	return info, nil
}

func (m *Media) Advance(start, end time.Duration, bus *EventBus) error {
	if start < 0 || end < start || bus == nil {
		return fmt.Errorf("%w: invalid media advance", ErrInvalidArgument)
	}
	playing := m.bgmVoice != nil && m.bgmVoice.state == ClipPlaying
	for _, clip := range m.clips {
		if clip.state == ClipPlaying {
			playing = true
			break
		}
	}
	if !playing {
		// With nothing playing an advance mixes no frames, moves no clip and
		// raises no event, so there is nothing to undo and no reason to copy
		// every clip's source first. Adapters that call this every tick paid
		// for that copy through all the silence of a session.
		return m.advanceLocked(start, end, bus)
	}
	// As in Services.Advance, only playback cursors and the output queue
	// can change. In particular, immutable encoded and decoded clips stay put.
	var mediaBefore mediaAdvanceState
	m.captureAdvance(&mediaBefore)
	var busBefore EventBusState
	bus.SnapshotInto(&busBefore)
	droppedBefore := m.dropped
	if err := m.advanceLocked(start, end, bus); err != nil {
		m.restoreAdvance(&mediaBefore)
		_ = bus.Restore(busBefore)
		m.dropped = droppedBefore
		return err
	}
	return nil
}

// advanceLocked mixes and advances the media timeline without taking its own
// rollback snapshot. Services.Advance already snapshots the whole service state
// (media and the event bus included) for its per-frame transaction, so it calls
// this directly to avoid cloning the event queue and clip sources twice every
// frame — that duplicate snapshot dominated per-frame allocation. On error it
// leaves partial state; the caller (public Advance or Services.Advance) owns the
// restore. Standalone callers use the public Advance wrapper above.
func (m *Media) advanceLocked(start, end time.Duration, bus *EventBus) error {
	if start < 0 || end < start || bus == nil {
		return fmt.Errorf("%w: invalid media advance", ErrInvalidArgument)
	}
	delta := end - start
	voices := m.playbackVoices()
	// Release clip pointers even if the next tick has fewer voices or never runs.
	defer clear(voices)
	activeDecoded := false
	audible := false
	for _, clip := range voices {
		if clip.state != ClipPlaying {
			continue
		}
		if clip.decoded == nil || clip.decoded.duration <= 0 {
			if clip.waitingForData {
				continue
			}
			return fmt.Errorf("%w: playing clip has no decoder", ErrMediaUnsupported)
		}
		activeDecoded = true
		if !clip.muted && !m.globalMute && clip.volume != 0 && m.globalVolume != 0 {
			audible = true
		}
	}
	if !activeDecoded {
		m.outputRemainder = 0
		return nil
	}
	rate := uint64(m.limits.OutputSampleRate)
	if uint64(delta) > (math.MaxUint64-m.outputRemainder)/rate {
		return fmt.Errorf("%w: media output frame count overflow", ErrLimitExceeded)
	}
	numerator := m.outputRemainder + uint64(delta)*rate
	frameCount := numerator / uint64(time.Second)
	if frameCount > uint64(math.MaxInt) {
		return fmt.Errorf("%w: media advance exceeds host limits", ErrLimitExceeded)
	}
	// The mixer retains the newest MaxQueuedSamples samples. Frames older than
	// that window cannot survive this advance, so they are neither mixed nor
	// stored: rendering them would only produce work that retention discards.
	firstFrame := uint64(0)
	if maxFrames := m.retainedFrames(); audible && frameCount > maxFrames {
		firstFrame = frameCount - maxFrames
	}
	sampleCount := uint64(0)
	if audible {
		sampleCount = (frameCount - firstFrame) * uint64(m.limits.OutputChannels)
	}

	if cap(m.mixScratch) < int(sampleCount) {
		m.mixScratch = make([]int64, int(sampleCount))
	} else {
		m.mixScratch = m.mixScratch[:int(sampleCount)]
		clear(m.mixScratch)
	}
	// outputRemainder measures the fraction of a frame already elapsed at
	// start. Recover the preceding sample boundary (rounded down to whole
	// nanoseconds) and its fractional nanosecond. Use that same origin both
	// to sample the clip and to move its cursor. Then splitting a block cannot
	// round its duration down again at each boundary or shift completion times.
	pendingNS := (m.outputRemainder + rate - 1) / rate
	phase := pendingNS*rate - m.outputRemainder
	timelineStart := max(time.Duration(0), start-time.Duration(pendingNS))
	frameOffset := func(frame uint64) time.Duration {
		return time.Duration((frame*uint64(time.Second) + phase) / rate)
	}
	mixed := m.mixScratch
	for _, clip := range voices {
		if clip.state != ClipPlaying || clip.decoded == nil ||
			clip.decoded.duration <= 0 || clip.muted || m.globalMute ||
			clip.volume == 0 || m.globalVolume == 0 {
			continue
		}
		// Native-rate voices already use output frame indices. Convert the
		// saved position and loop length just once per block.
		native := clip.decoded.sampleRate == m.limits.OutputSampleRate
		var base, length uint64
		if native {
			base, length = clip.pcmFrames()
		}
		for frame := firstFrame; frame < frameCount; frame++ {
			var left, right int16
			var ok bool
			if native {
				left, right, ok = clip.pcmSampleAt(base+frame, length)
			} else {
				left, right, ok = m.clipSampleAt(clip, frameOffset(frame))
			}
			if !ok {
				continue
			}
			left, right = applyGain(
				left,
				right,
				uint32(clip.volume)*uint32(m.globalVolume),
				clip.pan,
			)
			slot := frame - firstFrame
			if m.limits.OutputChannels == 1 {
				mixed[slot] += (int64(left) + int64(right)) / 2
			} else {
				mixed[slot*2] += int64(left)
				mixed[slot*2+1] += int64(right)
			}
		}
	}
	m.dropped += firstFrame * uint64(m.limits.OutputChannels)
	m.queueOutput(mixed, start, end, firstFrame, audible)
	m.outputRemainder = numerator % uint64(time.Second)
	for _, clip := range voices {
		if clip.state != ClipPlaying || clip.decoded == nil || clip.decoded.duration <= 0 {
			continue
		}
		if err := m.advanceClipTimeline(clip, frameCount, frameOffset, timelineStart, bus); err != nil {
			return err
		}
	}
	return nil
}

// retainedFrames reports how many output frames fit in the retention window.
func (m *Media) retainedFrames() uint64 {
	return uint64(m.limits.MaxQueuedSamples) / uint64(m.limits.OutputChannels)
}

// DroppedSamples reports how many mixed samples retention has discarded
// because the host did not drain them in time.
func (m *Media) DroppedSamples() uint64 {
	return m.dropped
}

func (m *Media) Drain() AudioBuffer {
	result := AudioBuffer{
		SampleRate: int(m.limits.OutputSampleRate),
		Channels:   int(m.limits.OutputChannels),
		PCM16:      append([]int16(nil), m.queuedPCM16...),
	}
	m.queuedPCM16 = m.queuedPCM16[:0]
	m.queuedAudioSpans = m.queuedAudioSpans[:0]
	m.untimedSamples = 0
	return result
}

// mediaAdvanceState is the part of a Media that advanceLocked can change, kept
// so Services.Advance can undo the advance when a later step of the same tick
// fails.
//
// It exists because the rollback used the full Snapshot, which clones every
// clip's source bytes.
// That runs on every tick whether or not anything fails, and on a title with
// audio loaded it was 17% of the frame - all of it copying bytes advanceLocked
// cannot touch. Advancing only moves playback positions and the mixed output
// queue, so only those are captured, into buffers reused across ticks.
//
// Like MediaState, it deliberately does not carry the dropped-sample counter:
// Restore does not reset it either, so a rolled-back advance leaves the same
// diagnostic total it always has.
type mediaAdvanceState struct {
	outputRemainder  uint64
	queuedPCM16      []int16
	queuedAudioSpans []mediaAudioSpan
	untimedSamples   int
	clips            []mediaClipAdvanceState
}

// mediaClipAdvanceState is one voice's rollback record. The clip is held by
// pointer because advanceLocked never adds or removes a voice, so the set is
// the same when the rollback runs.
type mediaClipAdvanceState struct {
	clip           *mediaClip
	position       time.Duration
	state          ClipPlaybackState
	remainingPlays int32
}

// captureAdvance records what an advance may change, reusing destination's
// buffers.
func (m *Media) captureAdvance(destination *mediaAdvanceState) {
	destination.outputRemainder = m.outputRemainder
	destination.queuedPCM16 = append(
		destination.queuedPCM16[:0],
		m.queuedPCM16...,
	)
	destination.queuedAudioSpans = append(destination.queuedAudioSpans[:0], m.queuedAudioSpans...)
	destination.untimedSamples = m.untimedSamples
	destination.clips = destination.clips[:0]
	for _, clip := range m.clips {
		if clip.state != ClipPlaying {
			continue
		}
		destination.clips = append(destination.clips, mediaClipAdvanceState{
			clip:           clip,
			position:       clip.position,
			state:          clip.state,
			remainingPlays: clip.remainingPlays,
		})
	}
	if m.bgmVoice != nil && m.bgmVoice.state == ClipPlaying {
		destination.clips = append(destination.clips, mediaClipAdvanceState{
			clip:           m.bgmVoice,
			position:       m.bgmVoice.position,
			state:          m.bgmVoice.state,
			remainingPlays: m.bgmVoice.remainingPlays,
		})
	}
}

// restoreAdvance puts back what captureAdvance recorded.
func (m *Media) restoreAdvance(saved *mediaAdvanceState) {
	m.outputRemainder = saved.outputRemainder
	m.queuedPCM16 = append(m.queuedPCM16[:0], saved.queuedPCM16...)
	m.queuedAudioSpans = append(m.queuedAudioSpans[:0], saved.queuedAudioSpans...)
	m.untimedSamples = saved.untimedSamples
	for _, clip := range saved.clips {
		clip.clip.position = clip.position
		clip.clip.state = clip.state
		clip.clip.remainingPlays = clip.remainingPlays
	}
}

func (m *Media) Snapshot() MediaState {
	state := MediaState{
		Limits:               m.limits,
		GlobalVolume:         m.globalVolume,
		GlobalMute:           m.globalMute,
		OutputRemainder:      m.outputRemainder,
		QueuedPCM16:          append([]int16(nil), m.queuedPCM16...),
		AudioMixMode:         m.mixMode,
		PreserveStoppedLoops: m.preserveStoppedLoops,
	}
	if m.bgmVoice != nil {
		state.BGMVoice = &BGMVoiceState{
			MediaType:  m.bgmVoice.mediaType,
			Source:     cloneBytes(m.bgmVoice.source),
			PositionNS: int64(m.bgmVoice.position),
			Volume:     m.bgmVoice.volume,
			Muted:      m.bgmVoice.muted,
			Pan:        m.bgmVoice.pan,
		}
	}
	for _, id := range m.sortedClipIDs() {
		clip := m.clips[id]
		state.Clips = append(state.Clips, ClipState{
			ID:             clip.id,
			Owner:          clip.owner,
			MediaType:      clip.mediaType,
			Capacity:       clip.capacity,
			Source:         cloneBytes(clip.source),
			PositionNS:     int64(clip.position),
			State:          clip.state,
			Volume:         clip.volume,
			Muted:          clip.muted,
			Pan:            clip.pan,
			RemainingPlays: clip.remainingPlays,
		})
	}
	return state
}

func (m *Media) Restore(state MediaState) error {
	if err := state.Limits.Validate(); err != nil ||
		state.GlobalVolume > 100 ||
		(state.BGMVoice != nil && !state.PreserveStoppedLoops) ||
		state.BGMEndedElapsedNS < 0 ||
		time.Duration(state.BGMEndedElapsedNS) > 750*time.Millisecond ||
		state.OutputRemainder >= uint64(time.Second) ||
		len(state.QueuedPCM16) > int(state.Limits.MaxQueuedSamples) ||
		len(state.Clips) > int(state.Limits.MaxClips) {
		return fmt.Errorf("%w: invalid media state limits", ErrInvalidState)
	}
	clips := make(map[ServiceID]*mediaClip, len(state.Clips))
	var previous ServiceID
	for index, saved := range state.Clips {
		if !saved.ID.Valid() || (index != 0 && saved.ID <= previous) ||
			len(saved.MediaType) > 127 ||
			strings.IndexByte(saved.MediaType, 0) >= 0 ||
			saved.MediaType != strings.ToLower(strings.TrimSpace(saved.MediaType)) ||
			saved.Capacity > state.Limits.MaxSourceBytes ||
			uint64(len(saved.Source)) > state.Limits.MaxSourceBytes ||
			(saved.Capacity != 0 && uint64(len(saved.Source)) > saved.Capacity) ||
			saved.PositionNS < 0 || !saved.State.Valid() ||
			saved.Volume > 100 || saved.Pan < -100 || saved.Pan > 100 ||
			saved.RemainingPlays < -1 ||
			m.registry.Validate(saved.ID, saved.Owner, KindClip) != nil {
			return fmt.Errorf("%w: invalid media clip %d", ErrInvalidState, index)
		}
		if (saved.State == ClipStopped || saved.State == ClipRecording) &&
			saved.RemainingPlays != 0 ||
			(saved.State == ClipPlaying || saved.State == ClipPaused) &&
				saved.RemainingPlays != -1 && saved.RemainingPlays <= 0 {
			return fmt.Errorf("%w: invalid media clip %d playback count", ErrInvalidState, index)
		}
		clip := &mediaClip{
			id:             saved.ID,
			owner:          saved.Owner,
			mediaType:      saved.MediaType,
			capacity:       saved.Capacity,
			source:         cloneBytes(saved.Source),
			position:       time.Duration(saved.PositionNS),
			state:          saved.State,
			volume:         saved.Volume,
			muted:          saved.Muted,
			pan:            saved.Pan,
			remainingPlays: saved.RemainingPlays,
		}
		clip.decoded = decodeWavePCM16(clip.source)
		if clip.decoded == nil && looksLikeSequencedScore(clip.source) {
			// Restoring the decoder is not limited to sounding clips. A stopped
			// score clip still reports its duration through Info and still owes
			// a decreasing watermark to AvailableBytes, so leaving it undecoded
			// makes a restored machine disagree with the one it was saved from.
			clip.decoded = m.decodeScoreAtRate(
				clip.source,
				state.Limits.OutputSampleRate,
			)
		}
		if clip.decoded == nil &&
			(saved.State == ClipPlaying || saved.State == ClipPaused) {
			// A sounding clip whose buffer does not decode yet is stalled
			// waiting for the rest of its stream, which is the same state
			// Append leaves behind. Advance skips it; it must not fail the
			// load.
			clip.waitingForData = true
		}
		if clip.decoded != nil && clip.position > clip.decoded.duration {
			return fmt.Errorf("%w: media clip %d position exceeds duration", ErrInvalidState, index)
		}
		clips[saved.ID] = clip
		previous = saved.ID
	}
	var bgmVoice *mediaClip
	if state.BGMVoice != nil {
		v := state.BGMVoice
		if len(v.MediaType) > 127 || strings.IndexByte(v.MediaType, 0) >= 0 ||
			v.MediaType != strings.ToLower(strings.TrimSpace(v.MediaType)) ||
			uint64(len(v.Source)) > state.Limits.MaxSourceBytes ||
			v.PositionNS < 0 || v.Volume > 100 ||
			v.Pan < -100 || v.Pan > 100 {
			return fmt.Errorf("%w: invalid media music voice", ErrInvalidState)
		}
		decoded := decodeWavePCM16(v.Source)
		if decoded == nil && looksLikeSequencedScore(v.Source) {
			decoded = m.decodeScoreAtRate(
				v.Source,
				state.Limits.OutputSampleRate,
			)
		}
		if decoded != nil && time.Duration(v.PositionNS) > decoded.duration {
			return fmt.Errorf("%w: media music voice position exceeds duration", ErrInvalidState)
		}
		if state.PreserveStoppedLoops && decoded != nil && decoded.duration > 0 {
			bgmVoice = &mediaClip{
				mediaType:      v.MediaType,
				source:         cloneBytes(v.Source),
				decoded:        decoded,
				position:       time.Duration(v.PositionNS),
				state:          ClipPlaying,
				volume:         v.Volume,
				muted:          v.Muted,
				pan:            v.Pan,
				remainingPlays: -1,
			}
		}
	}
	m.limits = state.Limits
	m.clips = clips
	m.globalVolume = state.GlobalVolume
	m.globalMute = state.GlobalMute
	m.outputRemainder = state.OutputRemainder
	m.queuedPCM16 = append([]int16(nil), state.QueuedPCM16...)
	// Presentation anchors are host state, like outputRevision. Keep the
	// legacy snapshot PCM contract, but never invent timestamps for it.
	m.queuedAudioSpans = m.queuedAudioSpans[:0]
	m.untimedSamples = len(m.queuedPCM16)
	m.mixMode = state.AudioMixMode
	m.preserveStoppedLoops = state.PreserveStoppedLoops
	m.bgmVoice = bgmVoice
	m.outputRevision++
	return nil
}

func looksLikeSequencedPrefix(data []byte) bool {
	return len(data) >= 4 && (string(data[:4]) == "MMMD" || string(data[:4]) == "MThd")
}

func (m *Media) get(owner OwnerID, id ServiceID) (*mediaClip, error) {
	if err := m.registry.Validate(id, owner, KindClip); err != nil {
		return nil, err
	}
	clip := m.clips[id]
	if clip == nil {
		return nil, fmt.Errorf("%w: media clip %s", ErrInvalidState, id)
	}
	return clip, nil
}

func (m *Media) sortedClipIDs() []ServiceID {
	ids := make([]ServiceID, 0, len(m.clips))
	for id := range m.clips {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (m *Media) decodeScore(data []byte) *decodedPCM {
	return m.decodeScoreAtRate(data, m.limits.OutputSampleRate)
}

// decodeScoreAtRate shares a deterministic decoded stream for identical score
// bytes, in either container the synthesiser plays. Playback position, gain,
// looping, and completion state live on each mediaClip, while decoded PCM is a
// content property. A lazy stream may append to its shared sample prefix, but
// never changes an existing sample.
func (m *Media) decodeScoreAtRate(data []byte, sampleRate uint32) *decodedPCM {
	key := smafDecodeCacheKey{
		digest:     sha256.Sum256(data),
		sampleRate: sampleRate,
	}
	if cached, ok := m.smafCache[key]; ok {
		return cached.decoded
	}
	decoded := decodeScoreLazyPCM16(data, sampleRate)
	if m.smafCache == nil {
		m.smafCache = make(map[smafDecodeCacheKey]smafDecodeCacheEntry)
	}
	if len(m.smafCacheFIFO) == maxSMAFDecodeCacheEntries {
		m.evictOldestSMAFDecode()
	}
	m.smafCache[key] = smafDecodeCacheEntry{decoded: decoded}
	m.smafCacheFIFO = append(m.smafCacheFIFO, key)
	// The newest entry is always kept: a single score longer than the budget
	// must still be shared by the clip and the persistent music voice.
	for len(m.smafCacheFIFO) > 1 &&
		m.smafCacheSamples() > maxSMAFDecodeCacheSamples {
		m.evictOldestSMAFDecode()
	}
	return decoded
}

// smafCacheSamples reports the PCM the cache holds. A dropped entry keeps
// playing for whichever clip already points at it; only the sharing is lost.
func (m *Media) smafCacheSamples() int {
	total := 0
	for _, key := range m.smafCacheFIFO {
		if entry := m.smafCache[key]; entry.decoded != nil {
			total += len(entry.decoded.samples)
		}
	}
	return total
}

// noteIdle records that a clip has just stopped sounding.
func (m *Media) noteIdle(clip *mediaClip) {
	m.idleSequence++
	clip.idleSince = m.idleSequence
}

// idleScoreRender is one lazily rendered score that no voice is playing.
type idleScoreRender struct {
	decoded *decodedPCM
	source  []byte
	// busy marks a score a playing or paused clip, or the detached music
	// voice, still reads.
	busy bool
	// resumable marks a score some clip stopped part-way through. Playing
	// that clip again continues from there, which needs everything before
	// it rendered again in one go.
	resumable bool
	idleSince uint64
	clip      ServiceID
}

// releaseIdleScoreRenders bounds the PCM kept for scores nothing is playing.
//
// A score is synthesized as playback reaches it and the result is kept, so
// that a loop or a replay costs nothing. It was kept for as long as the clip
// existed: a title that creates every effect and tune as a clip at start-up
// and holds them to the end kept every second of every one it had ever
// played, 176 KB a second at the default output and up to 32 MB a tune
// (issue #684). The cache's own budget did not help, as it counts only what
// the cache table holds and an entry it drops stays with its clip.
//
// The synthesizer is deterministic, so a render can be thrown away and made
// again. Once the idle renders together pass restartBudget, those whose clips
// would start over (never played part-way, or played to the end) give theirs
// up, longest idle first: playing one again renders as the first time did.
// Past resumeBudget the ones stopped part-way follow. Renders that a playing
// or paused clip or the music voice reads are never touched.
//
// It runs when a clip starts or stops. Renders only grow while something
// plays, so between two calls the excess is at most what was playing.
func (m *Media) releaseIdleScoreRenders(restartBudget, resumeBudget int) {
	// Most titles never come near the budget. This sum counts a shared
	// render once per clip, so it can only overstate.
	bound := m.smafCacheSamples()
	for _, clip := range m.clips {
		if clip.decoded != nil && clip.decoded.smaf != nil {
			bound += len(clip.decoded.samples)
		}
	}
	if bound <= restartBudget {
		return
	}

	renders := make(map[*decodedPCM]*idleScoreRender)
	var ordered []*idleScoreRender
	for _, id := range m.sortedClipIDs() {
		clip := m.clips[id]
		decoded := clip.decoded
		if decoded == nil || decoded.smaf == nil {
			continue
		}
		render := renders[decoded]
		if render == nil {
			render = &idleScoreRender{decoded: decoded, source: clip.source, clip: id}
			renders[decoded] = render
			ordered = append(ordered, render)
		}
		switch {
		case clip.state != ClipStopped:
			render.busy = true
		case clip.position > 0 && clip.position < decoded.duration:
			render.resumable = true
		}
		render.idleSince = max(render.idleSince, clip.idleSince)
	}
	if voice := m.bgmVoice; voice != nil && voice.decoded != nil {
		if render := renders[voice.decoded]; render != nil {
			render.busy = true
		} else {
			renders[voice.decoded] = &idleScoreRender{decoded: voice.decoded, busy: true}
		}
	}

	idle := 0
	for _, render := range ordered {
		if !render.busy {
			idle += len(render.decoded.samples)
		}
	}
	// An entry only the cache still names is kept for a clip that may ask
	// for the same score again. Nothing would resume it, so it goes first.
	unowned := func(key smafDecodeCacheKey) int {
		if decoded := m.smafCache[key].decoded; decoded != nil && renders[decoded] == nil {
			return len(decoded.samples)
		}
		return 0
	}
	for _, key := range m.smafCacheFIFO {
		idle += unowned(key)
	}
	if idle > restartBudget {
		kept := m.smafCacheFIFO[:0]
		for _, key := range m.smafCacheFIFO {
			if samples := unowned(key); samples != 0 && idle > restartBudget {
				idle -= samples
				delete(m.smafCache, key)
				continue
			}
			kept = append(kept, key)
		}
		m.smafCacheFIFO = kept
	}

	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].idleSince != ordered[j].idleSince {
			return ordered[i].idleSince < ordered[j].idleSince
		}
		return ordered[i].clip < ordered[j].clip
	})
	for _, pass := range []struct {
		resumable bool
		budget    int
	}{{false, restartBudget}, {true, resumeBudget}} {
		for _, render := range ordered {
			if idle <= pass.budget {
				break
			}
			if render.busy || render.resumable != pass.resumable ||
				len(render.decoded.samples) == 0 {
				continue
			}
			released := len(render.decoded.samples)
			if render.decoded.restartRender(render.source) {
				idle -= released
			}
		}
	}
}

// restartRender discards what a lazily rendered score has synthesized and
// puts a fresh stream over the same bytes in its place. The object stays, so
// the clips and the cache entry that share it need no change, and the next
// frame asked of it is rendered from the start again. It answers false, and
// changes nothing, when the bytes no longer decode to the same score.
func (decoded *decodedPCM) restartRender(source []byte) bool {
	fresh := decodeScoreLazyPCM16(source, decoded.sampleRate)
	if fresh == nil || fresh.smaf == nil ||
		fresh.duration != decoded.duration || fresh.channels != decoded.channels {
		return false
	}
	decoded.samples, decoded.smaf = nil, fresh.smaf
	return true
}

func (m *Media) evictOldestSMAFDecode() {
	if len(m.smafCacheFIFO) == 0 {
		return
	}
	oldest := m.smafCacheFIFO[0]
	copy(m.smafCacheFIFO, m.smafCacheFIFO[1:])
	m.smafCacheFIFO = m.smafCacheFIFO[:len(m.smafCacheFIFO)-1]
	delete(m.smafCache, oldest)
}

func durationForFrame(frame uint64, rate uint32) time.Duration {
	return time.Duration(frame * uint64(time.Second) / uint64(rate))
}

// nearestPCMFrame recovers an exact frame number from its integer nanosecond
// timestamp. Split the seconds out so long advances cannot overflow the product.
func nearestPCMFrame(at time.Duration, rate uint32) uint64 {
	seconds, rest := uint64(at/time.Second), uint64(at%time.Second)
	return seconds*uint64(rate) + (rest*uint64(rate)+uint64(time.Second)/2)/uint64(time.Second)
}

func (clip *mediaClip) pcmFrames() (position, length uint64) {
	rate := clip.decoded.sampleRate
	return nearestPCMFrame(clip.position, rate), nearestPCMFrame(clip.decoded.duration, rate)
}

// Wrap in whole samples. Repeatedly subtracting a loop duration rounded
// to nanoseconds shifts even a two-sample waveform out of phase.
func (clip *mediaClip) pcmSampleAt(frame, total uint64) (int16, int16, bool) {
	if total == 0 {
		return 0, 0, false
	}
	if frame >= total {
		if clip.remainingPlays != -1 && frame/total >= uint64(clip.remainingPlays) {
			return 0, 0, false
		}
		frame %= total
	}
	clip.decoded.ensureFrame(frame)
	frames := uint64(len(clip.decoded.samples)) / uint64(clip.decoded.channels)
	if frame >= frames {
		return 0, 0, false
	}
	if clip.decoded.channels == 1 {
		value := clip.decoded.samples[frame]
		return value, value, true
	}
	return clip.decoded.samples[frame*2], clip.decoded.samples[frame*2+1], true
}

func (m *Media) clipSampleAt(clip *mediaClip, offset time.Duration) (int16, int16, bool) {
	duration := clip.decoded.duration
	if duration <= 0 {
		return 0, 0, false
	}
	rate := clip.decoded.sampleRate
	if rate == m.limits.OutputSampleRate {
		base, length := clip.pcmFrames()
		return clip.pcmSampleAt(base+nearestPCMFrame(offset, rate), length)
	}
	position := clip.position + offset
	if position >= duration {
		if clip.remainingPlays != -1 && int64(position/duration) >= int64(clip.remainingPlays) {
			return 0, 0, false
		}
		position %= duration
	}
	cursor := uint64(position) * uint64(rate)
	frame := cursor / uint64(time.Second)
	// A rate the mixer does not share has to be reconstructed rather than
	// held; see media_resample.go for why the held version sounded wrong.
	kernel := clip.decoded.kernelFor(m.limits.OutputSampleRate)
	clip.decoded.ensureFrame(frame + uint64(kernel.half))
	frames := uint64(len(clip.decoded.samples)) / uint64(clip.decoded.channels)
	if frame >= frames {
		return 0, 0, false
	}
	fraction := float64(cursor%uint64(time.Second)) / float64(time.Second)
	left, right := clip.decoded.resampleAt(kernel, frame, fraction, frames)
	return left, right, true
}

// kernelFor returns the reconstruction kernel for this decoded stream and
// mixer rate. Generic WAV clips used to enter the global, mutex-protected
// kernel map for every output sample. A decoded stream is owned by one Media
// timeline, and its source rate is immutable, so retaining the last output-rate
// lookup removes that lock from the hot loop while still handling a restored
// state whose output rate differs.
func (decoded *decodedPCM) kernelFor(outputRate uint32) *resampleKernel {
	if decoded.resampleKernel == nil || decoded.resampleOutputRate != outputRate {
		decoded.resampleKernel = resampleKernelFor(decoded.sampleRate, outputRate)
		decoded.resampleOutputRate = outputRate
	}
	return decoded.resampleKernel
}

func (decoded *decodedPCM) ensureFrame(frame uint64) {
	if decoded == nil || decoded.smaf == nil ||
		frame < uint64(len(decoded.samples))/uint64(decoded.channels) {
		return
	}
	target := frame + 1
	current := uint64(len(decoded.samples)) / uint64(decoded.channels)
	prefetch := decoded.smaf.prefetchFrames
	if prefetch == 0 {
		prefetch = smafMaximumPrefetchFrames
	}
	target = max(target, current+prefetch)
	decoded.samples = decoded.smaf.renderUntil(decoded.samples, target)
}

func applyGain(left, right int16, gain uint32, pan int8) (int16, int16) {
	leftGain, rightGain := int64(gain), int64(gain)
	if pan > 0 {
		leftGain = leftGain * int64(100-pan) / 100
	} else if pan < 0 {
		rightGain = rightGain * int64(100+pan) / 100
	}
	return clampInt16(int64(left) * leftGain / 10_000),
		clampInt16(int64(right) * rightGain / 10_000)
}

func clampInt16(value int64) int16 {
	if value > math.MaxInt16 {
		return math.MaxInt16
	}
	if value < math.MinInt16 {
		return math.MinInt16
	}
	return int16(value)
}

func (m *Media) advanceClipTimeline(
	clip *mediaClip,
	frames uint64,
	frameOffset func(uint64) time.Duration,
	start time.Duration,
	bus *EventBus,
) error {
	if frames == 0 && clip.position < clip.decoded.duration {
		return nil
	}
	// Use the same units as clipSampleAt. Native-rate loops have an exact
	// length in samples. Resampled voices retain their sub-sample position
	// in nanoseconds across advances and save states.
	rate := clip.decoded.sampleRate
	native := rate == m.limits.OutputSampleRate
	length, position, step := uint64(clip.decoded.duration), uint64(clip.position), frames
	if native {
		position, length = clip.pcmFrames()
	} else {
		step = uint64(frameOffset(frames))
	}
	if length == 0 || position > length || step > math.MaxInt64-position {
		return fmt.Errorf("%w: invalid media position", ErrLimitExceeded)
	}
	total := position + step
	completed := total / length
	if clip.remainingPlays == -1 || completed < uint64(clip.remainingPlays) {
		if clip.remainingPlays != -1 {
			clip.remainingPlays -= int32(completed)
		}
		next := total % length
		if native {
			clip.position = durationForFrame(next, rate)
		} else {
			clip.position = time.Duration(next)
		}
		return nil
	}
	// The final boundary is within total, so this product cannot overflow.
	remaining := uint64(clip.remainingPlays)*length - position
	untilComplete := time.Duration(remaining)
	if native {
		untilComplete = frameOffset(remaining)
	}
	clip.position = clip.decoded.duration
	clip.state = ClipStopped
	clip.remainingPlays = 0
	m.noteIdle(clip)
	_, err := bus.Enqueue(Event{
		At:        start + untilComplete,
		Kind:      EventAudioComplete,
		Owner:     clip.owner,
		ServiceID: clip.id,
		Name:      "complete",
	})
	if err != nil {
		return err
	}
	return nil
}

func decodeWavePCM16(data []byte) *decodedPCM {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil
	}
	var (
		format     uint16
		channels   uint16
		sampleRate uint32
		bits       uint16
		pcm        []byte
	)
	for offset := uint64(12); offset+8 <= uint64(len(data)); {
		size := uint64(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		start := offset + 8
		if start > uint64(len(data)) || size > uint64(len(data))-start {
			return nil
		}
		chunk := data[start : start+size]
		switch string(data[offset : offset+4]) {
		case "fmt ":
			if len(chunk) < 16 {
				return nil
			}
			format = binary.LittleEndian.Uint16(chunk[0:2])
			channels = binary.LittleEndian.Uint16(chunk[2:4])
			sampleRate = binary.LittleEndian.Uint32(chunk[4:8])
			bits = binary.LittleEndian.Uint16(chunk[14:16])
		case "data":
			pcm = chunk
		}
		next := start + size + size%2
		if next <= offset {
			return nil
		}
		offset = next
	}
	if format != 1 || (channels != 1 && channels != 2) ||
		sampleRate < 8_000 || sampleRate > 192_000 ||
		(bits != 8 && bits != 16) || len(pcm) == 0 {
		return nil
	}
	bytesPerSample := int(bits / 8)
	frameBytes := int(channels) * bytesPerSample
	if len(pcm)%frameBytes != 0 {
		return nil
	}
	samples := make([]int16, len(pcm)/bytesPerSample)
	for index := range samples {
		if bits == 8 {
			samples[index] = int16(int32(pcm[index])-128) << 8
		} else {
			samples[index] = int16(binary.LittleEndian.Uint16(pcm[index*2:]))
		}
	}
	frames := len(samples) / int(channels)
	duration := time.Duration(uint64(frames) * uint64(time.Second) / uint64(sampleRate))
	if duration <= 0 {
		return nil
	}
	return &decodedPCM{
		sampleRate: sampleRate,
		channels:   uint8(channels),
		samples:    samples,
		duration:   duration,
	}
}
