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
	"unicode/utf16"

	"github.com/mirusu400/aram-core/cpu"
)

func findKTFJavaMethod(class JavaClass, name, descriptor string) (JavaMethod, bool) {
	// Host augmentation appends a concrete implementation after an abstract
	// or unusable framework declaration with the same signature. The last
	// declaration is therefore the effective one, matching vtable rebuilding.
	for index := len(class.Methods) - 1; index >= 0; index-- {
		method := class.Methods[index]
		if method.Name == name && method.Descriptor == descriptor {
			return method, true
		}
	}
	return JavaMethod{}, false
}

func findKTFDeclaredJavaMethod(
	class JavaClass,
	name, descriptor string,
) (JavaMethod, bool) {
	for index := len(class.Methods) - 1; index >= 0; index-- {
		method := class.Methods[index]
		if method.DeclaringClass == class.Address &&
			method.Name == name &&
			method.Descriptor == descriptor {
			return method, true
		}
	}
	return JavaMethod{}, false
}

func (r *Runtime) ensureJavaClassInitialized(
	ctx context.Context,
	class JavaClass,
) (returnedErr error) {
	switch r.javaClassInit[class.Address] {
	case ktfJavaClassInitializing, ktfJavaClassInitialized:
		return nil
	}
	r.javaClassInit[class.Address] = ktfJavaClassInitializing
	defer func() {
		if returnedErr != nil {
			delete(r.javaClassInit, class.Address)
			return
		}
		r.javaClassInit[class.Address] = ktfJavaClassInitialized
	}()

	if class.Parent != 0 {
		parent, err := r.InspectJavaClass(class.Parent)
		if err != nil {
			return fmt.Errorf(
				"inspect parent of Java class %q: %w",
				class.Name,
				err,
			)
		}
		if err := r.ensureJavaClassInitialized(ctx, parent); err != nil {
			return fmt.Errorf(
				"initialize parent of Java class %q: %w",
				class.Name,
				err,
			)
		}
	}
	initializer, ok := findKTFDeclaredJavaMethod(
		class,
		"<clinit>",
		"()V",
	)
	if !ok || initializer.Body == 0 {
		r.tracef("java_class_initialized:%s:no_clinit", class.Name)
		return nil
	}
	result, _, err := r.call(
		ctx,
		initializer.Body,
		nil,
		ktfBootstrapInstructionMax,
	)
	if err != nil {
		return fmt.Errorf(
			"run Java class initializer %s.<clinit>()V at PC 0x%08x "+
				"after %d instructions: %w",
			class.Name,
			result.PC,
			result.Instructions,
			err,
		)
	}
	r.tracef(
		"java_class_initialized:%s:<clinit>@0x%08x",
		class.Name,
		initializer.Body,
	)
	return nil
}

func (r *Runtime) NewJavaInstanceForClass(class JavaClass) (uint32, error) {
	vtableIndex, err := r.ensureJavaVTableIndex(class.Address, class.VTable)
	if err != nil {
		return 0, err
	}
	instance, err := r.AllocateWords(2)
	if err != nil {
		return 0, err
	}
	defer r.pinJavaConstruction(instance)()
	reservedOwners, err := r.instanceReservedFieldOwners(class)
	if err != nil {
		return 0, err
	}
	size := uint32(class.FieldSize) + 4
	if len(reservedOwners) != 0 && ktfHostReservedFieldLimit+4 > size {
		size = ktfHostReservedFieldLimit + 4
	}
	fields, err := r.allocateJavaHeapBytes(size, true)
	if err != nil {
		return 0, err
	}
	if fields == 0 {
		return 0, r.javaHeapExhausted("Java object fields")
	}
	defer r.pinJavaConstruction(fields)()
	header, err := r.javaObjectClassHeader(class, vtableIndex)
	if err != nil {
		return 0, err
	}
	if err := r.WriteU32(fields, header); err != nil {
		return 0, err
	}
	if err := r.writeWords(instance, []uint32{fields, class.Address}); err != nil {
		return 0, err
	}
	for _, owner := range reservedOwners {
		for _, field := range HostJavaClassSpecs[owner].fields {
			value, err := r.hostJavaInstanceFieldValue(owner, field.name)
			if err != nil {
				return 0, err
			}
			if value == 0 {
				continue
			}
			offset, ok := ktfHostInstanceFieldOffset(
				owner,
				field.name,
				field.descriptor,
			)
			if !ok {
				continue
			}
			if err := r.WriteU32(fields+4+offset, value); err != nil {
				return 0, err
			}
		}
	}
	return instance, nil
}

