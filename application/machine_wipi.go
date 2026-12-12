// Package application implements ARAM's WIPI native-application machine.
package application

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	raptorrt "github.com/mirusu400/aram-core/application/internal/raptor"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/application/internal/minigame"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	shared "github.com/mirusu400/aram-core/runtime"
)

func (m *Machine) runSlice(ctx context.Context, frame bool) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return cpu.ErrClosed
	}
	switch m.state {
	case machinecore.StateReady, machinecore.StatePaused:
	default:
		state := m.state
		m.mu.Unlock()
		return fmt.Errorf("execute from %s: %w", state, ErrInvalidState)
	}
	if m.execution.target != machinecore.StateEmpty {
		m.mu.Unlock()
		return nil
	}
	pc, err := m.cpu.ReadRegister(cpu.RegisterPC)
	if err != nil {
		m.state = machinecore.StateFaulted
		m.mu.Unlock()
		return err
	}
	cpsr, err := m.cpu.ReadRegister(cpu.RegisterCPSR)
	if err != nil {
		m.state = machinecore.StateFaulted
		m.mu.Unlock()
		return err
	}
	mode := cpu.ModeARM
	if cpsr&cpu.StatusThumb != 0 {
		mode = cpu.ModeThumb
	}
	budget := m.runBudget
	if frame {
		budget = m.frameRunBudget
	}
	m.state = machinecore.StateRunning
	if m.wipi != nil {
		if err := m.wipi.BeginServiceExecution(); err != nil {
			m.state = machinecore.StateFaulted
			m.mu.Unlock()
			return err
		}
	}
	m.mu.Unlock()

	result := m.runWIPISlice(ctx, pc, mode, budget, true)

	m.mu.Lock()
	defer m.mu.Unlock()
	requestedState := m.execution.target
	if result.Err == nil {
		switch {
		case result.PC == 0:
			result.Reason = cpu.StopExited
		case result.Reason == cpu.StopBreakpoint &&
			result.PC >= 2 && result.PC-2 == guest.ReturnSentinel:
			result.Reason = cpu.StopExited
			result.PC = 0
		}
	}
	m.lastResult = result
	switch result.Reason {
	case cpu.StopBudget, cpu.StopBreakpoint:
		m.state = machinecore.StatePaused
	case cpu.StopExited:
		m.state = machinecore.StateStopped
	case cpu.StopRequested:
		switch {
		case m.closed || requestedState == machinecore.StateStopped:
			m.state = machinecore.StateStopped
		case requestedState == machinecore.StatePaused:
			m.state = machinecore.StatePaused
		case errors.Is(result.Err, cpu.ErrStopped):
			m.state = machinecore.StateStopped
		default:
			m.state = machinecore.StatePaused
		}
	case cpu.StopFault:
		m.state = machinecore.StateFaulted
	default:
		m.state = machinecore.StateFaulted
	}
	if m.wipi != nil {
		fault := ""
		if result.Err != nil {
			fault = result.Err.Error()
		}
		if err := m.wipi.FinishServiceExecution(
			m.state,
			result.Instructions,
			fault,
		); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
	}
	if result.Err != nil && !errors.Is(result.Err, cpu.ErrStopped) {
		return fmt.Errorf("execute guest at 0x%08x: %w", result.PC, result.Err)
	}
	return nil
}

