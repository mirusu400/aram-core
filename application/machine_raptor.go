package application

import (
	"context"
	"encoding/binary"
	"fmt"
	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	"github.com/mirusu400/aram-core/application/internal/quirkdb"
	raptorrt "github.com/mirusu400/aram-core/application/internal/raptor"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"

	"github.com/mirusu400/aram-core/application/internal/guest"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
)

func (m *Machine) runRaptorStart(ctx context.Context) error {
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
		return fmt.Errorf("execute Raptor application from %s: %w", state, ErrInvalidState)
	}
	runtime := m.raptor
	m.state = machinecore.StateRunning
	if err := m.wipi.BeginServiceExecution(); err != nil {
		m.state = machinecore.StateFaulted
		m.mu.Unlock()
		return err
	}
	m.execution.initializing = true
	m.mu.Unlock()

	var (
		result cpu.Result
		err    error
	)
	if !runtime.ModuleInitialized {
		result, _, err = m.invokeWIPICallback(ctx, wipirt.GuestCallback{
			Procedure: runtime.Pkg.Image.Entry | 1,
			Args: [4]uint32{
				raptorrt.KernelBase,
				raptorrt.DletBase,
				raptorrt.WIPICBase,
			},
		})
		if err == nil {
			runtime.ModuleInitialized = true
			var dataBase [4]byte
			if readErr := m.cpu.ReadMemory(
				raptorrt.KernelBase+raptorrt.DependencyDataSlot,
				dataBase[:],
			); readErr != nil {
				err = readErr
			} else if got := binary.LittleEndian.Uint32(dataBase[:]); got != runtime.Clet.Table {
				err = fmt.Errorf(
					"Raptor initializer installed data base 0x%08x, want 0x%08x",
					got,
					runtime.Clet.Table,
				)
			}
		}
	}
	if err == nil && !runtime.Started {
		procedure := runtime.Clet.Start
		if procedure == 0 {
			procedure = runtime.Clet.Initialize
		}
		result, _, err = m.invokeWIPICallback(ctx, wipirt.GuestCallback{
			Procedure: procedure,
		})
		if err == nil {
			err = m.startRaptorJava(ctx)
		}
		if err == nil {
			runtime.Started = true
		}
	}
	if err == nil && runtime.Started && result.Instructions == 0 {
		result = cpu.Result{
			Reason: cpu.StopBreakpoint,
			PC:     guest.ReturnSentinel,
		}
	}
	return m.finishRaptorCall(result, err, result.Instructions)
}

func (m *Machine) startRaptor(ctx context.Context) error {
	m.mu.Lock()
	started := m.raptor != nil && m.raptor.Started
	m.mu.Unlock()
	if started {
		return m.stepRaptorFrame(ctx)
	}
	if err := m.runRaptorStart(ctx); err != nil {
		return err
	}
	// Raptor Clets commonly return from startClet after arming a timer. Advance
	// that event loop to the first visibly changed frame so the product Start
	// command reaches an actual application screen instead of the callback
	// return sentinel.
	for range raptorrt.StartupFrameLimit {
		if err := m.stepRaptorFrame(ctx); err != nil {
			return err
		}
		if m.raptorFrameVisible() {
			return nil
		}
		m.mu.Lock()
		stopped := m.state == machinecore.StateStopped || m.execution.target != machinecore.StateEmpty
		m.mu.Unlock()
		if stopped {
			return nil
		}
	}
	return nil
}

// UncaughtGuestExceptions reports how many guest Java exceptions escaped an
// event callback without ending the session, and the fault text of the last
// one. It has the same shape as the SKVM machine's report, so a harness that
// stops on the old fault still sees it.
func (m *Machine) UncaughtGuestExceptions() (uint64, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.raptor == nil {
		return 0, ""
	}
	return m.raptor.UncaughtJavaExceptions()
}

func (m *Machine) raptorFrameVisible() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for offset := 0; offset+3 < len(m.frame.Pix); offset += 4 {
		if m.frame.Pix[offset] != 0 ||
			m.frame.Pix[offset+1] != 0 ||
			m.frame.Pix[offset+2] != 0 {
			return true
		}
	}
	return false
}