// instanceReservedFieldOwners names the host-modelled ancestors of class that
// declare instance fields, so its objects reserve and initialise those slots.
// The answer depends only on the class chain, so it is decided once per class
// rather than per allocation, and it no longer depends on whether the title
// has already resolved one of those fields: an object built before the first
// resolution used to get no reserved space at all.
func (r *Runtime) instanceReservedFieldOwners(
	class JavaClass,
) ([]string, error) {
	if len(ktfHostInstanceFieldClasses) == 0 {
		return nil, nil
	}
	if owners, ok := r.reservedFieldOwners[class.Address]; ok {
		return owners, nil
	}
	var owners []string
	if ktfHostInstanceFieldClasses[class.Name] {
		owners = append(owners, class.Name)
	}
	for address := class.Parent; address != 0; {
		ancestor, err := r.InspectJavaClass(address)
		if err != nil {
			return nil, err
		}
		if ktfHostInstanceFieldClasses[ancestor.Name] {
			owners = append(owners, ancestor.Name)
		}
		address = ancestor.Parent
	}
	if r.reservedFieldOwners == nil {
		r.reservedFieldOwners = make(map[uint32][]string)
	}
	r.reservedFieldOwners[class.Address] = owners
	return owners, nil
}

// sharedHostInputMethodHandler answers every org/kwis/msp/lwc/TextComponent
// descendant's imHandler with the same instance, matching the one physical
// keypad IME a real handset has (handleInputMethodHandlerMethod's own
// comment: "the host never opens" it, it only models the calls).
func (r *Runtime) sharedHostInputMethodHandler() (uint32, error) {
	if r.sharedInputMethodHandler != 0 {
		return r.sharedInputMethodHandler, nil
	}
	instance, err := r.NewHostJavaObject("org/kwis/msp/lcdui/InputMethodHandler")
	if err != nil {
		return 0, err
	}
	r.sharedInputMethodHandler = instance
	return instance, nil
}

func (r *Runtime) NewJavaString(value string) (uint32, error) {
	instance, err := r.newJavaInstance("java/lang/String", 0)
	if err != nil {
		return 0, err
	}
	if err := r.materializeJavaString(instance, value); err != nil {
		return 0, err
	}
	return instance, nil
}

// materializeJavaString records value for instance host-side and writes the
// value/offset/count fields plus a fresh char array into guest memory.
// Platform AOT code (String.getChars, compiled concatenation) reads those
// fields directly, so a map-only string turns into NUL characters the moment
// the guest copies it (issue #44).
func (r *Runtime) materializeJavaString(instance uint32, value string) error {
	defer r.pinJavaConstruction(instance)()
	codeUnits := utf16.Encode([]rune(value))
	characters, err := r.NewJavaArray(
		"[C",
		uint32(len(codeUnits)),
		2,
	)
	if err != nil {
		return err
	}
	fields, err := r.ReadU32(characters)
	if err != nil {
		return err
	}
	if len(codeUnits) != 0 {
		encoded := make([]byte, len(codeUnits)*2)
		for index, codeUnit := range codeUnits {
			binary.LittleEndian.PutUint16(encoded[index*2:], codeUnit)
		}
		if err := r.CPU.WriteMemory(fields+8, encoded); err != nil {
			return err
		}
	}
	if err := r.WriteJavaFieldWord(instance, 0, characters); err != nil {
		return err
	}
	if err := r.WriteJavaFieldWord(instance, 4, 0); err != nil {
		return err
	}
	if err := r.WriteJavaFieldWord(
		instance,
		8,
		uint32(len(codeUnits)),
	); err != nil {
		return err
	}
	r.JavaStrings[instance] = value
	return nil
}

func (r *Runtime) newJavaReferenceArray(
	className string,
	elements []uint32,
) (uint32, error) {
	instance, err := r.NewJavaArray(className, uint32(len(elements)), 4)
	if err != nil {
		return 0, err
	}
	instanceWords, err := r.ReadWords(instance, 2)
	if err != nil {
		return 0, err
	}
	if err := r.writeWords(instanceWords[0]+8, elements); err != nil {
		return 0, err
	}
	return instance, nil
}

func (r *Runtime) NewJavaArray(
	className string,
	count uint32,
	elementSize uint32,
) (uint32, error) {
	wantSize, err := ktfJavaArrayElementSize(className)
	if err != nil {
		return 0, err
	}
	if elementSize != wantSize {
		return 0, fmt.Errorf("KTF Java array %s element size %d, want %d", className, elementSize, wantSize)
	}
	if elementSize == 0 || elementSize > 8 {
		return 0, fmt.Errorf("invalid KTF Java array element size %d", elementSize)
	}
	if uint64(count)*uint64(elementSize)+8 > uint64(^uint32(0)) {
		return 0, fmt.Errorf(
			"KTF Java array allocation overflows: count=%d element_size=%d",
			count,
			elementSize,
		)
	}
	classAddress, err := r.EnsureJavaClass(className)
	if err != nil {
		return 0, err
	}
	class, err := r.InspectJavaClass(classAddress)
	if err != nil {
		return 0, err
	}
	vtableIndex, err := r.ensureJavaVTableIndex(class.Address, class.VTable)
	if err != nil {
		return 0, err
	}
	instance, err := r.AllocateWords(2)
	if err != nil {
		return 0, err
	}
	defer r.pinJavaConstruction(instance)()
	fields, err := r.allocateJavaHeapBytes(count*elementSize+8, true)
	if err != nil {
		return 0, err
	}
	if fields == 0 {
		return 0, r.javaHeapExhausted("Java array")
	}
	defer r.pinJavaConstruction(fields)()
	header, err := r.javaObjectClassHeader(class, vtableIndex)
	if err != nil {
		return 0, err
	}
	if err := r.WriteU32(fields, header); err != nil {
		return 0, err
	}
	if err := r.writeWords(instance, []uint32{fields, class.Address}); err != nil {
		return 0, err
	}
	if err := r.WriteU32(fields+4, count); err != nil {
		return 0, err
	}
	return instance, nil
}

