package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mirusu400/aram-core/application/internal/brewrt"
	"github.com/mirusu400/aram-core/application/internal/guest"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	shared "github.com/mirusu400/aram-core/runtime"
)

const (
	maxBREWInputEvents    = 1024
	maxBREWInputTrace     = 4096
	brewFrameDuration     = 16 * time.Millisecond
	brewKeyRepeatDelay    = 400 * time.Millisecond
	brewKeyRepeatInterval = 100 * time.Millisecond
	maxBREWArchiveSize    = int64(128 << 20)

	// Qualcomm AEEVCodes.h starts handset virtual keys at AEE_AVK_BASE
	// (0xe020). Keep these values explicit: applets compare EVT_KEY wParam
	// against the AVK constants, not small keypad ordinals.
	brewAVK0      = uint32(0xe021)
	brewAVKStar   = uint32(0xe02b)
	brewAVKPound  = uint32(0xe02c)
	brewAVKEnd    = uint32(0xe02e)
	brewAVKSend   = uint32(0xe02f)
	brewAVKClear  = uint32(0xe030)
	brewAVKUp     = uint32(0xe031)
	brewAVKDown   = uint32(0xe032)
	brewAVKLeft   = uint32(0xe033)
	brewAVKRight  = uint32(0xe034)
	brewAVKSelect = uint32(0xe035)
	brewAVKSoft1  = uint32(0xe036)
	brewAVKSoft2  = uint32(0xe037)
	brewAVKMenu   = uint32(0xe03e)
)

// brewMachine executes bounded BREW packages through the portable runtime.
// Package artwork remains diagnostic-only; published frames come from the guest
// RGB565 surface after IDisplay::Update.
type brewMachine struct {
	mu                sync.Mutex
	state             machinecore.State
	source            machinecore.Source
	pkg               brewrt.Package
	runtime           *brewrt.Runtime
	persistence       *brewrt.PersistentState
	hasSaveData       bool
	fallbackFont      string
	socketExchange    shared.SocketExchange
	wallEpochMillis   int64
	frame             *image.RGBA
	input             []machinecore.InputEvent
	heldKeys          map[uint32]brewHeldKey
	keyPresses        uint64 // numbers presses; the latest held key repeats
	inputTrace        []string
	inputTraceDropped int
	started           bool
	guestFrame        bool
	now               time.Duration
	closed            bool

	audioGeneration        uint64
	audioGenerationPending bool
	audioEpochGuestNS      int64
	audioCursorSample      uint64
	audioCursorValid       bool
	mediaOutputRevision    uint64
}

type brewHeldKey struct {
	control    string
	nextRepeat time.Duration
	pressOrder uint64
}

func (f Factory) createBREWMachine(ctx context.Context, source machinecore.Source) (machinecore.Machine, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := source.Validate(); err != nil || source.Size <= 0 || source.Size > maxBREWArchiveSize {
		return nil, false, nil
	}
	data, err := io.ReadAll(io.NewSectionReader(source.ReaderAt, 0, source.Size))
	if err != nil {
		return nil, false, nil
	}
	if int64(len(data)) != source.Size {
		return nil, false, nil
	}
	pkg, matched, err := brewrt.Match(data)
	if !matched || err != nil {
		return nil, matched, err
	}
	if !pkg.Authenticated && !f.AllowUntrustedBREW {
		return nil, false, nil
	}
	digest := sha256.Sum256(data)
	actualSHA := hex.EncodeToString(digest[:])
	if source.SHA256 != "" && !strings.EqualFold(source.SHA256, actualSHA) {
		return nil, true, fmt.Errorf("load %q: SHA-256 mismatch: expected %s, got %s", source.Name, source.SHA256, actualSHA)
	}
	source.SHA256 = actualSHA
	if pkg.NativeCanvas == (image.Point{}) && !pkg.Authenticated {
		pkg.NativeCanvas = brewProbedCanvas(source, pkg, actualSHA, f.FallbackFont)
	}
	machine := newBREWMachine(source, pkg)
	machine.fallbackFont = f.FallbackFont
	machine.socketExchange = f.SocketExchange
	machine.wallEpochMillis = f.WallEpochMillis
	return machine, true, nil
}

func newBREWMachine(source machinecore.Source, pkg brewrt.Package) *brewMachine {
	frame := image.NewRGBA(image.Rectangle{Max: pkg.DisplaySize()})
	draw.Draw(frame, frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	return &brewMachine{
		state:           machinecore.StateReady,
		source:          source,
		pkg:             pkg,
		frame:           frame,
		audioGeneration: 1,
	}
}

func (m *brewMachine) Load(ctx context.Context, source machinecore.Source) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state != machinecore.StateEmpty {
		return fmt.Errorf("load from %s: %w", m.state, ErrInvalidState)
	}
	return fmt.Errorf("load BREW bootstrap directly: %w", ErrInvalidState)
}

