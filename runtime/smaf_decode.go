package runtime

import (
	"encoding/binary"
	"math"
	"sort"
	"time"

	"github.com/mirusu400/aram-core/internal/performance"
)

const (
	maxSMAFEvents      = 400_000
	maxSMAFSeconds     = 180
	smafATRChannelBase = 128
	smafChannelCount   = smafATRChannelBase + 256*4
)

type smafTrack struct {
	number                 int
	format                 byte
	durationBase, gateBase byte
	audio                  bool
	channelStatus          []byte
	setup, sequence        []byte
	waves                  []smafWave
}

type smafWave struct {
	number     int
	sampleRate int
	channels   int
	pcm        []int16
}

type smafEventKind uint8

const (
	smafNoteOn smafEventKind = iota
	smafNoteOff
	smafProgram
	smafBankMSB
	smafBankLSB
	smafVolume
	smafPan
	smafExpression
	smafPitchBend
	smafModulation
	smafWaveOn
	smafVoiceChange
	smafWaveChange
	smafHoldPedal
	smafAllSoundOff
	smafResetControllers
	smafAllNotesOff
	smafRPNMSB
	smafRPNLSB
	smafNRPNSelect
	smafDataEntryMSB
	smafDataEntryLSB
	smafDirectKeyOn  // MA-2 register key-on: a = frequency in mHz
	smafDirectPitch  // MA-2 register F-Number change while keyed
	smafDirectKeyOff // MA-2 register key-off
	smafMasterVolumeChange
	smafStreamLevelChange // 7F 0B: a = stream level out of smafStreamFullLevel
	smafVoiceSlot         // MA-2 43 03 91: a = setup voice slot
)

type smafEvent struct {
	sample  uint64
	kind    smafEventKind
	noteID  uint32
	channel int
	track   int // ATR wave IDs are local to their audio track.
	a, b    int
}

type smafChannel struct {
	bankMSB, bankLSB, program int
	volume, expression, pan   float64
	bend                      float64 // semitones: bendValue scaled by the sensitivity
	bendValue                 int     // last pitch bend, -8192..8191
	bendSensitivity           smafBendSensitivity
	rpn                       smafRegisteredParameter
	streamLevel               smafStreamLevel // 7F 0B level of this channel's stream audio
	voiceSlot                 int             // MA-2 43 03 91 setup slot + 1; 0 follows the program
	bankByte                  int             // the bank select as sent, bit 7 (HandyPhone drum bank) included
	modulation                float64
	holdPedal                 bool
	octaveShift               int
	drum, rhythm              bool
	streamWaves               []smafWave
	sampledWaves              []smafWave
}

type smafDecoder struct {
	rate         uint32
	tracks       []smafTrack
	events       []smafEvent
	voices       []smafParsedVoice
	voiceChanges []smafParsedVoice
	waveChanges  []smafWave
	channels     [smafChannelCount]smafChannel
	pool         [32]smafVoice
	pcmPool      [16]smafPCMVoice
	activeVoices []int
	activePCM    []int
	voiceListed  [32]bool
	pcmListed    [16]bool
	nextVoice    int
	nextPCM      int
	timelineEnd  uint64 // declared rest/NOP/end time, independent of voice tails
	masterVolume smafMasterVolume
	ma2Slots     [16]smafParsedVoice // HandyPhone setup voices by slot, for 43 03 91
}

type smafPCMVoice struct {
	pcm            []int16
	channels       int
	kernel         *resampleKernel
	position       float64
	step           float64
	pan            float64
	panGains       smafPanGains
	active         bool
	channel        int
	keyNote        int
	noteID         uint32
	generation     uint64 // note-on identity for the length probe
	gated          bool
	velocity       float64
	volume         float64
	sampled        bool
	keyDown        bool
	holdEnabled    bool
	heldByPedal    bool
	envelope       smafEnvelope
	totalGain      float64
	baseRate       float64
	panFixed       bool
	loopStart, end int // decoded frame indices; end is exclusive
	loop, looped   bool
	stream         bool // a score-track stream wave (Mtsp), not an instrument or ATR wave
}

// tick reads one output sample from the wave bank. The banks hold Yamaha ADPCM
// recorded at 4 to 22 kHz, so nearly every one is played back well above its
// own rate and has to be reconstructed rather than interpolated. Drawing a
// straight line between two stored samples, which is what this did, left the
// source's spectral images only about 14 dB below the sound itself across the
// local corpus - the grit percussion in these scores used to have. The mixer's
// windowed sinc puts them 55 dB down. See media_resample.go.
func (voice *smafPCMVoice) tick() float64 {
	left, _ := voice.tickStereo()
	return left
}

func looksLikeSMAF(data []byte) bool {
	if len(data) < 12 || string(data[:4]) != "MMMD" {
		return false
	}
	size := binary.BigEndian.Uint32(data[4:8])
	return size >= 8 && uint64(size) <= uint64(len(data))
}

func decodeSMAFPCM16(data []byte, sampleRate uint32) *decodedPCM {
	if sampleRate < 8_000 || sampleRate > 192_000 {
		return nil
	}
	decoder := &smafDecoder{rate: sampleRate}
	if !decoder.parse(data) || !decoder.buildEvents() {
		return nil
	}
	stream := newSMAFRenderStream(decoder)
	samples := stream.renderUntil(nil, stream.end)
	if len(samples) == 0 {
		return nil
	}
	frames := len(samples) / 2
	return &decodedPCM{
		sampleRate: sampleRate,
		channels:   2,
		samples:    samples,
		duration: time.Duration(
			uint64(frames) * uint64(time.Second) / uint64(sampleRate),
		),
	}
}

func decodeSMAFLazyPCM16(data []byte, sampleRate uint32) *decodedPCM {
	if sampleRate < 8_000 || sampleRate > 192_000 {
		return nil
	}
	decoder := &smafDecoder{rate: sampleRate}
	if !decoder.parse(data) || !decoder.buildEvents() {
		return nil
	}
	// ATR is also used alongside long FM scores. The presence of an audio
	// track says nothing about the score's length: use the same incremental
	// playback and exact natural-length probe as other scores.
	return finishLazyScoreDecode(decoder, sampleRate, func() *smafDecoder {
		probeDecoder := &smafDecoder{rate: sampleRate}
		if !probeDecoder.parse(data) || !probeDecoder.buildEvents() {
			return nil
		}
		return probeDecoder
	})
}