func (m *Machine) runWIPISlice(
	ctx context.Context,
	pc uint32,
	mode cpu.Mode,
	budget uint64,
	stopOnPresent bool,
) cpu.Result {
	var instructions uint64
	presentations := uint32(0)
	javaPresentations := uint32(0)
	stopOnPresent = stopOnPresent && m.wipi != nil
	if stopOnPresent {
		presentations = m.wipi.Stats.PresentCount
		if m.raptor != nil && m.raptor.Java != nil {
			javaPresentations = m.raptor.Java.Host.PresentCount
		}
	}
	if m.raptor != nil {
		m.raptor.BeginGuestSlice()
	}
	for instructions < budget {
		run := m.cpu.Run(ctx, pc, mode, budget-instructions)
		instructions += run.Instructions
		if m.raptor != nil && m.raptor.Java != nil && m.raptor.Java.Host != nil {
			// Raptor drives this loop directly instead of going through the
			// KTF scheduler's own call(), so its shared java.Host never
			// otherwise learns how many instructions ran. Its clock read
			// credits busy-wait time against exactly that counter (see
			// monotonicReadMS); left at zero, a title that paces itself by
			// polling System.currentTimeMillis() in a bare spin - no
			// sleep()/wait() to yield on - saw the clock never move and
			// spun until the run budget's deadline (훼밀리마트타이쿤 polls
			// the clock this way after its earlier construct-time faults
			// were fixed).
			m.raptor.Java.Host.TotalInstructions += run.Instructions
		}
		run.Instructions = instructions
		if run.Err != nil {
			if result, delivered := m.deliverRaptorJavaThrow(instructions); delivered {
				return result
			}
		}
		if run.Err != nil || run.Reason != cpu.StopBreakpoint || m.wipi == nil {
			return run
		}
		if run.PC < 2 {
			return run
		}
		trap := run.PC - 2
		var handled bool
		var err error
		if m.raptor != nil {
			handled, err = m.raptor.DispatchTrap(ctx, trap)
		}
		if err == nil && !handled {
			handled, err = m.wipi.DispatchTrap(ctx, trap)
		}
		if err == nil && !handled && m.clet != nil {
			handled, err = m.clet.dispatchUnboundTrap(m.wipi, trap)
		}
		if err != nil {
			run.Reason = cpu.StopFault
			run.Err = err
			return run
		}
		if !handled {
			return run
		}
		if m.wipi.ExitRequested {
			run.Reason = cpu.StopExited
			run.PC = 0
			return run
		}
		nextPC, err := m.cpu.ReadRegister(cpu.RegisterPC)
		if err != nil {
			return cpu.Result{
				Reason:       cpu.StopFault,
				Instructions: instructions,
				PC:           run.PC,
				Err:          err,
			}
		}
		javaPresented := m.raptor != nil && m.raptor.Java != nil &&
			m.raptor.Java.Host.PresentCount != javaPresentations
		if stopOnPresent && (m.wipi.Stats.PresentCount != presentations || javaPresented) {
			// A frontend frame is a presentation quantum. Yield immediately
			// after the guest submits visible output instead of running the
			// remainder of the handset budget and hiding intermediate frames.
			return cpu.Result{
				Reason:       cpu.StopBudget,
				Instructions: instructions,
				PC:           nextPC,
			}
		}
		if m.raptor != nil && (m.raptor.TakeJavaYield() || m.raptor.TakeClockPollYield()) {
			// A Java thread parked itself, or a resumable Clet callback is
			// polling a clock that advances with the next frame. Save its
			// context and let the frame pump advance virtual time.
			return cpu.Result{
				Reason:       cpu.StopBudget,
				Instructions: instructions,
				PC:           nextPC,
			}
		}
		if instructions >= budget {
			return cpu.Result{
				Reason:       cpu.StopBudget,
				Instructions: instructions,
				PC:           nextPC,
			}
		}
		cpsr, err := m.cpu.ReadRegister(cpu.RegisterCPSR)
		if err != nil {
			return cpu.Result{
				Reason:       cpu.StopFault,
				Instructions: instructions,
				PC:           nextPC,
				Err:          err,
			}
		}
		mode = cpu.ModeARM
		if cpsr&cpu.StatusThumb != 0 {
			mode = cpu.ModeThumb
		}
		pc = nextPC
	}
	return cpu.Result{
		Reason:       cpu.StopBudget,
		Instructions: instructions,
		PC:           pc,
	}
}

const (
	// raptorCallbackInstructionLimit bounds one synchronous guest call: the
	// Clet initializer, a Jlet constructor or startApp, and a Java Card's
	// paint(). None of them is resumable - each runs to completion inside the
	// host call that entered it - so the bound has to cover the longest single
	// piece of work a title does in one, not a frame. LGT 월드장기체스 spends
	// up to 342,812,803 instructions in a single Card.paint() call (a couple
	// of seconds on a 200 MHz ARM926 handset), which faulted the old 256M
	// bound. Runaways still fault, four times later than before.
	raptorCallbackInstructionLimit = uint64(1_024_000_000)
)

