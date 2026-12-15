// Package debugkit provides a headless, scriptable debugger around core.Machine.
//
// It intentionally depends only on the public machine contract so runtime
// implementations can evolve independently from debugging tools.
package debugkit

import (
	"context"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	machinecore "github.com/mirusu400/aram-core/core"
)

const (
	DefaultFrameDuration = 16 * time.Millisecond
	MaxStepFrames        = 1_000_000
)

type Options struct {
	// FrameDuration overrides the debugger timeline. Zero follows the guest
	// clock and uses the machine's frame quantum, falling back to 16 ms.
	FrameDuration time.Duration
	// Diagnostics exposes immutable runtime-specific information without
	// coupling debugkit to a concrete machine implementation.
	Diagnostics func() map[string]any
}

type Session struct {
	mu            sync.Mutex
	machine       machinecore.Machine
	clock         machinecore.GuestClockMachine
	frameDuration time.Duration
	diagnostics   func() map[string]any
	frame         uint64
	elapsed       time.Duration
}

type Status struct {
	State     string         `json:"state"`
	Frame     uint64         `json:"frame"`
	ElapsedMS int64          `json:"elapsed_ms"`
	Screen    ScreenReport   `json:"screen"`
	CPU       *CPUReport     `json:"cpu,omitempty"`
	Runtime   map[string]any `json:"runtime,omitempty"`
}

func machineFrameDuration(machine machinecore.Machine, fallback time.Duration) time.Duration {
	if timed, ok := machine.(interface{ FrameQuantum() time.Duration }); ok {
		if quantum := timed.FrameQuantum(); quantum > 0 {
			return quantum
		}
	}
	return fallback
}

func New(machine machinecore.Machine, options Options) (*Session, error) {
	if machine == nil {
		return nil, fmt.Errorf("debug session machine is nil")
	}
	frameDuration := options.FrameDuration
	var clock machinecore.GuestClockMachine
	if frameDuration == 0 {
		clock, _ = machine.(machinecore.GuestClockMachine)
		frameDuration = machineFrameDuration(machine, DefaultFrameDuration)
	}
	if frameDuration < 0 {
		return nil, fmt.Errorf("debug frame duration %s is negative", frameDuration)
	}
	return &Session{
		machine:       machine,
		clock:         clock,
		frameDuration: frameDuration,
		diagnostics:   options.Diagnostics,
	}, nil
}

func (s *Session) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.machine.Start(ctx); err != nil {
		return err
	}
	s.syncClockLocked()
	return nil
}

func (s *Session) syncClockLocked() {
	if s.clock != nil {
		s.elapsed = max(0, s.clock.GuestTime())
	}
}

func (s *Session) Step(ctx context.Context, count int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stepLocked(ctx, count)
}

func (s *Session) stepLocked(ctx context.Context, count int) error {
	if count < 0 || count > MaxStepFrames {
		return fmt.Errorf("step frame count %d is outside 0..%d", count, MaxStepFrames)
	}
	// One guest call may include a sleep or stop partway through a frame.
	// Sample the clock even on cancellation, and count only completed steps.
	defer s.syncClockLocked()
	for index := 0; index < count; index++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.machine.StepFrame(ctx); err != nil {
			return fmt.Errorf("step frame %d: %w", s.frame+1, err)
		}
		s.frame++
		if s.clock == nil {
			s.elapsed += s.frameDuration
		}
	}
	return nil
}

func (s *Session) KeyDown(control string) error {
	return s.queueKey(control, true)
}

func (s *Session) KeyUp(control string) error {
	return s.queueKey(control, false)
}

func (s *Session) queueKey(control string, pressed bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queueKeyLocked(control, pressed)
}

func (s *Session) queueKeyLocked(control string, pressed bool) error {
	s.syncClockLocked()
	event := machinecore.InputEvent{
		Control: control,
		Pressed: pressed,
		At:      s.elapsed,
	}
	if err := s.machine.QueueInput(event); err != nil {
		action := "release"
		if pressed {
			action = "press"
		}
		return fmt.Errorf("%s key %q: %w", action, control, err)
	}
	return nil
}

// Tap queues a key press, advances holdFrames, queues the release, and advances
// one more frame so runtimes that consume one input event per frame observe both
// edges.
func (s *Session) Tap(ctx context.Context, control string, holdFrames int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if holdFrames < 1 || holdFrames >= MaxStepFrames {
		return fmt.Errorf("tap hold frame count %d is outside 1..%d", holdFrames, MaxStepFrames-1)
	}
	if err := s.queueKeyLocked(control, true); err != nil {
		return err
	}
	if err := s.stepLocked(ctx, holdFrames); err != nil {
		_ = s.queueKeyLocked(control, false)
		return err
	}
	if err := s.queueKeyLocked(control, false); err != nil {
		return err
	}
	return s.stepLocked(ctx, 1)
}