// finishLazyScoreDecode determines a score's playable length without synthesizing
// PCM at Play. Even short effects can take longer to render than the host audio
// buffer can cover, especially on WASM. All scores render incrementally when
// playback requests samples. rebuild supplies the length probe's own decoder.
func finishLazyScoreDecode(
	decoder *smafDecoder,
	sampleRate uint32,
	rebuild func() *smafDecoder,
) *decodedPCM {
	stream := newSMAFRenderStream(decoder)
	if stream.end == 0 {
		return nil
	}
	// stream.end is a render ceiling, including long sampled release tails.
	// Looping and completion need the actual last rendered frame, including
	// scores longer than thirty seconds. The event-driven envelope probe finds
	// that frame without walking every sample or synthesizing the score at Play.
	// It consumes its decoder, so the incremental playback stream keeps its own.
	length := stream.end
	if probeDecoder := rebuild(); probeDecoder != nil {
		probe := newSMAFRenderStream(probeDecoder)
		if probed := probe.probeEnd(); probed != 0 {
			length = probed
			stream.prefetchFrames = smafPrefetchFramesForWork(probe.peakRenderWork)
		}
	}
	return &decodedPCM{
		sampleRate: sampleRate,
		channels:   2,
		duration: time.Duration(
			length * uint64(time.Second) / uint64(sampleRate),
		),
		smaf: stream,
	}
}

// Bound the initial allocation for an explicit whole-score render. Playback
// uses finishLazyScoreDecode and does not allocate or synthesize this prefix.
const smafRenderAllocationSeconds = 3

func (decoder *smafDecoder) parse(data []byte) bool {
	if !looksLikeSMAF(data) {
		return false
	}
	end := 8 + int(binary.BigEndian.Uint32(data[4:8]))
	if end > len(data) {
		end = len(data)
	}
	for offset := 8; offset+8 <= end; {
		if !smafChunkIDValid(data[offset:]) {
			offset++
			continue
		}
		size := int(binary.BigEndian.Uint32(data[offset+4 : offset+8]))
		body := offset + 8
		if size < 0 || body > len(data) {
			return false
		}
		if size > len(data)-body {
			size = len(data) - body
		}
		if string(data[offset:offset+3]) == "MTR" {
			decoder.parseTrack(data[body:body+size], int(data[offset+3]))
		} else if string(data[offset:offset+3]) == "ATR" {
			decoder.parseAudioTrack(data[body:body+size], int(data[offset+3]))
		}
		offset = body + size
		if size == 0 {
			offset++
		}
	}
	return len(decoder.tracks) != 0
}

func (decoder *smafDecoder) parseAudioTrack(data []byte, number int) {
	// ATR owns the two-byte WaveType. Its Awa chunks contain only sample data.
	if len(data) < 6 {
		return
	}
	track := smafTrack{
		number:       number,
		format:       data[0],
		durationBase: data[4],
		gateBase:     data[5],
		audio:        true,
	}
	for offset := 6; offset+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[offset+4 : offset+8]))
		body := offset + 8
		if size < 0 || body > len(data) {
			break
		}
		if size > len(data)-body {
			return
		}
		switch string(data[offset : offset+3]) {
		case "Ats":
			if data[offset+3] == 'q' {
				track.sequence = append([]byte(nil), data[body:body+size]...)
			}
		case "Awa":
			if wave := decodeSMAFWave(
				int(data[offset+3]),
				data[2:4],
				data[body:body+size],
			); len(wave.pcm) != 0 {
				track.waves = append(track.waves, wave)
			}
		}
		offset = body + size
	}
	if len(track.sequence) != 0 && len(track.waves) != 0 {
		decoder.tracks = append(decoder.tracks, track)
	}
}

func decodeSMAFWave(number int, waveType, data []byte) smafWave {
	if len(waveType) != 2 {
		return smafWave{}
	}
	rates := [...]int{4_000, 8_000, 11_025, 22_050, 44_100}
	rateCode := int(waveType[0] & 15)
	if rateCode >= len(rates) {
		return smafWave{}
	}
	format := int(waveType[0] >> 4 & 7)
	if format == 1 { // ATR format 1 is Yamaha ADPCM; Mwa format 2 is ADPCM.
		format = 2
	} else if format != 0 {
		return smafWave{}
	}
	return decodeSMAFSamples(number, rates[rateCode], 1+int(waveType[0]>>7), format, int(waveType[1]>>4), data)
}

func decodeYamahaADPCM(data []byte) []int16 {
	return decodeYamahaADPCMChannels(data, 1)
}

func decodeYamahaADPCMChannels(data []byte, channels int) []int16 {
	result := make([]int16, 0, len(data)*2)
	previous, steps := [2]int{}, [2]int{127, 127}
	decode := func(code byte, channel int) int16 {
		step := steps[channel]
		delta := step >> 3
		if code&1 != 0 {
			delta += step >> 2
		}
		if code&2 != 0 {
			delta += step >> 1
		}
		if code&4 != 0 {
			delta += step
		}
		if code&8 != 0 {
			delta = -delta
		}
		previous[channel] = max(-32768, min(32767, previous[channel]+delta))
		switch code & 7 {
		case 0, 1, 2, 3:
			step = step * 115 / 128
		case 4:
			step = step * 307 / 256
		case 5:
			step = step * 409 / 256
		case 6:
			step *= 2
		case 7:
			step = step * 307 / 128
		}
		step = max(127, min(24576, step))
		steps[channel] = step
		return int16(previous[channel])
	}
	for _, value := range data {
		// SMAF wave banks use the low nibble first.
		// Stereo packs left in the low nibble and right in the high nibble,
		// with an independent predictor for each channel.
		result = append(result, decode(value&15, 0), decode(value>>4&15, channels-1))
	}
	return result
}

func smafChunkIDValid(data []byte) bool {
	if len(data) < 3 {
		return false
	}
	for _, value := range data[:3] {
		if value < 0x20 || value > 0x7e {
			return false
		}
	}
	return true
}