func (r *Runtime) RegisterHostCall(name string, handler ktfHostHandler) uint32 {
	address := r.nextHostCall
	if address+4 > HostBase+HostSize {
		panic("KTF host-call page exhausted")
	}
	r.nextHostCall += 4
	r.hostCalls[address] = ktfHostCall{name: name, handler: handler}
	return address | 1
}

// errKTFGuestHeapExhausted marks an allocation the heap could not serve even
// after a collection. A WIPI-C entry point that can answer "no memory"
// tests for it; anywhere else it is the fault it always was.
var errKTFGuestHeapExhausted = errors.New("KTF guest heap exhausted")

func (r *Runtime) AllocateWords(count uint32) (uint32, error) {
	if count > ^uint32(0)/4 {
		return 0, errors.New("KTF allocation word count overflows")
	}
	address, err := r.allocateJavaHeapBytes(count*4, true)
	if err != nil {
		return 0, err
	}
	if address == 0 {
		return 0, fmt.Errorf("%w allocating %d words", errKTFGuestHeapExhausted, count)
	}
	return address, nil
}

func (r *Runtime) allocateBytes(data []byte, terminate bool) (uint32, error) {
	size := len(data)
	if terminate {
		size++
	}
	if uint64(size) > uint64(^uint32(0)) {
		return 0, errors.New("KTF byte allocation exceeds uint32")
	}
	address, err := r.allocateJavaHeapBytes(uint32(size), true)
	if err != nil {
		return 0, err
	}
	if address == 0 {
		return 0, fmt.Errorf("%w allocating %d bytes", errKTFGuestHeapExhausted, size)
	}
	if err := r.CPU.WriteMemory(address, data); err != nil {
		return 0, err
	}
	return address, nil
}

func (r *Runtime) writeWords(address uint32, words []uint32) error {
	data := make([]byte, len(words)*4)
	for index, value := range words {
		binary.LittleEndian.PutUint32(data[index*4:], value)
	}
	if err := r.CPU.WriteMemory(address, data); err != nil {
		return fmt.Errorf("write KTF structure at 0x%08x: %w", address, err)
	}
	return nil
}

func ktfAlloc(_ context.Context, runtime *Runtime) (uint32, error) {
	size, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	address, err := runtime.allocateJavaHeapBytes(size, false)
	if err != nil {
		return 0, err
	}
	return address, nil
}

func ktfUnsupportedJavaCallback(name string) ktfHostHandler {
	return func(context.Context, *Runtime) (uint32, error) {
		return 0, fmt.Errorf("%s is not implemented", name)
	}
}

func ktfJavaThrow(_ context.Context, runtime *Runtime) (uint32, error) {
	runtime.snapshotJavaThrow()
	nameAddress, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	if nameAddress == 0 {
		return 0, errors.New("KTF Java exception has a null class name")
	}
	name, err := runtime.readCString(nameAddress, 1024)
	if err != nil {
		return 0, fmt.Errorf(
			"read KTF Java exception class at 0x%08x: %w",
			nameAddress,
			err,
		)
	}
	runtime.rememberJavaThrowName(name)
	detail, _ := runtime.parameter(1)
	return runtime.raiseJavaException(name, detail)
}

func ktfJavaThrowObject(_ context.Context, runtime *Runtime) (uint32, error) {
	runtime.snapshotJavaThrow()
	detail, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	if detail == 0 {
		return 0, errors.New("KTF Java exception object is null")
	}
	classAddress, err := runtime.ReadU32(detail + 4)
	if err != nil {
		return 0, fmt.Errorf(
			"read KTF Java exception object class at 0x%08x: %w",
			detail,
			err,
		)
	}
	class, err := runtime.InspectJavaClass(classAddress)
	if err != nil {
		return 0, fmt.Errorf(
			"inspect KTF Java exception object class at 0x%08x: %w",
			classAddress,
			err,
		)
	}
	runtime.rememberJavaThrowName(class.Name)
	return runtime.raiseJavaException(class.Name, detail)
}

