package system

import (
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
)

func TestClockedRunnerAdvancesDevicesInDeterministicQuanta(t *testing.T) {
	backend := interpreter.New()
	check(t, backend.Map(
		0x1000, 0x1000,
		cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute,
	))
	writeClockedRunnerARM(t, backend, 0x1000, []uint32{
		0xe1a00000, // MOV r0, r0
		0xeafffffd, // B 0x1000
	})
	clock := &recordingClock{}
	runner, err := NewClockedRunner(backend, backend, 4, clock)
	check(t, err)
	result := runner.Run(context.Background(), 0x1000, cpu.ModeARM, 10)
	if result.Err != nil || result.Reason != cpu.StopBudget ||
		result.Instructions != 10 || result.PC != 0x1000 {
		t.Fatalf("clocked result = %+v", result)
	}
	if want := []uint64{4, 4, 2}; !reflect.DeepEqual(clock.advances, want) {
		t.Fatalf("device advances = %v, want %v", clock.advances, want)
	}
}

func TestClockedRunnerPreservesModeAcrossSlicesAndStops(t *testing.T) {
	backend := interpreter.New()
	check(t, backend.Map(
		0x1000, 0x1000,
		cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute,
	))
	writeClockedRunnerARM(t, backend, 0x1000, []uint32{
		0xe12fff10, // BX r0
	})
	if err := backend.WriteMemory(0x1100, []byte{
		0x01, 0x21, // MOVS r1, #1
		0x00, 0xbe, // BKPT
	}); err != nil {
		t.Fatal(err)
	}
	check(t, backend.WriteRegister(cpu.RegisterR0, 0x1101))
	clock := &recordingClock{}
	runner, err := NewClockedRunner(backend, backend, 1, clock)
	check(t, err)
	result := runner.Run(context.Background(), 0x1000, cpu.ModeARM, 8)
	if result.Err != nil || result.Reason != cpu.StopBreakpoint ||
		result.Instructions != 3 || result.PC != 0x1104 {
		t.Fatalf("ARM-to-Thumb clocked result = %+v", result)
	}
	if want := []uint64{1, 1, 1}; !reflect.DeepEqual(clock.advances, want) {
		t.Fatalf("device advances = %v, want %v", clock.advances, want)
	}
	if value, err := backend.ReadRegister(cpu.RegisterR1); err != nil || value != 1 {
		t.Fatalf("Thumb result r1 = %d, error %v", value, err)
	}
}

func TestClockedRunnerReportsDeviceAdvanceFault(t *testing.T) {
	backend := interpreter.New()
	check(t, backend.Map(
		0x1000, 0x1000,
		cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute,
	))
	writeClockedRunnerARM(t, backend, 0x1000, []uint32{0xeafffffe})
	advanceFailure := errors.New("synthetic clock failure")
	clock := &recordingClock{err: advanceFailure}
	runner, err := NewClockedRunner(backend, backend, 4, clock)
	check(t, err)
	result := runner.Run(context.Background(), 0x1000, cpu.ModeARM, 8)
	if result.Reason != cpu.StopFault || result.Instructions != 4 ||
		!errors.Is(result.Err, advanceFailure) {
		t.Fatalf("device fault result = %+v", result)
	}
}