func (m *Machine) stepRaptorFrame(ctx context.Context) error {
	m.mu.Lock()
	started := m.raptor != nil && m.raptor.Started
	hasCallbackTask := started && len(m.raptor.CallbackTasks) != 0
	m.mu.Unlock()
	if !started {
		if err := m.runRaptorStart(ctx); err != nil {
			return err
		}
	}
	m.mu.Lock()
	if m.execution.target != machinecore.StateEmpty {
		m.mu.Unlock()
		return nil
	}
	if m.raptor != nil {
		if err := m.raptor.ServiceAuthCompletion(); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	m.mu.Unlock()
	if hasCallbackTask {
		// A callback that spans frames still advances guest time by one video
		// quantum per frame: titles that implement a fixed delay as a busy
		// wait on MC_knlCurrentTime (제노니아1's data-loading screen spins
		// until the clock reaches a deadline) would otherwise deadlock,
		// because a frozen clock never reaches the deadline. The pump also
		// drains ready service events every frame, so timers that come due
		// during the callback fire and queue behind the in-progress task in
		// order rather than piling up unboundedly (issue #36).
		if _, stopped, err := m.pumpWIPICallbacks(
			ctx,
			guest.WIPIFrameDuration,
		); err != nil || stopped {
			return err
		}
		return m.stepRaptorCallbackTask(ctx, 0)
	}
	callbackResult, stopped, err := m.pumpWIPICallbacks(ctx, guest.WIPIFrameDuration)
	if err != nil || stopped {
		return err
	}
	m.mu.Lock()
	hasCallbackTask = len(m.raptor.CallbackTasks) != 0
	m.mu.Unlock()
	if hasCallbackTask {
		return m.stepRaptorCallbackTask(ctx, callbackResult.Instructions)
	}
	if m.raptor.Java != nil {
		m.raptor.Java.Host.TickMS = m.raptor.Public.TickMS
	}
	javaResult, ranJava, javaErr := m.stepRaptorJavaTask(ctx)
	if javaErr != nil {
		return m.finishRaptorCall(javaResult, javaErr, javaResult.Instructions)
	}
	if ranJava {
		m.mu.Lock()
		m.lastResult = javaResult
		m.state = machinecore.StatePaused
		m.mu.Unlock()
	}
	if m.raptor.Clet.Paint == 0 {
		// A Java title has no Clet paint entry; its card is repainted here
		// instead, once per frame, for the repaints it has asked for.
		if _, err := m.raptor.RepaintDirtyJavaCard(ctx); err != nil {
			return err
		}
		return nil
	}
	m.mu.Lock()
	runtime := m.raptor
	bounds := m.frame.Bounds()
	runtime.CallbackTasks = append(runtime.CallbackTasks, &raptorrt.CallbackTask{
		Callback: wipirt.GuestCallback{
			Procedure: runtime.Clet.Paint,
			Args: [4]uint32{
				0,
				0,
				uint32(bounds.Dx()),
				uint32(bounds.Dy()),
			},
		},
	})
	m.mu.Unlock()
	return m.stepRaptorCallbackTask(ctx, callbackResult.Instructions)
}

// maxRaptorCallbacksPerFrame bounds how many queued callbacks one frame runs,
// so a title whose callbacks queue each other cannot hold the frame open even
// while each one costs almost nothing.
const maxRaptorCallbacksPerFrame = 64

// stepRaptorCallbackTask runs the queued callbacks a frame can afford.
//
// A handset runs a callback to completion and takes the next one; only work
// that actually takes time is spread over frames. Running exactly one callback
// per frame instead starved a title whose timer callbacks arrive faster than a
// frame: 화이트데이 arms its splash timers in a loop, and each frame retired
// one 25-instruction callback out of a queue that grew all the while, so the
// Clet's paint - which is only queued when the queue is empty - never ran
// again and the title froze on the rating screen (issue #150).
//
// A callback that spends the frame's whole budget, or presents, still ends the
// frame: Raptor Clets legitimately spend more than one handset video quantum
// in a paint or event callback while loading and decoding resources, and the
// guest CPU context is preserved at that yield so the callback resumes on the
// next frame rather than being faulted at an arbitrary instruction cap.
func (m *Machine) stepRaptorCallbackTask(
	ctx context.Context,
	precedingInstructions uint64,
) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return cpu.ErrClosed
	}
	if m.raptor == nil || len(m.raptor.CallbackTasks) == 0 {
		m.mu.Unlock()
		return nil
	}
	if m.state != machinecore.StatePaused && m.state != machinecore.StateReady {
		state := m.state
		m.mu.Unlock()
		return fmt.Errorf("resume Raptor callback from %s: %w", state, ErrInvalidState)
	}
	budget := max(m.frameRunBudget, uint64(1))
	if m.raptorFrameRunBudget != 0 {
		budget = m.raptorFrameRunBudget
	}
	presentations := m.wipi.Stats.PresentCount
	callbackLimit := maxRaptorCallbacksPerFrame
	if raptorQueueHasInputCallback(m.raptor.CallbackTasks, m.raptor.Clet.HandleEvent) {
		callbackLimit = 1
	}
	m.state = machinecore.StateRunning
	if err := m.wipi.BeginServiceExecution(); err != nil {
		m.state = machinecore.StateFaulted
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()

	var (
		result           cpu.Result
		callErr          error
		spent            uint64
		safepointYielded bool
	)
	for range callbackLimit {
		m.mu.Lock()
		if m.execution.target != machinecore.StateEmpty || m.raptor == nil || len(m.raptor.CallbackTasks) == 0 {
			m.mu.Unlock()
			break
		}
		taskIndex := raptorRunnableCallbackTaskIndex(
			m.raptor.CallbackTasks,
			m.raptor.Clet.HandleEvent,
		)
		task := m.raptor.CallbackTasks[taskIndex]
		if taskIndex != 0 && !task.HasContext() {
			task.Stack = raptorrt.CallbackPreemptionStack
		}
		m.mu.Unlock()

		slice := budget - spent
		if spent >= budget {
			slice = 1
		}
		var completed bool
		var yielded bool
		result, completed, yielded, callErr = m.runRaptorCallbackTask(ctx, task, slice)
		if yielded {
			safepointYielded = true
		}
		spent += result.Instructions
		if completed {
			m.mu.Lock()
			m.raptor.CallbackTasks = removeRaptorCallbackTask(
				m.raptor.CallbackTasks,
				task,
			)
			m.mu.Unlock()
		}
		if callErr != nil || !completed || result.Reason == cpu.StopExited {
			break
		}
		if m.raptor.Clet.Paint == 0 && m.raptor.IsJavaInputCallback(task.Callback) {
			// A Java card's repaint() queues a paint behind the key event
			// that asked for it, and on a handset the next key arrives after
			// that paint has run. Several held keys can deliver their events
			// in the same frame here, so service that paint before the next
			// callback. Without this the paint only ran in a frame with no
			// callbacks at all. 월드장기체스's menu switches to its message
			// box state on one key and opens the box over the paints after
			// it. A second key in the same frame reached the box's handler
			// before the box had been painted once (issue #575). The present
			// this paint records ends the frame below.
			if _, err := m.raptor.RepaintDirtyJavaCard(ctx); err != nil {
				callErr = err
				break
			}
		}
		if spent >= budget {
			break
		}
		m.mu.Lock()
		presented := m.wipi.Stats.PresentCount != presentations
		m.mu.Unlock()
		if presented {
			break
		}
	}
	serviceInstructions := spent
	result.Instructions = spent + precedingInstructions
	finishErr := m.finishRaptorCall(result, callErr, serviceInstructions)
	if finishErr != nil || !safepointYielded {
		return finishErr
	}
	return m.stepRaptorJavaAfterSafepoint(ctx)
}