// javaHeapExhausted reports a Java allocation the heap cannot serve even after
// collecting. The title is thrown OutOfMemoryError, which it can catch around
// a large allocation; before, the Go error ended the session outright. When
// the exception object itself cannot be built the Go error stands.
func (r *Runtime) javaHeapExhausted(what string) error {
	exhausted := fmt.Errorf("KTF guest heap exhausted allocating %s", what)
	if r.raisingOutOfMemory {
		return exhausted
	}
	r.raisingOutOfMemory = true
	defer func() { r.raisingOutOfMemory = false }()
	err := r.raiseHostJavaException("java/lang/OutOfMemoryError")
	var unwind *ktfJavaExceptionUnwind
	var unhandled *ktfUnhandledJavaException
	if errors.As(err, &unwind) || errors.As(err, &unhandled) {
		return err
	}
	return exhausted
}

func (r *Runtime) snapshotJavaThrow() {
	r.LastJavaThrowRegisters = make([]uint32, cpu.RegisterR12+1)
	for register := range r.LastJavaThrowRegisters {
		r.LastJavaThrowRegisters[register], _ =
			r.CPU.ReadRegister(uint32(register))
	}
	r.LastJavaThrowSP, _ = r.CPU.ReadRegister(cpu.RegisterSP)
	r.LastJavaThrowStack, _ = r.ReadWords(r.LastJavaThrowSP, 64)
	r.tracef("java_throw_snapshot:sp=0x%08x", r.LastJavaThrowSP)
}

func (r *Runtime) rememberJavaThrowName(name string) {
	r.LastJavaThrowName = name
	if r.FirstJavaThrowName != "" {
		return
	}
	r.FirstJavaThrowName = name
	r.FirstJavaThrowRegisters = append(
		[]uint32(nil),
		r.LastJavaThrowRegisters...,
	)
	r.FirstJavaThrowSP = r.LastJavaThrowSP
	r.FirstJavaThrowStack = append(
		[]uint32(nil),
		r.LastJavaThrowStack...,
	)
}

func (r *Runtime) raiseJavaException(
	name string,
	detail uint32,
) (uint32, error) {
	if detail == 0 {
		var err error
		detail, err = r.NewHostJavaObject(name)
		if err != nil {
			return 0, fmt.Errorf(
				"construct KTF Java exception %s: %w",
				name,
				err,
			)
		}
	}
	r.JavaExceptionFrames = r.JavaExceptionFrames[:0]
	target, caught, dispatchErr := r.dispatchJavaException(name, detail)
	if dispatchErr != nil {
		return 0, fmt.Errorf("dispatch KTF Java exception %s: %w", name, dispatchErr)
	}
	if caught {
		r.tracef(
			"java_exception_caught:%s@0x%08x:restore=0x%08x",
			name,
			target.handler,
			target.restore,
		)
		return 0, &ktfJavaExceptionUnwind{Target: target}
	}
	exceptionState, _ := r.ReadWords(
		r.exceptionContext,
		ktfJavaEnvironmentWords,
	)
	if r.LastJavaMethod != "" {
		return 0, &ktfUnhandledJavaException{
			name:   name,
			detail: detail,
			Context: fmt.Sprintf(
				"after=%s, return=0x%08x, jump=0x%08x, "+
					"call_lr=0x%08x, frames=%v, state=%08x",
				r.LastJavaMethod,
				r.LastJavaReturn,
				r.lastJavaJump,
				r.LastJavaCallLR,
				r.JavaExceptionFrames,
				exceptionState,
			),
		}
	}
	return 0, &ktfUnhandledJavaException{
		name:    name,
		detail:  detail,
		Context: fmt.Sprintf("state=%08x", exceptionState),
	}
}