func TestClockedRunnerDrivesSyntheticQualcommTimeTickIRQ(t *testing.T) {
	backend := interpreter.New()
	controller := NewQualcommInterruptController(backend)
	bootControl, err := NewQualcommBootControl(QualcommBootControlConfig{
		HardwareRevision: 0x10000000, NANDInterfaceMode: 2,
		EBIMemoryConfiguration: 0x5680, ClockModeStatus: 1,
		NANDReady: NewStatusSignal(), InterruptController: controller,
		TimeTickClock: &QualcommTimeTickClockConfig{
			InstructionsPerSecond: 1, TimeTickHz: 1, InterruptSource: 2,
		},
	})
	check(t, err)
	bus := NewBus()
	check(t, bus.MapRAM("vectors-and-code", 0, 0x2000))
	check(t, bus.MapMMIO(
		"qualcomm-control", 0x80000000, QualcommBootControlWindowSize, bootControl,
	))
	writeBusWord := func(address, value uint32) {
		t.Helper()
		var encoded [4]byte
		binary.LittleEndian.PutUint32(encoded[:], value)
		check(t, bus.Write(address, encoded[:], cpu.PermissionWrite))
	}
	writeBusWord(0x18, 0xe3a00004) // MOV r0, #4 (source mask)
	writeBusWord(0x1c, 0xe59f1004) // LDR r1, [pc, #4]
	writeBusWord(0x20, 0xe5810000) // STR r0, [r1] (INT_CLEAR_0)
	writeBusWord(0x24, 0xe25ef004) // SUBS pc, lr, #4
	writeBusWord(0x28, 0x80000900)
	writeBusWord(0x1000, 0xe2822001) // ADD r2, r2, #1
	writeBusWord(0x1004, 0xeafffffd) // B 0x1000
	writeBusWord(0x80000914, 1<<2)
	writeBusWord(0x800054c4, 2)
	check(t, backend.AttachSystemBus(bus))
	check(t, backend.WriteRegister(cpu.RegisterCPSR, 0x13))
	runner, err := NewClockedRunner(backend, backend, 1, bootControl)
	check(t, err)
	result := runner.Run(context.Background(), 0x1000, cpu.ModeARM, 8)
	if result.Err != nil || result.Reason != cpu.StopBudget ||
		result.Instructions != 8 || result.PC != 0x1000 {
		t.Fatalf("timer IRQ result = %+v", result)
	}
	if value, err := backend.ReadRegister(cpu.RegisterR2); err != nil || value != 2 {
		t.Fatalf("post-IRQ r2 = %d, error %v", value, err)
	}
	if status, _ := controller.Read(qualcommInterruptStatus0Offset, Width32); status != 0 {
		t.Fatalf("acknowledged interrupt status = %#x", status)
	}
}

type recordingClock struct {
	advances []uint64
	err      error
}

func (clock *recordingClock) Advance(cycles uint64) error {
	clock.advances = append(clock.advances, cycles)
	return clock.err
}

func writeClockedRunnerARM(
	t *testing.T,
	backend cpu.Backend,
	address uint32,
	instructions []uint32,
) {
	t.Helper()
	code := make([]byte, len(instructions)*4)
	for index, instruction := range instructions {
		binary.LittleEndian.PutUint32(code[index*4:], instruction)
	}
	check(t, backend.WriteMemory(address, code))
}

type stopBetweenQuantaDevice struct {
	r *ClockedRunner
	b cpu.Backend
	n int
}

func (d *stopBetweenQuantaDevice) Advance(n uint64) error {
	d.n++
	if d.n == 1 {
		// Exactly Machine.Stop, between quantum 1 and 2.
		d.r.RequestStop()
		return d.b.Stop()
	}
	return nil
}