func (decoder *smafDecoder) parseTrack(data []byte, number int) {
	if len(data) < 4 {
		return
	}
	track := smafTrack{
		number:       number,
		format:       data[0],
		durationBase: data[2],
		gateBase:     data[3],
	}
	statusLength := 16
	if track.format == 0 {
		statusLength = 2
	} else if track.format == 3 {
		statusLength = 32
	}
	header := min(4+statusLength, len(data))
	track.channelStatus = append([]byte(nil), data[4:header]...)
	for offset := header; offset+8 <= len(data); {
		if !smafChunkIDValid(data[offset:]) {
			offset++
			continue
		}
		size := int(binary.BigEndian.Uint32(data[offset+4 : offset+8]))
		body := offset + 8
		if size < 0 || body > len(data) {
			break
		}
		if size > len(data)-body {
			size = len(data) - body
		}
		switch string(data[offset : offset+4]) {
		case "Mtsu":
			track.setup = append([]byte(nil), data[body:body+size]...)
		case "Mtsq":
			track.sequence = append([]byte(nil), data[body:body+size]...)
		case "Mtsp":
			track.waves = parseSMAFStreamWaves(data[body : body+size])
		}
		offset = body + size
		if size == 0 {
			offset++
		}
	}
	if len(track.sequence) != 0 {
		decoder.tracks = append(decoder.tracks, track)
	}
}

func smafTimeBase(value byte) float64 {
	switch value {
	case 0:
		return 1
	case 1:
		return 2
	case 2:
		return 4
	case 3:
		return 5
	case 0x10:
		return 10
	case 0x11:
		return 20
	case 0x12:
		return 40
	case 0x13:
		return 50
	default:
		return 4
	}
}

func (decoder *smafDecoder) buildEvents() bool {
	for index := range decoder.channels {
		decoder.channels[index].volume = 100.0 / 127
		decoder.channels[index].expression = 1
	}
	for _, track := range decoder.tracks {
		if track.audio {
			if track.number >= 0 && track.number < 256 {
				decoder.decodeHandyPhone(track, smafATRChannelBase+track.number*4, true)
			}
			continue
		}
		base := track.number * 16
		if track.format == 0 {
			base = track.number * 4
		}
		if base < 0 || base > 112 {
			base = 0
		}
		decoder.applyRhythmChannels(track, base)
		channelCount := 16
		if track.format == 0 {
			channelCount = 4
		}
		for channel := base; channel < base+channelCount && channel < len(decoder.channels); channel++ {
			decoder.channels[channel].streamWaves = track.waves
		}
		decoder.collectVoices(track.setup, track.format != 0, base)
		switch track.format {
		case 0:
			decoder.decodeHandyPhone(track, base, false)
		case 1:
			inflated := inflateSMAFHuffman(track.sequence)
			if len(inflated) != 0 {
				track.sequence = inflated
				decoder.decodeMobile(track, base)
			}
		default:
			decoder.decodeMobile(track, base)
		}
	}
	if len(decoder.events) == 0 && decoder.timelineEnd == 0 {
		return false
	}
	setupWindow := uint64(decoder.rate) / 20
	var seen [smafChannelCount][3]bool
	for index := range decoder.events {
		event := &decoder.events[index]
		kind := -1
		switch event.kind {
		case smafBankMSB:
			kind = 0
		case smafBankLSB:
			kind = 1
		case smafProgram:
			kind = 2
		}
		if kind < 0 || seen[event.channel][kind] {
			continue
		}
		seen[event.channel][kind] = true
		if event.sample <= setupWindow {
			event.sample = 0
		}
	}
	sortSMAFEvents(decoder.events)
	return true
}

// sortSMAFEvents puts the timeline in the order the render loop consumes it.
// Preserve sequence order within a sample: an exclusive or controller affects
// notes following it, including those with a zero duration between events.
func sortSMAFEvents(events []smafEvent) {
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].sample < events[j].sample
	})
}

func (decoder *smafDecoder) applyRhythmChannels(track smafTrack, base int) {
	if track.format == 0 {
		for index := 0; index < 4 && index/2 < len(track.channelStatus); index++ {
			status := track.channelStatus[index/2] & 15
			if index%2 == 0 {
				status = track.channelStatus[index/2] >> 4
			}
			decoder.channels[(base+index)&127].rhythm = status&3 == 3
		}
		return
	}
	for index, status := range track.channelStatus {
		if index >= 32 {
			break
		}
		decoder.channels[(base+index)&127].rhythm = status&3 == 3
	}
}

func (decoder *smafDecoder) collectVoices(data []byte, mobile bool, base int) {
	count := 4
	if mobile {
		count = 16
	}
	for offset := 0; offset < len(data); {
		if data[offset] == 0xff {
			offset++
			if offset >= len(data) {
				break
			}
		}
		if data[offset] != 0xf0 {
			offset++
			continue
		}
		offset++
		length := 0
		if mobile {
			length = readSMAFVLQ(data, &offset)
		} else {
			length = readSMAFHPS(data, &offset)
		}
		if length <= 0 || length > len(data)-offset {
			break
		}
		payload := data[offset : offset+length]
		if payload[len(payload)-1] == 0xf7 {
			payload = payload[:len(payload)-1]
		}
		decoder.decodeExclusive(payload, base, count, 0, false)
		offset += length
	}
}

func readSMAFVLQ(data []byte, offset *int) int {
	value := 0
	for guard := 0; *offset < len(data) && guard < 5; guard++ {
		next := data[*offset]
		*offset++
		value = value<<7 | int(next&0x7f)
		if next&0x80 == 0 {
			break
		}
	}
	return value
}

func readSMAFHPS(data []byte, offset *int) int {
	if *offset >= len(data) {
		return 0
	}
	first := data[*offset]
	*offset++
	if first < 0x80 {
		return int(first)
	}
	if *offset >= len(data) {
		return int(first & 0x7f)
	}
	second := data[*offset]
	*offset++
	return (int(first&0x7f)+1)<<7 | int(second)
}

func (decoder *smafDecoder) addEvent(event smafEvent) bool {
	if len(decoder.events) >= maxSMAFEvents {
		return false
	}
	decoder.events = append(decoder.events, event)
	return true
}

func (decoder *smafDecoder) sampleAt(milliseconds float64) uint64 {
	if milliseconds <= 0 {
		return 0
	}
	maximum := float64(maxSMAFSeconds * decoder.rate)
	sample := milliseconds * float64(decoder.rate) / 1000
	if sample >= maximum {
		return uint64(maximum)
	}
	return uint64(sample)
}