func (r *Runtime) dispatchJavaException(
	name string,
	detail uint32,
) (ktfJavaExceptionTarget, bool, error) {
	if r.exceptionContext == 0 {
		return ktfJavaExceptionTarget{}, false, nil
	}
	bytecodePCWord, detailWord := uint32(3), uint32(4)
	if r.mnContext != 0 {
		// MN setjmp frames put the thrown object before the bytecode cursor.
		// Compiled try regions update frame+16, not the ordinary frame+12.
		bytecodePCWord, detailWord = 4, 3
	}
	frame, err := r.ReadU32(r.exceptionContext + 8*4)
	if err != nil {
		return ktfJavaExceptionTarget{}, false, err
	}
	for depth := 0; frame != 0; depth++ {
		if depth >= 4096 {
			return ktfJavaExceptionTarget{}, false, errors.New(
				"KTF Java exception frame chain exceeds limit",
			)
		}
		frameWords, err := r.ReadWords(frame, 6)
		if err != nil {
			return ktfJavaExceptionTarget{}, false, fmt.Errorf(
				"inspect Java exception frame 0x%08x: %w",
				frame,
				err,
			)
		}
		methodAddress := frameWords[0]
		previousFrame := frameWords[2]
		bytecodePC := frameWords[bytecodePCWord]
		methodWords, err := r.ReadWords(methodAddress, 7)
		if err != nil {
			return ktfJavaExceptionTarget{}, false, fmt.Errorf(
				"inspect Java exception method 0x%08x: %w",
				methodAddress,
				err,
			)
		}
		methodName := fmt.Sprintf("0x%08x", methodAddress)
		if method, inspectErr := r.InspectJavaMethod(methodAddress); inspectErr == nil {
			methodName = method.Name + method.Descriptor
			if declaring, classErr := r.InspectJavaClass(
				methodWords[1],
			); classErr == nil {
				methodName = declaring.Name + "." + methodName
			}
		}
		frameTrace := fmt.Sprintf(
			"java_exception_frame:%s:bcp=%d:frame=0x%08x",
			methodName,
			bytecodePC,
			frame,
		)
		r.trace(frameTrace)
		r.JavaExceptionFrames = append(r.JavaExceptionFrames, frameTrace)
		exceptionCount := int(methodWords[4] & 0xffff)
		if exceptionCount > 4096 {
			return ktfJavaExceptionTarget{}, false, fmt.Errorf(
				"Java method 0x%08x has excessive exception count %d",
				methodAddress,
				exceptionCount,
			)
		}
		table, err := r.ReadWords(methodWords[2], exceptionCount)
		if err != nil {
			return ktfJavaExceptionTarget{}, false, fmt.Errorf(
				"inspect Java exception table for method 0x%08x: %w",
				methodAddress,
				err,
			)
		}
		for _, entryAddress := range table {
			entry, err := r.ReadWords(entryAddress, 4)
			if err != nil {
				return ktfJavaExceptionTarget{}, false, fmt.Errorf(
					"inspect Java exception entry 0x%08x: %w",
					entryAddress,
					err,
				)
			}
			// A JVM exception table entry protects the half-open bytecode
			// range [start_pc, end_pc): end_pc is the first instruction
			// after the try body, which is where javac places the catch
			// handler whenever the body ends in a return or a throw. The
			// frame cursor is parked on the handler (below) exactly so a
			// throw from the catch block escapes this entry, and treating
			// end_pc as covered undid that whenever handler == end_pc:
			// 자백's GameScript.readLineFromText wraps its catch and
			// rethrows, so its own handler caught the rethrow forever, the
			// Jlet constructor never returned, and the title never opened
			// a card that could take a key.
			if bytecodePC < entry[0] || bytecodePC >= entry[1] {
				continue
			}
			matches, err := r.javaExceptionMatches(name, entry[3])
			if err != nil {
				return ktfJavaExceptionTarget{}, false, err
			}
			if !matches {
				continue
			}
			if err := r.WriteU32(frame+detailWord*4, detail); err != nil {
				return ktfJavaExceptionTarget{}, false, err
			}
			handler := entry[2]
			if handler == 0 {
				handler = 1
			}
			// Move the frame's bytecode cursor to the handler before
			// resuming. Compiled KTF methods only publish a bytecode PC at
			// the points that can throw inside the protected region, so a
			// frame left pointing at the original throw makes any exception
			// raised by the handler body look like it came from inside the
			// same try. This method wraps and rethrows in its catch block,
			// which then caught itself forever until the guest heap ran out.
			if err := r.WriteU32(frame+bytecodePCWord*4, handler); err != nil {
				return ktfJavaExceptionTarget{}, false, err
			}
			if err := r.WriteU32(r.exceptionContext+8*4, frame); err != nil {
				return ktfJavaExceptionTarget{}, false, err
			}
			restore, err := r.ReadU32(frameWords[5] + 4)
			if err != nil {
				return ktfJavaExceptionTarget{}, false, fmt.Errorf(
					"resolve Java exception restore function for frame 0x%08x: %w",
					frame,
					err,
				)
			}
			if restore == 0 {
				return ktfJavaExceptionTarget{}, false, fmt.Errorf(
					"Java exception frame 0x%08x has no restore function",
					frame,
				)
			}
			return ktfJavaExceptionTarget{
				contextBase: frame + 6*4,
				handler:     handler,
				restore:     restore,
			}, true, nil
		}
		frame = previousFrame
	}
	return ktfJavaExceptionTarget{}, false, nil
}