// raptorRunnableCallbackTaskIndex lets an input edge run between slices of a
// callback that has already yielded. Some Clets implement their whole game
// loop inside one callback and return only on exit; keeping strict FIFO behind
// that suspended task makes every key event unreachable. A callback that has
// not yielded still keeps handset run-to-completion ordering.
func raptorRunnableCallbackTaskIndex(
	tasks []*raptorrt.CallbackTask,
	handleEvent uint32,
) int {
	if len(tasks) == 0 || tasks[0] == nil || !tasks[0].HasContext() {
		return 0
	}
	if raptorrt.IsInputCallback(tasks[0].Callback, handleEvent) {
		return 0
	}
	for index := 1; index < len(tasks); index++ {
		task := tasks[index]
		if task != nil && raptorrt.IsInputCallback(task.Callback, handleEvent) {
			return index
		}
	}
	return 0
}

func removeRaptorCallbackTask(
	tasks []*raptorrt.CallbackTask,
	target *raptorrt.CallbackTask,
) []*raptorrt.CallbackTask {
	for index, task := range tasks {
		if task != target {
			continue
		}
		copy(tasks[index:], tasks[index+1:])
		tasks[len(tasks)-1] = nil
		tasks = tasks[:len(tasks)-1]
		if len(tasks) == 0 {
			return nil
		}
		return tasks
	}
	return tasks
}