// A SMAF note carries its own gate rather than a separate MIDI key-off.
// Preserve that pairing: another note of the same pitch can start before this
// gate ends, and its gate can even end first. A pitch-only lookup may release
// the wrong note (or keep releasing an old tail while the new note is held).
func (decoder *smafDecoder) addGatedNote(
	on, off uint64,
	channel, note, velocity int,
) {
	if len(decoder.events) > maxSMAFEvents-2 {
		return
	}
	// Event positions are unique across tracks and bounded by maxSMAFEvents.
	// Zero is reserved for legacy/manual events without a paired note ID.
	id := uint32(len(decoder.events) + 1)
	decoder.events = append(decoder.events,
		smafEvent{
			sample: on, kind: smafNoteOn, noteID: id,
			channel: channel, a: note, b: velocity,
		},
		smafEvent{
			sample: off, kind: smafNoteOff, noteID: id,
			channel: channel, a: note,
		},
	)
}

func (decoder *smafDecoder) decodeMobile(track smafTrack, base int) {
	data := track.sequence
	durationBase := smafTimeBase(track.durationBase)
	gateBase := smafTimeBase(track.gateBase)
	var velocity [16]byte
	var hold [16]bool
	for index := range velocity {
		velocity[index] = 64
	}
	offset := 0
	milliseconds := 0.0
	for guard := 0; offset < len(data) && guard < 4_000_000 &&
		len(decoder.events) < maxSMAFEvents; guard++ {
		duration := readSMAFVLQ(data, &offset)
		milliseconds += float64(duration) * durationBase
		if milliseconds > maxSMAFSeconds*1000 || offset >= len(data) {
			break
		}
		status := data[offset]
		offset++
		if status < 0x80 {
			continue
		}
		channel := base + int(status&15)
		at := decoder.sampleAt(milliseconds)
		switch status & 0xf0 {
		case 0x80, 0x90:
			if offset >= len(data) {
				return
			}
			note := int(data[offset] & 0x7f)
			offset++
			currentVelocity := int(velocity[status&15])
			if status&0xf0 == 0x90 {
				if offset >= len(data) {
					return
				}
				currentVelocity = int(data[offset] & 0x7f)
				velocity[status&15] = byte(currentVelocity)
				offset++
			}
			gate := readSMAFVLQ(data, &offset)
			if gate == 0 {
				continue
			}
			off := at + decoder.sampleAt(float64(gate)*gateBase)
			decoder.addGatedNote(at, off, channel, note, currentVelocity)
		case 0xa0:
			offset = min(offset+2, len(data))
		case 0xb0:
			if offset+2 > len(data) {
				return
			}
			control, value := data[offset], int(data[offset+1])
			offset += 2
			if kind, ok := smafControllerKind(int(control)); ok {
				if kind == smafResetControllers {
					velocity[status&15] = 64
					hold[status&15] = false
				} else if kind == smafHoldPedal {
					hold[status&15] = value&0x7f >= 64
				}
				decoder.addEvent(smafEvent{
					sample: at, kind: kind, channel: channel, a: value,
				})
			}
		case 0xc0:
			if offset >= len(data) {
				return
			}
			decoder.addEvent(smafEvent{
				sample: at, kind: smafProgram, channel: channel,
				a: int(data[offset] & 0x7f),
			})
			offset++
		case 0xd0:
			if offset < len(data) {
				offset++
			}
		case 0xe0:
			if offset+2 > len(data) {
				return
			}
			value := int(data[offset]&0x7f) |
				int(data[offset+1]&0x7f)<<7
			offset += 2
			decoder.addEvent(smafEvent{
				sample: at, kind: smafPitchBend, channel: channel,
				a: value - 8192,
			})
		case 0xf0:
			switch status {
			case 0xf0:
				length := readSMAFVLQ(data, &offset)
				if length <= 0 || length > len(data)-offset {
					return
				}
				payload := data[offset : offset+length]
				if payload[len(payload)-1] == 0xf7 {
					payload = payload[:len(payload)-1]
				}
				decoder.decodeExclusive(payload, base, 16, at, true)
				offset += length
			case 0xff:
				if offset >= len(data) {
					return
				}
				meta := data[offset]
				offset++
				if meta == 0 {
					decoder.timelineEnd = max(decoder.timelineEnd, at)
					continue
				}
				if meta == 0x2f {
					decoder.timelineEnd = max(decoder.timelineEnd, at)
					// Lift any unclosed pedal at EOS, allowing ordinary release
					// tails and XOF one-shots to finish instead of looping to the
					// render ceiling. Gates still retain their paired key-offs.
					for index, held := range hold {
						if held {
							decoder.addEvent(smafEvent{sample: at, kind: smafHoldPedal, channel: base + index})
						}
					}
					return
				}
				if offset >= len(data) {
					return
				}
				length := int(data[offset])
				offset++
				offset = min(offset+length, len(data))
			}
		}
	}
}

// smafHandyPhoneModulation maps the HandyPhone short-form modulation index
// (class 2) to a modulation depth, per the format's table.
var smafHandyPhoneModulation = [16]uint8{
	0, 0x00, 0x08, 0x10, 0x18, 0x20, 0x28, 0x30,
	0x38, 0x40, 0x48, 0x50, 0x60, 0x70, 0x7f, 0x7f,
}

