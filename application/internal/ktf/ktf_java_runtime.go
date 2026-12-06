package ktf

import (
	"context"
	"errors"
	"fmt"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"path"
	"strings"
)

func (r *Runtime) handleClassMethod(
	ctx context.Context,
	name, descriptor string,
) (uint32, error) {
	switch name + descriptor {
	case "<init>()V":
		return 0, nil
	case "getName()Ljava/lang/String;":
		classObject, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		classAddress, err := r.javaClassObjectTarget(classObject)
		if err != nil {
			return 0, err
		}
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			return 0, err
		}
		return r.NewJavaString(strings.ReplaceAll(class.Name, "/", "."))
	case "isAssignableFrom(Ljava/lang/Class;)Z":
		expectedObject, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		expected, err := r.javaClassObjectTarget(expectedObject)
		if err != nil {
			return 0, err
		}
		actualObject, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		actual, err := r.javaClassObjectTarget(actualObject)
		if err != nil {
			return 0, err
		}
		for depth := 0; actual != 0; depth++ {
			if depth >= 256 {
				return 0, errors.New("KTF Java class hierarchy exceeds limit")
			}
			if actual == expected {
				return 1, nil
			}
			class, inspectErr := r.InspectJavaClass(actual)
			if inspectErr != nil {
				return 0, inspectErr
			}
			actual = class.Parent
		}
		return 0, nil
	case "getResourceAsStream(Ljava/lang/String;)Ljava/io/InputStream;":
		classObject, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		nameAddress, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		className := ""
		if classAddress, classErr := r.javaClassObjectTarget(classObject); classErr == nil {
			if class, inspectErr := r.InspectJavaClass(classAddress); inspectErr == nil {
				className = class.Name
			}
		}
		candidates := javaClassResourceCandidates(className, r.javaText(nameAddress))
		if len(candidates) == 0 {
			return 0, nil
		}
		resourceName := candidates[0]
		var data []byte
		var ok bool
		for _, candidate := range candidates {
			data, ok = r.Pkg.Resources[candidate]
			if !ok {
				for name, payload := range r.Pkg.Resources {
					if strings.EqualFold(name, candidate) {
						candidate, data, ok = name, payload, true
						break
					}
				}
			}
			if ok {
				resourceName = candidate
				break
			}
		}
		r.tracef(
			"java_resource:%s:class=%s:found=%t:size=%d",
			resourceName,
			className,
			ok,
			len(data),
		)
		if !ok {
			return 0, nil
		}
		// A resource is read from memory, and titles that run on the
		// handset cast this stream to ByteArrayInputStream, so that is the
		// class it has to be.
		classAddress, err := r.EnsureJavaClass("java/io/ByteArrayInputStream")
		if err != nil {
			return 0, err
		}
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			return 0, err
		}
		instance, err := r.NewJavaInstanceForClass(class)
		if err != nil {
			return 0, err
		}
		r.inputStreams[instance] = &ktfInputStream{data: data}
		return instance, nil
	case "forName(Ljava/lang/String;)Ljava/lang/Class;":
		nameAddress, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		if nameAddress == 0 {
			return 0, r.raiseHostJavaException(
				"java/lang/NullPointerException",
			)
		}
		className := strings.ReplaceAll(r.javaText(nameAddress), ".", "/")
		if className == "" {
			return 0, r.raiseHostJavaException(
				"java/lang/ClassNotFoundException",
			)
		}
		classAddress := r.JavaClasses[className]
		if classAddress == 0 {
			if _, hostClass := HostJavaClassSpecs[className]; hostClass {
				classAddress, err = r.EnsureJavaClass(className)
				if err != nil {
					return 0, err
				}
			} else {
				class, loadErr := r.LoadClass(ctx, className)
				if loadErr != nil {
					r.tracef(
						"java_class_for_name:%s:found=false",
						className,
					)
					return 0, r.raiseHostJavaException(
						"java/lang/ClassNotFoundException",
					)
				}
				classAddress = class.Address
			}
		}
		r.tracef("java_class_for_name:%s:found=true", className)
		return r.javaClassObject(classAddress)
	case "isArray()Z", "isInterface()Z":
		classObject, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		classAddress, err := r.javaClassObjectTarget(classObject)
		if err != nil {
			return 0, err
		}
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			return 0, err
		}
		if name == "isArray" {
			return boolWord(strings.HasPrefix(class.Name, "[")), nil
		}
		return boolWord(class.AccessFlags&0x0200 != 0), nil
	case "isInstance(Ljava/lang/Object;)Z":
		classObject, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		expected, err := r.javaClassObjectTarget(classObject)
		if err != nil {
			return 0, err
		}
		object, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		if object == 0 {
			return 0, nil
		}
		actual, err := r.ReadU32(object + 4)
		if err != nil {
			return 0, err
		}
		for depth := 0; actual != 0; depth++ {
			if depth >= 256 {
				return 0, errors.New("KTF Java class hierarchy exceeds limit")
			}
			if actual == expected {
				return 1, nil
			}
			class, inspectErr := r.InspectJavaClass(actual)
			if inspectErr != nil {
				return 0, nil
			}
			actual = class.Parent
		}
		return 0, nil
	case "newInstance()Ljava/lang/Object;":
		classObject, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		classAddress, err := r.javaClassObjectTarget(classObject)
		if err != nil {
			return 0, err
		}
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			return 0, err
		}
		if class.AccessFlags&0x0600 != 0 {
			return 0, r.raiseHostJavaException(
				"java/lang/InstantiationException",
			)
		}
		if !r.hostJavaClass[class.Address] && class.AccessFlags&0x0001 == 0 {
			return 0, r.raiseHostJavaException(
				"java/lang/IllegalAccessException",
			)
		}
		constructor, found := findKTFDeclaredJavaMethod(class, "<init>", "()V")
		if !found {
			return 0, r.raiseHostJavaException(
				"java/lang/InstantiationException",
			)
		}
		if !r.hostJavaClass[class.Address] && constructor.AccessFlags&0x0001 == 0 {
			return 0, r.raiseHostJavaException(
				"java/lang/IllegalAccessException",
			)
		}
		instance, err := r.NewJavaInstanceForClass(class)
		if err != nil {
			return 0, err
		}
		if _, invokeErr := r.invokeJavaVirtual(
			ctx,
			instance,
			"<init>",
			"()V",
		); invokeErr != nil {
			return 0, invokeErr
		}
		return instance, nil
	case "toString()Ljava/lang/String;":
		classObject, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		classAddress, err := r.javaClassObjectTarget(classObject)
		if err != nil {
			return 0, err
		}
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			return 0, err
		}
		return r.NewJavaString(
			"class " + strings.ReplaceAll(class.Name, "/", "."),
		)
	default:
		return 0, nil
	}
}

