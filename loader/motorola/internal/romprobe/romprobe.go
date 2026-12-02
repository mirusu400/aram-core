// Package romprobe executes a bounded startup trace over read-only image segments.
package romprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/system"
)

const MaxInstructions = 1_000_000

// MaxBoardInstructions bounds whole-board cold boots, including RAM initialization.
const MaxBoardInstructions = 1_000_000_000

type Segment struct {
	Address uint32
	Bytes   []byte
}

// Fault attributes the first rejected physical bus access to its guest instruction.
// Value is the little-endian value of a rejected store.
type Fault struct {
	PC, Address, Value uint32
	Width              int
	Permission         cpu.Permissions
	Mode               cpu.Mode
	cause              error
}

func (f *Fault) Error() string { return fmt.Sprintf("guest PC %#x: %v", f.PC, f.cause) }
func (f *Fault) Unwrap() error { return f.cause }

// ExternalAbort keeps the diagnostic stop visible to the host before the CPU
// can vector into a guest data- or prefetch-abort handler.
func (f *Fault) ExternalAbort() bool { return false }

type Result struct {
	// Elapsed is the virtual instruction budget used, including gated clock time.
	Elapsed uint64
	CPU     cpu.Result
	Fault   *Fault
}

// Run starts a fresh ARM interpreter in supervisor mode with IRQ/FIQ masked.
// CPU contains the backend's stop reason and retired count. Setup errors are
// returned separately. The model-specific caller supplies the image's ARM entry.
func Run(ctx context.Context, segments []Segment, entry uint32, budget uint64) (Result, error) {
	if ctx == nil || budget == 0 || budget > MaxInstructions || entry&3 != 0 || len(segments) == 0 {
		return Result{}, fmt.Errorf("invalid ROM probe context, budget, entry, or segments")
	}
	bus := system.NewBus()
	for index, seg := range segments {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if err := bus.MapROM(fmt.Sprintf("rom-%d", index), seg.Address, seg.Bytes); err != nil {
			return Result{}, err
		}
	}
	return RunBus(ctx, bus, entry, budget)
}

// RunBus starts an ARM reset trace on an already configured board. Rejected
// accesses carry the issuing instruction's address, including Thumb accesses.
func RunBus(ctx context.Context, bus cpu.MemoryBus, entry uint32, budget uint64) (Result, error) {
	return runBoard(ctx, bus, entry, budget, nil)
}

// BoardClock connects a machine's clocked peripherals to CPU interrupt inputs.
type BoardClock interface {
	system.ClockedDevice
	ConnectCPU(system.InterruptLineSink)
}

func RunClockedBus(ctx context.Context, bus cpu.MemoryBus, entry uint32, budget uint64, clock BoardClock) (Result, error) {
	if clock == nil {
		return Result{}, fmt.Errorf("missing board clock")
	}
	return runBoard(ctx, bus, entry, budget, clock)
}
func runBoard(ctx context.Context, bus cpu.MemoryBus, entry uint32, budget uint64, clock BoardClock) (Result, error) {
	if budget == 0 || budget > MaxBoardInstructions {
		return Result{}, fmt.Errorf("invalid board execution budget")
	}
	s, err := NewSession(ctx, bus, entry, clock)
	if err != nil {
		return Result{}, err
	}
	defer s.Close()
	return s.Run(ctx, budget)
}

// Session retains the core and its actual ARM/Thumb state between execution slices.
type retirementCounter struct {
	system.ExecutionRunner
	total uint64
}

func (r *retirementCounter) Run(ctx context.Context, addr uint32, mode cpu.Mode, budget uint64) cpu.Result {
	result := r.ExecutionRunner.Run(ctx, addr, mode, budget)
	r.total += result.Instructions
	return result
}

type Session struct {
	retired *retirementCounter
	clock   BoardClock
	core    *interpreter.Backend
	runner  system.ExecutionRunner
	pc      uint32
	mode    cpu.Mode
	stopped bool
}

func NewSession(ctx context.Context, bus cpu.MemoryBus, entry uint32, clock BoardClock) (*Session, error) {
	if ctx == nil || bus == nil || entry&3 != 0 {
		return nil, fmt.Errorf("invalid board context, bus or reset vector")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	core := interpreter.NewWithARMv4TLoads()
	if err := core.AttachSystemBus(diagnosticBus{bus}); err != nil {
		core.Close()
		return nil, err
	}
	if err := core.WriteRegister(cpu.RegisterCPSR, 0xd3); err != nil {
		core.Close()
		return nil, err
	}
	counter := &retirementCounter{ExecutionRunner: core}
	var runner system.ExecutionRunner = counter
	if clock != nil {
		timed, err := system.NewClockedRunner(core, counter, system.DefaultClockedRunnerQuantum, clock)
		if err != nil {
			core.Close()
			return nil, err
		}
		runner = timed
		if gated, ok := clock.(interface{ ConnectCPUHalt(*system.CPUHaltLine) }); ok {
			halt := system.NewCPUHaltLine(core, core.Stop)
			timed.SetCPUHalt(halt)
			gated.ConnectCPUHalt(halt)
			clock.ConnectCPU(halt)
		} else {
			clock.ConnectCPU(core)
		}
	}
	return &Session{retired: counter, core: core, runner: runner, pc: entry, mode: cpu.ModeARM, clock: clock}, nil
}

func (s *Session) Identity() cpu.Identity { return s.core.Identity() }

func (s *Session) ExecutionMode() cpu.Mode { return s.mode }

func (s *Session) Close() error {
	if s.core == nil {
		return nil
	}
	err := s.core.Close()
	s.core = nil
	return err
}

func (s *Session) Run(ctx context.Context, budget uint64) (Result, error) {
	if ctx == nil || budget == 0 || budget > MaxBoardInstructions || s.core == nil || s.stopped {
		return Result{}, fmt.Errorf("invalid board session or execution budget")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	start := s.retired.total
	result := Result{CPU: s.runner.Run(ctx, s.pc, s.mode, budget)}
	result.Elapsed = result.CPU.Instructions
	result.CPU.Instructions = s.retired.total - start
	errors.As(result.CPU.Err, &result.Fault)
	if result.CPU.Reason == cpu.StopBudget || result.CPU.Reason == cpu.StopRequested {
		s.pc = result.CPU.PC
		status, err := s.core.ReadRegister(cpu.RegisterCPSR)
		if err != nil {
			return result, err
		}
		s.mode = cpu.ModeARM
		if status&cpu.StatusThumb != 0 {
			s.mode = cpu.ModeThumb
		}
	} else {
		s.stopped = true
	}
	return result, nil
}

// Only expose the scalar bus interface, so every guest access reaches the
// context-bearing methods even when the interpreter enables its cache.
type diagnosticBus struct{ cpu.MemoryBus }

func (b diagnosticBus) ReadContext(c cpu.MemoryAccessContext, addr uint32, dst []byte, perm cpu.Permissions) error {
	if err := b.Read(addr, dst, perm); err != nil {
		return &Fault{PC: c.InstructionAddress, Address: addr, Mode: c.Mode, Width: len(dst), Permission: perm, cause: err}
	}
	return nil
}

func (b diagnosticBus) WriteContext(c cpu.MemoryAccessContext, addr uint32, src []byte, perm cpu.Permissions) error {
	if err := b.Write(addr, src, perm); err != nil {
		var word [4]byte
		copy(word[:], src)
		return &Fault{PC: c.InstructionAddress, Address: addr, Mode: c.Mode, Width: len(src), Permission: perm, Value: binary.LittleEndian.Uint32(word[:]), cause: err}
	}
	return nil
}
