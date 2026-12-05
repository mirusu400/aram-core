package ktf

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
	shared "github.com/mirusu400/aram-core/runtime"
)

func (r *Runtime) call(
	ctx context.Context,
	procedure uint32,
	args []uint32,
	instructionLimit uint64,
) (result cpu.Result, returnValue uint32, returnedErr error) {
	if !r.Mapped {
		return cpu.Result{}, 0, errors.New("KTF runtime memory is not mapped")
	}
	if procedure == 0 {
		return cpu.Result{}, 0, errors.New("KTF procedure is null")
	}
	if instructionLimit == 0 {
		return cpu.Result{}, 0, errors.New("KTF instruction limit is zero")
	}
	nativeParameterBase := r.NativeParameterBase
	r.NativeParameterBase = 0
	r.executionDepth++
	defer func() {
		r.executionDepth--
		r.NativeParameterBase = nativeParameterBase
	}()
	// The nested call returns to the address space it was made from, so the
	// return uses the reusable execution context. The portable one would retire
	// the TLB and every translated block on each host callback that re-enters
	// guest code, and a title does that many times per frame.
	saved, err := r.saveNestedCallContext()
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
	}
	callerStack, callerStackErr := r.CPU.ReadRegister(cpu.RegisterSP)
	if callerStackErr != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: callerStackErr}, 0, callerStackErr
	}
	defer func() {
		if restoreErr := saved.Restore(r.CPU); restoreErr != nil && returnedErr == nil {
			result = cpu.Result{Reason: cpu.StopFault, Err: restoreErr}
			returnValue = 0
			returnedErr = restoreErr
		}
	}()

	stackLimit := guest.DefaultStackBase + guest.DefaultStackSize
	stack := stackLimit - 0x100
	if callerStack >= guest.DefaultStackBase && callerStack <= stackLimit {
		// A host callback can synchronously re-enter guest Java code. Grow that
		// call below the suspended guest frame instead of reusing the root stack
		// top and corrupting its locals.
		if callerStack < guest.DefaultStackBase+0x100 {
			return cpu.Result{}, 0, errors.New("KTF nested call exhausted guest stack")
		}
		stack = callerStack - 0x100
	}
	if extra := len(args) - 4; extra > 0 {
		extraSize := uint32(extra * 4)
		if stack < guest.DefaultStackBase+extraSize {
			return cpu.Result{}, 0, errors.New("KTF nested call exhausted guest stack")
		}
		stack -= extraSize
		for index, value := range args[4:] {
			var encoded [4]byte
			binary.LittleEndian.PutUint32(encoded[:], value)
			if err := r.CPU.WriteMemory(stack+uint32(index*4), encoded[:]); err != nil {
				return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
			}
		}
	}
	for register := uint32(cpu.RegisterR0); register <= cpu.RegisterR3; register++ {
		var value uint32
		if int(register) < len(args) {
			value = args[register]
		}
		if err := r.CPU.WriteRegister(register, value); err != nil {
			return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
		}
	}
	for _, registerValue := range []struct {
		register uint32
		value    uint32
	}{
		{register: cpu.RegisterSP, value: stack},
		{register: cpu.RegisterLR, value: ktfReturnSentinel | 1},
		{register: cpu.RegisterPC, value: procedure &^ 1},
		{register: cpu.RegisterCPSR, value: ModeStatus(procedure)},
	} {
		if err := r.CPU.WriteRegister(registerValue.register, registerValue.value); err != nil {
			return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
		}
	}
	// A relocatable MN module expects its two callee-saved registers to be set
	// by whoever enters its code: the global offset table it was relocated
	// around, and the context it reads its call-out stack from.
	if err := r.applyMNRegisters(); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}, 0, err
	}
	mode := cpu.ModeARM
	if procedure&1 != 0 {
		mode = cpu.ModeThumb
	}
	pc := procedure &^ 1
	var instructions uint64
	for instructions < instructionLimit {
		r.inspectMemo.reset()
		run := r.CPU.Run(ctx, pc, mode, instructionLimit-instructions)
		instructions += run.Instructions
		r.TotalInstructions += run.Instructions
		run.Instructions = instructions
		result = run
		if run.Err != nil {
			registers := make([]uint32, cpu.RegisterR12+1)
			for register := range registers {
				registers[register], _ = r.CPU.ReadRegister(uint32(register))
			}
			sp, _ := r.CPU.ReadRegister(cpu.RegisterSP)
			lr, _ := r.CPU.ReadRegister(cpu.RegisterLR)
			status, _ := r.CPU.ReadRegister(cpu.RegisterCPSR)
			stack, _ := r.ReadWords(sp, 64)
			err := fmt.Errorf(
				"%w (r0-r12=%08x sp=%08x lr=%08x cpsr=%08x stack=%08x)",
				run.Err,
				registers,
				sp,
				lr,
				status,
				stack,
			)
			run.Err = err
			return run, 0, err
		}
		if run.Reason == cpu.StopBudget {
			if err := r.CPU.WriteRegister(cpu.RegisterPC, run.PC); err != nil {
				run.Reason = cpu.StopFault
				run.Err = err
				return run, 0, err
			}
			status := uint32(0)
			if mode == cpu.ModeThumb {
				status = cpu.StatusThumb
			}
			if err := r.CPU.WriteRegister(cpu.RegisterCPSR, status); err != nil {
				run.Reason = cpu.StopFault
				run.Err = err
				return run, 0, err
			}
			err := fmt.Errorf(
				"KTF procedure 0x%08x reached instruction budget at "+
					"0x%08x after %d instructions",
				procedure,
				run.PC,
				run.Instructions,
			)
			run.Err = err
			return run, 0, err
		}
		if run.Reason != cpu.StopBreakpoint || run.PC < 2 {
			err := fmt.Errorf(
				"KTF procedure 0x%08x stopped as %d at 0x%08x after %d instructions",
				procedure,
				run.Reason,
				run.PC,
				run.Instructions,
			)
			run.Reason = cpu.StopFault
			run.Err = err
			return run, 0, err
		}
		trap := run.PC - 2
		if trap == ktfReturnSentinel {
			returnValue, err = r.CPU.ReadRegister(cpu.RegisterR0)
			if err != nil {
				run.Reason = cpu.StopFault
				run.Err = err
				return run, 0, err
			}
			return run, returnValue, nil
		}
		host, ok := r.hostCalls[trap]
		if !ok {
			err := fmt.Errorf("unknown KTF host call at 0x%08x", trap)
			run.Reason = cpu.StopFault
			run.Err = err
			return run, 0, err
		}
		r.TraceHostCall(host.name)
		value, err := r.invokeHostHandler(ctx, host)
		if err != nil {
			var unwind *ktfJavaExceptionUnwind
			if errors.As(err, &unwind) &&
				r.callOwnsJavaExceptionUnwind(callerStack, unwind) {
				r.trace("java_exception_unwind_boundary:call")
				pc, mode, err = r.applyJavaExceptionUnwind(unwind)
				if err != nil {
					run.Reason = cpu.StopFault
					run.Err = err
					return run, 0, err
				}
				continue
			}
			err = fmt.Errorf("KTF host call %s: %w", host.name, err)
			run.Reason = cpu.StopFault
			run.Err = err
			return run, 0, err
		}
		if strings.HasPrefix(host.name, "java.method.") {
			r.LastJavaReturn = value
		}
		if r.terminationRequested {
			run.Reason = cpu.StopExited
			return run, value, nil
		}
		if err := r.CPU.WriteRegister(cpu.RegisterR0, value); err != nil {
			return cpu.Result{Reason: cpu.StopFault, PC: trap, Err: err}, 0, err
		}
		lr, err := r.CPU.ReadRegister(cpu.RegisterLR)
		if err != nil {
			return cpu.Result{Reason: cpu.StopFault, PC: trap, Err: err}, 0, err
		}
		pc = lr &^ 1
		mode = cpu.ModeARM
		status := uint32(0)
		if lr&1 != 0 {
			mode = cpu.ModeThumb
			status = cpu.StatusThumb
		}
		if err := r.CPU.WriteRegister(cpu.RegisterPC, pc); err != nil {
			return cpu.Result{Reason: cpu.StopFault, PC: trap, Err: err}, 0, err
		}
		if err := r.CPU.WriteRegister(cpu.RegisterCPSR, status); err != nil {
			return cpu.Result{Reason: cpu.StopFault, PC: trap, Err: err}, 0, err
		}
	}
	err = fmt.Errorf("KTF procedure 0x%08x exceeded %d instructions", procedure, instructionLimit)
	return cpu.Result{
		Reason:       cpu.StopBudget,
		Instructions: instructionLimit,
		PC:           pc,
		Err:          err,
	}, 0, err
}