func (decoder *smafDecoder) decodeHandyPhone(
	track smafTrack,
	base int,
	waveMode bool,
) {
	data := track.sequence
	durationBase := smafTimeBase(track.durationBase)
	gateBase := smafTimeBase(track.gateBase)
	offset := 0
	milliseconds := 0.0
	var registers smafMA2Registers
	defer func() {
		registers.releaseAll(decoder, base, decoder.sampleAt(milliseconds))
	}()
	// A bank select is held until the channel's next program change, as in
	// MIDI: the bank alone does not change the sound. Three MA-1 scores
	// select banks 0x7A and 0x7C right after their program changes and never
	// change program again, so their notes still play the voices those
	// program changes picked - the only voices an MA-1 chip has.
	var pendingBank [4]int
	var bankPending [4]bool
	for guard := 0; offset < len(data) && guard < 2_000_000 &&
		len(decoder.events) < maxSMAFEvents; guard++ {
		duration := readSMAFHPS(data, &offset)
		milliseconds += float64(duration) * durationBase
		if milliseconds > maxSMAFSeconds*1000 || offset >= len(data) {
			break
		}
		first := data[offset]
		offset++
		if first == 0xff {
			if offset >= len(data) {
				return
			}
			second := data[offset]
			offset++
			if second == 0 {
				decoder.timelineEnd = max(decoder.timelineEnd, decoder.sampleAt(milliseconds))
				continue
			}
			if second == 0xf0 {
				length := readSMAFHPS(data, &offset)
				if length <= 0 || length > len(data)-offset {
					return
				}
				payload := data[offset : offset+length]
				if payload[len(payload)-1] == 0xf7 {
					payload = payload[:len(payload)-1]
				}
				at := decoder.sampleAt(milliseconds)
				if !waveMode && registers.write(decoder, payload, base, at) {
					offset += length
					continue
				}
				decoder.decodeExclusive(payload, base, 4, at, true)
				offset += length
				continue
			}
			if offset >= len(data) {
				return
			}
			length := int(data[offset])
			offset++
			offset = min(offset+length, len(data))
			continue
		}
		if first == 0 {
			if offset >= len(data) {
				return
			}
			second := data[offset]
			offset++
			if second == 0 {
				if offset >= len(data) || data[offset] == 0 {
					decoder.timelineEnd = max(decoder.timelineEnd, decoder.sampleAt(milliseconds))
					return
				}
				offset++
				continue
			}
			channel := base + int(second>>6&3)
			class := second >> 4 & 3
			value := int(second & 15)
			at := decoder.sampleAt(milliseconds)
			if class == 3 {
				if offset >= len(data) {
					return
				}
				longValue := int(data[offset])
				offset++
				kind := smafEventKind(255)
				part := second >> 6 & 3
				switch value {
				case 0:
					kind = smafProgram
					longValue &= 0x7f
					if bankPending[part] {
						decoder.addEvent(smafEvent{
							sample: at, kind: smafBankLSB, channel: channel, a: pendingBank[part],
						})
						bankPending[part] = false
					}
				case 1:
					pendingBank[part], bankPending[part] = longValue, true
				case 2:
					shift := 0
					if longValue >= 0x81 && longValue <= 0x84 {
						shift = -12 * (longValue - 0x80)
					} else if longValue >= 1 && longValue <= 4 {
						shift = 12 * longValue
					}
					decoder.addEvent(smafEvent{
						sample: at, kind: smafModulation, channel: channel,
						a: 1000 + shift, b: 1,
					})
				case 3:
					kind = smafModulation
					longValue &= 0x7f
				case 4:
					kind = smafPitchBend
					longValue = (longValue - 64) * 128
				case 7:
					kind = smafVolume
					longValue &= 0x7f
				case 0x0a:
					kind = smafPan
					longValue &= 0x7f
				case 0x0b:
					kind = smafExpression
					longValue &= 0x7f
				}
				if kind != 255 {
					decoder.addEvent(smafEvent{
						sample: at, kind: kind, channel: channel, a: longValue,
					})
				}
			} else if class == 0 {
				expression := 0
				if value > 1 {
					expression = min(value*8+15, 127)
				}
				decoder.addEvent(smafEvent{
					sample: at, kind: smafExpression, channel: channel,
					a: expression,
				})
			} else if class == 1 {
				decoder.addEvent(smafEvent{
					sample: at, kind: smafPitchBend, channel: channel,
					a: (value*8)<<7 - 8192,
				})
			} else if class == 2 {
				decoder.addEvent(smafEvent{
					sample: at, kind: smafModulation, channel: channel,
					a: int(smafHandyPhoneModulation[value]),
				})
			}
			continue
		}
		channel := base + int(first>>6&3)
		note := int(first&15) + int(first>>4&3)*12 + 36
		gate := readSMAFHPS(data, &offset)
		if gate == 0 {
			continue
		}
		on := decoder.sampleAt(milliseconds)
		off := on + decoder.sampleAt(float64(gate)*gateBase)
		if waveMode {
			index := len(decoder.events)
			waveID := int(first & 0x3f)
			if waveID == 0 || waveID == 0x3f {
				continue
			}
			decoder.addGatedNote(on, off, channel, waveID, 127)
			if index < len(decoder.events) {
				decoder.events[index].kind = smafWaveOn
				decoder.events[index].track = track.number
			}
			continue
		}
		decoder.addGatedNote(on, off, channel, note, 127)
	}
}

func (decoder *smafDecoder) resolveVoice(
	channel smafChannel,
	note int,
) *smafParsedVoice {
	if channel.voiceSlot > 0 {
		if voice := &decoder.ma2Slots[channel.voiceSlot-1]; voice.valid && voice.hasSlot {
			return voice
		}
	}
	var melody *smafParsedVoice
	for index := range decoder.voices {
		voice := &decoder.voices[index]
		bank := channel.bankLSB
		if voice.handyPhone {
			// A HandyPhone voice keeps its whole bank byte: bank 0x80 (the
			// drum bank) and bank 0 are different banks.
			bank = channel.bankByte
		}
		if voice.key.bankMSB != channel.bankMSB ||
			voice.key.bankLSB != bank ||
			voice.key.program != channel.program {
			continue
		}
		if voice.key.drumNote != 0 {
			if voice.key.drumNote == note {
				return voice
			}
		} else if melody == nil {
			melody = voice
		}
	}
	if melody != nil {
		return melody
	}
	return nil
}

func smafNoteFrequency(note int) float64 {
	return 440 * math.Pow(2, (float64(note)-69)/12)
}