// Class.getResourceAsStream uses the declaring class's package for a relative
// name. Keep a root fallback because some WIPI titles omit the leading slash
// even for resources placed at the JAR root.
func javaClassResourceCandidates(className, requested string) []string {
	// A script may concatenate a NUL-terminated token with a suffix,
	// producing a name such as "scenario/logo\x00.txt".
	requested = strings.ReplaceAll(requested, "\x00", "")
	requested = strings.ReplaceAll(requested, `\`, "/")
	absolute := strings.HasPrefix(requested, "/")
	name := path.Clean(strings.TrimPrefix(requested, "/"))
	if name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return nil
	}
	if !absolute && className != "" {
		if dir := path.Dir(className); dir != "." {
			return []string{path.Join(dir, name), name}
		}
	}
	return []string{name}
}

func (r *Runtime) javaClassObject(classAddress uint32) (uint32, error) {
	if classAddress == 0 {
		return 0, nil
	}
	if object := r.javaClassObjs[classAddress]; object != 0 {
		return object, nil
	}
	classClassAddress, err := r.EnsureJavaClass("java/lang/Class")
	if err != nil {
		return 0, err
	}
	classClass, err := r.InspectJavaClass(classClassAddress)
	if err != nil {
		return 0, err
	}
	object, err := r.NewJavaInstanceForClass(classClass)
	if err != nil {
		return 0, err
	}
	r.javaClassObjs[classAddress] = object
	r.classObjTarget[object] = classAddress
	return object, nil
}

func (r *Runtime) javaClassObjectTarget(object uint32) (uint32, error) {
	if object == 0 {
		return 0, errors.New("KTF java.lang.Class instance is null")
	}
	if target := r.classObjTarget[object]; target != 0 {
		return target, nil
	}
	return 0, fmt.Errorf("unknown KTF java.lang.Class instance 0x%08x", object)
}

func (r *Runtime) waitJavaObject(object uint32, millis int64, nanos int32) error {
	if object == 0 {
		return r.raiseHostJavaException("java/lang/NullPointerException")
	}
	if millis < 0 || nanos < 0 || nanos > 999_999 {
		return r.raiseHostJavaException("java/lang/IllegalArgumentException")
	}
	if !r.DeferThreads || r.activeTask == nil {
		return nil
	}
	delay := uint64(millis)
	if nanos != 0 && delay != ^uint64(0) {
		// Object.wait rounds a positive nanosecond remainder up to the next
		// millisecond on the millisecond scheduler.
		delay++
	}
	r.activeTask.monitorWait = object
	r.activeTask.WakeAtMS = 0
	if delay != 0 {
		if delay > ^uint64(0)-r.TickMS {
			r.activeTask.WakeAtMS = ^uint64(0)
		} else {
			r.activeTask.WakeAtMS = r.TickMS + delay
		}
	}
	r.yieldRequested = true
	r.tracef(
		"java_object_wait:object=0x%08x:wake_at_ms=%d",
		object,
		r.activeTask.WakeAtMS,
	)
	return nil
}

func (r *Runtime) notifyJavaObject(object uint32, all bool) error {
	if object == 0 {
		return r.raiseHostJavaException("java/lang/NullPointerException")
	}
	woken := 0
	for _, task := range r.Tasks {
		if task == nil || task.Done || task.monitorWait != object {
			continue
		}
		task.monitorWait = 0
		task.WakeAtMS = 0
		woken++
		if !all {
			break
		}
	}
	r.tracef("java_object_notify:object=0x%08x:all=%t:woken=%d", object, all, woken)
	return nil
}

const (
	ktfThreadPriorityFieldOffset = uint32(4)
	ktfThreadStateFieldOffset    = uint32(8)
	ktfThreadStateNew            = uint32(0)
	ktfThreadStateStarted        = uint32(1)
)

func (r *Runtime) javaThreadField(thread, offset uint32) (uint32, error) {
	if thread == 0 {
		return 0, r.raiseHostJavaException("java/lang/NullPointerException")
	}
	fields, err := r.ReadU32(thread)
	if err != nil {
		return 0, err
	}
	return r.ReadU32(fields + offset)
}

func (r *Runtime) writeJavaThreadField(thread, offset, value uint32) error {
	if thread == 0 {
		return r.raiseHostJavaException("java/lang/NullPointerException")
	}
	fields, err := r.ReadU32(thread)
	if err != nil {
		return err
	}
	return r.WriteU32(fields+offset, value)
}

func (r *Runtime) initializeJavaThread(thread uint32) error {
	if err := r.writeJavaThreadField(thread, ktfThreadPriorityFieldOffset, 5); err != nil {
		return err
	}
	return r.writeJavaThreadField(thread, ktfThreadStateFieldOffset, ktfThreadStateNew)
}

// javaThreadAlive derives liveness from scheduler state rather than retaining
// a stale boolean after a task slot is recycled. Pending starts count as alive
// too: start() has returned and the VM has accepted the thread for execution.
func (r *Runtime) javaThreadAlive(thread uint32) bool {
	if thread == 0 {
		return false
	}
	for _, task := range r.Tasks {
		if task == nil || task.Done {
			continue
		}
		if task.javaThread == thread ||
			(task.javaThread == 0 && r.currentThread == thread) {
			return true
		}
	}
	for _, call := range r.PendingJavaCalls {
		if call.name == "run" && call.descriptor == "()V" &&
			r.javaThreadFor(call.instance) == thread {
			return true
		}
	}
	return r.executionDepth != 0 && r.currentThread == thread
}

func (r *Runtime) activeJavaThreadCount() uint32 {
	threads := make(map[uint32]bool)
	const anonymousMain = ^uint32(0)
	for _, task := range r.Tasks {
		if task == nil || task.Done {
			continue
		}
		thread := task.javaThread
		if thread == 0 {
			thread = r.currentThread
			if thread == 0 {
				thread = anonymousMain
			}
		}
		threads[thread] = true
	}
	for _, call := range r.PendingJavaCalls {
		if call.name == "run" && call.descriptor == "()V" {
			threads[r.javaThreadFor(call.instance)] = true
		}
	}
	if r.executionDepth != 0 && r.currentThread != 0 {
		threads[r.currentThread] = true
	}
	delete(threads, 0)
	return uint32(len(threads))
}

func (r *Runtime) handleThreadMethod(
	ctx context.Context,
	name, descriptor string,
) (uint32, error) {
	switch name + descriptor {
	case "<init>()V", "<init>(Z)V":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		return 0, r.initializeJavaThread(thread)
	case "<init>(Ljava/lang/Runnable;)V":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		target, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		r.ThreadTargets[thread] = target
		return 0, r.initializeJavaThread(thread)
	case "start()V":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		state, err := r.javaThreadField(thread, ktfThreadStateFieldOffset)
		if err != nil {
			return 0, err
		}
		if state != ktfThreadStateNew {
			return 0, r.raiseHostJavaException("java/lang/IllegalThreadStateException")
		}
		if err := r.writeJavaThreadField(
			thread,
			ktfThreadStateFieldOffset,
			ktfThreadStateStarted,
		); err != nil {
			return 0, err
		}
		if r.DeferThreads {
			target := r.ThreadTargets[thread]
			if target == 0 {
				target = thread
			}
			// A start with no free task slot waits for one. Killing the title
			// instead is the worst of the three things a VM could do here, and
			// it is what random key input reached on 리얼타짜맞고: the title
			// starts a network thread per attempt, those threads never end,
			// and the seventeenth start took the whole title down.
			if !r.hasBackgroundJavaTaskCapacity() {
				if len(r.PendingJavaCalls) >= ktfMaxPendingJavaCalls {
					return 0, fmt.Errorf(
						"KTF pending Java call limit %d reached",
						ktfMaxPendingJavaCalls,
					)
				}
				r.PendingJavaCalls = append(
					r.PendingJavaCalls,
					ktfPendingJavaCall{
						instance:   target,
						name:       "run",
						descriptor: "()V",
					},
				)
				r.tracef(
					"java_thread_start_defer_full:thread=0x%08x:pending=%d",
					thread,
					len(r.PendingJavaCalls),
				)
				return 0, nil
			}
			task, err := r.queueJavaVirtualTask(target, "run", "()V")
			if err != nil {
				return 0, err
			}
			task.javaThread = thread
			r.deferStartedThread(task)
			return 0, nil
		}
		previous := r.currentThread
		r.currentThread = thread
		_, invokeErr := r.invokeJavaVirtual(ctx, thread, "run", "()V")
		r.currentThread = previous
		return 0, invokeErr
	case "run()V":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		target := r.ThreadTargets[thread]
		if target == 0 {
			return 0, nil
		}
		return r.invokeJavaVirtual(ctx, target, "run", "()V")
	case "join()V":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		if r.DeferThreads && r.activeTask != nil && r.javaThreadAlive(thread) {
			r.activeTask.joinThread = thread
			r.yieldRequested = true
		}
		return 0, nil
	case "setPriority(I)V":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		priority, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		if priority < 1 || priority > 10 {
			return 0, r.raiseHostJavaException("java/lang/IllegalArgumentException")
		}
		return 0, r.writeJavaThreadField(thread, ktfThreadPriorityFieldOffset, priority)
	case "sleep(J)V":
		low, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		high, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		millis := int64(uint64(high)<<32 | uint64(low))
		if millis < 0 {
			return r.raiseJavaException("java/lang/IllegalArgumentException", 0)
		}
		if r.DeferThreads {
			if r.activeTask != nil && millis != 0 {
				delay := uint64(millis)
				if delay > ^uint64(0)-r.TickMS {
					r.activeTask.WakeAtMS = ^uint64(0)
				} else {
					r.activeTask.WakeAtMS = r.TickMS + delay
				}
				r.tracef(
					"java_thread_sleep:duration_ms=%d:wake_at_ms=%d",
					millis,
					r.activeTask.WakeAtMS,
				)
			}
			r.yieldRequested = true
		}
		return 0, nil
	case "yield()V":
		if r.DeferThreads {
			r.yieldRequested = true
		}
		return 0, nil
	case "isAlive()Z":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		// This exact client waits for its sleeping startup task before painting.
		if r.mainThreadLivenessCompat && len(r.Tasks) != 0 &&
			r.Tasks[0] != nil && r.Tasks[0].javaThread == thread &&
			r.activeTask != r.Tasks[0] {
			return 0, nil
		}
		if r.javaThreadAlive(thread) {
			return 1, nil
		}
		return 0, nil
	case "currentThread()Ljava/lang/Thread;":
		// A started thread has to see its own java/lang/Thread here. A title
		// that guards its loop with `if (Thread.currentThread() != this.worker)
		// return;` otherwise leaves run() on its first instruction and every
		// thread it owns ends: 라피스라줄리 stopped on a black screen that way,
		// with all three of its tasks finished (issue #147).
		if r.activeTask != nil && r.activeTask.javaThread != 0 {
			return r.activeTask.javaThread, nil
		}
		if r.currentThread != 0 {
			return r.currentThread, nil
		}
		classAddress, err := r.EnsureJavaClass("java/lang/Thread")
		if err != nil {
			return 0, err
		}
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			return 0, err
		}
		r.currentThread, err = r.NewJavaInstanceForClass(class)
		if err != nil {
			return 0, err
		}
		if err := r.initializeJavaThread(r.currentThread); err != nil {
			return 0, err
		}
		if err := r.writeJavaThreadField(
			r.currentThread,
			ktfThreadStateFieldOffset,
			ktfThreadStateStarted,
		); err != nil {
			return 0, err
		}
		return r.currentThread, nil
	case "activeCount()I":
		return r.activeJavaThreadCount(), nil
	case "getPriority()I":
		thread, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		priority, err := r.javaThreadField(thread, ktfThreadPriorityFieldOffset)
		if err != nil {
			return 0, err
		}
		if priority == 0 {
			priority = 5
		}
		return priority, nil
	case "toString()Ljava/lang/String;":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		priority, err := r.javaThreadField(instance, ktfThreadPriorityFieldOffset)
		if err != nil {
			return 0, err
		}
		if priority == 0 {
			priority = 5
		}
		return r.NewJavaString(fmt.Sprintf("Thread[Thread-%08x,%d]", instance, priority))
	default:
		return 0, nil
	}
}