func (r *Runtime) callOwnsJavaExceptionUnwind(
	callerStack uint32,
	unwind *ktfJavaExceptionUnwind,
) bool {
	if unwind == nil {
		return false
	}
	if r.executionDepth <= 1 {
		return true
	}
	// A synchronous re-entry starts below the suspended caller's SP. Exception
	// frames below that boundary belong to this call and must run their guest
	// restore trampoline here. Frames at or above it belong to the suspended
	// caller and remain for the outer execution boundary to unwind.
	return callerStack >= guest.DefaultStackBase &&
		callerStack <= guest.DefaultStackBase+guest.DefaultStackSize &&
		unwind.Target.contextBase >= guest.DefaultStackBase &&
		unwind.Target.contextBase < callerStack
}

func (r *Runtime) QueueJavaVirtual(
	instance uint32,
	name, descriptor string,
	args ...uint32,
) error {
	if !r.hasBackgroundJavaTaskCapacity() {
		if len(r.PendingJavaCalls) >= ktfMaxPendingJavaCalls {
			return fmt.Errorf(
				"KTF pending Java call limit %d reached",
				ktfMaxPendingJavaCalls,
			)
		}
		r.PendingJavaCalls = append(r.PendingJavaCalls, ktfPendingJavaCall{
			instance:   instance,
			name:       name,
			descriptor: descriptor,
			args:       append([]uint32(nil), args...),
		})
		r.tracef(
			"java_task_defer:%s%s:instance=0x%08x:pending=%d",
			name,
			descriptor,
			instance,
			len(r.PendingJavaCalls),
		)
		return nil
	}
	_, err := r.queueJavaVirtualTask(instance, name, descriptor, args...)
	return err
}

// queueSerialRunnable queues the Runnable handed to Display.callSerially. A
// handset runs it on the event thread once the pending repaint cycle is
// over, so it cannot start while the shown card's paint is still running.
// 천공의 기사단 calls callSerially from paint and then sleeps inside that
// paint; started early, its Runnable's repaint() landed on the paint still
// in flight and was coalesced away, and the loading screen never advanced.
func (r *Runtime) queueSerialRunnable(runnable uint32) error {
	paint := r.PaintTasks[r.DisplayCards[r.DefaultDisplay]]
	if paint == nil || paint.Done || !r.hasBackgroundJavaTaskCapacity() {
		return r.QueueJavaVirtual(runnable, "run", "()V")
	}
	task, err := r.queueJavaVirtualTask(runnable, "run", "()V")
	if err != nil {
		return err
	}
	task.serialAfter = paint
	r.tracef("java_serial_after_paint:card=0x%08x", paint.paintCard)
	return nil
}

func (r *Runtime) ActivatePendingJavaCalls() error {
	for len(r.PendingJavaCalls) != 0 && r.hasBackgroundJavaTaskCapacity() {
		call := r.PendingJavaCalls[0]
		copy(r.PendingJavaCalls, r.PendingJavaCalls[1:])
		r.PendingJavaCalls = r.PendingJavaCalls[:len(r.PendingJavaCalls)-1]
		if call.timer != nil &&
			r.javaTimerTaskStates[call.instance] != ktfJavaTimerScheduled {
			// Cancelled, or already run, while it waited for a slot.
			continue
		}
		queued, err := r.queueJavaVirtualTask(
			call.instance,
			call.name,
			call.descriptor,
			call.args...,
		)
		if err != nil {
			return err
		}
		if call.timer != nil {
			r.applyJavaTimer(queued, call.instance, *call.timer)
		}
		if call.timer == nil && call.name == "run" && call.descriptor == "()V" {
			// A thread that waited for a free slot still has to know its own
			// java/lang/Thread when it runs. See handleThreadMethod's start.
			queued.javaThread = r.javaThreadFor(call.instance)
		}
	}
	return nil
}

// javaThreadFor answers the java/lang/Thread whose run() a task with this
// receiver is executing: the receiver itself when the title subclassed Thread,
// or the Thread the receiver was handed to as a Runnable.
func (r *Runtime) javaThreadFor(instance uint32) uint32 {
	if instance == 0 {
		return 0
	}
	if _, ok := r.ThreadTargets[instance]; ok {
		return instance
	}
	for _, thread := range guest.SortedUint32Keys(r.ThreadTargets) {
		if r.ThreadTargets[thread] == instance {
			return thread
		}
	}
	return instance
}

func (r *Runtime) queueJavaVirtualTask(
	instance uint32,
	name, descriptor string,
	args ...uint32,
) (*Task, error) {
	return r.queueJavaVirtualTaskWithin(
		ktfBackgroundTaskLimit,
		instance,
		name,
		descriptor,
		args...,
	)
}

// queueJavaInputTask uses the one KTF task stack held back from guest
// background work. Handset UI dispatch has to stay available while a title's
// own worker or TimerTask threads are asleep; otherwise a real key can only
// accumulate in Machine's host queue.
func (r *Runtime) queueJavaInputTask(
	instance uint32,
	name, descriptor string,
	args ...uint32,
) (*Task, error) {
	return r.queueJavaVirtualTaskWithin(MaxTasks, instance, name, descriptor, args...)
}

func (r *Runtime) queueJavaVirtualTaskWithin(
	limit int,
	instance uint32,
	name, descriptor string,
	args ...uint32,
) (*Task, error) {
	if instance == 0 {
		return nil, fmt.Errorf(
			"queue Java method %s%s: instance is null",
			name,
			descriptor,
		)
	}
	taskIndex, ok := r.nextJavaTaskIndex(limit)
	if !ok {
		return nil, fmt.Errorf("KTF Java task limit %d reached", limit)
	}
	instanceWords, err := r.ReadWords(instance, 2)
	if err != nil {
		return nil, err
	}
	methodAddress, err := r.resolveJavaMethod(instanceWords[1], name, descriptor)
	if err != nil {
		return nil, err
	}
	method, err := r.InspectJavaMethod(methodAddress)
	if err != nil {
		return nil, err
	}
	if method.Body == 0 {
		return nil, fmt.Errorf(
			"queue Java class 0x%08x method %s%s: method has no executable body",
			instanceWords[1],
			name,
			descriptor,
		)
	}
	callArgs := make([]uint32, 0, len(args)+2)
	callArgs = append(callArgs, 0, instance)
	callArgs = append(callArgs, args...)
	task, err := r.NewTask(method.Body, callArgs, taskIndex)
	if err != nil {
		return nil, err
	}
	if taskIndex < len(r.Tasks) {
		r.Tasks[taskIndex] = task
	} else {
		r.Tasks = append(r.Tasks, task)
	}
	r.tracef(
		"java_task_queue:%s%s:instance=0x%08x:procedure=0x%08x",
		name,
		descriptor,
		instance,
		method.Body,
	)
	return task, nil
}