func (decoder *smafDecoder) fire(event smafEvent) {
	if event.channel < 0 || event.channel >= len(decoder.channels) {
		return
	}
	channel := &decoder.channels[event.channel]
	switch event.kind {
	case smafVoiceChange:
		if event.a >= 0 && event.a < len(decoder.voiceChanges) {
			decoder.setVoice(decoder.voiceChanges[event.a])
		}
	case smafWaveChange:
		if event.a >= 0 && event.a < len(decoder.waveChanges) {
			decoder.setSampledWave(event.channel, event.b, decoder.waveChanges[event.a])
		}
	case smafProgram:
		channel.program = event.a
		channel.voiceSlot = 0
	case smafBankMSB:
		channel.bankMSB = event.a
	case smafBankLSB:
		channel.bankByte = event.a & 0xff
		channel.bankLSB = event.a & 0x7f
		channel.drum = event.a&0x80 != 0
	case smafVolume:
		channel.volume = float64(event.a&0x7f) / 127
		decoder.updateChannelVolume(event.channel)
	case smafExpression:
		channel.expression = float64(event.a&0x7f) / 127
		decoder.updateChannelVolume(event.channel)
	case smafPan:
		channel.pan = float64(event.a&0x7f-64) / 64
		for index := range decoder.pool {
			voice := &decoder.pool[index]
			if voice.active && voice.channel == event.channel && !voice.patch.panFixed {
				voice.pan = channel.pan
			}
		}
		for index := range decoder.pcmPool {
			voice := &decoder.pcmPool[index]
			if voice.active && voice.gated && !voice.panFixed && voice.channel == event.channel {
				voice.pan = channel.pan
			}
		}
	case smafModulation:
		if event.b == 1 {
			channel.octaveShift = event.a - 1000
		} else {
			channel.modulation = float64(event.a&0x7f) / 127
			decoder.updateChannelModulation(event.channel)
		}
	case smafPitchBend:
		channel.bendValue = event.a
		channel.applyBend()
		decoder.updateChannelPitch(event.channel)
	case smafRPNMSB, smafRPNLSB, smafNRPNSelect:
		channel.rpn.selectParameter(event.kind, event.a)
	case smafDataEntryMSB, smafDataEntryLSB:
		if channel.rpn.pitchBendSensitivity() {
			channel.bendSensitivity.set(event.kind == smafDataEntryMSB, event.a)
			channel.applyBend()
			decoder.updateChannelPitch(event.channel)
		}
	case smafHoldPedal:
		decoder.setHoldPedal(event.channel, event.a&0x7f >= 64)
	case smafAllSoundOff:
		decoder.allSoundOff(event.channel)
	case smafResetControllers:
		// Reset All Controllers centres the bend and drops the parameter
		// selection; the sensitivity a score set stays (GM RP-015).
		channel.expression, channel.bend, channel.bendValue, channel.modulation = 1, 0, 0, 0
		channel.rpn.reset()
		decoder.setHoldPedal(event.channel, false)
		decoder.updateChannelVolume(event.channel)
		decoder.updateChannelPitch(event.channel)
		decoder.updateChannelModulation(event.channel)
	case smafAllNotesOff:
		decoder.allNotesOff(event.channel)
	case smafNoteOff:
		for index := range decoder.pool {
			voice := &decoder.pool[index]
			if voice.active && voice.keyDown &&
				voice.channel == event.channel && voice.keyNote == event.a &&
				(event.noteID == 0 || voice.noteID == event.noteID) {
				voice.noteOffWithPedal(channel.holdPedal)
				break
			}
		}
		for index := range decoder.pcmPool {
			voice := &decoder.pcmPool[index]
			if voice.active && voice.gated && voice.channel == event.channel &&
				(!voice.sampled || voice.keyDown) && voice.keyNote == event.a &&
				(event.noteID == 0 || voice.noteID == event.noteID) {
				if voice.sampled {
					voice.noteOffWithPedal(channel.holdPedal)
				} else {
					voice.active = false
				}
				break
			}
		}
	case smafNoteOn:
		if channel.bankMSB == 125 && channel.bankLSB == 0 {
			if number := smafStreamWaveNumber(event.a); number != 0 {
				decoder.startStreamWave(event, number)
				return
			}
		}
		embedded := decoder.resolveVoice(*channel, event.a)
		if embedded != nil && embedded.pcm != nil {
			decoder.startSampledVoice(event, embedded.pcm, embedded.key.drumNote != 0)
			return
		}
		var patch smafPatch
		if embedded != nil {
			patch = embedded.patch
		} else {
			if channel.rhythm || channel.drum {
				patch = drumSMAFPatch(event.a)
			} else {
				patch = gmSMAFPatch(channel.program)
			}
		}
		slot := decoder.allocateFMVoice()
		soundingNote := event.a + channel.octaveShift + patch.noteShift
		frequency := smafNoteFrequency(soundingNote) *
			math.Pow(2, channel.bend/12)
		voice := &decoder.pool[slot]
		voice.sampleRate = float64(decoder.rate)
		voice.channel = event.channel
		voice.note = soundingNote
		voice.keyNote = event.a
		voice.direct = false
		voice.noteID = event.noteID
		voice.volume = channel.volume * channel.expression
		velocity := float64(event.b&0x7f) / 127
		voice.noteOn(patch, frequency, velocity*velocity)
		voice.setModulation(channel.modulation)
		voice.pan = channel.pan
		if patch.panFixed {
			voice.pan = patch.panDefault
		}
		decoder.listFMVoice(slot)
	case smafMasterVolumeChange:
		decoder.masterVolume.set(event.a)
	case smafVoiceSlot:
		channel.voiceSlot = event.a + 1
	case smafStreamLevelChange:
		channel.streamLevel.set(event.a)
		decoder.updatePCMVolume(event.channel)
	case smafDirectKeyOn:
		decoder.startDirectVoice(event)
	case smafDirectPitch:
		if voice := decoder.directVoice(event); voice != nil {
			voice.setFrequency(float64(event.a) / 1000)
		}
	case smafDirectKeyOff:
		if voice := decoder.directVoice(event); voice != nil {
			voice.noteOff()
		}
	case smafWaveOn:
		var wave *smafWave
		for trackIndex := range decoder.tracks {
			if !decoder.tracks[trackIndex].audio || decoder.tracks[trackIndex].number != event.track {
				continue
			}
			for waveIndex := range decoder.tracks[trackIndex].waves {
				candidate := &decoder.tracks[trackIndex].waves[waveIndex]
				if candidate.number == event.a {
					wave = candidate
					break
				}
			}
			if wave != nil {
				break
			}
		}
		if wave == nil || len(wave.pcm) == 0 {
			return
		}
		voice := decoder.startPCMWave(wave)
		voice.channel, voice.keyNote, voice.noteID = event.channel, event.a, event.noteID
		voice.gated = true
		voice.velocity = 1
		voice.volume = channel.volume * channel.expression
		voice.pan = channel.pan
	}
}