func (r *Runtime) handleDisplayMethod(
	ctx context.Context,
	name, descriptor string,
) (uint32, error) {
	switch name + descriptor {
	case "<init>(Lorg/kwis/msp/lcdui/Jlet;Lorg/kwis/msp/lcdui/DisplayProxy;)V":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		if instance == 0 {
			return 0, errors.New("initialize KTF Display: instance is null")
		}
		if r.DefaultDisplay == 0 {
			r.DefaultDisplay = instance
		}
		return 0, nil
	case "getDisplay(Ljava/lang/String;)Lorg/kwis/msp/lcdui/Display;",
		"getDefaultDisplay()Lorg/kwis/msp/lcdui/Display;":
		return r.ensureDefaultDisplay()
	case "isDoubleBuffered()Z":
		return 1, nil
	case "getDockedCard()Lorg/kwis/msp/lcdui/Card;":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		return r.DisplayCards[instance], nil
	case "pushCard(Lorg/kwis/msp/lcdui/Card;)V":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		card, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		wasDirty := r.dirtyCards[card]
		r.tracef(
			"java_display_push_card:card=0x%08x:dirty=%t:tasks=%d",
			card,
			wasDirty,
			len(r.Tasks),
		)
		r.DisplayCards[instance] = card
		if card == 0 {
			return 0, nil
		}
		r.dirtyCards[card] = true
		if r.DeferThreads && r.activeTask != nil {
			r.deferCardPaint(r.activeTask, card, true)
			return 0, nil
		}
		if err := r.notifyCardShown(ctx, card, true); err != nil {
			return 0, err
		}
		if err := r.paintCard(ctx, card); err != nil {
			var unhandled *ktfUnhandledJavaException
			if !errors.As(err, &unhandled) {
				return 0, err
			}
			r.paintInitializedCards[card] = true
			r.tracef(
				"java_initial_paint_discard:%s:card=0x%08x",
				unhandled.name,
				card,
			)
		}
		return 0, nil
	case "removeAllCards()V":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		delete(r.DisplayCards, instance)
		return 0, nil
	case "getWidth()I":
		return r.DisplayWidth(), nil
	case "getHeight()I":
		// Default Cards are sized to this logical Display. An opaque
		// annunciator reserves rows here, but not in the physical framebuffer.
		return r.DefaultCardHeight(), nil
	case "callSerially(Ljava/lang/Runnable;)V",
		"callSerially(Ljava/lang/Runnable;I)V":
		runnable, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		if runnable == 0 {
			return 0, nil
		}
		if r.DeferThreads {
			return 0, r.queueSerialRunnable(runnable)
		}
		return r.invokeJavaVirtual(ctx, runnable, "run", "()V")
	case "getGameAction(I)I":
		key, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		return ktfGameAction(int32(key)), nil
	case "getKeyCode(I)I":
		action, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		return uint32(ktfGameKeyCode(int32(action))), nil
	case "getKeyName(I)Ljava/lang/String;":
		key, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		return r.NewJavaString(ktfKeyName(int32(key)))
	case "countCard()I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		if r.DisplayCards[instance] != 0 {
			return 1, nil
		}
		return 0, nil
	case "popCard()Lorg/kwis/msp/lcdui/Card;":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		card := r.DisplayCards[instance]
		delete(r.DisplayCards, instance)
		r.tracef("java_display_pop_card:card=0x%08x", card)
		return card, nil
	case "removeCard(Lorg/kwis/msp/lcdui/Card;)Z":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		card, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		if card != 0 && r.DisplayCards[instance] == card {
			delete(r.DisplayCards, instance)
			r.tracef("java_display_remove_card:card=0x%08x", card)
			return 1, nil
		}
		return 0, nil
	case "setDockedCard(Lorg/kwis/msp/lcdui/Card;I)V":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		card, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		r.DisplayCards[instance] = card
		if card != 0 {
			r.dirtyCards[card] = true
		}
		return 0, nil
	case "flush()V", "where()V":
		return 0, nil
	case "setJletEventListener(Lorg/kwis/msp/lcdui/JletEventListener;)V":
		listener, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		r.jletEventListeners = r.jletEventListeners[:0]
		if listener != 0 {
			r.jletEventListeners = append(r.jletEventListeners, listener)
		}
		return 0, nil
	case "addJletEventListener(Lorg/kwis/msp/lcdui/JletEventListener;)V":
		listener, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		if listener == 0 {
			return 0, nil
		}
		for _, existing := range r.jletEventListeners {
			if existing == listener {
				return 0, nil
			}
		}
		r.jletEventListeners = append(r.jletEventListeners, listener)
		return 0, nil
	case "removeJletEventListener(Lorg/kwis/msp/lcdui/JletEventListener;)V":
		listener, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		for index, existing := range r.jletEventListeners {
			if existing != listener {
				continue
			}
			copy(r.jletEventListeners[index:], r.jletEventListeners[index+1:])
			r.jletEventListeners = r.jletEventListeners[:len(r.jletEventListeners)-1]
			break
		}
		return 0, nil
	case "grabKey(ILorg/kwis/msp/lcdui/JletEventListener;)V":
		key, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		listener, err := r.parameter(3)
		if err != nil {
			return 0, err
		}
		if listener != 0 {
			if _, grabbed := r.grabbedKeys[int32(key)]; !grabbed {
				r.grabbedKeys[int32(key)] = listener
			}
		}
		return 0, nil
	case "ungrabKey(I)V":
		key, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		delete(r.grabbedKeys, int32(key))
		return 0, nil
	case "isColor()Z":
		return 1, nil
	case "numColors()I":
		return 65536, nil
	case "getBitsPerPixel()I":
		return 16, nil
	case "hasPointerEvents()Z", "hasPointerMotionEvents()Z":
		return 0, nil
	case "hasRepeatEvents()Z":
		return 1, nil
	default:
		return 0, nil
	}
}