func (r *Runtime) HasJavaTaskCapacity() bool {
	_, ok := r.nextJavaTaskIndex(MaxTasks)
	return ok
}

const ktfBackgroundTaskLimit = MaxTasks - 1

// hasBackgroundJavaTaskCapacity excludes the one task stack reserved for the
// primary-display key dispatcher. Guest worker threads, TimerTasks, paints,
// and carrier callbacks must defer rather than consume that stack.
func (r *Runtime) hasBackgroundJavaTaskCapacity() bool {
	_, ok := r.nextJavaTaskIndex(ktfBackgroundTaskLimit)
	return ok
}

func (r *Runtime) nextJavaTaskIndex(limit int) (int, bool) {
	if limit < 0 || limit > MaxTasks {
		return 0, false
	}
	for index := 0; index < len(r.Tasks) && index < limit; index++ {
		if r.Tasks[index].Done {
			return index, true
		}
	}
	if len(r.Tasks) < limit {
		return len(r.Tasks), true
	}
	return 0, false
}

// queueKeyEvent posts one handset key event to the card currently on the
// primary display. Returning false means the event must remain in Machine's
// input queue until a card or a task slot becomes available.
// CanQueueKeyEvent reports whether a key event handed to the runtime now would
// reach the card, rather than bouncing off a busy paint or key task.
//
// The machine consults this before it moves an input off its own queue and on
// to the shared event bus. That matters because the bus is strictly ordered
// and DrainServiceEvents leaves an undeliverable input at the head to retry:
// an input that reaches the bus and then cannot be delivered blocks every
// later event behind it, including the per-quantum lifecycle records nothing
// else consumes, until the queue hits its thousand-event limit and the machine
// faults with "event queue reached 1024". Keeping the two checks identical is
// what stops the bus from ever holding an input it cannot deliver.
func (r *Runtime) CanQueueKeyEvent() bool {
	return r.canQueueCardKeyEvent()
}

// CanQueueKeyEventFor is the input gate used when the handset key is known.
// A grabbed key bypasses the Card paint/key serialization because it is sent
// directly to its JletEventListener; an ordinary key still has to wait for the
// visible Card.
func (r *Runtime) CanQueueKeyEventFor(key int32) bool {
	if r.grabbedKeys[key] != 0 {
		return r.HasJavaTaskCapacity()
	}
	return r.canQueueCardKeyEvent()
}

func (r *Runtime) canQueueCardKeyEvent() bool {
	card := r.DisplayCards[r.DefaultDisplay]
	if card == 0 || r.pendingKeyTask(card) != nil ||
		r.pendingWIPICTimerTask() != nil ||
		!r.HasJavaTaskCapacity() {
		return false
	}
	if task := r.PaintTasks[card]; task != nil && !task.Done {
		// Object.wait suspends the paint callback until another task notifies
		// it or its timeout expires. The card's key handler can supply that
		// notification, so it must remain dispatchable while paint is waiting.
		waiting := task.monitorWait != 0 &&
			(task.WakeAtMS == 0 || task.WakeAtMS > r.TickMS)
		if !waiting {
			return false
		}
	}
	return true
}

func (r *Runtime) QueueKeyEvent(pressed bool, key int32) (bool, error) {
	edge := KeyReleased
	if pressed {
		edge = KeyPressed
	}
	return r.queueKeyEdge(edge, key)
}

// QueueKeyRepeat posts one auto-repeat of a held key. It follows the same
// delivery rules as QueueKeyEvent.
func (r *Runtime) QueueKeyRepeat(key int32) (bool, error) {
	return r.queueKeyEdge(KeyRepeated, key)
}

// queueKeyEdge delivers one KWIS key event type (KeyPressed, KeyReleased or
// KeyRepeated) for a handset key.
func (r *Runtime) queueKeyEdge(edge uint32, key int32) (bool, error) {
	if listener := r.grabbedKeys[key]; listener != 0 {
		if !r.HasJavaTaskCapacity() {
			return false, nil
		}
		// A grabbed key's listener has always been handed an auto-repeat as
		// another press.
		eventType := edge
		if eventType == KeyRepeated {
			eventType = KeyPressed
		}
		if err := r.queueJletEventListener(listener, ktfJavaEvent{
			1,
			eventType,
			uint32(key),
			0,
		}); err != nil {
			return false, err
		}
		r.tracef(
			"java_key_event_grabbed:type=%d:key=%d:listener=0x%08x",
			eventType,
			key,
			listener,
		)
		return true, nil
	}
	if !r.canQueueCardKeyEvent() {
		return false, nil
	}
	card := r.DisplayCards[r.DefaultDisplay]
	eventType, err := r.keyEventType(card, edge)
	if err != nil {
		return false, err
	}
	task, err := r.queueJavaInputTask(
		card,
		"keyNotify",
		"(II)Z",
		eventType,
		uint32(key),
	)
	if err != nil {
		return false, err
	}
	task.KeyCard = card
	if r.dirtyCards[card] {
		// paintCard held this card's repaint back so the key could run
		// first; the handler's return paints it.
		r.deferCardPaint(task, card, false)
	}
	r.tracef(
		"java_key_event:type=%d:key=%d:card=0x%08x",
		eventType,
		key,
		card,
	)
	return true, nil
}

// keyEventType chooses the keyNotify type the selected card receives for one
// key edge. Every card, Clet$CletCard included, is a KWIS Card and is given
// the EventQueue values: KEY_PRESSED (1) and KEY_RELEASED (2).
//
// Clet$CletCard is the facade the KTF SDK compiles into every Clet client. Its
// keyNotify forwards KEY_PRESSED to the native handler as event 2,
// KEY_RELEASED as 3 and every other type as 4, the WIPI-C press, release and
// repeat events; all 96 Clet builds in the test corpus carry that same
// mapping. These two edges used to be swapped for Clet cards, which made a
// native Clet see a key go up when it was pressed and go down when it was
// released: a direction held in SBS포트리스4 (issue #570) or 크로노스윙 (issue
// #547) did nothing until it was let go, and then the tank or ship kept moving
// on its own.
//
// An auto-repeat is KEY_REPEATED (3) for a Clet card, which its facade turns
// into the native repeat event. Delivering it as another press would hand the
// native code a second press with no release in between. Other cards have
// always been given an auto-repeat as another KEY_PRESSED, and keep it.
func (r *Runtime) keyEventType(card uint32, edge uint32) (uint32, error) {
	if edge != KeyRepeated {
		return edge, nil
	}
	cardWords, err := r.ReadWords(card, 2)
	if err != nil {
		return 0, err
	}
	class, err := r.InspectJavaClass(cardWords[1])
	if err != nil {
		return 0, err
	}
	if class.Name == "Clet$CletCard" {
		return KeyRepeated, nil
	}
	return KeyPressed, nil
}

func (r *Runtime) pendingKeyTask(card uint32) *Task {
	for _, task := range r.Tasks {
		if task != nil && !task.Done && task.KeyCard == card {
			return task
		}
	}
	return nil
}

func (r *Runtime) pendingWIPICTimerTask() *Task {
	for _, task := range r.Tasks {
		if task != nil && !task.Done && task.WipicTimer {
			return task
		}
	}
	return nil
}

func (r *Runtime) CanAwaitEvents() bool {
	if r.terminationRequested {
		return false
	}
	if r.DefaultDisplay != 0 && r.DisplayCards[r.DefaultDisplay] != 0 {
		return true
	}
	// A native Clet commonly schedules its game loop, paints its first frame,
	// and then returns from startClet. The provider must keep the application
	// alive for that timer just as it does for a Java Card; otherwise the host
	// mistakes the normal startClet return for application termination.
	for _, timer := range r.wipicTimers {
		if timer != nil && timer.active {
			return true
		}
	}
	return false
}