type smafRenderStream struct {
	decoder                         *smafDecoder
	cursor, end                     uint64
	eventIndex                      int
	prefetchFrames                  uint64
	peakRenderWork                  uint64 // conservative per-frame work from the length probe
	highPassCoefficient             float64
	highPassInputLeft               float64
	highPassInputRight              float64
	highPassOutputLeft              float64
	highPassOutputRight             float64
	filterCoefficient               float64
	filter1Left, filter1Right       float64
	filter2Left, filter2Right       float64
	limiterEnvelope, limiterRelease float64
	finished                        bool
}

const (
	smafMaximumPrefetchFrames = 2048
	smafMinimumPrefetchFrames = 64
	// A two-operator note retains the former 2048-frame cache quantum. Busier
	// scores synthesize less speculative audio per refill. This is a cache-work
	// estimate, not a guest time or instruction budget: every requested frame is
	// still rendered, with the same sample arithmetic and event boundaries.
	smafPrefetchWork = 2 * smafMaximumPrefetchFrames
)

func smafPrefetchFramesForWork(work uint64) uint64 {
	return max(smafMinimumPrefetchFrames,
		min(smafMaximumPrefetchFrames, smafPrefetchWork/max(uint64(1), work)))
}

func (decoder *smafDecoder) scoreEnd() uint64 {
	end := decoder.timelineEnd
	if len(decoder.events) != 0 {
		end = max(end, decoder.events[len(decoder.events)-1].sample)
	}
	return end
}

func newSMAFRenderStream(decoder *smafDecoder) *smafRenderStream {
	stream := &smafRenderStream{decoder: decoder}
	if len(decoder.events) == 0 && decoder.timelineEnd == 0 {
		stream.finished = true
		return stream
	}
	last := decoder.scoreEnd()
	maximum := uint64(decoder.rate) * maxSMAFSeconds
	stream.end = last + uint64(decoder.rate)*2
	// Sampled envelopes and one-shots can outlive the score by more than the
	// FM release allowance. Their sample loop still stops at the natural end.
	if decoder.hasPCMWaves() && decoder.hasSampledVoices() {
		stream.end = maximum
	}
	if stream.end > maximum {
		stream.end = maximum
	}
	if stream.end == 0 || stream.end > uint64(math.MaxInt/2) {
		stream.end = 0
		stream.finished = true
		return stream
	}
	stream.filterCoefficient = 1 - math.Exp(
		-2*math.Pi*10_000/float64(decoder.rate),
	)
	stream.highPassCoefficient = math.Exp(
		-2 * math.Pi * 20 / float64(decoder.rate),
	)
	stream.limiterRelease = math.Exp(-1 / (0.15 * float64(decoder.rate)))
	return stream
}

// renderUntil synthesizes samples up to target and appends them to output.
func (stream *smafRenderStream) renderUntil(
	output []int16,
	target uint64,
) []int16 {
	return stream.render(output, target, false)
}

// probeEnd reports the sample a full render would stop at: the score's natural
// end, where the last voice's envelopes go idle, which is usually well before
// the release ceiling in stream.end.
//
// The probe jumps between events and envelope phase transitions, preserving
// each voice's retirement sample. Non-looping PCM voices keep the renderer's
// exact source-position additions, without reconstructing their waveform.
//
// The stream is consumed: probing leaves it at its end, so the caller renders
// from a fresh one.
func (stream *smafRenderStream) probeEnd() uint64 {
	if stream == nil || stream.end == 0 {
		return 0
	}
	if stream.cursor != 0 {
		stream.render(nil, stream.end, true)
		return stream.cursor
	}
	return stream.probeEventEnd()
}

// refreshPanGains prepares the gains for the next event-free render interval.
// Pan can only change when a score event fires, so checking the same memo on
// every sample of every voice is redundant. Refresh at render entry as well:
// callers may have advanced or edited the decoder between incremental renders.
func (decoder *smafDecoder) refreshPanGains() {
	for _, index := range decoder.activeVoices {
		voice := &decoder.pool[index]
		if voice.active {
			voice.panGains.gains(voice.pan)
		}
	}
	for _, index := range decoder.activePCM {
		voice := &decoder.pcmPool[index]
		if voice.active {
			voice.panGains.gains(voice.pan)
		}
	}
}

// render is the shared body. When silent is set it advances exactly the same
// decoder, voice, and stream state, but samples no waveform, runs no filter,
// and produces no output.
func (stream *smafRenderStream) render(
	output []int16,
	target uint64,
	silent bool,
) []int16 {
	if performance.Enabled {
		defer performance.Finish(performance.AudioSMAF, performance.Start())
	}
	if stream == nil || stream.finished || stream.end == 0 {
		return output
	}
	if target > stream.end {
		target = stream.end
	}
	decoder := stream.decoder
	last := decoder.scoreEnd()
	// A render that starts from nothing - the eager whole-track path - knows
	// exactly how many samples it will produce, so reserve them instead of
	// letting append double a multi-megabyte slice a dozen times. An
	// incremental render is handed the samples rendered so far and must keep
	// append's amortized growth, or extending it would copy everything again
	// on every call.
	if output == nil && !silent {
		if remaining := target - stream.cursor; remaining > 0 {
			if stream.end == uint64(decoder.rate)*maxSMAFSeconds {
				remaining = min(remaining, uint64(decoder.rate)*smafRenderAllocationSeconds)
			}
			output = make([]int16, 0, int(remaining)*2)
		}
	}
	if !silent {
		decoder.refreshPanGains()
	}
	for stream.cursor < target {
		if stream.eventIndex < len(decoder.events) &&
			decoder.events[stream.eventIndex].sample <= stream.cursor {
			for stream.eventIndex < len(decoder.events) &&
				decoder.events[stream.eventIndex].sample <= stream.cursor {
				decoder.fire(decoder.events[stream.eventIndex])
				stream.eventIndex++
			}
			if !silent {
				decoder.refreshPanGains()
			}
		}
		left, right := 0.0, 0.0
		active := false
		// The live lists are rebuilt only on the sample where a voice actually
		// ends. Re-appending every surviving index on every one of the 44100
		// samples a second holds was a bounds check and a store per voice per
		// sample, for a list that changes a handful of times in a whole track.
		retired := false
		for _, index := range decoder.activeVoices {
			voice := &decoder.pool[index]
			if !voice.active {
				decoder.voiceListed[index] = false
				retired = true
				continue
			}
			active = true
			value := voice.tick(silent) * 0.32
			if !silent {
				left += value * voice.panGains.left
				right += value * voice.panGains.right
			}
			if !voice.active {
				decoder.voiceListed[index] = false
				retired = true
			}
		}
		if retired {
			kept := decoder.activeVoices[:0]
			for _, index := range decoder.activeVoices {
				if decoder.pool[index].active {
					kept = append(kept, index)
				}
			}
			decoder.activeVoices = kept
		}
		retired = false
		for _, index := range decoder.activePCM {
			voice := &decoder.pcmPool[index]
			if !voice.active {
				decoder.pcmListed[index] = false
				retired = true
				continue
			}
			active = true
			pcmLeft, pcmRight := voice.tickStereo()
			if !silent {
				gain := voice.volume * 0.32
				left += pcmLeft * gain * voice.panGains.left
				right += pcmRight * gain * voice.panGains.right
			}
			if !voice.active {
				decoder.pcmListed[index] = false
				retired = true
			}
		}
		if retired {
			kept := decoder.activePCM[:0]
			for _, index := range decoder.activePCM {
				if decoder.pcmPool[index].active {
					kept = append(kept, index)
				}
			}
			decoder.activePCM = kept
		}
		// A silent pass skips the presentation chain entirely: nothing in it
		// can change whether a voice is still sounding, which is all the pass
		// is looking for.
		if !silent {
			gain := decoder.masterVolume.gain()
			output = stream.mixSample(output, left*gain, right*gain)
		}
		stream.cursor++
		if stream.eventIndex >= len(decoder.events) && !active &&
			stream.cursor > last {
			stream.finished = true
			break
		}
	}
	if stream.cursor >= stream.end {
		stream.finished = true
	}
	return output
}