func ktfGameAction(key int32) uint32 {
	switch key {
	case -1:
		return 1 // EventQueue.UP
	case -2:
		return 6 // EventQueue.DOWN
	case -3:
		return 2 // EventQueue.LEFT
	case -4:
		return 5 // EventQueue.RIGHT
	case -5:
		return 8 // EventQueue.FIRE
	case -6:
		return 90 // EventQueue.SOFT1
	case -7:
		return 91 // EventQueue.SOFT2
	case -8:
		return 92 // EventQueue.SOFT3
	case -13:
		return 96 // EventQueue.SIDE_UP
	case -14:
		return 97 // EventQueue.SIDE_DOWN
	case -15:
		return 98 // EventQueue.SIDE_SEL
	case -16:
		return 99 // EventQueue.CLEAR
	default:
		if key < 0 {
			// Handset keys outside the game-action set - SEND, END, POWER,
			// and the flip keys - have no game action at all. Reporting the
			// raw negative key code lets a title index its key-state array
			// with it, so report "no game action" the way the rest of the
			// WIPI surface does.
			return 0
		}
		return uint32(key)
	}
}

func ktfGameKeyCode(action int32) int32 {
	switch action {
	case 1: // EventQueue.UP
		return -1
	case 6: // EventQueue.DOWN
		return -2
	case 2: // EventQueue.LEFT
		return -3
	case 5: // EventQueue.RIGHT
		return -4
	case 8: // EventQueue.FIRE
		return -5
	case 90: // EventQueue.SOFT1
		return -6
	case 91: // EventQueue.SOFT2
		return -7
	case 92: // EventQueue.SOFT3
		return -8
	case 96: // EventQueue.SIDE_UP
		return -13
	case 97: // EventQueue.SIDE_DOWN
		return -14
	case 98: // EventQueue.SIDE_SEL
		return -15
	case 99: // EventQueue.CLEAR
		return -16
	default:
		return action
	}
}