// CanAwaitKeyEvent reports whether a physical key still has a Java recipient.
// A system-level grab remains a recipient even when no Card is docked.
func (r *Runtime) CanAwaitKeyEvent(key int32) bool {
	return !r.terminationRequested &&
		(r.grabbedKeys[key] != 0 || r.CanAwaitEvents())
}

func (r *Runtime) requestJavaTermination(instance uint32) {
	if r.terminationRequested {
		return
	}
	r.terminationRequested = true
	r.PendingJavaCalls = nil
	for _, task := range r.Tasks {
		task.Done = true
		r.releaseTerminatedTask(task)
	}
	r.tracef(
		"java_lifecycle:notifyDestroyed:instance=0x%08x",
		instance,
	)
}

// requestCletTermination ends the running Clet the way MC_knlExit does on a
// handset: the provider tears the program down and never returns to the caller.
// A native Clet that reaches its exit path (for example the first-run "restart
// required" notice in 에픽크로니클PE) otherwise keeps its game-loop timer alive
// and the handset appears hung, because the host call would simply return.
func (r *Runtime) requestCletTermination() {
	if r.terminationRequested {
		return
	}
	r.terminationRequested = true
	r.PendingJavaCalls = nil
	for _, task := range r.Tasks {
		task.Done = true
		r.releaseTerminatedTask(task)
	}
}

func (r *Runtime) deferStartedThread(task *Task) {
	parent := r.activeTask
	if task == nil || parent == nil || parent == task || parent.Done {
		return
	}
	grace := ktfThreadStartGrace
	if r.DefaultDisplay == 0 || r.DisplayCards[r.DefaultDisplay] == 0 {
		grace = ktfInitialThreadStartGrace
	}
	task.startBlocker = parent
	parent.childStartGrace = grace + r.ActiveInstructions
	r.tracef(
		"java_thread_start_defer:grace=%d",
		grace,
	)
}

func (r *Runtime) chargeThreadStartGrace(task *Task, instructions uint64) {
	if task == nil || task.childStartGrace == 0 {
		return
	}
	if instructions < task.childStartGrace {
		task.childStartGrace -= instructions
		return
	}
	r.releaseStartedThreads(task, "grace")
}

func (r *Runtime) releaseStartedThreads(parent *Task, reason string) {
	if parent == nil {
		return
	}
	released := 0
	for _, task := range r.Tasks {
		if task.startBlocker == parent {
			task.startBlocker = nil
			released++
		}
	}
	parent.childStartGrace = 0
	if released != 0 {
		r.tracef(
			"java_thread_start_release:reason=%s:tasks=%d",
			reason,
			released,
		)
	}
}

// releaseTerminatedTask removes a task's pointer from every collection keyed
// on it once the task can never run again, without releaseDeferredCardPaints'
// side effect of painting a card - right for whole-application termination,
// where nothing should render again, unlike a single task's own exit. Every
// other *Task-keyed collection (deferredPaintCards, deferredShownCards,
// PaintTasks) must be scrubbed here too, or the task's table slot being
// recycled leaves a stale pointer no snapshot can account for, and the next
// SaveState rejects it as pointing outside the task table.
func (r *Runtime) releaseTerminatedTask(task *Task) {
	if task == nil {
		return
	}
	r.releaseStartedThreads(task, "terminate")
	// A TimerTask whose run() was ended by an exception is finished, as a
	// Timer's thread is on a handset. Its table entry would otherwise go on
	// naming this task after the slot has been given to another.
	if instance := task.timerTask; instance != 0 && r.javaTimerTasks[instance] == task {
		delete(r.javaTimerTasks, instance)
		r.javaTimerTaskStates[instance] = ktfJavaTimerExecuted
		if task.timerPeriodMS != 0 {
			r.javaTimerTaskStates[instance] = ktfJavaTimerCancelled
		}
	}
	delete(r.deferredPaintCards, task)
	delete(r.deferredShownCards, task)
	for card, owner := range r.PaintTasks {
		if owner == task {
			delete(r.PaintTasks, card)
		}
	}
}

// saveNestedCallContext captures the caller state for one level of nesting,
// reusing that level's storage across calls. r.call is reentrant, so each
// depth keeps its own: a deeper call must not overwrite the state its caller
// is going to return to. executionDepth has already been incremented.
func (r *Runtime) saveNestedCallContext() (cpu.ScopedContext, error) {
	index := r.executionDepth - 1
	if index < 0 {
		index = 0
	}
	for len(r.nestedCallContexts) <= index {
		r.nestedCallContexts = append(r.nestedCallContexts, cpu.ScopedContext{})
	}
	saved, err := cpu.SaveScopedContext(r.CPU, r.nestedCallContexts[index])
	if err != nil {
		r.nestedCallContexts[index] = cpu.ScopedContext{}
		return cpu.ScopedContext{}, err
	}
	r.nestedCallContexts[index] = saved
	return saved, nil
}

func (r *Runtime) NewTask(
	procedure uint32,
	args []uint32,
	index int,
) (*Task, error) {
	fast, hasFast := r.CPU.(cpu.ExecutionContextBackend)
	var (
		savedFast cpu.ExecutionContext
		saved     []byte
		err       error
	)
	if hasFast {
		savedFast, err = fast.SaveExecutionContext(nil)
		if errors.Is(err, cpu.ErrExecutionContextUnavailable) {
			hasFast = false
			err = nil
		}
	}
	if err == nil && !hasFast {
		saved, err = r.CPU.SaveContext()
	}
	if err != nil {
		return nil, err
	}
	restore := func() error {
		if hasFast {
			return fast.RestoreExecutionContext(savedFast)
		}
		return r.CPU.RestoreContext(saved)
	}
	stackTop := guest.DefaultStackBase + guest.DefaultStackSize -
		uint32(index)*ktfTaskStackSize
	stack := stackTop - 0x100
	if extra := len(args) - 4; extra > 0 {
		extraSize := uint32(extra * 4)
		if stack < guest.DefaultStackBase+extraSize {
			_ = restore()
			return nil, errors.New("KTF Java task exhausted guest stack")
		}
		stack -= extraSize
		if err := r.writeWords(stack, args[4:]); err != nil {
			_ = restore()
			return nil, err
		}
	}
	for register := uint32(cpu.RegisterR0); register <= cpu.RegisterR12; register++ {
		var value uint32
		if int(register) < len(args) {
			value = args[register]
		}
		if err := r.CPU.WriteRegister(register, value); err != nil {
			_ = restore()
			return nil, err
		}
	}
	// Relocatable MN methods use r10 as their GOT base and r11 as their VM
	// context. NewTask builds a fresh register file, so deferred startApp,
	// paint, timer, and input callbacks must restore those callee-saved ABI
	// registers just like synchronous calls do.
	if err := r.applyMNRegisters(); err != nil {
		_ = restore()
		return nil, err
	}
	for _, registerValue := range []struct {
		register uint32
		value    uint32
	}{
		{register: cpu.RegisterSP, value: stack},
		{register: cpu.RegisterLR, value: ktfReturnSentinel | 1},
		{register: cpu.RegisterPC, value: procedure &^ 1},
		{register: cpu.RegisterCPSR, value: ModeStatus(procedure)},
	} {
		if err := r.CPU.WriteRegister(registerValue.register, registerValue.value); err != nil {
			_ = restore()
			return nil, err
		}
	}
	var taskFast cpu.ExecutionContext
	var taskContext []byte
	if hasFast {
		taskFast, err = fast.SaveExecutionContext(nil)
		if err == nil {
			taskContext, err = fast.MarshalExecutionContext(taskFast, nil)
		}
	} else {
		taskContext, err = r.CPU.SaveContext()
	}
	if err != nil {
		_ = restore()
		return nil, err
	}
	if err := restore(); err != nil {
		return nil, err
	}
	return &Task{Context: taskContext, executionContext: taskFast}, nil
}