// raptorCallbackAlreadyQueued reports whether an identical callback is
// waiting and has not started running.
func raptorCallbackAlreadyQueued(
	tasks []*raptorrt.CallbackTask,
	pending []wipirt.GuestCallback,
	callback wipirt.GuestCallback,
) bool {
	for _, queued := range pending {
		if queued == callback {
			return true
		}
	}
	for _, task := range tasks {
		if task != nil && !task.HasContext() && task.Callback == callback {
			return true
		}
	}
	return false
}

func raptorQueueHasInputCallback(
	tasks []*raptorrt.CallbackTask,
	procedure uint32,
) bool {
	for _, task := range tasks {
		if task != nil && raptorrt.IsInputCallback(task.Callback, procedure) {
			return true
		}
	}
	return false
}

func (m *Machine) runRaptorCallbackTask(
	ctx context.Context,
	task *raptorrt.CallbackTask,
	budget uint64,
) (result cpu.Result, completed bool, safepointYielded bool, returnedErr error) {
	outer, err := cpu.SaveScopedContext(m.cpu, cpu.ScopedContext{})
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
	}
	defer func() {
		if returnedErr != nil && result.Reason == cpu.StopFault {
			return // Preserve the failed callback's CPU state for crash reports.
		}
		if restoreErr := outer.Restore(m.cpu); restoreErr != nil {
			result = cpu.Result{Reason: cpu.StopFault, Err: restoreErr}
			completed = false
			returnedErr = restoreErr
		}
	}()

	if !task.HasContext() {
		if task.Stack != 0 {
			if err := m.cpu.WriteRegister(cpu.RegisterSP, task.Stack); err != nil {
				return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
			}
		}
		for register := cpu.RegisterR0; register <= cpu.RegisterR3; register++ {
			if err := m.cpu.WriteRegister(register, task.Callback.Args[register]); err != nil {
				return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
			}
		}
		if err := m.cpu.WriteRegister(cpu.RegisterLR, guest.ReturnSentinel|1); err != nil {
			return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
		}
		if err := m.cpu.WriteRegister(
			cpu.RegisterPC,
			task.Callback.Procedure&^1,
		); err != nil {
			return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
		}
		status, err := m.cpu.ReadRegister(cpu.RegisterCPSR)
		if err != nil {
			return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
		}
		if task.Callback.Procedure&1 != 0 {
			status |= cpu.StatusThumb
		} else {
			status &^= cpu.StatusThumb
		}
		if err := m.cpu.WriteRegister(cpu.RegisterCPSR, status); err != nil {
			return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
		}
	} else if err := task.RestoreContext(m.cpu); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
	}

	pc, err := m.cpu.ReadRegister(cpu.RegisterPC)
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
	}
	status, err := m.cpu.ReadRegister(cpu.RegisterCPSR)
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, false, false, err
	}
	mode := cpu.ModeARM
	if status&cpu.StatusThumb != 0 {
		mode = cpu.ModeThumb
	}
	m.raptor.SetCallbackTaskActive(true)
	result = m.runWIPISlice(ctx, pc, mode, max(budget, uint64(1)), true)
	m.raptor.SetCallbackTaskActive(false)
	safepointYielded = m.raptor.TakeJavaSafepointYield()
	m.resumeRaptorInvalidDraw(&result)
	// An interruption, like a budget yield, must save the callback registers
	// before the deferred restore returns control to the enclosing guest.
	interrupted := interruptedSlice(result.Reason, result.Err)
	if result.Err != nil && !interrupted {
		fault := fmt.Sprintf("execute Raptor Clet at 0x%08x: %v", result.PC, result.Err)
		if m.raptor.AbsorbUncaughtJavaException(task.Callback, result.Err, fault) {
			// The key event is over, as if keyNotify had returned. The
			// deferred restore puts back the context this callback
			// interrupted, and the caller retires the task.
			result.Reason = cpu.StopBreakpoint
			result.Err = nil
			return result, true, safepointYielded, nil
		}
		return result, false, safepointYielded, result.Err
	}
	if result.Reason == cpu.StopExited {
		return result, true, safepointYielded, nil
	}
	if result.Reason == cpu.StopBreakpoint && result.PC >= 2 &&
		result.PC-2 == guest.ReturnSentinel {
		return result, true, safepointYielded, nil
	}
	if result.Reason != cpu.StopBudget && !interrupted {
		err := fmt.Errorf(
			"Raptor callback 0x%08x stopped before returning (stop %d at 0x%08x)",
			task.Callback.Procedure,
			result.Reason,
			result.PC,
		)
		result.Reason = cpu.StopFault
		result.Err = err
		return result, false, safepointYielded, err
	}
	err = task.SaveContext(m.cpu)
	if err != nil {
		result.Reason = cpu.StopFault
		result.Err = err
		return result, false, safepointYielded, err
	}
	return result, false, safepointYielded, result.Err
}