func (s *Session) Reset(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.machine.Reset(ctx); err != nil {
		return err
	}
	s.frame = 0
	s.elapsed = 0
	return nil
}

func (s *Session) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.machine.Stop()
}

func (s *Session) Snapshot() image.Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.machine.Framebuffer()
}

func (s *Session) Screen() ScreenReport {
	return InspectScreen(s.Snapshot())
}

func (s *Session) Pixel(x, y int) (Pixel, error) {
	frame := s.Snapshot()
	if frame == nil {
		return Pixel{}, fmt.Errorf("machine returned a nil framebuffer")
	}
	if !image.Pt(x, y).In(frame.Bounds()) {
		return Pixel{}, fmt.Errorf("pixel (%d,%d) is outside %v", x, y, frame.Bounds())
	}
	return pixelAt(frame, x, y), nil
}

func (s *Session) Screenshot(path string) (ScreenReport, error) {
	frame := s.Snapshot()
	report := InspectScreen(frame)
	if err := WritePNG(path, frame); err != nil {
		return ScreenReport{}, err
	}
	return report, nil
}

func (s *Session) SaveState(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeFile(path, func(output io.Writer) error {
		return s.machine.SaveState(output)
	})
}

func (s *Session) LoadState(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	input, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open state %q: %w", path, err)
	}
	defer input.Close()
	if err := s.machine.LoadState(input); err != nil {
		return fmt.Errorf("load state %q: %w", path, err)
	}
	// Save files belong to the machine. Recover the input timeline without
	// wrapping its format or depending on which session wrote the file.
	// For a variable-step machine only elapsed time survives in the guest
	// state. Its frame count here is an estimate from the nominal quantum.
	s.elapsed = 0
	switch machine := s.machine.(type) {
	case machinecore.GuestClockMachine:
		s.elapsed = max(0, machine.GuestTime())
	case machinecore.VideoPresentationMachine:
		s.elapsed = max(0, time.Duration(machine.VideoPresentation().GuestNS))
	}
	quantum := machineFrameDuration(s.machine, s.frameDuration)
	s.frame = uint64(s.elapsed / quantum)
	if s.clock == nil && quantum != s.frameDuration {
		// The file records guest time even when the user selected a different
		// debugger step. Recover the step count before applying that override.
		s.elapsed = time.Duration(s.frame) * s.frameDuration
	}
	return nil
}

func (s *Session) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := Status{
		State:     s.machine.State().String(),
		Frame:     s.frame,
		ElapsedMS: s.elapsed.Milliseconds(),
		Screen:    InspectScreen(s.machine.Framebuffer()),
	}
	if report, err := s.cpuLocked(); err == nil {
		status.CPU = &report
	}
	status.Runtime = s.diagnosticsLocked()
	return status
}

func (s *Session) Diagnostics() (map[string]any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	diagnostics := s.diagnosticsLocked()
	return diagnostics, diagnostics != nil
}

func (s *Session) diagnosticsLocked() map[string]any {
	if s.diagnostics == nil {
		return nil
	}
	return s.diagnostics()
}

func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.machine.Close()
}

func writeFile(path string, write func(io.Writer) error) error {
	if path == "" {
		return fmt.Errorf("output path is empty")
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create output directory %q: %w", parent, err)
	}
	// A failing encoder can have written a partial state. Publish a completed
	// file from the same directory only after all writes and the close succeed.
	output, err := os.CreateTemp(parent, ".aram-output-*")
	if err != nil {
		return fmt.Errorf("create temporary file for %q: %w", path, err)
	}
	tmp := output.Name()
	defer func() {
		if tmp != "" {
			_ = output.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := write(output); err != nil {
		return err
	}
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o200 != 0 {
		if err := output.Chmod(info.Mode().Perm()); err != nil {
			return fmt.Errorf("preserve mode of %q: %w", path, err)
		}
	}
	if err := output.Sync(); err != nil {
		return fmt.Errorf("sync %q: %w", path, err)
	}
	if err := output.Close(); err != nil {
		return fmt.Errorf("close %q: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace %q: %w", path, err)
	}
	tmp = ""
	return nil
}