func (r *Runtime) javaExceptionMatches(
	thrownName string,
	catchClass uint32,
) (bool, error) {
	if catchClass == 0 {
		return true, nil
	}
	catch, err := r.InspectJavaClass(catchClass)
	if err != nil {
		return false, fmt.Errorf(
			"inspect Java exception catch class 0x%08x: %w",
			catchClass,
			err,
		)
	}
	if thrownClass := r.JavaClasses[thrownName]; thrownClass != 0 {
		for depth, address := 0, thrownClass; address != 0; depth++ {
			if depth >= 256 {
				return false, fmt.Errorf(
					"Java exception hierarchy for %q exceeds limit",
					thrownName,
				)
			}
			if address == catchClass {
				return true, nil
			}
			class, err := r.InspectJavaClass(address)
			if err != nil {
				return false, err
			}
			address = class.Parent
		}
	}
	for depth, current := 0, thrownName; current != ""; depth++ {
		if depth >= 256 {
			return false, fmt.Errorf(
				"Java exception name hierarchy for %q exceeds limit",
				thrownName,
			)
		}
		if current == catch.Name {
			return true, nil
		}
		parent, known := ktfJavaExceptionParents[current]
		if !known {
			if strings.HasSuffix(current, "Exception") {
				parent = "java/lang/Exception"
			} else {
				break
			}
		}
		current = parent
	}
	return false, nil
}

func ktfJavaCheckType(_ context.Context, runtime *Runtime) (uint32, error) {
	targetClass, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	instance, err := runtime.parameter(1)
	if err != nil {
		return 0, err
	}
	unknown, err := runtime.parameter(2)
	if err != nil {
		return 0, err
	}
	if instance == 0 {
		return 0, nil
	}
	instanceWords, err := runtime.ReadWords(instance, 2)
	if err != nil {
		return 0, fmt.Errorf(
			"inspect KTF Java instance at 0x%08x: %w",
			instance,
			err,
		)
	}
	actualClass := instanceWords[1]
	if actualClass == 0 {
		return 0, fmt.Errorf(
			"KTF Java instance at 0x%08x has a null class",
			instance,
		)
	}
	actual, err := runtime.InspectJavaClass(actualClass)
	if err != nil {
		return 0, fmt.Errorf(
			"inspect KTF Java instance class at 0x%08x: %w",
			actualClass,
			err,
		)
	}
	// The unknown nonzero form is accepted before the Java type system is
	// consulted.
	if unknown != 0 {
		return 1, nil
	}
	if strings.HasPrefix(actual.Name, "[") {
		// On the handset an array is an instance of java/lang/Object and of
		// compatible array classes, and of nothing else (SPH-W8300, Java
		// interface slot +0x10; the array path answers `target == Object`
		// for a target that is not an array class). Answering yes for every
		// target made `x instanceof Graphics` true for an int[], and a
		// title that tells its table entries apart that way then drew
		// through the array as if it were a Graphics.
		//
		// The handset also compares element types between two array
		// classes; that part is still answered yes here.
		if target, targetErr := runtime.InspectJavaClass(targetClass); targetErr == nil &&
			!strings.HasPrefix(target.Name, "[") && target.Name != "java/lang/Object" {
			return 0, nil
		}
		return 1, nil
	}
	if targetClass == 0 {
		return 0, nil
	}
	for depth := 0; ; depth++ {
		if depth >= 256 {
			return 0, fmt.Errorf(
				"KTF Java class hierarchy for %q exceeds limit",
				actual.Name,
			)
		}
		if actual.Address == targetClass {
			return 1, nil
		}
		if actual.Parent == 0 {
			return 0, nil
		}
		actual, err = runtime.InspectJavaClass(actual.Parent)
		if err != nil {
			return 0, fmt.Errorf(
				"inspect KTF Java parent class at 0x%08x: %w",
				actual.Parent,
				err,
			)
		}
	}
}

func ktfJavaClassLoad(_ context.Context, runtime *Runtime) (uint32, error) {
	target, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	nameAddress, err := runtime.parameter(1)
	if err != nil {
		return 0, err
	}
	name, err := runtime.readCString(nameAddress, 1024)
	if err != nil {
		return 0, err
	}
	runtime.tracef("java_class_load:%s@0x%08x", name, target)
	class, err := runtime.EnsureJavaClass(name)
	if err != nil {
		return 0, err
	}
	if err := runtime.writeWords(target, []uint32{class}); err != nil {
		return 0, err
	}
	return 0, nil
}

func ktfJavaNew(ctx context.Context, runtime *Runtime) (uint32, error) {
	classAddress, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	if classAddress == 0 {
		return 0, errors.New("Java class pointer is null")
	}
	class, err := runtime.InspectJavaClass(classAddress)
	if err != nil {
		return 0, fmt.Errorf("inspect Java class at 0x%08x: %w", classAddress, err)
	}
	if err := runtime.ensureJavaClassInitialized(ctx, class); err != nil {
		return 0, err
	}
	instance, err := runtime.NewJavaInstanceForClass(class)
	if err != nil {
		return 0, fmt.Errorf("allocate Java instance of %q: %w", class.Name, err)
	}
	instanceWords, _ := runtime.ReadWords(instance, 2)
	header, _ := runtime.ReadU32(instanceWords[0])
	runtime.tracef(
		"java_new:%s@0x%08x:fields=0x%08x:header=0x%08x",
		class.Name,
		instance,
		instanceWords[0],
		header,
	)
	return instance, nil
}