// resumeRaptorInvalidDraw treats a verified title's absent sprite entry as a
// no-op. Its draw dispatcher calls through a zero virtual function pointer;
// the precise interpreter and native tier both fault at PC zero. The package
// identity, callsite, zero method, and observed invalid receiver must all agree
// before the callback resumes after that call in Thumb mode.
func (m *Machine) resumeRaptorInvalidDraw(result *cpu.Result) {
	if result.Err == nil || result.PC != 0 || m.raptor == nil {
		return
	}
	lr, err := m.cpu.ReadRegister(cpu.RegisterLR)
	if err != nil {
		return
	}
	methodRegister, objectRegister, expectedObject, ok :=
		quirkdb.LookupRaptorInvalidDrawCall(
			m.source.SHA256,
			m.raptor.Pkg.Descriptor.AID,
			m.raptor.Pkg.Descriptor.MainClass,
			lr,
		)
	if !ok {
		return
	}
	method, err := m.cpu.ReadRegister(methodRegister)
	if err != nil || method != 0 {
		return
	}
	object, err := m.cpu.ReadRegister(objectRegister)
	if err != nil || object != expectedObject {
		return
	}
	status, err := m.cpu.ReadRegister(cpu.RegisterCPSR)
	if err != nil || m.cpu.WriteRegister(cpu.RegisterR0, 0) != nil ||
		m.cpu.WriteRegister(cpu.RegisterPC, lr&^1) != nil ||
		m.cpu.WriteRegister(cpu.RegisterCPSR, status|cpu.StatusThumb) != nil {
		return
	}
	result.Reason = cpu.StopBudget
	result.PC = lr &^ 1
	result.Err = nil
}

// stepRaptorJavaAfterSafepoint lets one runnable Java task execute after a
// resumable callback voluntarily yielded at an AOT loop safepoint. The callback
// CPU context has already been saved by runRaptorCallbackTask, so this cannot
// overwrite the suspended callback; the next frame restores it and re-checks
// the condition it was polling.
func (m *Machine) stepRaptorJavaAfterSafepoint(ctx context.Context) error {
	m.mu.Lock()
	runtime := m.raptor
	if m.execution.target != machinecore.StateEmpty || runtime == nil || runtime.Java == nil {
		m.mu.Unlock()
		return nil
	}
	if runtime.Java.Host != nil {
		runtime.Java.Host.TickMS = runtime.Public.TickMS
	}
	m.mu.Unlock()

	result, ranJava, err := m.stepRaptorJavaTask(ctx)
	if err != nil {
		return m.finishRaptorCall(result, err, result.Instructions)
	}
	if !ranJava {
		return nil
	}
	m.mu.Lock()
	m.lastResult = result
	m.state = machinecore.StatePaused
	m.mu.Unlock()
	return nil
}