func ktfKeyName(key int32) string {
	switch key {
	case -1:
		return "UP"
	case -2:
		return "DOWN"
	case -3:
		return "LEFT"
	case -4:
		return "RIGHT"
	case -5:
		return "FIRE"
	case -6:
		return "SOFT1"
	case -7:
		return "SOFT2"
	case -8:
		return "SOFT3"
	case -10:
		return "SEND"
	case -11:
		return "END"
	case -12:
		return "POWER"
	case -13:
		return "SIDE_UP"
	case -14:
		return "SIDE_DOWN"
	case -15:
		return "SIDE_SEL"
	case -16:
		return "CLEAR"
	case '*', '#', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return string(rune(key))
	default:
		return ""
	}
}

func (r *Runtime) ensureDefaultDisplay() (uint32, error) {
	if r.DefaultDisplay != 0 {
		return r.DefaultDisplay, nil
	}
	classAddress, err := r.EnsureJavaClass("org/kwis/msp/lcdui/Display")
	if err != nil {
		return 0, err
	}
	class, err := r.InspectJavaClass(classAddress)
	if err != nil {
		return 0, err
	}
	r.DefaultDisplay, err = r.NewJavaInstanceForClass(class)
	if err != nil {
		return 0, err
	}
	return r.DefaultDisplay, nil
}