func ktfJavaArrayNew(_ context.Context, runtime *Runtime) (uint32, error) {
	elementType, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	count, err := runtime.parameter(1)
	if err != nil {
		return 0, err
	}
	className, elementSize, err := runtime.javaArrayClass(elementType)
	if err != nil {
		return 0, err
	}
	instance, err := runtime.NewJavaArray(className, count, elementSize)
	if err != nil {
		return 0, fmt.Errorf(
			"allocate Java array %s[%d]: %w",
			className,
			count,
			err,
		)
	}
	runtime.tracef(
		"java_array_new:%s[%d]@0x%08x",
		className,
		count,
		instance,
	)
	return instance, nil
}

// ktfJavaStringCopy implements the AOT VM callback used by native Clet
// wrappers to materialize a Java String as a zero-terminated byte string.
// The carrier runtime passes the destination capacity including the trailing
// zero. WIPI application and class names are ASCII; UTF-8 also preserves
// deterministic behavior for other host-created strings.
func ktfJavaStringCopy(
	_ context.Context,
	runtime *Runtime,
) (uint32, error) {
	source, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	destination, err := runtime.parameter(1)
	if err != nil {
		return 0, err
	}
	capacity, err := runtime.parameter(2)
	if err != nil {
		return 0, err
	}
	if capacity == 0 {
		return 0, nil
	}
	if destination == 0 {
		return 0, errors.New("copy KTF Java string: destination is null")
	}
	encoded := []byte(runtime.javaStringValue(source))
	copyCount := uint32(len(encoded))
	if copyCount >= capacity {
		copyCount = capacity - 1
	}
	output := make([]byte, int(copyCount)+1)
	copy(output, encoded[:copyCount])
	if err := runtime.CPU.WriteMemory(destination, output); err != nil {
		return 0, fmt.Errorf("copy KTF Java string: %w", err)
	}
	runtime.tracef(
		"java_string_copy:source=0x%08x:destination=0x%08x:"+
			"capacity=%d:bytes=%d",
		source,
		destination,
		capacity,
		copyCount,
	)
	return copyCount, nil
}

func (r *Runtime) javaArrayClass(elementType uint32) (string, uint32, error) {
	if elementType <= 0x100 {
		descriptor := byte(elementType)
		elementSizes := map[byte]uint32{
			'Z': 1,
			'B': 1,
			'C': 2,
			'S': 2,
			'I': 4,
			'F': 4,
			'J': 8,
			'D': 8,
		}
		elementSize, ok := elementSizes[descriptor]
		if !ok {
			return "", 0, fmt.Errorf(
				"unsupported KTF Java primitive array type 0x%02x",
				elementType,
			)
		}
		return "[" + string(descriptor), elementSize, nil
	}
	class, err := r.InspectJavaClass(elementType)
	if err != nil {
		return "", 0, fmt.Errorf(
			"inspect KTF Java array element class at 0x%08x: %w",
			elementType,
			err,
		)
	}
	switch {
	case strings.HasPrefix(class.Name, "["):
		// The KTF multi-array helper passes the full array class for each
		// recursive level. Unlike anewarray, it does not pass the component
		// class, so prepending another '[' creates an extra dimension. A
		// one-dimensional long or double array still needs eight-byte slots.
		size, err := ktfJavaArrayElementSize(class.Name)
		return class.Name, size, err
	case strings.HasPrefix(class.Name, "L") &&
		strings.HasSuffix(class.Name, ";"):
		return "[" + class.Name, 4, nil
	default:
		return "[L" + class.Name + ";", 4, nil
	}
}