func (m *Machine) pumpWIPICallbacks(
	ctx context.Context,
	elapsed time.Duration,
) (cpu.Result, bool, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return cpu.Result{}, false, cpu.ErrClosed
	}
	switch m.state {
	case machinecore.StateReady, machinecore.StatePaused:
	default:
		state := m.state
		m.mu.Unlock()
		return cpu.Result{}, false, fmt.Errorf(
			"pump WIPI callbacks from %s: %w",
			state,
			ErrInvalidState,
		)
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return cpu.Result{}, false, err
	}
	if m.execution.target != machinecore.StateEmpty {
		m.mu.Unlock()
		return cpu.Result{}, true, nil
	}
	previousState := m.state
	m.state = machinecore.StateRunning
	if err := m.wipi.BeginServiceExecution(); err != nil {
		m.state = machinecore.StateFaulted
		m.lastResult = cpu.Result{Reason: cpu.StopFault, Err: err}
		m.mu.Unlock()
		return cpu.Result{Reason: cpu.StopFault, Err: err}, false, err
	}
	callbacks := append([]wipirt.GuestCallback(nil), m.wipi.PendingCallbacks...)
	m.wipi.PendingCallbacks = nil
	target := m.wipi.Services.Clock.Monotonic() + elapsed
	pendingInput := m.input[:0]
	for _, event := range m.input {
		if event.At > target {
			pendingInput = append(pendingInput, event)
			continue
		}
		if err := m.wipi.Services.QueueInput(
			m.wipi.ServiceOwner,
			event.Control,
			event.Pressed,
			event.At,
		); err != nil {
			m.state = machinecore.StateFaulted
			m.lastResult = cpu.Result{Reason: cpu.StopFault, Err: err}
			_ = m.wipi.FinishServiceExecution(
				m.state,
				0,
				err.Error(),
			)
			m.mu.Unlock()
			return cpu.Result{Reason: cpu.StopFault, Err: err}, false, err
		}
	}
	m.input = pendingInput
	audioStart := m.wipi.Services.Clock.Monotonic()
	if err := m.wipi.Services.Advance(
		m.wipi.ServiceOwner,
		elapsed,
	); err != nil {
		m.state = machinecore.StateFaulted
		m.lastResult = cpu.Result{Reason: cpu.StopFault, Err: err}
		_ = m.wipi.FinishServiceExecution(m.state, 0, err.Error())
		m.mu.Unlock()
		return cpu.Result{Reason: cpu.StopFault, Err: err}, false, err
	}
	m.publishAudioFromMedia(m.wipi.Services.Media, audioStart)
	m.wipi.TickMS = uint64(m.wipi.Services.Clock.Monotonic() / time.Millisecond)
	for {
		event, ready := m.wipi.Services.Events.PopReady(
			m.wipi.Services.Clock.Monotonic(),
		)
		if !ready {
			break
		}
		switch event.Kind {
		case shared.EventInputPress, shared.EventInputRelease, shared.EventInputRepeat:
			if m.minigame != nil {
				key, known := minigame.InputKeyCode(event.Control)
				if known && !m.minigame.QueueKeyAt(key, event.Kind != shared.EventInputRelease, event.At) {
					if event.Kind == shared.EventInputRepeat {
						// A held key keeps producing repeats; one the full queue
						// cannot take is dropped, as a handset would, rather
						// than ending the title.
						continue
					}
					err := fmt.Errorf("EADS input queue is full")
					m.state = machinecore.StateFaulted
					m.lastResult = cpu.Result{Reason: cpu.StopFault, Err: err}
					_ = m.wipi.FinishServiceExecution(m.state, 0, err.Error())
					result := m.lastResult
					m.mu.Unlock()
					return result, false, err
				}
				continue
			}
			if m.clet != nil {
				if event.Kind == shared.EventInputRepeat {
					// A Clet is told about a key going down and coming up.
					continue
				}
				if callback, ok := m.clet.inputCallback(machinecore.InputEvent{
					Control: event.Control,
					Pressed: event.Kind != shared.EventInputRelease,
					At:      event.At,
				}); ok {
					callbacks = append(callbacks, callback)
				}
				continue
			}
			if m.raptor == nil || !m.raptor.Started {
				continue
			}
			input := machinecore.InputEvent{
				Control: event.Control,
				Pressed: event.Kind != shared.EventInputRelease,
				At:      event.At,
			}
			callback, ok := m.raptor.JavaInputCallback(input)
			if !ok {
				callback, ok = raptorrt.InputCallback(
					m.raptor.Clet.HandleEvent,
					input,
				)
			}
			if ok && event.Kind == shared.EventInputRepeat &&
				raptorCallbackAlreadyQueued(m.raptor.CallbackTasks, callbacks, callback) {
				// A repeat is delivered as another press. When the title has
				// not yet taken the previous one, a second copy tells it
				// nothing new; queued anyway, a held key outran a title that
				// handles one key callback a frame, kept the character moving
				// long after release, and grew the queue past what a state
				// save accepts.
				continue
			}
			if ok {
				callbacks = append(callbacks, callback)
			}
		case shared.EventTimer:
			address := uint32(event.Value)
			timer, active := m.wipi.Timers[address]
			if !active || m.wipi.TimerServices[address] != event.ServiceID {
				continue
			}
			// Raptor's MCTimer has only a callback word. Public WIPI also
			// clears the active field at +24 when the one-shot timer fires.
			if err := m.wipi.UnsetTimer(address, m.raptor == nil); err != nil {
				m.state = machinecore.StateFaulted
				m.lastResult = cpu.Result{Reason: cpu.StopFault, Err: err}
				_ = m.wipi.FinishServiceExecution(m.state, 0, err.Error())
				m.mu.Unlock()
				return cpu.Result{Reason: cpu.StopFault, Err: err}, false, err
			}
			if timer.Callback != 0 {
				callbacks = append(callbacks, wipirt.GuestCallback{
					Procedure: timer.Callback,
					Args:      [4]uint32{address, timer.Parameter},
				})
			}
		case shared.EventAudioComplete:
			handled := false
			for handle, serviceID := range m.wipi.MediaServices {
				if serviceID != event.ServiceID {
					continue
				}
				handled = true
				if clip := m.wipi.MediaClips[handle]; clip != nil {
					clip.State = 0
					clip.Repeat = false
					// LGT Raptor's provider reports a distinct end-of-media
					// status. A title reads it to decide that the clip is
					// finished and that its handle may be freed, which is what
					// lets it build the next one; the shared WIPI value says
					// "stopped" instead and leaves the handle owned forever
					// (issue #49). The title frees the clip itself through
					// MC_sndFree, so the clip table stays bounded without the
					// adapter releasing it here (issue #36).
					code := uint32(guest.WIPIMediaEnd)
					if m.raptor != nil {
						code = wipirt.RaptorClipEndCode
					}
					m.wipi.EnqueueCallback(clip.Callback, handle, code)
				}
				break
			}
			if !handled && m.raptor != nil {
				callback, javaHandled := m.raptor.JavaMediaCompletionCallback(
					event.ServiceID,
				)
				if javaHandled && callback.Procedure != 0 {
					callbacks = append(callbacks, callback)
				}
			}
		case shared.EventSerialComplete:
			if event.Name == "read" {
				m.wipi.DeliverSerialRead(event.ServiceID)
			}
		case shared.EventNetworkReady:
			// Async socket data arrived: wake a guest that armed a read
			// callback and is waiting for a server reply (the connect reply
			// path fires its own callback directly at connect time).
			if event.Name == "read" {
				m.wipi.DeliverSocketRead(event.ServiceID)
			}
		}
	}
	callbacks = append(callbacks, m.wipi.PendingCallbacks...)
	m.wipi.PendingCallbacks = nil
	if m.raptor != nil && len(callbacks) != 0 {
		for _, callback := range callbacks {
			m.raptor.CallbackTasks = append(
				m.raptor.CallbackTasks,
				&raptorrt.CallbackTask{Callback: callback},
			)
		}
		callbacks = nil
	}
	m.mu.Unlock()

	var callbackResult cpu.Result
	var callbackErr error
	var remaining []wipirt.GuestCallback
	for i, callback := range callbacks {
		if err := ctx.Err(); err != nil {
			callbackErr = err
			callbackResult.Reason, callbackResult.Err = cpu.StopRequested, err
			remaining = callbacks[i:]
			break
		}
		// Stop can arrive between callbacks, before the next Run resets its
		// backend stop flag. Leave that callback and the rest of the batch queued.
		m.mu.Lock()
		interrupted := m.execution.target != machinecore.StateEmpty
		m.mu.Unlock()
		if interrupted {
			callbackErr = cpu.ErrStopped
			callbackResult.Reason, callbackResult.Err = cpu.StopRequested, callbackErr
			remaining = callbacks[i:]
			break
		}
		result, _, err := m.invokeWIPICallback(ctx, callback)
		callbackResult.Instructions += result.Instructions
		callbackResult.PC = result.PC
		callbackResult.Reason = result.Reason
		callbackResult.Err = result.Err
		callbackErr = err
		if callbackErr != nil {
			// Never replay a partially executed callback. A CPU interrupted
			// before its first instruction has made no guest changes.
			if result.Instructions != 0 {
				i++
			}
			remaining = callbacks[i:]
			break
		}
		if result.Reason == cpu.StopExited {
			break
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if callbackErr != nil {
		m.lastResult = callbackResult
		if callbackResult.Reason == cpu.StopRequested && (errors.Is(callbackErr, cpu.ErrStopped) ||
			errors.Is(callbackErr, context.Canceled) ||
			errors.Is(callbackErr, context.DeadlineExceeded)) {
			// The interrupted CPU context has been restored. Report cancellation
			// to this caller without poisoning subsequent saves of the paused guest.
			m.lastResult.Err = nil
			if len(remaining) > 0 {
				m.wipi.PendingCallbacks = append(remaining, m.wipi.PendingCallbacks...)
			}
			m.state = machinecore.StatePaused
		} else {
			m.state = machinecore.StateFaulted
		}
		if serviceErr := m.wipi.FinishServiceExecution(
			m.state,
			callbackResult.Instructions,
			callbackErr.Error(),
		); serviceErr != nil && m.state != machinecore.StateFaulted {
			m.state = machinecore.StateFaulted
			return callbackResult, false, serviceErr
		}
		return callbackResult, false, callbackErr
	}
	if callbackResult.Reason == cpu.StopExited {
		m.lastResult = callbackResult
		m.state = machinecore.StateStopped
		if err := m.wipi.FinishServiceExecution(
			m.state,
			callbackResult.Instructions,
			"",
		); err != nil {
			m.state = machinecore.StateFaulted
			return callbackResult, false, err
		}
		return callbackResult, true, nil
	}
	if m.closed {
		m.state = machinecore.StateStopped
		_ = m.wipi.FinishServiceExecution(
			m.state,
			callbackResult.Instructions,
			"",
		)
		return callbackResult, true, cpu.ErrClosed
	}
	if m.state == machinecore.StateRunning {
		m.state = previousState
	}
	if err := m.wipi.FinishServiceExecution(
		m.state,
		callbackResult.Instructions,
		"",
	); err != nil {
		m.state = machinecore.StateFaulted
		return callbackResult, false, err
	}
	return callbackResult, m.execution.target != machinecore.StateEmpty || m.state == machinecore.StateStopped, nil
}

func (m *Machine) invokeWIPICallback(
	ctx context.Context,
	callback wipirt.GuestCallback,
) (result cpu.Result, returnValue uint32, returnedErr error) {
	// The callback returns to the address space it interrupted, so the return
	// uses the reusable execution context. The portable one retires the TLB and
	// every translated block, which a title pays on every callback it runs.
	savedContext, err := cpu.SaveScopedContext(m.cpu, cpu.ScopedContext{})
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
	}
	defer func() {
		// A fault ends execution instead of returning to the interrupted code.
		// Keep its registers and stack pointer for the crash snapshot.
		if returnedErr != nil && result.Reason == cpu.StopFault {
			return
		}
		if restoreErr := savedContext.Restore(m.cpu); restoreErr != nil {
			// A failed restore takes precedence over the interruption: continuing
			// would run with the callback's registers in the caller's context.
			returnedErr = fmt.Errorf("restore WIPI callback CPU context: %w", restoreErr)
			result.Reason, result.Err = cpu.StopFault, returnedErr
			returnValue = 0
		}
	}()

	for register := cpu.RegisterR0; register <= cpu.RegisterR3; register++ {
		if err := m.cpu.WriteRegister(register, callback.Args[register]); err != nil {
			return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
		}
	}
	if err := m.cpu.WriteRegister(cpu.RegisterLR, guest.ReturnSentinel|1); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
	}
	if err := m.cpu.WriteRegister(cpu.RegisterPC, callback.Procedure&^1); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
	}
	cpsr, err := m.cpu.ReadRegister(cpu.RegisterCPSR)
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
	}
	mode := cpu.ModeARM
	if callback.Procedure&1 != 0 {
		cpsr |= cpu.StatusThumb
		mode = cpu.ModeThumb
	} else {
		cpsr &^= cpu.StatusThumb
	}
	if err := m.cpu.WriteRegister(cpu.RegisterCPSR, cpsr); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
	}
	instructionLimit := wipirt.CallbackInstructionLimit
	if m.raptor != nil || m.clet != nil {
		instructionLimit = raptorCallbackInstructionLimit
	}
	result = m.runWIPISlice(
		ctx,
		callback.Procedure&^1,
		mode,
		instructionLimit,
		false,
	)
	if result.Err != nil {
		if m.raptor != nil {
			registers := make([]uint32, cpu.RegisterR12+1)
			for register := range registers {
				registers[register], _ = m.cpu.ReadRegister(uint32(register))
			}
			sp, _ := m.cpu.ReadRegister(cpu.RegisterSP)
			lr, _ := m.cpu.ReadRegister(cpu.RegisterLR)
			status, _ := m.cpu.ReadRegister(cpu.RegisterCPSR)
			stack := make([]uint32, 16)
			data := make([]byte, len(stack)*4)
			if readErr := m.cpu.ReadMemory(sp, data); readErr == nil {
				for index := range stack {
					stack[index] = binary.LittleEndian.Uint32(data[index*4:])
				}
			} else {
				stack = nil
			}
			result.Err = fmt.Errorf(
				"%w (r0-r12=%08x sp=%08x lr=%08x cpsr=%08x stack=%08x)",
				result.Err,
				registers,
				sp,
				lr,
				status,
				stack,
			)
		}
		return result, 0, result.Err
	}
	if result.Reason == cpu.StopExited {
		return result, 0, nil
	}
	if result.Reason != cpu.StopBreakpoint || result.PC < 2 ||
		result.PC-2 != guest.ReturnSentinel {
		err := fmt.Errorf(
			"WIPI callback 0x%08x did not return within %d instructions (stop %d at 0x%08x)",
			callback.Procedure,
			instructionLimit,
			result.Reason,
			result.PC,
		)
		result.Reason = cpu.StopFault
		result.Err = err
		return result, 0, err
	}
	returnValue, err = m.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		result.Reason = cpu.StopFault
		result.Err = err
		return result, 0, err
	}
	return result, returnValue, nil
}