func (r *Runtime) ensureJavaRuntime() (uint32, error) {
	if r.defaultRuntime != 0 {
		return r.defaultRuntime, nil
	}
	classAddress, err := r.EnsureJavaClass("java/lang/Runtime")
	if err != nil {
		return 0, err
	}
	class, err := r.InspectJavaClass(classAddress)
	if err != nil {
		return 0, err
	}
	r.defaultRuntime, err = r.NewJavaInstanceForClass(class)
	if err != nil {
		return 0, err
	}
	return r.defaultRuntime, nil
}

func (r *Runtime) invokeJavaVirtual(
	ctx context.Context,
	instance uint32,
	name, descriptor string,
	args ...uint32,
) (uint32, error) {
	if instance == 0 {
		return 0, fmt.Errorf("invoke Java method %s%s: instance is null", name, descriptor)
	}
	instanceWords, err := r.ReadWords(instance, 2)
	if err != nil {
		return 0, err
	}
	methodAddress, err := r.resolveJavaMethod(instanceWords[1], name, descriptor)
	if err != nil {
		return 0, err
	}
	method, err := r.InspectJavaMethod(methodAddress)
	if err != nil {
		return 0, err
	}
	if method.Body == 0 {
		return 0, fmt.Errorf(
			"Java class 0x%08x method %s%s has no executable body",
			instanceWords[1],
			name,
			descriptor,
		)
	}
	callArgs := make([]uint32, 0, len(args)+2)
	callArgs = append(callArgs, 0, instance)
	callArgs = append(callArgs, args...)
	// A guest Java method invoked from a host call has the same shape as a
	// Clet native invoked from one: it runs to completion inside that host
	// call and nothing about it is resumable, so its bound has to cover the
	// longest single piece of work a title does rather than a frame's worth.
	// The bootstrap bound does not: 투스워즈 preloads all 39 of its .mmf.gz
	// sound resources in one such call and needs 122.3 million instructions,
	// so it faulted at 100 million the first time the title loaded audio
	// (issue #163). That is the same miscategorisation issue #147 found for
	// natives, and the same bound answers it.
	result, value, err := r.call(
		ctx,
		method.Body,
		callArgs,
		ktfJavaNativeInstructionMax,
	)
	if err != nil {
		return 0, fmt.Errorf(
			"invoke Java method %s%s at PC 0x%08x after %d instructions: %w",
			name,
			descriptor,
			result.PC,
			result.Instructions,
			err,
		)
	}
	return value, nil
}