func TestClockedRunnerHonorsStopBetweenActiveQuanta(t *testing.T) {
	b := interpreter.New()
	defer b.Close()
	check(t, b.Map(0x1000, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
	writeClockedRunnerARM(t, b, 0x1000, []uint32{0xeafffffe})
	d := &stopBetweenQuantaDevice{b: b}
	r, err := NewClockedRunner(b, b, 16, d)
	check(t, err)
	d.r = r
	x := r.Run(context.Background(), 0x1000, cpu.ModeARM, 1024)
	if x.Instructions != 16 || x.Reason != cpu.StopRequested || !errors.Is(x.Err, cpu.ErrStopped) || d.n != 1 {
		t.Fatalf("device advances = %d, result = %+v", d.n, x)
	}
}

type clockGateDevice struct{ h *CPUHaltLine }

func (*clockGateDevice) Reset() error                             { return nil }
func (*clockGateDevice) Read(off uint32, w Width) (uint32, error) { return 0, nil }
func (d *clockGateDevice) Write(off uint32, w Width, v uint32) error {
	if v == 1 {
		d.h.Request()
	}
	return nil
}

func TestClockGateStopsBeforeSuccessor(t *testing.T) {
	t.Run("interpreter", func(t *testing.T) { checkClockGate(t, interpreter.New) })
	t.Run("jit", func(t *testing.T) { checkClockGate(t, interpreter.NewJIT) })
	t.Run("accelerated", func(t *testing.T) {
		checkClockGate(t, func() *interpreter.Backend {
			return interpreter.NewJITWithOptions(interpreter.JITOptions{LoopAcceleration: true})
		})
	})
}

func checkClockGate(t *testing.T, newBackend func() *interpreter.Backend) {
	t.Helper()
	for _, mode := range []cpu.Mode{cpu.ModeARM, cpu.ModeThumb} {
		b := newBackend()
		t.Cleanup(func() { _ = b.Close() })
		h := NewCPUHaltLine(b, b.Stop)
		bus := NewBus()
		check(t, bus.MapRAM("code", 0x1000, 0x1000))
		check(t, bus.MapMMIO("processor-clock", 0x80000000, 0x1000, &clockGateDevice{h: h}))
		check(t, b.AttachSystemBus(bus))
		// STR r0, [r1] gates the clock. The following ADD r2, #1 cannot retire.
		nextPC := uint32(0x1004)
		if mode == cpu.ModeARM {
			writeClockedRunnerARM(t, b, 0x1000, []uint32{0xe5810000, 0xe2822001, 0xeafffffd})
		} else {
			nextPC = 0x1002
			check(t, b.WriteMemory(0x1000, []byte{0x08, 0x60, 0x01, 0x32, 0xfd, 0xe7}))
		}
		check(t, b.WriteRegister(cpu.RegisterR0, 1))
		check(t, b.WriteRegister(cpu.RegisterR1, 0x80000000))
		r, err := NewClockedRunner(b, b, 64)
		check(t, err)
		r.SetCPUHalt(h)
		result := r.Run(t.Context(), 0x1000, mode, 128)
		value, err := b.ReadRegister(cpu.RegisterR2)
		check(t, err)
		if result.Err != nil || value != 0 || !r.halted || result.PC != nextPC {
			t.Errorf("mode %v: result = %+v, r2 = %d, halted = %t", mode, result, value, r.halted)
		}
	}
}

func TestGuestWriteReplacesTranslatedCode(t *testing.T) {
	checkGuestCodeWrite(t, interpreter.NewJIT)
}

func checkGuestCodeWrite(t *testing.T, newBackend func() *interpreter.Backend) {
	t.Helper()
	for _, route := range []string{"direct", "observed", "probe", "sparse"} {
		t.Run(route, func(t *testing.T) {
			b := newBackend()
			defer b.Close()
			bus := NewBus()
			if route == "sparse" {
				check(t, bus.MapSparseRAM("bank", 0x1000, 0x3000))
			} else {
				check(t, bus.MapRAM("main", 0x1000, 0x3000))
			}
			if route == "observed" {
				check(t, bus.SetMemoryObserver(0x1000, 0x3000, func(MemoryAccess) {}))
			}
			if route == "probe" {
				bus.SetMMIOObserver(NewLCDTransferProbe().ObserveMMIOAccess)
			}
			check(t, b.AttachSystemBus(bus))
			writeClockedRunnerARM(t, b, 0x1000, []uint32{0xe3a02001, 0xeafffffe}) // MOV r2,1
			writeClockedRunnerARM(t, b, 0x2000, []uint32{0xe5810000, 0xeafffffe}) // STR r0,[r1]
			check(t, b.WriteRegister(cpu.RegisterR0, 0xe3a02002))                 // MOV r2,2
			check(t, b.WriteRegister(cpu.RegisterR1, 0x1000))
			run := func(pc uint32) {
				r := b.Run(t.Context(), pc, cpu.ModeARM, 2)
				if r.Instructions != 2 || r.Err != nil {
					t.Fatal(r)
				}
			}
			run(0x1000)
			run(0x2000)
			var code [4]byte
			check(t, b.ReadMemory(0x1000, code[:]))
			if binary.LittleEndian.Uint32(code[:]) != 0xe3a02002 {
				t.Fatal("wrong instruction bytes")
			}
			run(0x1000)
			v, err := b.ReadRegister(cpu.RegisterR2)
			check(t, err)
			if v != 2 {
				t.Errorf("%s %s executed stale instruction", route, b.Identity().Name)
			}
		})
	}
}