// deliverRaptorJavaThrow ends the current guest invocation when it faults
// while executing the aftermath of a Java exception ARAM could not deliver.
//
// A Raptor Clet raises Java's implicit runtime checks by calling a helper in
// module 100 that never returns (see raptor.recordRaptorJavaThrow). ARAM has no
// way to reach the AOT catch handler, so the guest resumes at the instruction
// after the throw - which is the operation the check had just rejected. Reading
// a field out of a null reference survives, because address 0 reads as zero,
// but dispatching a virtual call through it branches to address 0 and faults
// the machine on a fetch that explains nothing.
//
// From here on that fault is attributed to the exception instead. The
// invocation returns at the sentinel, exactly as if the callback, Java task or
// host-invoked method had returned, which is what a handset's dispatcher does
// with a task that lets an exception escape - and the exception itself is
// already recorded under RAPTOR.Java.throw.<class>, so a report names what
// ARAM could not deliver instead of an address-zero branch (issue #164).
func (m *Machine) deliverRaptorJavaThrow(instructions uint64) (cpu.Result, bool) {
	if m.raptor == nil {
		return cpu.Result{}, false
	}
	if _, undelivered := m.raptor.TakeUndeliveredJavaThrow(); !undelivered {
		return cpu.Result{}, false
	}
	if err := m.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
		return cpu.Result{}, false
	}
	return cpu.Result{
		Reason:       cpu.StopBreakpoint,
		Instructions: instructions,
		PC:           guest.ReturnSentinel + 2,
	}, true
}