func (m *brewMachine) State() machinecore.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *brewMachine) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.state != machinecore.StateReady && m.state != machinecore.StatePaused {
		return fmt.Errorf("start from %s: %w", m.state, ErrInvalidState)
	}
	if m.runtime == nil {
		runtime, err := m.newRuntime()
		if err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		m.runtime = runtime
		m.mediaOutputRevision = runtime.AudioOutputRevision()
		if m.persistence != nil {
			if err := runtime.RestorePersistentState(*m.persistence, m.pkg.Files); err != nil {
				_ = runtime.Close()
				m.runtime = nil
				m.state = machinecore.StateFaulted
				return fmt.Errorf("restore BREW persistence after reset: %w", err)
			}
			m.persistence = nil
		}
	}
	m.state = machinecore.StateRunning
	if !m.started {
		if err := m.runtime.Bootstrap(ctx); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("bootstrap BREW module: %w", err)
		}
		if err := m.runtime.ProbeAppletBoundary(ctx); err != nil {
			var boundary *brewrt.ExecutionBoundaryError
			if errors.As(err, &boundary) {
				m.state = machinecore.StatePaused
			} else {
				m.state = machinecore.StateFaulted
			}
			return err
		}
		handled, err := m.runtime.DispatchEvent(ctx, 0, 0, 0)
		if err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("dispatch BREW EVT_APP_START: %w", err)
		}
		if !handled {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("BREW EVT_APP_START was not handled")
		}
		m.started = true
	}
	if stopped, err := m.finishCloseRequestLocked(ctx); stopped || err != nil {
		return err
	}
	return m.stepLocked(ctx)
}

func (m *brewMachine) newRuntime() (*brewrt.Runtime, error) {
	runtime, err := brewrt.NewWithFallbackFont(m.pkg, m.fallbackFont)
	if err == nil {
		runtime.SetWallEpoch(m.wallEpochMillis)
		runtime.SetSocketExchange(m.socketExchange)
	}
	return runtime, err
}

func (m *brewMachine) renderSplash() {
	draw.Draw(m.frame, m.frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	if m.pkg.Splash == nil {
		return
	}
	destination := image.Pt(
		(m.frame.Bounds().Dx()-m.pkg.Splash.Bounds().Dx())/2,
		(m.frame.Bounds().Dy()-m.pkg.Splash.Bounds().Dy())/2,
	)
	draw.Draw(m.frame, m.pkg.Splash.Bounds().Add(destination), m.pkg.Splash, m.pkg.Splash.Bounds().Min, draw.Src)
}

func (m *brewMachine) Pause() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state == machinecore.StatePaused {
		return nil
	}
	if m.state != machinecore.StateRunning {
		return fmt.Errorf("pause from %s: %w", m.state, ErrInvalidState)
	}
	m.state = machinecore.StatePaused
	return nil
}

func (m *brewMachine) Resume() error { return m.Start(context.Background()) }

func (m *brewMachine) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state == machinecore.StateEmpty {
		return fmt.Errorf("stop from %s: %w", m.state, ErrInvalidState)
	}
	m.resetBREWAudioLocked(m.now)
	m.heldKeys = nil
	m.state = machinecore.StateStopped
	return nil
}