func (m *Machine) finishRaptorCall(
	result cpu.Result,
	err error,
	serviceInstructions uint64,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	initializing := m.execution.initializing
	m.execution.initializing = false
	m.lastResult = result
	switch {
	case result.Reason == cpu.StopRequested && m.requestedStopLocked(err):
		m.state = machinecore.StateStopped
	case !initializing && interruptedSlice(result.Reason, err):
		m.state = machinecore.StatePaused
	case err != nil:
		m.state = machinecore.StateFaulted
	case result.Reason == cpu.StopExited:
		m.state = machinecore.StateStopped
	default:
		m.state = machinecore.StatePaused
	}
	fault := ""
	if err != nil {
		fault = err.Error()
	}
	if serviceErr := m.wipi.FinishServiceExecution(
		m.state,
		serviceInstructions,
		fault,
	); serviceErr != nil {
		m.state = machinecore.StateFaulted
		return serviceErr
	}
	if err != nil {
		return fmt.Errorf("execute Raptor Clet at 0x%08x: %w", result.PC, err)
	}
	return nil
}

func (m *Machine) stepRaptorJavaTask(ctx context.Context) (result cpu.Result, ranJava bool, returnedErr error) {
	runtime := m.raptor
	if runtime == nil || runtime.Java == nil {
		return cpu.Result{}, false, nil
	}
	task := runtime.NextRunnableJavaTask()
	if task == nil {
		return cpu.Result{}, false, nil
	}
	m.applyRaptorThreadRunPatch(task)
	runtime.SetActiveJavaTask(task)
	defer runtime.SetActiveJavaTask(nil)
	outer, err := cpu.SaveScopedContext(m.cpu, cpu.ScopedContext{})
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, true, err
	}
	defer func() {
		if returnedErr != nil && result.Reason == cpu.StopFault {
			return // Preserve the failed thread's CPU state for crash reports.
		}
		if restoreErr := outer.Restore(m.cpu); restoreErr != nil {
			result = cpu.Result{Reason: cpu.StopFault, Err: restoreErr}
			returnedErr = restoreErr
		}
	}()
	if !task.HasContext() {
		stack := task.Stack
		if stack == 0 {
			stack = raptorrt.RaptorJavaTaskStack(0)
		}
		for register := cpu.RegisterR0; register <= cpu.RegisterR12; register++ {
			if err := m.cpu.WriteRegister(register, 0); err != nil {
				return cpu.Result{Reason: cpu.StopFault, Err: err}, true, err
			}
		}
		for register, value := range map[uint32]uint32{
			cpu.RegisterR0:   task.Target,
			cpu.RegisterSP:   stack,
			cpu.RegisterLR:   guest.ReturnSentinel | 1,
			cpu.RegisterPC:   task.Procedure &^ 1,
			cpu.RegisterCPSR: ktfrt.ModeStatus(task.Procedure),
		} {
			if err := m.cpu.WriteRegister(register, value); err != nil {
				return cpu.Result{Reason: cpu.StopFault, Err: err}, true, err
			}
		}
	} else if err := task.RestoreContext(m.cpu); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, true, err
	}
	pc, err := m.cpu.ReadRegister(cpu.RegisterPC)
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, true, err
	}
	status, err := m.cpu.ReadRegister(cpu.RegisterCPSR)
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, true, err
	}
	mode := cpu.ModeARM
	if status&cpu.StatusThumb != 0 {
		mode = cpu.ModeThumb
	}
	result = m.runWIPISlice(
		ctx,
		pc,
		mode,
		raptorrt.JavaTaskInstructionBudget,
		true,
	)
	if result.Err != nil && !interruptedSlice(result.Reason, result.Err) {
		registers := make([]uint32, cpu.RegisterR12+1)
		for register := range registers {
			registers[register], _ = m.cpu.ReadRegister(uint32(register))
		}
		sp, _ := m.cpu.ReadRegister(cpu.RegisterSP)
		lr, _ := m.cpu.ReadRegister(cpu.RegisterLR)
		result.Err = fmt.Errorf(
			"%w (r0-r12=%08x sp=%08x lr=%08x)",
			result.Err,
			registers,
			sp,
			lr,
		)
		return result, true, result.Err
	}
	if result.Reason == cpu.StopBreakpoint && result.PC >= 2 &&
		result.PC-2 == guest.ReturnSentinel {
		task.Done = true
		return result, true, nil
	}
	err = task.SaveContext(m.cpu)
	if err != nil {
		result.Reason = cpu.StopFault
		result.Err = err
		return result, true, err
	}
	return result, true, result.Err
}