func (r *Runtime) RunTaskSlice(
	ctx context.Context,
	instructionLimit uint64,
) cpu.Result {
	if instructionLimit == 0 {
		return cpu.Result{
			Reason: cpu.StopFault,
			Err:    errors.New("KTF task instruction limit is zero"),
		}
	}
	if r.terminationRequested {
		for _, task := range r.Tasks {
			task.Done = true
		}
		return cpu.Result{Reason: cpu.StopExited}
	}
	r.executionDepth++
	defer func() {
		r.executionDepth--
	}()
	if err := r.ActivatePendingJavaCalls(); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}
	}
	if err := r.activateDueWIPICTimers(); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}
	}
	task := r.nextRunnableTask()
	if task == nil {
		reason := cpu.StopExited
		if r.hasLiveTask() {
			reason = cpu.StopBudget
		}
		return cpu.Result{Reason: reason}
	}
	r.beginJavaTimerTask(task)
	lastJavaMethod := r.LastJavaMethod
	r.LastJavaMethod = task.LastJavaMethod
	r.activeTask = task
	r.ActiveInstructions = 0
	task.slices++
	if task.timerOwner != 0 {
		task.timerStarted = true
	}
	defer func() {
		r.chargeThreadStartGrace(task, r.ActiveInstructions)
		task.instructions += r.ActiveInstructions
		task.LastJavaMethod = r.LastJavaMethod
		r.LastJavaMethod = lastJavaMethod
		r.activeTask = nil
		r.ActiveInstructions = 0
	}()
	if err := r.restoreTaskContext(task); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}
	}
	if err := r.restoreTaskExceptionFrame(task); err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}
	}
	taskIndex := -1
	for index, candidate := range r.Tasks {
		if candidate == task {
			taskIndex = index
			break
		}
	}
	pc, err := r.CPU.ReadRegister(cpu.RegisterPC)
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, Err: err}
	}
	status, err := r.CPU.ReadRegister(cpu.RegisterCPSR)
	if err != nil {
		return cpu.Result{Reason: cpu.StopFault, PC: pc, Err: err}
	}
	mode := cpu.ModeARM
	if status&cpu.StatusThumb != 0 {
		mode = cpu.ModeThumb
	}
	if r.traceMode == KTFTraceFull {
		stack, _ := r.CPU.ReadRegister(cpu.RegisterSP)
		register10, _ := r.CPU.ReadRegister(cpu.RegisterR10)
		link, _ := r.CPU.ReadRegister(cpu.RegisterLR)
		r.tracef(
			"java_task_slice:index=%d:pc=0x%08x:sp=0x%08x:r10=0x%08x:lr=0x%08x",
			taskIndex,
			pc,
			stack,
			register10,
			link,
		)
	}
	r.yieldRequested = false
	var instructions uint64
	for instructions < instructionLimit {
		runBudget := instructionLimit - instructions
		r.inspectMemo.reset()
		run := r.CPU.Run(ctx, pc, mode, runBudget)
		instructions += run.Instructions
		r.ActiveInstructions = instructions
		r.TotalInstructions += run.Instructions
		run.Instructions = instructions
		if run.Err != nil {
			task.lastYieldReason = "fault"
			r.tracef(
				"java_task_fault:index=%d:pc=0x%08x:error=%v",
				taskIndex,
				run.PC,
				run.Err,
			)
			return run
		}
		if run.Reason == cpu.StopBudget {
			if err := r.saveTaskContext(task); err != nil {
				run.Reason = cpu.StopFault
				run.Err = err
				task.lastYieldReason = "fault"
			} else {
				task.yields++
				task.lastYieldReason = "budget"
			}
			return run
		}
		if run.Reason != cpu.StopBreakpoint || run.PC < 2 {
			run.Reason = cpu.StopFault
			run.Err = fmt.Errorf(
				"KTF task stopped as %d at 0x%08x after %d instructions",
				run.Reason,
				run.PC,
				run.Instructions,
			)
			return run
		}
		trap := run.PC - 2
		if trap == ktfReturnSentinel {
			task.Done = true
			task.lastYieldReason = "return"
			if err := r.completeJavaTimerTask(task); err != nil {
				run.Reason = cpu.StopFault
				run.Err = err
				return run
			}
			r.releaseStartedThreads(task, "return")
			if task.layoutOnReturn != 0 {
				instance := task.layoutOnReturn
				task.layoutOnReturn = 0
				if _, err := r.queueJavaVirtualTask(
					instance,
					"layout",
					"()V",
				); err != nil {
					run.Reason = cpu.StopFault
					run.Err = fmt.Errorf("queue KTF main layout: %w", err)
					return run
				}
				r.tracef(
					"java_main_layout:instance=0x%08x",
					instance,
				)
			}
			if err := r.releaseDeferredCardPaints(ctx, task); err != nil {
				run.Reason = cpu.StopFault
				run.Err = err
				return run
			}
			if task.presentOnReturn {
				task.presentOnReturn = false
				r.paintInitializedCards[task.paintCard] = true
				// This task is PaintTasks[paintCard]'s owner (the two are
				// only ever set together, in paintCard). Its normal
				// completion is the common case, and unlike the discard and
				// force-cancel paths this one never cleared the entry: it
				// stayed keyed on a *Task no longer in the task table the
				// moment this slot was recycled, and the next SaveState
				// rejected it as pointing outside the task table.
				if r.PaintTasks[task.paintCard] == task {
					delete(r.PaintTasks, task.paintCard)
				}
				if err := r.RecordPresentation(); err != nil {
					run.Reason = cpu.StopFault
					run.Err = err
					return run
				}
			}
			if !r.hasLiveTask() {
				run.Reason = cpu.StopExited
				return run
			}
			run.Reason = cpu.StopBudget
			return run
		}
		host, ok := r.hostCalls[trap]
		if !ok {
			run.Reason = cpu.StopFault
			run.Err = fmt.Errorf("unknown KTF host call at 0x%08x", trap)
			return run
		}
		r.TraceHostCall(host.name)
		value, err := r.invokeHostHandler(ctx, host)
		if err != nil {
			var unwind *ktfJavaExceptionUnwind
			if errors.As(err, &unwind) {
				r.tracef(
					"java_exception_unwind_boundary:task=%d",
					taskIndex,
				)
				pc, mode, err = r.applyJavaExceptionUnwind(unwind)
				if err == nil {
					continue
				}
			}
			var unhandled *ktfUnhandledJavaException
			if task.bestEffortPaint && errors.As(err, &unhandled) {
				task.Done = true
				task.bestEffortPaint = false
				delete(r.PaintTasks, task.paintCard)
				// This task exits by the same door as a normal return or
				// yield, so it needs the same two cleanups those paths run:
				// otherwise a child thread stays parked on a startBlocker
				// that will never clear, and this task's pointer stays keyed
				// in the deferred-paint maps after its task-table slot is
				// recycled - the next SaveState then finds a *Task no
				// snapshot can account for and fails.
				r.releaseStartedThreads(task, "discard")
				if err := r.releaseDeferredCardPaints(ctx, task); err != nil {
					run.Reason = cpu.StopFault
					run.Err = err
					return run
				}
				r.tracef(
					"java_initial_paint_discard:%s:card=0x%08x",
					unhandled.name,
					task.paintCard,
				)
				run.Reason = cpu.StopBudget
				run.Err = nil
				if !r.hasLiveTask() {
					run.Reason = cpu.StopExited
				}
				return run
			}
			if errors.As(err, &unhandled) {
				// CLDC/KVM thread semantics: an exception nothing in the
				// guest catches only terminates the thread that threw it and
				// prints it - it does not bring the rest of the VM down. A
				// task other than this one still running means the title has
				// more than a single boot task, so isolate the failure to it
				// rather than hard-faulting the whole session (issue #152).
				task.Done = true
				if r.hasLiveTask() {
					r.releaseTerminatedTask(task)
					r.recordIsolatedTaskFault(taskIndex, unhandled)
					r.tracef(
						"java_task_exception_isolate:index=%d:%s",
						taskIndex,
						unhandled.name,
					)
					run.Reason = cpu.StopBudget
					run.Err = nil
					return run
				}
				// This was the title's last live task. If the title has
				// already presented at least one real frame, it demonstrably
				// finished booting, and this is the handset's own last
				// thread dying mid-session: the KVM prints the stack trace
				// and the Jlet ends, it does not take the phone down with it
				// (issues #174, #185, #191, #201). The session has nothing
				// left to run either way, so end it exactly like a task that
				// returned normally with none of its siblings left (above):
				// StopExited, not a fault.
				//
				// A title that dies this way before ever presenting gets no
				// such benefit of the doubt: that is indistinguishable from
				// a genuine boot failure, and issue #147's fixes depended on
				// it surfacing as a fault instead of a silent black screen.
				if r.PresentCount > 0 {
					r.releaseTerminatedTask(task)
					r.recordIsolatedTaskFault(taskIndex, unhandled)
					r.tracef(
						"java_task_exception_exit:index=%d:%s",
						taskIndex,
						unhandled.name,
					)
					run.Reason = cpu.StopExited
					run.Err = nil
					return run
				}
				task.Done = false
			}
			run.Reason = cpu.StopFault
			run.Err = fmt.Errorf("KTF host call %s: %w", host.name, err)
			return run
		}
		if r.traceMode == KTFTraceFull && strings.HasPrefix(host.name, "java.bridge.") {
			register10, _ := r.CPU.ReadRegister(cpu.RegisterR10)
			link, _ := r.CPU.ReadRegister(cpu.RegisterLR)
			stack, _ := r.CPU.ReadRegister(cpu.RegisterSP)
			r.tracef(
				"java_bridge_return:%s:r10=0x%08x:sp=0x%08x:lr=0x%08x",
				host.name,
				register10,
				stack,
				link,
			)
		}
		if strings.HasPrefix(host.name, "java.method.") {
			r.LastJavaReturn = value
		}
		if r.terminationRequested {
			run.Reason = cpu.StopExited
			return run
		}
		lr, err := r.CPU.ReadRegister(cpu.RegisterLR)
		if err != nil {
			return cpu.Result{
				Reason:       cpu.StopFault,
				Instructions: instructions,
				PC:           trap,
				Err:          err,
			}
		}
		pc = lr &^ 1
		mode = cpu.ModeARM
		status = 0
		if lr&1 != 0 {
			mode = cpu.ModeThumb
			status = cpu.StatusThumb
		}
		var commit cpu.RegisterCommit
		_ = commit.Set(cpu.RegisterR0, value)
		_ = commit.Set(cpu.RegisterPC, pc)
		_ = commit.Set(cpu.RegisterCPSR, status)
		if err := cpu.CommitHostCallRegisters(r.CPU, commit); err != nil {
			return cpu.Result{
				Reason:       cpu.StopFault,
				Instructions: instructions,
				PC:           trap,
				Err:          err,
			}
		}
		if r.yieldRequested {
			r.yieldRequested = false
			r.releaseStartedThreads(task, "yield")
			if err := r.saveTaskContext(task); err != nil {
				task.lastYieldReason = "fault"
				return cpu.Result{
					Reason:       cpu.StopFault,
					Instructions: instructions,
					PC:           pc,
					Err:          err,
				}
			}
			if err := r.releaseDeferredCardPaints(ctx, task); err != nil {
				task.lastYieldReason = "fault"
				return cpu.Result{
					Reason:       cpu.StopFault,
					Instructions: instructions,
					PC:           pc,
					Err:          err,
				}
			}
			task.yields++
			task.lastYieldReason = "host"
			return cpu.Result{
				Reason:       cpu.StopBudget,
				Instructions: instructions,
				PC:           pc,
			}
		}
	}
	if err := r.saveTaskContext(task); err != nil {
		task.lastYieldReason = "fault"
		return cpu.Result{
			Reason:       cpu.StopFault,
			Instructions: instructions,
			PC:           pc,
			Err:          err,
		}
	}
	task.yields++
	task.lastYieldReason = "budget"
	return cpu.Result{
		Reason:       cpu.StopBudget,
		Instructions: instructions,
		PC:           pc,
	}
}