// mixSample runs one mixed stereo sample through the presentation chain - the
// DC-blocking high pass, the two-pole low pass, and the limiter - and appends
// it to output.
func (stream *smafRenderStream) mixSample(
	output []int16,
	left, right float64,
) []int16 {
	highPassedLeft := stream.highPassCoefficient *
		(stream.highPassOutputLeft + left - stream.highPassInputLeft)
	highPassedRight := stream.highPassCoefficient *
		(stream.highPassOutputRight + right - stream.highPassInputRight)
	stream.highPassInputLeft = left
	stream.highPassInputRight = right
	stream.highPassOutputLeft = highPassedLeft
	stream.highPassOutputRight = highPassedRight
	left, right = highPassedLeft, highPassedRight
	stream.filter1Left += stream.filterCoefficient *
		(left - stream.filter1Left)
	stream.filter2Left += stream.filterCoefficient *
		(stream.filter1Left - stream.filter2Left)
	stream.filter1Right += stream.filterCoefficient *
		(right - stream.filter1Right)
	stream.filter2Right += stream.filterCoefficient *
		(stream.filter1Right - stream.filter2Right)
	left, right = stream.filter2Left, stream.filter2Right
	peak := max(math.Abs(left), math.Abs(right))
	stream.limiterEnvelope = max(
		peak,
		stream.limiterEnvelope*stream.limiterRelease,
	)
	if stream.limiterEnvelope > 0.92 {
		gain := 0.92 / stream.limiterEnvelope
		left *= gain
		right *= gain
	}
	return append(output, smafFloatToPCM(left), smafFloatToPCM(right))
}

func smafFloatToPCM(value float64) int16 {
	value = smafClampUnit(value)
	if value < 0 {
		return int16(value*32768 - 0.5)
	}
	return int16(value*32767 + 0.5)
}

func inflateSMAFHuffman(data []byte) []byte {
	if len(data) < 4 {
		return nil
	}
	decoded := binary.BigEndian.Uint32(data[:4])
	if decoded == 0 || decoded > 8<<20 {
		return nil
	}
	bits := data[4:]
	bitOffset := 0
	readBit := func() int {
		if bitOffset/8 >= len(bits) {
			return -1
		}
		value := int(bits[bitOffset/8] >> (7 - bitOffset%8) & 1)
		bitOffset++
		return value
	}
	readByte := func() int {
		value := 0
		for range 8 {
			bit := readBit()
			if bit < 0 {
				return -1
			}
			value = value<<1 | bit
		}
		return value
	}
	var left, right [511]int
	nextInternal := 256
	failed := false
	var readTree func(int) int
	readTree = func(depth int) int {
		if failed || depth > 256 {
			failed = true
			return 0
		}
		bit := readBit()
		if bit < 0 {
			failed = true
			return 0
		}
		if bit == 0 {
			value := readByte()
			if value < 0 {
				failed = true
				return 0
			}
			return value
		}
		if nextInternal > 510 {
			failed = true
			return 0
		}
		index := nextInternal
		nextInternal++
		left[index] = readTree(depth + 1)
		right[index] = readTree(depth + 1)
		return index
	}
	root := readTree(0)
	if failed {
		return nil
	}
	// A tree that is a single leaf spends no bits per symbol, so the declared
	// length is all that bounds the output: a dozen bytes could ask for eight
	// megabytes, per track. Every other tree spends at least one bit a symbol.
	if root < 256 && uint64(decoded) > uint64(len(bits))*8 {
		return nil
	}
	output := make([]byte, 0, decoded)
	for range decoded {
		node := root
		for guard := 0; node >= 256 && guard < 256; guard++ {
			bit := readBit()
			if bit < 0 {
				return output
			}
			if bit == 0 {
				node = left[node]
			} else {
				node = right[node]
			}
		}
		output = append(output, byte(node))
	}
	return output
}

// allocateFMVoice returns a free FM voice slot, or steals the oldest one.
func (decoder *smafDecoder) allocateFMVoice() int {
	for index := range decoder.pool {
		if !decoder.pool[index].active {
			return index
		}
	}
	slot := decoder.nextVoice % len(decoder.pool)
	decoder.nextVoice++
	return slot
}

func (decoder *smafDecoder) listFMVoice(slot int) {
	if !decoder.voiceListed[slot] {
		decoder.voiceListed[slot] = true
		decoder.activeVoices = append(decoder.activeVoices, slot)
	}
}