func (m *Machine) startRaptorJava(ctx context.Context) error {
	runtime := m.raptor
	java := runtime.Java
	if java == nil || !java.LaunchRequested || java.MainInstance != 0 {
		return nil
	}
	class := java.ClassByName[java.MainClass]
	if class == nil {
		recovered, err := runtime.RecoverUnregisteredMainClass(java, java.MainClass)
		if err != nil {
			return fmt.Errorf(
				"recover Raptor Java main class %q: %w", java.MainClass, err)
		}
		class = recovered
	}
	if class == nil {
		return fmt.Errorf("Raptor Java main class %q was not registered", java.MainClass)
	}
	// An obfuscated or launcher-wrapped title can name a helper as the main class
	// while the real Jlet subclass carries an obfuscated name; run the lifecycle
	// on the class that actually declares startApp when the named one does not.
	construct := func(cls *raptorrt.JavaClass) (uint32, error) {
		instance, err := runtime.NewRaptorJavaMainObject(cls.Holder)
		if err != nil {
			return 0, fmt.Errorf("allocate Raptor Java main class %q: %w", cls.Name, err)
		}
		constructor, ok := raptorrt.DeclaredMethod(cls, "<init>", "()V")
		if !ok || constructor.Body == 0 {
			return 0, fmt.Errorf("Raptor Java main class %q has no default constructor", cls.Name)
		}
		result, _, err := m.invokeWIPICallback(ctx, wipirt.GuestCallback{
			Procedure: constructor.Body,
			Args:      [4]uint32{instance},
		})
		if err != nil {
			return 0, fmt.Errorf(
				"construct Raptor Java main class %q at PC 0x%08x after %d instructions: %w",
				cls.Name, result.PC, result.Instructions, err,
			)
		}
		return instance, nil
	}
	class = runtime.ResolveRaptorJletMainClass(class)
	instance, err := construct(class)
	if err != nil {
		return err
	}
	// Constructing a launcher/helper class can register the obfuscated Jlet
	// subclass only during its <init>; re-resolve and construct the real Jlet
	// (배틀몬스터: "Game".<init> links class "a", which extends Jlet with startApp).
	if resolved := runtime.ResolveRaptorJletMainClass(class); resolved != class {
		class = resolved
		instance, err = construct(class)
		if err != nil {
			return err
		}
	}
	values := []string{class.Name, "", "true", "true"}
	strings := make([]uint32, len(values))
	for index, value := range values {
		strings[index], err = runtime.NewRaptorJavaString(value)
		if err != nil {
			return err
		}
	}
	arguments, err := runtime.NewRaptorJavaReferenceArray(strings)
	if err != nil {
		return err
	}
	start, ok := runtime.RaptorJletStartApp(class)
	if !ok || start.Body == 0 {
		return fmt.Errorf("Raptor Java main class %q has no startApp(String[])", class.Name)
	}
	result, _, err := m.invokeWIPICallback(ctx, wipirt.GuestCallback{
		Procedure: start.Body,
		Args:      [4]uint32{instance, arguments},
	})
	if err != nil {
		return fmt.Errorf(
			"start Raptor Java main class %q at PC 0x%08x after %d instructions: %w",
			class.Name,
			result.PC,
			result.Instructions,
			err,
		)
	}
	return runtime.SyncRaptorJavaVTables(java)
}