func (r *Runtime) activateDueWIPICTimers() error {
	// Carrier WIPI-C timer callbacks are serialized within an application.
	// Starting another callback while one is suspended at a host slice can
	// expose partially initialized Clet globals that the handset scheduler
	// would not make concurrently observable.
	for _, task := range r.Tasks {
		if task != nil && !task.Done &&
			(task.WipicTimer || task.KeyCard != 0) {
			return nil
		}
	}
	// A carrier network callback is serialized the same way and runs before
	// media and timers: a title that asked to connect is blocked on that one
	// verdict and does nothing else until it arrives (issue #56).
	if len(r.pendingNetCallbacks) != 0 {
		pending := r.pendingNetCallbacks[0]
		taskIndex, ok := r.nextJavaTaskIndex(ktfBackgroundTaskLimit)
		if !ok {
			return nil
		}
		r.pendingNetCallbacks = r.pendingNetCallbacks[1:]
		if len(r.pendingNetCallbacks) == maxKTFStateEntries-1 {
			r.retrySocketReadiness()
		}
		args := []uint32{pending.result, pending.parameter}
		if pending.socket != 0 {
			args = []uint32{pending.socket, pending.result, pending.parameter}
		}
		task, err := r.NewTask(pending.procedure, args, taskIndex)
		if err != nil {
			return fmt.Errorf(
				"queue KTF WIPI-C network callback 0x%08x: %w",
				pending.procedure,
				err,
			)
		}
		if taskIndex < len(r.Tasks) {
			r.Tasks[taskIndex] = task
		} else {
			r.Tasks = append(r.Tasks, task)
		}
		task.WipicTimer = true
		r.tracef(
			"wipic_net_callback:callback=0x%08x:result=%d:tick=%d",
			pending.procedure,
			int32(pending.result),
			r.TickMS,
		)
		return nil
	}
	// Media completion callbacks share the timer callbacks' serialization
	// discipline and take priority over due timers: the handset reports a
	// finished clip before the next tick so titles that share one clip
	// handle can reload their background track (issue #48).
	if len(r.pendingMediaCallbacks) != 0 {
		pending := r.pendingMediaCallbacks[0]
		clip := r.wipicMediaClips[pending.handle]
		if clip == nil || clip.callback == 0 {
			r.pendingMediaCallbacks = r.pendingMediaCallbacks[1:]
			return nil
		}
		taskIndex, ok := r.nextJavaTaskIndex(ktfBackgroundTaskLimit)
		if !ok {
			return nil
		}
		r.pendingMediaCallbacks = r.pendingMediaCallbacks[1:]
		task, err := r.NewTask(
			clip.callback,
			[]uint32{pending.handle, uint32(pending.event)},
			taskIndex,
		)
		if err != nil {
			return fmt.Errorf(
				"queue KTF WIPI-C media callback 0x%08x for clip 0x%08x: %w",
				clip.callback,
				pending.handle,
				err,
			)
		}
		if taskIndex < len(r.Tasks) {
			r.Tasks[taskIndex] = task
		} else {
			r.Tasks = append(r.Tasks, task)
		}
		task.WipicTimer = true
		r.tracef(
			"wipic_media_callback:handle=0x%08x:callback=0x%08x:tick=%d",
			pending.handle,
			clip.callback,
			r.TickMS,
		)
		return nil
	}
	for {
		var selected uint32
		found := false
		for address, timer := range r.wipicTimers {
			if timer == nil || !timer.active || timer.deadline > r.TickMS {
				continue
			}
			if !found || address < selected {
				selected = address
				found = true
			}
		}
		if !found {
			return nil
		}
		timer := r.wipicTimers[selected]
		if timer.callback == 0 {
			timer.active = false
			continue
		}
		taskIndex, ok := r.nextJavaTaskIndex(ktfBackgroundTaskLimit)
		if !ok {
			// Timer callbacks share the cooperative Java/WIPI-C task pool.
			// A full pool delays the callback until a later host slice; it is
			// not a guest fault and must not consume the one-shot timer.
			return nil
		}
		timer.active = false
		task, err := r.NewTask(
			timer.callback,
			[]uint32{selected, timer.parameter},
			taskIndex,
		)
		if err != nil {
			return fmt.Errorf(
				"queue KTF WIPI-C timer 0x%08x callback 0x%08x: %w",
				selected,
				timer.callback,
				err,
			)
		}
		if taskIndex < len(r.Tasks) {
			r.Tasks[taskIndex] = task
		} else {
			r.Tasks = append(r.Tasks, task)
		}
		task.WipicTimer = true
		r.tracef(
			"wipic_timer_fire:timer=0x%08x:callback=0x%08x:parameter=0x%08x:tick=%d",
			selected,
			timer.callback,
			timer.parameter,
			r.TickMS,
		)
		// Only one native timer callback may be live at a time. Other expired
		// timers remain active and are selected after this callback returns.
		return nil
	}
}