func (m *brewMachine) Reset(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.runtime != nil {
		persistence := m.runtime.CapturePersistentState(m.pkg.Files)
		if err := persistence.Validate(m.pkg.Files); err != nil {
			return fmt.Errorf("capture BREW persistence for reset: %w", err)
		}
		m.resetBREWAudioLocked(0)
		if err := m.runtime.Close(); err != nil {
			return err
		}
		m.persistence = &persistence
		m.runtime = nil
	}
	m.input = nil
	m.heldKeys = nil
	m.inputTrace = nil
	m.inputTraceDropped = 0
	m.started = false
	m.guestFrame = false
	m.now = 0
	draw.Draw(m.frame, m.frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	m.state = machinecore.StateReady
	return nil
}

func (m *brewMachine) StepFrame(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.state != machinecore.StateRunning && m.state != machinecore.StatePaused {
		return fmt.Errorf("step frame from %s: %w", m.state, ErrInvalidState)
	}
	m.state = machinecore.StateRunning
	return m.stepLocked(ctx)
}

func (m *brewMachine) stepLocked(ctx context.Context) error {
	m.now += brewFrameDuration
	if err := m.runtime.RunCallbacks(ctx, brewFrameDuration); err != nil {
		return m.executionErrorLocked("run BREW timer callback", err)
	}
	if stopped, err := m.finishCloseRequestLocked(ctx); stopped || err != nil {
		return err
	}
	// The due events leave the queue before any of them is delivered. Taking
	// them off only after the whole batch meant an error part-way delivered
	// the earlier ones again on the next frame, and a control with no BREW
	// key stayed at the head and failed every frame after it.
	due := dueBREWInputCount(m.input, m.now)
	batch := append([]machinecore.InputEvent(nil), m.input[:due]...)
	m.input = append(m.input[:0], m.input[due:]...)
	for _, event := range batch {
		key, ok := brewKeyCode(event.Control)
		if !ok {
			// QueueInput accepted it and traced it as unknown; a handset
			// keypad has no such key to report.
			continue
		}
		if event.Control == "end" {
			if event.Pressed {
				closed, err := m.stopAppletLocked(ctx)
				if err != nil {
					return err
				}
				if closed {
					return nil
				}
			}
			continue
		}
		kind := uint32(0x102)
		if event.Pressed {
			if _, held := m.heldKeys[key]; held {
				continue
			}
			if m.heldKeys == nil {
				m.heldKeys = make(map[uint32]brewHeldKey)
			}
			m.keyPresses++
			m.heldKeys[key] = brewHeldKey{
				control:    event.Control,
				nextRepeat: m.now + brewKeyRepeatDelay,
				pressOrder: m.keyPresses,
			}
			kind = 0x101
		} else {
			repeating, wasRepeating := m.repeatingBREWKey()
			delete(m.heldKeys, key)
			if wasRepeating && repeating == key {
				// Releasing the repeating key hands repetition back to the
				// most recent key still down, after a fresh initial delay.
				if next, ok := m.repeatingBREWKey(); ok {
					held := m.heldKeys[next]
					held.nextRepeat = m.now + brewKeyRepeatDelay
					m.heldKeys[next] = held
				}
			}
			if !m.pkg.LegacyKeyOnPress {
				// BREW MP sends its legacy EVT_KEY before EVT_KEY_RELEASE. Held
				// keys also receive EVT_KEY repeats; a press sends EVT_KEY_PRESS.
				// Earlier KTF handsets delivered the one-shot EVT_KEY on the down
				// edge; exact titles that require it opt in above.
				if _, err := m.runtime.DispatchEvent(ctx, 0x100, key, 0); err != nil {
					return m.executionErrorLocked(fmt.Sprintf("dispatch BREW key %q", event.Control), err)
				}
				if stopped, err := m.finishCloseRequestLocked(ctx); stopped || err != nil {
					return err
				}
			}
		}
		if _, err := m.runtime.DispatchEvent(ctx, kind, key, 0); err != nil {
			return m.executionErrorLocked(fmt.Sprintf("dispatch BREW input %q", event.Control), err)
		}
		if stopped, err := m.finishCloseRequestLocked(ctx); stopped || err != nil {
			return err
		}
		if event.Pressed && m.pkg.LegacyKeyOnPress {
			if _, err := m.runtime.DispatchEvent(ctx, 0x100, key, 0); err != nil {
				return m.executionErrorLocked(fmt.Sprintf("dispatch BREW key %q", event.Control), err)
			}
			if stopped, err := m.finishCloseRequestLocked(ctx); stopped || err != nil {
				return err
			}
		}
	}
	// Only the most recently pressed key auto-repeats, as on a handset keypad
	// or a PC keyboard: pressing another key stops the first one's repeat.
	// Repeating every held key at once let an older key's EVT_KEY arrive right
	// after a newer key had changed the screen - 커맨드 앤 컨트롤 then called
	// the menu it had just released (#564).
	if key, ok := m.repeatingBREWKey(); ok && m.now >= m.heldKeys[key].nextRepeat {
		held := m.heldKeys[key]
		if _, err := m.runtime.DispatchEvent(ctx, 0x100, key, 0); err != nil {
			return m.executionErrorLocked(fmt.Sprintf("repeat BREW key %q", held.control), err)
		}
		if stopped, err := m.finishCloseRequestLocked(ctx); stopped || err != nil {
			return err
		}
		if held, ok = m.heldKeys[key]; ok {
			held.nextRepeat += brewKeyRepeatInterval
			m.heldKeys[key] = held
		}
	}
	frame, presented, err := m.runtime.Framebuffer()
	if err != nil {
		m.state = machinecore.StateFaulted
		return err
	}
	if presented {
		m.frame = frame
		m.guestFrame = true
	}
	return nil
}

// repeatingBREWKey names the held key that auto-repeats: the one pressed
// last.
func (m *brewMachine) repeatingBREWKey() (uint32, bool) {
	var (
		key   uint32
		order uint64
		found bool
	)
	for candidate, held := range m.heldKeys {
		if !found || held.pressOrder > order || held.pressOrder == order && candidate < key {
			key, order, found = candidate, held.pressOrder, true
		}
	}
	return key, found
}

func (m *brewMachine) finishCloseRequestLocked(ctx context.Context) (bool, error) {
	if !m.runtime.TakeCloseRequest() {
		return false, nil
	}
	return m.stopAppletLocked(ctx)
}

func (m *brewMachine) stopAppletLocked(ctx context.Context) (bool, error) {
	closed, err := m.runtime.StopApplet(ctx)
	if err != nil {
		return false, m.executionErrorLocked("stop BREW applet", err)
	}
	if closed {
		m.input = nil
		m.heldKeys = nil
		m.state = machinecore.StateStopped
	}
	return closed, nil
}

func dueBREWInputCount(input []machinecore.InputEvent, elapsed time.Duration) int {
	due := 0
	for due < len(input) && input[due].At <= elapsed {
		due++
	}
	return due
}

func (m *brewMachine) executionErrorLocked(operation string, err error) error {
	var boundary *brewrt.ExecutionBoundaryError
	if errors.As(err, &boundary) {
		m.state = machinecore.StatePaused
	} else {
		m.state = machinecore.StateFaulted
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func brewKeyCode(control string) (uint32, bool) {
	switch control {
	case "up":
		return brewAVKUp, true
	case "down":
		return brewAVKDown, true
	case "left":
		return brewAVKLeft, true
	case "right":
		return brewAVKRight, true
	case "fire", "select", "ok":
		return brewAVKSelect, true
	case "soft-left":
		return brewAVKSoft1, true
	case "soft-right":
		return brewAVKSoft2, true
	case "menu":
		return brewAVKMenu, true
	case "back", "clear":
		return brewAVKClear, true
	case "send":
		return brewAVKSend, true
	case "end":
		return brewAVKEnd, true
	case "star":
		return brewAVKStar, true
	case "hash", "pound":
		return brewAVKPound, true
	case "num0", "num1", "num2", "num3", "num4", "num5", "num6", "num7", "num8", "num9":
		return brewAVK0 + uint32(control[len(control)-1]-'0'), true
	default:
		return 0, false
	}
}

func (m *brewMachine) QueueInput(event machinecore.InputEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if err := event.Validate(); err != nil {
		return err
	}
	if len(m.input) >= maxBREWInputEvents {
		return fmt.Errorf("input queue is full")
	}
	index := sort.Search(len(m.input), func(index int) bool { return m.input[index].At > event.At })
	m.input = append(m.input, machinecore.InputEvent{})
	copy(m.input[index+1:], m.input[index:])
	m.input[index] = event
	control := event.Control
	if _, ok := brewKeyCode(control); !ok {
		control = "unknown"
	}
	m.inputTrace = append(m.inputTrace, fmt.Sprintf(
		"input queued_at=%dms due_at=%dms control=%s pressed=%t",
		m.now/time.Millisecond, event.At/time.Millisecond, control, event.Pressed,
	))
	if len(m.inputTrace) > maxBREWInputTrace {
		copy(m.inputTrace, m.inputTrace[1:])
		m.inputTrace = m.inputTrace[:maxBREWInputTrace]
		m.inputTraceDropped++
	}
	return nil
}

func (m *brewMachine) Framebuffer() image.Image {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := image.NewRGBA(m.frame.Bounds())
	copy(snapshot.Pix, m.frame.Pix)
	return snapshot
}

// BREWFrameStats exposes guest presentation state to integration tooling
// without exposing the private runtime or treating a diagnostic image as a
// successful guest frame.
func (m *brewMachine) BREWFrameStats() (BREWFrameStats, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runtime == nil {
		return BREWFrameStats{}, false
	}
	presentCount, frameValid := m.runtime.FrameStats()
	return BREWFrameStats{PresentCount: presentCount, FrameValid: frameValid}, true
}

func (m *brewMachine) DebugSnapshot(maxEntries int) DebugSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	var snapshot DebugSnapshot
	if m.runtime == nil {
		snapshot = DebugSnapshot{Runtime: "brew"}
	} else {
		snapshot = m.runtime.DebugSnapshot(maxEntries)
	}
	snapshot.State = m.state.String()
	entries := append([]string(nil), m.inputTrace...)
	entries = append(entries, snapshot.HostTrace.Entries...)
	snapshot.HostTrace = guest.NewDebugLogSnapshot(
		entries, m.inputTraceDropped, guest.NormalizeDebugSnapshotLimit(maxEntries),
	)
	return snapshot
}

func (m *brewMachine) DebugMemoryRegions(limit int) []DebugMemoryRegion {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != machinecore.StateFaulted || m.runtime == nil {
		return nil
	}
	return m.runtime.DebugMemoryRegions(limit)
}

func (m *brewMachine) DrainAudio() machinecore.AudioChunk {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runtime == nil {
		return machinecore.AudioChunk{}
	}
	audio, start, revision := m.runtime.DrainTimedAudio()
	if audio.SampleRate <= 0 || audio.Channels <= 0 || len(audio.PCM16) == 0 ||
		len(audio.PCM16)%audio.Channels != 0 {
		if revision != m.mediaOutputRevision {
			m.nextBREWAudioGenerationLocked(start)
			m.mediaOutputRevision = revision
		}
		if m.audioGenerationPending {
			m.audioGenerationPending = false
			return machinecore.AudioChunk{SampleRate: audio.SampleRate, Channels: audio.Channels,
				StartGuestNS: m.audioEpochGuestNS, Generation: m.audioGeneration}
		}
		return machinecore.AudioChunk{}
	}
	frames := len(audio.PCM16) / audio.Channels
	if revision != m.mediaOutputRevision {
		m.nextBREWAudioGenerationLocked(start)
		m.mediaOutputRevision = revision
	}
	startSample := brewSampleCursor(time.Duration(int64(start)-m.audioEpochGuestNS), audio.SampleRate)
	if m.audioCursorValid {
		slack := brewSampleCursor(time.Millisecond, audio.SampleRate)
		if brewDistanceWithin(startSample, m.audioCursorSample, slack) {
			startSample = m.audioCursorSample
		}
	}
	chunk := machinecore.AudioChunk{
		SampleRate:   audio.SampleRate,
		Channels:     audio.Channels,
		PCM16:        audio.PCM16,
		StartGuestNS: int64(start),
		StartSample:  startSample,
		Generation:   m.audioGeneration,
	}
	m.audioCursorSample = startSample + uint64(frames)
	m.audioCursorValid = true
	m.audioGenerationPending = false
	return chunk
}

// FrameQuantum reports the cooperative guest time advanced by StepFrame.
func (*brewMachine) FrameQuantum() time.Duration { return brewFrameDuration }

func brewDistanceWithin(left, right, limit uint64) bool {
	if left >= right {
		return left-right <= limit
	}
	return right-left <= limit
}

func brewSampleCursor(elapsed time.Duration, sampleRate int) uint64 {
	if elapsed <= 0 || sampleRate <= 0 {
		return 0
	}
	seconds := uint64(elapsed / time.Second)
	remainder := uint64(elapsed % time.Second)
	return seconds*uint64(sampleRate) + remainder*uint64(sampleRate)/uint64(time.Second)
}

func (m *brewMachine) nextBREWAudioGenerationLocked(epoch time.Duration) {
	if m.audioGeneration == 0 || m.audioGeneration == ^uint64(0) {
		m.audioGeneration = 1
	} else {
		m.audioGeneration++
	}
	m.audioGenerationPending = true
	m.audioEpochGuestNS = int64(max(epoch, 0))
	m.audioCursorSample = 0
	m.audioCursorValid = false
}

func (m *brewMachine) resetBREWAudioLocked(epoch time.Duration) {
	if m.runtime != nil {
		_, _, m.mediaOutputRevision = m.runtime.DrainAudio()
	}
	m.nextBREWAudioGenerationLocked(epoch)
}

func (m *brewMachine) SaveState(io.Writer) error {
	return fmt.Errorf("BREW bootstrap save state: %w", ErrUnsupportedSource)
}

func (m *brewMachine) LoadState(io.Reader) error {
	return fmt.Errorf("BREW bootstrap load state: %w", ErrUnsupportedSource)
}

func (m *brewMachine) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.resetBREWAudioLocked(m.now)
	m.closed = true
	if m.runtime != nil {
		return m.runtime.Close()
	}
	return nil
}

var _ machinecore.Machine = (*brewMachine)(nil)