func (r *Runtime) EnsureJavaClass(name string) (uint32, error) {
	if class := r.JavaClasses[name]; class != 0 {
		// The collector can reclaim the guest heap slot a cached class lived
		// in while this name cache still points at it (issue #145): the
		// descriptor word can read back zero, or - just as often - some
		// other block's leftover bytes, which is a wild, unmapped address
		// rather than a null one. Either way callers three layers away
		// (array/vtable construction, a Raptor-forwarded selectRecord or
		// InputStream.read) saw an unrelated crash with no hint the real
		// problem is here. InspectJavaClass already knows what a live class
		// looks like end to end (descriptor, name string, and all); reuse
		// that check instead of a narrower one that only catches a zeroed
		// descriptor and waves a wild one through as "live".
		if inspected, err := r.InspectJavaClass(class); err == nil {
			if _, ok := HostJavaClassSpecs[name]; ok {
				if err := r.augmentHostJavaClass(inspected, name); err != nil {
					return 0, err
				}
			}
			return class, nil
		}
	}
	if name == "" || len(name) > 1024 {
		return 0, fmt.Errorf("invalid Java class name %q", name)
	}
	spec, hasSpec := HostJavaClassSpecs[name]
	parentName := spec.Parent
	if !hasSpec && name != "java/lang/Object" {
		parentName = "java/lang/Object"
	}
	var parent uint32
	if parentName != "" {
		var err error
		parent, err = r.EnsureJavaClass(parentName)
		if err != nil {
			return 0, err
		}
	}
	class, err := r.AllocateWords(5)
	if err != nil {
		return 0, err
	}
	nameAddress, err := r.allocateBytes([]byte(name), true)
	if err != nil {
		return 0, err
	}
	methods, err := r.AllocateWords(1)
	if err != nil {
		return 0, err
	}
	fields, err := r.AllocateWords(1)
	if err != nil {
		return 0, err
	}
	vtable, err := r.AllocateWords(1)
	if err != nil {
		return 0, err
	}
	descriptor, err := r.AllocateWords(9)
	if err != nil {
		return 0, err
	}
	access := uint32(0x21)
	if spec.access != 0 {
		access = uint32(spec.access)
	}
	if err := r.writeWords(descriptor, []uint32{
		nameAddress,
		0,
		parent,
		methods,
		0,
		fields,
		uint32(spec.fieldSize) << 16,
		access,
		0,
	}); err != nil {
		return 0, err
	}
	if err := r.writeWords(class, []uint32{
		class + 4,
		0,
		descriptor,
		vtable,
		8 << 16,
	}); err != nil {
		return 0, err
	}
	r.JavaClasses[name] = class
	r.javaClassGeneration++
	r.hostJavaClass[class] = true
	if err := r.rebuildHostJavaVTable(class); err != nil {
		return 0, err
	}
	for _, method := range spec.methods {
		if deferKTFHostCompatibilityMethod(spec, method) {
			continue
		}
		if _, err := r.addHostJavaMethod(
			JavaClass{Address: class, Name: name},
			method.name,
			method.descriptor,
		); err != nil {
			return 0, err
		}
	}
	return class, nil
}

// class was inspected immediately before this call, with no intervening guest
// execution or metadata writes. Do not replace that live check with a durable
// "already augmented" flag: both the guest declarations and host specs can change.
func (r *Runtime) augmentHostJavaClass(class JavaClass, name string) error {
	spec, ok := HostJavaClassSpecs[name]
	if !ok {
		return nil
	}
	r.hostJavaClass[class.Address] = true
	if r.hostJavaClassComplete(class, name, spec) {
		return nil
	}
	for _, wanted := range spec.methods {
		if deferKTFHostCompatibilityMethod(spec, wanted) {
			continue
		}
		method, found := findKTFJavaMethod(
			class,
			wanted.name,
			wanted.descriptor,
		)
		if found && (method.Body != 0 || method.NativeBody != 0) {
			if name != "java/util/Enumeration" {
				continue
			}
			_, bodyIsHost := r.hostCalls[method.Body&^1]
			if bodyIsHost {
				continue
			}
		}
		if _, err := r.addHostJavaMethod(
			class,
			wanted.name,
			wanted.descriptor,
		); err != nil {
			return err
		}
		inspected, err := r.InspectJavaClass(class.Address)
		if err != nil {
			return err
		}
		class = inspected
	}
	return nil
}

// Classes constructed by EnsureJavaClass declare the non-deferred spec methods
// in order. Verify that entire shape on each call to avoid the quadratic lookup
// loop once construction is complete. Any extra, reordered, missing or bodyless
// declaration uses the original augmentation path; in particular an extra last
// duplicate must not be hidden because method lookup gives the last entry priority.
func (r *Runtime) hostJavaClassComplete(
	class JavaClass,
	name string,
	spec ktfHostJavaClassSpec,
) bool {
	index := 0
	for _, wanted := range spec.methods {
		if deferKTFHostCompatibilityMethod(spec, wanted) {
			continue
		}
		if index >= len(class.Methods) {
			return false
		}
		method := class.Methods[index]
		if method.Name != wanted.name || method.Descriptor != wanted.descriptor ||
			(method.Body == 0 && method.NativeBody == 0) {
			return false
		}
		if name == "java/util/Enumeration" {
			if _, bodyIsHost := r.hostCalls[method.Body&^1]; !bodyIsHost {
				return false
			}
		}
		index++
	}
	return index == len(class.Methods)
}

func deferKTFHostCompatibilityMethod(
	spec ktfHostJavaClassSpec,
	method ktfHostJavaMethodSpec,
) bool {
	return (spec.compatibilityVTable || method.compatibility) &&
		method.access&(0x0002|0x0008) == 0 &&
		!strings.HasPrefix(method.name, "<")
}