func (r *Runtime) DrainServiceEvents(now time.Duration) error {
	for {
		event, ok := r.Services.Events.Peek()
		if !ok || event.At > now {
			return nil
		}
		if event.Owner != 0 && event.Owner != r.ServiceOwner {
			return fmt.Errorf(
				"KTF service event %d belongs to owner %d",
				event.Sequence,
				event.Owner,
			)
		}
		switch event.Kind {
		case shared.EventInputPress,
			shared.EventInputRelease,
			shared.EventInputRepeat:
			key, known := guest.InputKeyCode(event.Control)
			if !known {
				r.tracef(
					"java_input_drop:control=%q:kind=%s",
					event.Control,
					event.Kind,
				)
				break
			}
			var (
				queued bool
				err    error
			)
			if event.Kind == shared.EventInputRepeat {
				queued, err = r.QueueKeyRepeat(int32(key))
			} else {
				queued, err = r.QueueKeyEvent(
					event.Kind == shared.EventInputPress,
					int32(key),
				)
			}
			if err != nil {
				return fmt.Errorf(
					"deliver shared KTF input %q: %w",
					event.Control,
					err,
				)
			}
			if !queued {
				// A press or a release carries state the title must see, so
				// leave it at the head and retry on the next drain. A repeat
				// does not: it is the periodic "still held" signal, and the
				// next one is already on its way. Dropping it is what keeps a
				// held key from filling the queue faster than a busy card can
				// take it - every held key emits a repeat per period whether
				// or not the previous one was consumed, and an undeliverable
				// one at the head blocks every later event behind it,
				// including the lifecycle records each quantum writes. Random
				// key fuzzing reached that on 133 of 218 KTF titles.
				if event.Kind != shared.EventInputRepeat {
					return nil
				}
				r.tracef("java_input_repeat_drop:control=%q", event.Control)
			}
		case shared.EventAudioComplete:
			if instance, listener, handled := r.CompleteJavaMedia(event.ServiceID); handled && listener != 0 {
				// PlayListener.playUpdate returns void, not boolean: the
				// SPH-W8300 firmware name table carries exactly one Clip-taking
				// playUpdate and it reads (Lorg/kwis/msp/media/Clip;II)V.
				// resolveJavaMethod matches descriptors exactly, so a Z here
				// misses the listener's own method and faults the title on every
				// completion instead of delivering the callback.
				if err := r.QueueJavaVirtual(
					listener,
					"playUpdate",
					"(Lorg/kwis/msp/media/Clip;II)V",
					instance,
					uint32(guest.WIPIMediaEnd),
					0,
				); err != nil {
					return fmt.Errorf(
						"queue KTF PlayListener completion: %w",
						err,
					)
				}
			}
			for handle, serviceID := range r.wipicMediaServices {
				if serviceID == event.ServiceID {
					if clip := r.wipicMediaClips[handle]; clip != nil && !clip.repeat {
						clip.state = 0
						clip.rewindPending = true
						clip.endedUnstopped = true
						r.tracef("wipic_media_complete:handle=0x%08x", handle)
						if clip.callback != 0 {
							r.pendingMediaCallbacks = append(r.pendingMediaCallbacks,
								ktfPendingMediaCallback{handle: handle, event: guest.WIPIMediaEnd})
						}
					}
					break
				}
			}
		}
		popped, ok := r.Services.Events.PopReady(now)
		if !ok || popped.Sequence != event.Sequence {
			return fmt.Errorf(
				"KTF service event queue changed while delivering event %d",
				event.Sequence,
			)
		}
	}
}

func (r *Runtime) nextRunnableTask() *Task {
	if len(r.Tasks) == 0 {
		return nil
	}
	for offset := range r.Tasks {
		index := (r.taskCursor + offset) % len(r.Tasks)
		task := r.Tasks[index]
		if task.joinThread != 0 && !r.javaThreadAlive(task.joinThread) {
			task.joinThread = 0
		}
		if task.startBlocker != nil &&
			(task.startBlocker.Done || task.startBlocker.childStartGrace == 0) {
			task.startBlocker = nil
		}
		if task.WakeAtMS != 0 && task.WakeAtMS <= r.TickMS {
			task.WakeAtMS = 0
			task.monitorWait = 0
		}
		if !task.Done && task.startBlocker == nil && task.joinThread == 0 &&
			task.monitorWait == 0 && task.WakeAtMS == 0 && !task.waitsForSerialPaint() &&
			r.canRunJavaTimerTask(task) {
			r.taskCursor = (index + 1) % len(r.Tasks)
			return task
		}
	}
	return nil
}

func (r *Runtime) hasRunnableTask() bool {
	for _, task := range r.Tasks {
		if task.joinThread != 0 && !r.javaThreadAlive(task.joinThread) {
			task.joinThread = 0
		}
		if task.startBlocker != nil &&
			(task.startBlocker.Done || task.startBlocker.childStartGrace == 0) {
			task.startBlocker = nil
		}
		if task.WakeAtMS != 0 && task.WakeAtMS <= r.TickMS {
			task.WakeAtMS = 0
			task.monitorWait = 0
		}
		if !task.Done && task.startBlocker == nil && task.joinThread == 0 &&
			task.monitorWait == 0 && task.WakeAtMS == 0 && !task.waitsForSerialPaint() &&
			r.canRunJavaTimerTask(task) {
			return true
		}
	}
	return false
}

// HasRunnableTask reports whether any task can execute at the current mirrored
// tick. The machine driver uses it to tell "the guest is busy" apart from "the
// guest is waiting for its next timer deadline", because only the second case
// may move the clock forward inside a presentation quantum.
func (r *Runtime) HasRunnableTask() bool {
	return r.hasRunnableTask()
}

func (r *Runtime) canRunJavaTimerTask(task *Task) bool {
	if task.timerOwner == 0 {
		return true
	}
	// A Timer owns one worker. A callback keeps that worker through sleep,
	// wait and budget yields; scheduling its successor does not start a second
	// invocation. Among callbacks that have not started, deadlines take priority
	// over the scheduler's rotating task cursor.
	var next *Task
	for _, other := range r.Tasks {
		if other.Done || other.timerOwner != task.timerOwner {
			continue
		}
		if next == nil ||
			(other.timerStarted && !next.timerStarted) ||
			(other.timerStarted == next.timerStarted && other.timerDeadlineMS < next.timerDeadlineMS) {
			next = other
		}
	}
	return next == task
}

// NextWakeWithin reports how much guest time has to pass before a sleeping task
// becomes runnable, when that happens no later than limit. ok is false when no
// task wakes inside the window.
//
// A KTF title paces itself by polling System.currentTimeMillis and sleeping in
// short steps. The mirrored tick only moved once per presentation quantum, so
// every such wait was rounded up to a whole 16.667 ms quantum and settings that
// ask for 40 ms and 50 ms frames produced exactly the same frame rate. Reporting
// the next deadline lets the driver stop the clock on it instead.
func (r *Runtime) NextWakeWithin(limit time.Duration) (time.Duration, bool) {
	if limit <= 0 {
		return 0, false
	}
	limitMS := uint64(limit / time.Millisecond)
	if limitMS == 0 {
		return 0, false
	}
	best := uint64(0)
	found := false
	for _, task := range r.Tasks {
		if task == nil || task.Done || task.startBlocker != nil ||
			task.joinThread != 0 || !r.canRunJavaTimerTask(task) {
			continue
		}
		// A zero deadline is a running task and the maximum is a task parked
		// until something other than the clock releases it.
		if task.WakeAtMS == 0 || task.WakeAtMS == ^uint64(0) {
			continue
		}
		if task.WakeAtMS <= r.TickMS {
			continue
		}
		delta := task.WakeAtMS - r.TickMS
		if delta > limitMS {
			continue
		}
		if !found || delta < best {
			best = delta
			found = true
		}
	}
	if !found {
		return 0, false
	}
	return time.Duration(best) * time.Millisecond, true
}

// TraceQuantumStep records one sub-quantum clock advance so a pacing question
// can be answered from a debug snapshot rather than a rebuild.
func (r *Runtime) TraceQuantumStep(step time.Duration) {
	r.tracef(
		"ktf_quantum_step:advance_ms=%d:tick_ms=%d",
		step/time.Millisecond,
		r.TickMS,
	)
}

// recordIsolatedTaskFault keeps the diagnostic for one isolated unhandled Java
// exception so the debug snapshot can surface it (issue #152). The bound caps a
// pathological title that keeps throwing from growing the slice without limit;
// the newest faults are the ones a report needs.
func (r *Runtime) recordIsolatedTaskFault(
	taskIndex int,
	unhandled *ktfUnhandledJavaException,
) {
	const maxIsolatedTaskFaults = 16
	fault := KTFIsolatedTaskFault{
		TaskIndex: taskIndex,
		Class:     unhandled.name,
		Context:   unhandled.Context,
	}
	if len(r.IsolatedTaskFaults) >= maxIsolatedTaskFaults {
		copy(r.IsolatedTaskFaults, r.IsolatedTaskFaults[1:])
		r.IsolatedTaskFaults[len(r.IsolatedTaskFaults)-1] = fault
		return
	}
	r.IsolatedTaskFaults = append(r.IsolatedTaskFaults, fault)
}

func (r *Runtime) hasLiveTask() bool {
	for _, task := range r.Tasks {
		if task != nil && !task.Done {
			return true
		}
	}
	return false
}

func (r *Runtime) saveTaskContext(task *Task) error {
	fast, hasFast := r.CPU.(cpu.ExecutionContextBackend)
	if hasFast {
		contextData, err := fast.SaveExecutionContext(task.executionContext)
		if err == nil {
			task.executionContext = contextData
			task.contextDirty = true
		} else if !errors.Is(err, cpu.ErrExecutionContextUnavailable) {
			return err
		} else {
			hasFast = false
		}
	}
	if !hasFast {
		contextData, err := r.CPU.SaveContext()
		if err != nil {
			return err
		}
		task.Context = contextData
		task.executionContext = nil
		task.contextDirty = false
	}
	var err error
	if r.exceptionContext != 0 {
		task.exceptionFrame, err = r.ReadU32(r.exceptionContext + 8*4)
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) restoreTaskContext(task *Task) error {
	fast, hasFast := r.CPU.(cpu.ExecutionContextBackend)
	if hasFast && task.executionContext != nil {
		if err := fast.RestoreExecutionContext(task.executionContext); err == nil {
			return nil
		} else if !errors.Is(err, cpu.ErrExecutionContextUnavailable) {
			return err
		}
	}
	if task.contextDirty {
		if err := r.materializeTaskContext(task); err != nil {
			return err
		}
	}
	if err := r.CPU.RestoreContext(task.Context); err != nil {
		return err
	}
	if hasFast {
		contextData, err := fast.SaveExecutionContext(task.executionContext)
		if err == nil {
			task.executionContext = contextData
			return nil
		}
		if !errors.Is(err, cpu.ErrExecutionContextUnavailable) {
			return err
		}
	}
	return nil
}

func (r *Runtime) materializeTaskContext(task *Task) error {
	if task == nil || !task.contextDirty {
		return nil
	}
	fast, ok := r.CPU.(cpu.ExecutionContextBackend)
	if !ok || task.executionContext == nil {
		return errors.New("KTF task has no serializable execution context")
	}
	contextData, err := fast.MarshalExecutionContext(
		task.executionContext,
		task.Context[:0],
	)
	if err != nil {
		return err
	}
	task.Context = contextData
	task.contextDirty = false
	return nil
}

func (r *Runtime) restoreTaskExceptionFrame(task *Task) error {
	if r.exceptionContext == 0 {
		return nil
	}
	return r.WriteU32(r.exceptionContext+8*4, task.exceptionFrame)
}

func (r *Runtime) applyJavaExceptionUnwind(
	unwind *ktfJavaExceptionUnwind,
) (uint32, cpu.Mode, error) {
	if unwind == nil || unwind.Target.contextBase == 0 ||
		unwind.Target.restore == 0 {
		return 0, cpu.ModeARM, errors.New("invalid KTF Java exception unwind")
	}
	if err := r.CPU.WriteRegister(
		cpu.RegisterR0,
		unwind.Target.contextBase,
	); err != nil {
		return 0, cpu.ModeARM, err
	}
	if err := r.CPU.WriteRegister(
		cpu.RegisterR1,
		unwind.Target.handler,
	); err != nil {
		return 0, cpu.ModeARM, err
	}
	pc := unwind.Target.restore &^ 1
	mode := cpu.ModeARM
	if unwind.Target.restore&1 != 0 {
		mode = cpu.ModeThumb
	}
	if err := r.CPU.WriteRegister(cpu.RegisterPC, pc); err != nil {
		return 0, cpu.ModeARM, err
	}
	if err := r.CPU.WriteRegister(
		cpu.RegisterCPSR,
		ModeStatus(unwind.Target.restore),
	); err != nil {
		return 0, cpu.ModeARM, err
	}
	r.tracef(
		"java_exception_unwind:context=0x%08x:handler=0x%08x:restore=0x%08x",
		unwind.Target.contextBase,
		unwind.Target.handler,
		unwind.Target.restore,
	)
	return pc, mode, nil
}

func ktfWIPICGraphicsPostEvent(
	_ context.Context,
	runtime *Runtime,
) (uint32, error) {
	values, err := readKTFWIPICParameters(runtime, 4, "post-event")
	if err != nil {
		return 0, err
	}
	data := make([]byte, 16)
	for index, value := range values {
		binary.LittleEndian.PutUint32(data[index*4:], value)
	}
	_, err = runtime.Services.Events.Enqueue(shared.Event{
		At:    runtime.Services.Clock.Monotonic(),
		Kind:  shared.EventApplication,
		Owner: runtime.ServiceOwner,
		Name:  "wipic.graphics",
		Value: int64(int32(values[0])),
		Data:  data,
	})
	if errors.Is(err, shared.ErrLimitExceeded) {
		return guest.WIPIReturnCode(guest.WIPINoMemory), nil
	}
	return 0, err
}
