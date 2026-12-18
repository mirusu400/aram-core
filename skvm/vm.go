package skvm

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	shared "github.com/mirusu400/aram-core/runtime"
)

const DefaultInstructionLimit = uint64(10_000_000)

const (
	// threadInstructionQuantum bounds a runnable Java worker that does not
	// voluntarily wait, sleep, or yield. A legacy SKT game may use such a
	// polling loop for a network manager; it must not consume the MIDlet's
	// complete startup budget before the cooperative scheduler can return.
	threadInstructionQuantum = uint64(10_000)
	// SKT menu workers need to finish drawing before the next key callback.
	// LGT titles depend on the original shorter scheduling cadence.
	sktThreadInstructionQuantum = uint64(40_000)
	applicationRootClass        = "javax/microedition/midlet/MIDlet"
	applicationRootField        = "__aramActiveApplication"
	applicationRootDescriptor   = "Ljava/lang/Object;"
	callSeriallyEventName       = "skvm.display.callSerially"
)

var (
	ErrInstructionLimit = errors.New("SKVM instruction limit reached")
	// ErrHalted unwinds the guest call stack when a title ends itself. It is
	// a control signal rather than a failure: the adapter swallows it and the
	// VM stops running guest code from then on. See VM.Halted.
	ErrHalted         = errors.New("SKVM halted")
	ErrMethodNotFound = errors.New("SKVM method not found")
)

type NativeFunc func(
	context.Context,
	*VM,
	uint32,
	[]Value,
) (Value, bool, error)

type TraceEvent struct {
	Class      string
	Method     string
	Descriptor string
	PC         int
	Opcode     byte
	Depth      int
	Target     string
}

type TraceHook func(TraceEvent) error

type Object struct {
	Class  string
	Fields map[string]Value
	Array  *Array
	Native any
}

type Array struct {
	Descriptor string
	Elements   []Value
}

type runtimeClass struct {
	class     *Class
	static    map[string]Value
	initState classInitState
}

type classInitState uint8

const (
	classUninitialized classInitState = iota
	classInitializing
	classInitialized
	classFailed
)

type nativeKey struct {
	class      string
	name       string
	descriptor string
}

type resolvedField struct {
	owner string
	key   string
}

type VM struct {
	nativePolicy      NativePolicy
	classes           map[string]*runtimeClass
	fieldOwners       map[Reference]resolvedField
	methodDescriptors map[string]methodDescriptor
	framePool         []*frame
	heap              map[uint32]*Object
	// threadObjects is a derived index, rebuilt on load and pruned by guest GC.
	// Scheduler and paint checks must scale with threads, not the entire heap.
	threadObjects    map[uint32]*Object
	nextReference    uint32
	natives          map[nativeKey]NativeFunc
	hostSupers       map[string]string
	hostStatic       map[string]Value
	hook             TraceHook
	frames           []*frame
	InstructionLimit uint64
	Instructions     uint64
	ScreenWidth      int
	ScreenHeight     int
	displayReference uint32
	currentDisplay   uint32
	activeTextInput  uint32
	properties       map[string]string
	screenGraphics   uint32
	services         *shared.Services
	serviceOwner     shared.OwnerID
	screenSurface    shared.ServiceID
	defaultFont      shared.ServiceID
	classDigest      [sha256.Size]byte
	runningThread    uint32
	// applicationReference is the MIDlet instance Start built. Its host holds
	// that reference outside the VM, so nothing in the guest need name it.
	applicationReference uint32
	// collectAt is the heap size at which CollectIfGrown next collects.
	collectAt int
	// arrayElementsSinceCollect counts the array elements allocated since
	// the last collection, and arrayCollectAt is how many of them earn the
	// next one. See CollectIfGrown.
	arrayElementsSinceCollect int
	arrayCollectAt            int
	// referencesReused is set once nextReference has run off the end of the
	// 32-bit space and started again, or a restored state shows that it had.
	// From then on a number may still name a live object, so takeReference
	// has to look before it hands one out (issue #683).
	referencesReused bool
	// nativeRoots holds the receiver and arguments of every native method
	// now running. They have left the Java stack, so nothing else names
	// them should a collection run inside the native.
	nativeRoots     [][]Value
	threadFrameBase int
	threadBudget    uint64
	// fontCache maps a Font.getFont request onto the instance that already
	// answers it. It holds no state of its own: an entry whose object is gone
	// is rebuilt on the next request.
	fontCache map[fontCacheKey]uint32
	// halted records that the title asked the VM to end, through
	// System.exit, Runtime.exit or MIDlet.notifyDestroyed. The machine keeps
	// presenting the last frame the title drew, the way the KTF runtime
	// treats its own termination request, rather than reporting a fault.
	halted bool
	// uncaught records the exceptions the title let escape an event callback
	// or a thread (see absorbUncaught). It is diagnostics only - the title
	// carries on without them - so it is not part of the saved machine.
	uncaught uncaughtLog
}

type frame struct {
	class    *Class
	method   Method
	locals   []Value
	stack    []Value
	pc       int
	invokePC int
}

type thrown struct {
	reference uint32
	class     string
	message   string
	// escapedFrom names the innermost frame the exception left without a
	// matching handler, so a report can say where an uncaught one came from.
	escapedFrom *frameSite
}

type frameSite struct {
	class      string
	method     string
	descriptor string
	pc         int
}

func (e *thrown) Error() string {
	if e.message != "" {
		return fmt.Sprintf("SKVM %s thrown: %s", e.class, e.message)
	}
	return fmt.Sprintf("SKVM %s object %d thrown", e.class, e.reference)
}

func New(classData map[string][]byte) (*VM, error) {
	services, err := shared.NewServices(shared.Config{})
	if err != nil {
		return nil, fmt.Errorf("initialize SKVM services: %w", err)
	}
	return NewWithServices(classData, services, 1)
}

// NewWithServices constructs an SKVM interpreter adapter over the shared
// deterministic runtime services. Java references remain VM-private and map to
// guest-neutral service IDs through native payloads.
func NewWithServices(
	classData map[string][]byte,
	services *shared.Services,
	owner shared.OwnerID,
) (*VM, error) {
	return NewWithNativePolicy(classData, services, owner, NativePolicySKT)
}

// NativePolicy selects the host API namespace independently of guest classes.
// J2ME supplies implemented Java/MIDP APIs, never carrier or WIPI extensions.
type NativePolicy uint8

const (
	NativePolicySKT NativePolicy = iota
	NativePolicyJ2ME
	// NativePolicyLGT exposes only documented, implemented MMPP additions.
	NativePolicyLGT
)

func NewWithNativePolicy(classData map[string][]byte, services *shared.Services, owner shared.OwnerID, policy NativePolicy) (*VM, error) {
	if policy != NativePolicySKT && policy != NativePolicyJ2ME && policy != NativePolicyLGT {
		return nil, fmt.Errorf("unknown Java native policy %d", policy)
	}
	if services == nil {
		return nil, fmt.Errorf("initialize SKVM: shared services are nil")
	}
	vm := &VM{
		nativePolicy:     policy,
		classes:          make(map[string]*runtimeClass, len(classData)),
		fieldOwners:      make(map[Reference]resolvedField),
		heap:             make(map[uint32]*Object),
		nextReference:    1,
		natives:          make(map[nativeKey]NativeFunc),
		hostSupers:       defaultHostSupers(),
		hostStatic:       make(map[string]Value),
		InstructionLimit: DefaultInstructionLimit,
		ScreenWidth:      int(services.Config.Device.ScreenWidth),
		ScreenHeight:     int(services.Config.Device.ScreenHeight),
		properties:       make(map[string]string),
		fontCache:        make(map[fontCacheKey]uint32),
		services:         services,
		serviceOwner:     owner,
		classDigest:      digestClassData(classData),
	}
	if policy != NativePolicySKT {
		// Preserve legacy SKVM state digests, but bind generic Java snapshots
		// to their native policy even when both VMs share identical services.
		domain := "j2me-native-policy-v1\x00"
		if policy == NativePolicyLGT {
			domain = "lgt-mmpp-native-policy-v3\x00"
		}
		vm.classDigest = sha256.Sum256(append([]byte(domain), vm.classDigest[:]...))
		for class := range vm.hostSupers {
			if !standardJavaClass(class) {
				delete(vm.hostSupers, class)
			}
		}
	}
	names := make([]string, 0, len(classData))
	for name := range classData {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, suppliedName := range names {
		class, err := ParseClass(suppliedName+".class", classData[suppliedName])
		if err != nil {
			return nil, err
		}
		if suppliedName != class.Name &&
			strings.TrimSuffix(suppliedName, ".class") != class.Name {
			return nil, fmt.Errorf(
				"SKVM class key %q does not match declared name %q",
				suppliedName,
				class.Name,
			)
		}
		if _, duplicate := vm.classes[class.Name]; duplicate {
			return nil, fmt.Errorf("duplicate SKVM class %q", class.Name)
		}
		runtime := &runtimeClass{
			class:  class,
			static: make(map[string]Value),
		}
		for _, field := range class.Fields {
			if field.AccessFlags&AccessStatic == 0 {
				continue
			}
			value, err := zeroValue(field.Descriptor)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", class.Name, field.Name, err)
			}
			if field.ConstantIndex != 0 {
				constant, constantErr := class.Constant(field.ConstantIndex)
				if constantErr != nil {
					return nil, fmt.Errorf("%s.%s: %w", class.Name, field.Name, constantErr)
				}
				value, constantErr = vm.constantValue(constant)
				if constantErr != nil {
					return nil, fmt.Errorf("%s.%s: %w", class.Name, field.Name, constantErr)
				}
			}
			runtime.static[fieldStorageKey(class.Name, field.Name, field.Descriptor)] = value
		}
		vm.classes[class.Name] = runtime
	}
	screen, err := services.Graphics.CreateSurface(owner, shared.SurfaceDescriptor{
		Width:  int32(vm.ScreenWidth),
		Height: int32(vm.ScreenHeight),
		Format: shared.PixelRGBA8888,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize SKVM screen: %w", err)
	}
	if err := services.Graphics.SetScreen(owner, screen); err != nil {
		_ = services.Graphics.DestroySurface(owner, screen)
		return nil, fmt.Errorf("select SKVM screen: %w", err)
	}
	font, err := services.Text.CreateFont(owner, shared.FontDescriptor{
		Family: "aram-fallback",
		// The MIDP default is the system face at medium size. Keep this in
		// sync with the medium branch in newFontObject.
		Size: 12,
	})
	if err != nil {
		_ = services.Graphics.SetScreen(owner, 0)
		_ = services.Graphics.DestroySurface(owner, screen)
		return nil, fmt.Errorf("initialize SKVM font: %w", err)
	}
	vm.screenSurface = screen
	vm.defaultFont = font
	vm.installCoreNatives()
	if policy == NativePolicyLGT {
		vm.installLGTMediaNatives()
		vm.installLGTVibrationNatives()
		vm.installLGTBacklightNatives()
		vm.installLGTMathNatives()
		vm.installLGTGraphicsTypes()
		vm.installLGTPhoneNatives()
		vm.installLGTTextFieldNatives()
	}
	return vm, nil
}

func digestClassData(classData map[string][]byte) [sha256.Size]byte {
	names := make([]string, 0, len(classData))
	for name := range classData {
		names = append(names, name)
	}
	sort.Strings(names)
	hash := sha256.New()
	var encoded [8]byte
	for _, name := range names {
		binary.LittleEndian.PutUint64(encoded[:], uint64(len(name)))
		_, _ = hash.Write(encoded[:])
		_, _ = hash.Write([]byte(name))
		data := classData[name]
		binary.LittleEndian.PutUint64(encoded[:], uint64(len(data)))
		_, _ = hash.Write(encoded[:])
		_, _ = hash.Write(data)
	}
	var digest [sha256.Size]byte
	copy(digest[:], hash.Sum(nil))
	return digest
}

// ClassSHA256 identifies the exact set of Java classes loaded into the VM.
// It is captured before any host-side cheat patches are applied, so catalogs
// remain bound to the original executable image while enabled patches may
// safely change the backing bytecode.
func (vm *VM) ClassSHA256() string {
	return hex.EncodeToString(vm.classDigest[:])
}

// ReplaceClassData reparses one class after a guarded host-side byte patch and
// rebinds live and parked frames to the replacement method bodies. Structural
// edits are rejected: catalog patches may change instructions and constants,
// but they must not invalidate objects, statics, or continuation layouts that
// already exist in the VM.
func (vm *VM) ReplaceClassData(name string, data []byte) error {
	current := vm.classes[name]
	if current == nil {
		return fmt.Errorf("replace unknown SKVM class %q", name)
	}
	replacement, err := ParseClass(name+".class", data)
	if err != nil {
		return err
	}
	if replacement.Name != name || !sameClassShape(current.class, replacement) {
		return fmt.Errorf("replace SKVM class %q: class structure changed", name)
	}
	frameLists := [][]*frame{vm.frames}
	for _, object := range vm.heap {
		if thread, ok := object.Native.(*threadState); ok {
			frameLists = append(frameLists, thread.continuation)
		}
	}
	for _, frames := range frameLists {
		for _, active := range frames {
			if active.class.Name != name {
				continue
			}
			method, ok := replacement.Method(active.method.Name, active.method.Descriptor)
			if !ok || len(method.Code) != len(active.method.Code) || active.pc > len(method.Code) {
				return fmt.Errorf(
					"replace SKVM class %q: active method %s%s changed shape",
					name,
					active.method.Name,
					active.method.Descriptor,
				)
			}
		}
	}
	current.class = replacement
	for _, frames := range frameLists {
		for _, active := range frames {
			if active.class.Name != name {
				continue
			}
			method, _ := replacement.Method(active.method.Name, active.method.Descriptor)
			active.class = replacement
			active.method = method
		}
	}
	return nil
}

func sameClassShape(left, right *Class) bool {
	if left == nil || right == nil ||
		left.AccessFlags != right.AccessFlags ||
		left.Name != right.Name ||
		left.SuperName != right.SuperName ||
		len(left.Interfaces) != len(right.Interfaces) ||
		len(left.Fields) != len(right.Fields) ||
		len(left.Methods) != len(right.Methods) {
		return false
	}
	for index := range left.Interfaces {
		if left.Interfaces[index] != right.Interfaces[index] {
			return false
		}
	}
	for index := range left.Fields {
		leftField, rightField := left.Fields[index], right.Fields[index]
		if leftField.AccessFlags != rightField.AccessFlags ||
			leftField.Name != rightField.Name ||
			leftField.Descriptor != rightField.Descriptor {
			return false
		}
	}
	for index := range left.Methods {
		leftMethod, rightMethod := left.Methods[index], right.Methods[index]
		if leftMethod.AccessFlags != rightMethod.AccessFlags ||
			leftMethod.Name != rightMethod.Name ||
			leftMethod.Descriptor != rightMethod.Descriptor ||
			leftMethod.MaxStack != rightMethod.MaxStack ||
			leftMethod.MaxLocals != rightMethod.MaxLocals ||
			len(leftMethod.Code) != len(rightMethod.Code) {
			return false
		}
	}
	return true
}

func (vm *VM) SetTraceHook(hook TraceHook) {
	vm.hook = hook
}

func (vm *VM) RegisterNative(
	class, name, descriptor string,
	native NativeFunc,
) {
	if !vm.nativeClassAllowed(class) {
		return
	}
	key := nativeKey{class: class, name: name, descriptor: descriptor}
	if native == nil {
		delete(vm.natives, key)
		return
	}
	vm.natives[key] = native
}

func (vm *VM) RegisterHostClass(class, super string) {
	if !vm.nativeClassAllowed(class) {
		return
	}
	vm.hostSupers[class] = super
}

func (vm *VM) RegisterStaticField(
	class, name, descriptor string,
	value Value,
) {
	if !vm.nativeClassAllowed(class) {
		return
	}
	vm.hostStatic[fieldStorageKey(class, name, descriptor)] = value
}

func (vm *VM) nativeClassAllowed(class string) bool {
	return vm.nativePolicy == NativePolicySKT || standardJavaClass(class) ||
		(vm.nativePolicy == NativePolicyLGT && (class == "mmpp/media/MediaPlayer" || class == "mmpp/media/BackLight" || class == lgtVibrationClass || class == "mmpp/lang/MathFP" || class == lgtGraphicsClass || class == lgtPhoneClass || class == lgtTextFieldClass))
}

func standardJavaClass(class string) bool {
	return strings.HasPrefix(class, "java/") || strings.HasPrefix(class, "javax/microedition/")
}

// fontCacheKey identifies one Font.getFont request.
type fontCacheKey struct {
	class string
	face  int32
	style int32
	size  int32
}

// Halted reports whether the title ended itself.
func (vm *VM) Halted() bool { return vm.halted }

func (vm *VM) SetProperties(properties map[string]string) {
	vm.properties = make(map[string]string, len(properties))
	for name, value := range properties {
		vm.properties[name] = value
	}
}

func (vm *VM) SetResources(resources map[string][]byte) {
	_ = vm.SetResourcesChecked(resources)
}

// SetResourcesChecked mounts validated package resources in the shared
// read-only namespace and reports malformed paths or quota failures.
func (vm *VM) SetResourcesChecked(resources map[string][]byte) error {
	if err := vm.services.Storage.MountPackage(resources); err != nil {
		return err
	}
	return nil
}

// SetXFileResourcesChecked mounts files delivered beside an SKT application's
// JAR. The handset installer made these files visible through XFile, while JAR
// resources remain available only through the class loader.
func (vm *VM) SetXFileResourcesChecked(resources map[string][]byte) error {
	mounted := make(map[string][]byte, len(resources))
	for name, data := range resources {
		mounted[xFileResourceName(name)] = data
	}
	return vm.services.Storage.MountPackage(mounted)
}

func (vm *VM) resource(name string) ([]byte, bool) {
	data, err := vm.services.Storage.ReadFile(shared.NamespacePackage, name)
	return data, err == nil
}

func (vm *VM) CurrentDisplay() uint32 {
	return vm.currentDisplay
}

func (vm *VM) FrameRGBA() []byte {
	pixels, err := vm.services.Graphics.RGBA(vm.serviceOwner, vm.screenSurface)
	if err != nil {
		return nil
	}
	return pixels
}

func (vm *VM) Services() *shared.Services {
	return vm.services
}

func (vm *VM) ServiceOwner() shared.OwnerID {
	return vm.serviceOwner
}

func (vm *VM) ScreenSurface() shared.ServiceID {
	return vm.screenSurface
}

func (vm *VM) Object(reference uint32) (*Object, bool) {
	if reference == 0 {
		return nil, false
	}
	object, ok := vm.heap[reference]
	return object, ok
}

// takeReference returns a reference no live object holds. References only
// count upwards, so until the counter has been round the whole 32-bit space
// the next number is always free. After that it is not: an object allocated
// hours earlier can still be alive, and handing its number out again would
// replace it under every field that names it. Zero is null and never given.
func (vm *VM) takeReference() uint32 {
	reference := vm.nextReference
	if vm.referencesReused {
		for reference == 0 || vm.heap[reference] != nil {
			reference++
		}
	}
	vm.nextReference = reference + 1
	if vm.nextReference == 0 {
		vm.nextReference = 1
		vm.referencesReused = true
	}
	return reference
}

func (vm *VM) NewObject(class string, native any) uint32 {
	reference := vm.takeReference()
	vm.heap[reference] = &Object{
		Class:  class,
		Fields: make(map[string]Value),
		Native: native,
	}
	vm.indexThreadObject(reference, vm.heap[reference])
	return reference
}

func (vm *VM) NewString(value string) uint32 {
	return vm.NewObject("java/lang/String", value)
}

func (vm *VM) String(reference uint32) (string, error) {
	object, ok := vm.Object(reference)
	if !ok {
		return "", fmt.Errorf("invalid string reference %d", reference)
	}
	value, ok := object.Native.(string)
	if !ok || object.Class != "java/lang/String" {
		return "", fmt.Errorf("object %d is not a java/lang/String", reference)
	}
	return value, nil
}

func (vm *VM) NewByteArray(data []byte) uint32 {
	elements := make([]Value, len(data))
	for index, value := range data {
		elements[index] = IntValue(int32(int8(value)))
	}
	return vm.newArray("[B", elements)
}

func (vm *VM) ByteArray(reference uint32) ([]byte, error) {
	// Native methods share this conversion boundary. A null byte-array argument
	// is a catchable Java failure, not an invalid host object that should fault
	// the whole machine.
	if reference == 0 {
		return nil, vm.newThrowable("java/lang/NullPointerException", "")
	}
	object, ok := vm.Object(reference)
	if !ok || object.Array == nil || object.Array.Descriptor != "[B" {
		return nil, fmt.Errorf("object %d is not a byte array", reference)
	}
	result := make([]byte, len(object.Array.Elements))
	for index, value := range object.Array.Elements {
		integer, err := value.Int()
		if err != nil {
			return nil, err
		}
		result[index] = byte(integer)
	}
	return result, nil
}

func (vm *VM) IsInstance(reference uint32, class string) bool {
	if reference == 0 {
		return false
	}
	object, ok := vm.Object(reference)
	if !ok {
		return false
	}
	if strings.HasPrefix(class, "[") {
		return object.Array != nil && object.Array.Descriptor == class
	}
	return vm.classAssignable(object.Class, class)
}

func (vm *VM) classAssignable(actual, target string) bool {
	pending := []string{actual}
	visited := make(map[string]struct{})
	for len(pending) != 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current == "" {
			continue
		}
		if _, seen := visited[current]; seen {
			continue
		}
		visited[current] = struct{}{}
		if current == target {
			return true
		}
		if runtime := vm.classes[current]; runtime != nil {
			pending = append(pending, runtime.class.SuperName)
			pending = append(pending, runtime.class.Interfaces...)
			continue
		}
		pending = append(pending, vm.hostSupers[current])
		pending = append(pending, hostInterfaces(current)...)
	}
	return target == "java/lang/Object"
}

// SupportsNativeReference reports whether a host method reference can resolve
// to a registered native directly or through a registered host implementor.
// It is intended for inspectors and compatibility audits, not invocation.
func (vm *VM) SupportsNativeReference(class, name, descriptor string) bool {
	for current := class; current != ""; current = vm.superName(current) {
		if _, ok := vm.natives[nativeKey{current, name, descriptor}]; ok {
			return true
		}
	}
	for key := range vm.natives {
		if key.name == name && key.descriptor == descriptor &&
			vm.classAssignable(key.class, class) {
			return true
		}
	}
	return false
}

// SupportsHostFieldReference reports whether a host static field is registered.
// Guest instance fields do not need registration because their storage is
// allocated lazily on each object.
func (vm *VM) SupportsHostFieldReference(class, name, descriptor string) bool {
	for current := class; current != ""; current = vm.superName(current) {
		if _, ok := vm.hostStatic[fieldStorageKey(current, name, descriptor)]; ok {
			return true
		}
	}
	return false
}

func hostInterfaces(class string) []string {
	switch class {
	case "javax/microedition/io/InputConnection",
		"javax/microedition/io/OutputConnection",
		"javax/microedition/io/DatagramConnection",
		"javax/microedition/io/StreamConnectionNotifier":
		return []string{"javax/microedition/io/Connection"}
	case "javax/microedition/media/Player":
		return []string{"javax/microedition/media/Controllable"}
	case "javax/microedition/media/control/ToneControl",
		"javax/microedition/media/control/VolumeControl":
		return []string{"javax/microedition/media/Control"}
	case "javax/microedition/io/SocketConnection":
		return []string{"javax/microedition/io/StreamConnection"}
	case "javax/microedition/io/SecureConnection":
		return []string{"javax/microedition/io/SocketConnection"}
	case "javax/microedition/io/HttpConnection":
		return []string{"javax/microedition/io/ContentConnection"}
	case "javax/microedition/io/HttpsConnection":
		return []string{"javax/microedition/io/HttpConnection"}
	case "javax/microedition/io/UDPDatagramConnection":
		return []string{"javax/microedition/io/DatagramConnection"}
	case "javax/microedition/io/ServerSocketConnection":
		return []string{"javax/microedition/io/StreamConnectionNotifier"}
	case "javax/microedition/io/CommConnection":
		return []string{"javax/microedition/io/StreamConnection"}
	case "javax/microedition/io/ContentConnection":
		return []string{"javax/microedition/io/StreamConnection"}
	case "javax/microedition/io/StreamConnection":
		return []string{
			"javax/microedition/io/InputConnection",
			"javax/microedition/io/OutputConnection",
		}
	case "java/io/DataInputStream":
		return []string{"java/io/DataInput"}
	case "java/io/DataOutputStream":
		return []string{"java/io/DataOutput"}
	case "javax/microedition/lcdui/ChoiceGroup",
		"javax/microedition/lcdui/List":
		return []string{"javax/microedition/lcdui/Choice"}
	default:
		return nil
	}
}

func isHostInterface(class string) bool {
	switch class {
	case "java/io/DataInput", "java/io/DataOutput", "java/lang/Runnable", "java/lang/Cloneable",
		"java/util/Enumeration", "javax/microedition/io/Connection",
		"javax/microedition/io/ContentConnection",
		"javax/microedition/io/Datagram",
		"javax/microedition/io/DatagramConnection",
		"javax/microedition/io/InputConnection",
		"javax/microedition/io/OutputConnection",
		"javax/microedition/io/StreamConnection",
		"javax/microedition/io/StreamConnectionNotifier",
		"javax/microedition/io/HttpConnection",
		"javax/microedition/io/HttpsConnection",
		"javax/microedition/io/SecureConnection",
		"javax/microedition/io/SecurityInfo",
		"javax/microedition/io/ServerSocketConnection",
		"javax/microedition/io/SocketConnection",
		"javax/microedition/io/UDPDatagramConnection",
		"javax/microedition/io/CommConnection",
		"javax/microedition/lcdui/Choice",
		"javax/microedition/lcdui/CommandListener",
		"javax/microedition/lcdui/ItemCommandListener",
		"javax/microedition/lcdui/ItemStateListener",
		"javax/microedition/media/Control",
		"javax/microedition/media/Controllable",
		"javax/microedition/media/Player",
		"javax/microedition/media/PlayerListener",
		"javax/microedition/media/control/ToneControl",
		"javax/microedition/media/control/VolumeControl",
		"javax/microedition/rms/RecordComparator",
		"javax/microedition/rms/RecordEnumeration",
		"javax/microedition/rms/RecordFilter",
		"javax/microedition/rms/RecordListener":
		return true
	default:
		return false
	}
}

func (vm *VM) InvokeStatic(
	ctx context.Context,
	className, name, descriptor string,
	args ...Value,
) (Value, bool, error) {
	budget := vm.remainingBudget()
	if err := vm.ensureInitialized(ctx, className, &budget); err != nil {
		return Value{}, false, err
	}
	class, method, err := vm.resolveDeclaredMethod(className, name, descriptor)
	if err != nil {
		if native, ok := vm.natives[nativeKey{className, name, descriptor}]; ok {
			return native(ctx, vm, 0, args)
		}
		return Value{}, false, err
	}
	if !method.Static() {
		return Value{}, false, fmt.Errorf("%s.%s%s is not static", className, name, descriptor)
	}
	return vm.execute(ctx, class, method, 0, args, &budget)
}

func (vm *VM) InvokeVirtual(
	ctx context.Context,
	receiver uint32,
	name, descriptor string,
	args ...Value,
) (Value, bool, error) {
	object, ok := vm.Object(receiver)
	if !ok {
		return Value{}, false, fmt.Errorf("SKVM invalid receiver %d", receiver)
	}
	class, method, err := vm.resolveVirtualMethod(object.Class, name, descriptor)
	if err != nil {
		return Value{}, false, fmt.Errorf(
			"%w: %s.%s%s",
			ErrMethodNotFound,
			object.Class,
			name,
			descriptor,
		)
	}
	budget := vm.remainingBudget()
	return vm.execute(ctx, class, method, receiver, args, &budget)
}

func (vm *VM) ShowCurrent(ctx context.Context) error {
	if vm.currentDisplay == 0 {
		return fmt.Errorf("SKVM has no current Displayable")
	}
	return vm.SyncDisplayLifecycle(ctx)
}

// SyncDisplayLifecycle delivers visibility callbacks before the next paint.
// Keeping the shown reference in VM state preserves the callback order across
// save/load and keeps a hidden Canvas alive until hideNotify has run.
func (vm *VM) SyncDisplayLifecycle(ctx context.Context) error {
	const maxTransitions = 16
	for range maxTransitions {
		shown, _ := vm.hostStatic[midpShownDisplay].Reference()
		if shown == vm.currentDisplay {
			return nil
		}
		if shown != 0 {
			vm.hostStatic[midpShownDisplay] = ReferenceValue(0)
			_, _, err := vm.InvokeVirtual(ctx, shown, "hideNotify", "()V")
			err = vm.absorbUncaught("hideNotify", err)
			if err != nil && !errors.Is(err, ErrMethodNotFound) {
				return err
			}
			continue
		}
		if vm.currentDisplay != 0 {
			current := vm.currentDisplay
			vm.hostStatic[midpShownDisplay] = ReferenceValue(current)
			_, _, err := vm.InvokeVirtual(ctx, current, "showNotify", "()V")
			err = vm.absorbUncaught("showNotify", err)
			if err != nil && !errors.Is(err, ErrMethodNotFound) {
				return err
			}
		}
	}
	return fmt.Errorf("SKVM display visibility did not settle")
}

func (vm *VM) PaintCurrent(ctx context.Context) error {
	if vm.currentDisplay == 0 {
		return fmt.Errorf("SKVM has no current Displayable")
	}
	if err := vm.SyncDisplayLifecycle(ctx); err != nil {
		return err
	}
	if vm.currentDisplay == 0 {
		return nil
	}
	// A worker can yield midway through paint(). Keep its repaint request queued
	// until that invocation finishes so another thread cannot advance game state
	// through the same paint cycle.
	if vm.paintInFlight() {
		return nil
	}
	// Consume the request before entering guest code so repaint() called from
	// paint() schedules another pass instead of being lost.
	vm.setRepaintPending(false)
	if err := vm.resetScreenGraphics(); err != nil {
		vm.setRepaintPending(true)
		return fmt.Errorf("reset SKVM paint graphics: %w", err)
	}
	_, _, err := vm.InvokeVirtual(
		ctx,
		vm.currentDisplay,
		"paint",
		vm.paintDescriptor(),
		ReferenceValue(vm.paintGraphics()),
	)
	// A paint that throws has still consumed its request, as on a handset:
	// only a repaint() the title makes again schedules another pass.
	err = vm.absorbUncaught("paint", err)
	if err != nil && !errors.Is(err, ErrMethodNotFound) {
		vm.setRepaintPending(true)
	}
	return err
}

func (vm *VM) paintInFlight() bool {
	descriptor := vm.paintDescriptor()
	containsPaint := func(frames []*frame) bool {
		for _, current := range frames {
			if current.method.Name != "paint" || current.method.Descriptor != descriptor || len(current.locals) == 0 {
				continue
			}
			receiver, err := current.locals[0].Reference()
			if err == nil && receiver == vm.currentDisplay {
				return true
			}
		}
		return false
	}
	if containsPaint(vm.frames) {
		return true
	}
	for _, object := range vm.threadObjects {
		if state, ok := object.Native.(*threadState); ok && state.active && containsPaint(state.continuation) {
			return true
		}
	}
	return false
}

// RepaintPending reports whether the current Displayable requested a paint.
// MIDP repaint requests are coalesced until the host dispatches paint().
func (vm *VM) RepaintPending() bool {
	if vm.currentDisplay == 0 {
		return false
	}
	pending, err := vm.hostStatic[midpRepaintPending].Int()
	return err == nil && pending != 0
}

func (vm *VM) setRepaintPending(pending bool) {
	vm.hostStatic[midpRepaintPending] = boolValue(pending)
}

func (vm *VM) KeyEvent(ctx context.Context, key int32, pressed bool) error {
	// Track physical keys even while another Displayable is current. Aliases
	// for one game action must retain independent held/suppressed lifetimes.
	physical := gameCanvasPhysicalKeyBit(key)
	held, _ := vm.hostStatic[gameCanvasHeldKeys].Int()
	if pressed {
		held |= physical
	} else {
		held &^= physical
	}
	vm.hostStatic[gameCanvasHeldKeys] = IntValue(held)
	if vm.currentDisplay == 0 {
		return fmt.Errorf("SKVM has no current Displayable")
	}
	if handled, err := vm.dispatchLGTTextInput(ctx, key, pressed); handled || err != nil {
		return err
	}
	if vm.currentDisplayIsCard() {
		return vm.dispatchKWISCardKey(ctx, key, pressed)
	}
	method := "keyReleased"
	if pressed {
		method = "keyPressed"
	}
	if vm.IsInstance(vm.currentDisplay, "javax/microedition/lcdui/game/GameCanvas") {
		object, _ := vm.Object(vm.currentDisplay)
		latched, _ := object.Fields["$game.latchedKeys"].Int()
		blocked, _ := object.Fields["$game.blockedKeys"].Int()
		if pressed {
			if physical&^blocked != 0 {
				latched |= gameCanvasKeyMask(key)
			}
		} else {
			blocked &^= physical
		}
		object.Fields["$game.keyStates"] = IntValue(gameCanvasPhysicalKeyMask(held &^ blocked))
		object.Fields["$game.latchedKeys"] = IntValue(latched)
		object.Fields["$game.blockedKeys"] = IntValue(blocked)
		suppress, _ := object.Fields["$game.suppressKeyEvents"].Int()
		if suppress != 0 {
			return nil
		}
	}
	return vm.invokeKeyCallback(ctx, method, key)
}

// KeyRepeat delivers the distinct MIDP keyRepeated callback without changing
// the physical key state established by the original press.
func (vm *VM) KeyRepeat(ctx context.Context, key int32) error {
	if vm.currentDisplay == 0 {
		return fmt.Errorf("SKVM has no current Displayable")
	}
	if vm.currentDisplayIsCard() {
		// The SKT handset generates no key repeats for a Card.
		return nil
	}
	if vm.IsInstance(vm.currentDisplay, "javax/microedition/lcdui/game/GameCanvas") {
		object, _ := vm.Object(vm.currentDisplay)
		suppress, _ := object.Fields["$game.suppressKeyEvents"].Int()
		if suppress != 0 {
			return nil
		}
	}
	return vm.invokeKeyCallback(ctx, "keyRepeated", key)
}

func (vm *VM) invokeKeyCallback(ctx context.Context, method string, key int32) error {
	_, _, err := vm.InvokeVirtual(
		ctx,
		vm.currentDisplay,
		method,
		"(I)V",
		IntValue(key),
	)
	if errors.Is(err, ErrMethodNotFound) {
		return nil
	}
	return vm.absorbUncaught(method, err)
}

// Advance is the SKVM adapter's explicit coordinator operation. It advances
// shared virtual time, delivers timer callbacks through the Java invocation
// gate, and offers other ready events to the adapter callback.
func (vm *VM) Advance(
	ctx context.Context,
	delta time.Duration,
	handle func(shared.Event) error,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if vm.halted {
		vm.services.Events.DropOwner(vm.serviceOwner)
	}
	if err := vm.services.Advance(vm.serviceOwner, delta); err != nil {
		return err
	}
	if vm.halted {
		// An ended title runs no more guest code. Virtual time still moves so
		// the host keeps producing frames of whatever it drew last.
		vm.services.Events.DropOwner(vm.serviceOwner)
		return nil
	}
	if err := vm.runReadyThreads(ctx); err != nil {
		return err
	}
	now := vm.services.Clock.Monotonic()
	for {
		event, ok := vm.services.Events.PopReady(now)
		if !ok {
			return nil
		}
		if event.Owner != vm.serviceOwner {
			if handle == nil {
				return fmt.Errorf(
					"SKVM event %d for owner %d has no adapter",
					event.Sequence,
					event.Owner,
				)
			}
			if err := handle(event); err != nil {
				return err
			}
			continue
		}
		if event.Kind == shared.EventTimer {
			taskReference := uint32(event.Value)
			task, err := vm.timerTask(taskReference)
			if err != nil || task.timer != event.ServiceID || task.cancelled {
				if err != nil {
					return err
				}
				continue
			}
			if task.catchUpPeriod != 0 {
				if err := vm.catchUpTimer(ctx, taskReference, task); err != nil {
					return err
				}
				continue
			}
			if object, ok := vm.Object(taskReference); ok {
				wallOffset := vm.services.Clock.WallMillis() - vm.services.Clock.Monotonic().Milliseconds()
				object.Fields[timerScheduledWall] = LongValue(wallOffset + event.At.Milliseconds())
			}
			timer, err := vm.services.Timers.Get(event.ServiceID, vm.serviceOwner)
			if err != nil {
				return err
			}
			if vm.nativePolicy == NativePolicyLGT && timer.Interval == 0 {
				// A one-shot TimerTask runs on the timer's own thread. Some
				// LGT titles keep that callback alive as their animation loop;
				// run it cooperatively so sleep can park it between frames.
				worker := &threadState{target: taskReference, started: true, active: true, wakeAt: now}
				workerReference := vm.NewObject("java/lang/Thread", worker)
				if err := vm.runThread(ctx, workerReference, worker); err != nil {
					return err
				}
			} else if _, _, err := vm.InvokeVirtual(ctx, taskReference, "run", "()V"); err != nil && !errors.Is(err, ErrMethodNotFound) {
				if err := vm.absorbUncaught("TimerTask.run", err); err != nil {
					return err
				}
			}
			if timer.Interval == 0 {
				if err := vm.retireTimerTask(taskReference, task); err != nil {
					return err
				}
			}
			continue
		}
		if event.Kind == shared.EventApplication &&
			event.Name == callSeriallyEventName {
			if event.Value <= 0 || uint64(event.Value) > uint64(^uint32(0)) {
				return fmt.Errorf("invalid SKVM callSerially reference %d", event.Value)
			}
			if _, _, err := vm.InvokeVirtual(
				ctx,
				uint32(event.Value),
				"run",
				"()V",
			); err != nil {
				if err := vm.absorbUncaught("callSerially", err); err != nil {
					return err
				}
			}
			continue
		}
		if event.Kind == shared.EventAudioComplete {
			for reference, object := range vm.heap {
				clip, ok := object.Native.(*audioClipState)
				if !ok || clip.clip != event.ServiceID {
					continue
				}
				if object.Class != "javax/microedition/media/Player" {
					handled, err := vm.notifyKWISClipEnd(ctx, reference, object)
					if err != nil {
						if err := vm.absorbUncaught("playUpdate", err); err != nil {
							return err
						}
					}
					if handled {
						break
					}
					continue
				}
				if err := vm.finishMIDPPlayer(ctx, reference, object, clip); err != nil {
					return err
				}
				break
			}
			continue
		}
		if handle != nil {
			if err := handle(event); err != nil {
				return err
			}
		}
	}
}

// Start constructs the descriptor main class and executes its MIDlet
// startApp lifecycle method. The returned reference identifies the MIDlet
// object and may be retained by a scheduler or debugger.
func (vm *VM) Start(ctx context.Context, mainClass string) (uint32, error) {
	mainClass = strings.ReplaceAll(mainClass, ".", "/")
	budget := vm.remainingBudget()
	if err := vm.ensureInitialized(ctx, mainClass, &budget); err != nil {
		return 0, err
	}
	reference, err := vm.allocateObject(mainClass)
	if err != nil {
		return 0, err
	}
	vm.applicationReference = reference
	class, constructor, err := vm.resolveDeclaredMethod(mainClass, "<init>", "()V")
	if err != nil {
		return 0, err
	}
	if _, _, err := vm.execute(ctx, class, constructor, reference, nil, &budget); err != nil {
		return 0, err
	}
	class, start, err := vm.resolveVirtualMethod(mainClass, "startApp", "()V")
	if err == nil {
		if _, _, err := vm.execute(ctx, class, start, reference, nil, &budget); err != nil {
			return 0, err
		}
	} else {
		class, start, err = vm.resolveVirtualMethod(
			mainClass,
			"startApp",
			"([Ljava/lang/String;)V",
		)
		if err != nil {
			return 0, err
		}
		arguments := vm.newArray("[Ljava/lang/String;", nil)
		if _, _, err := vm.execute(
			ctx,
			class,
			start,
			reference,
			[]Value{ReferenceValue(arguments)},
			&budget,
		); err != nil {
			return 0, err
		}
	}
	vm.hostStatic[fieldStorageKey(
		applicationRootClass,
		applicationRootField,
		applicationRootDescriptor,
	)] = ReferenceValue(reference)
	return reference, nil
}

func (vm *VM) remainingBudget() uint64 {
	if vm.InstructionLimit == 0 {
		return ^uint64(0)
	}
	if vm.Instructions >= vm.InstructionLimit {
		return 0
	}
	return vm.InstructionLimit - vm.Instructions
}

func (vm *VM) ensureInitialized(
	ctx context.Context,
	className string,
	budget *uint64,
) error {
	runtime, ok := vm.classes[className]
	if !ok {
		return nil
	}
	switch runtime.initState {
	case classInitialized, classInitializing:
		return nil
	case classFailed:
		return fmt.Errorf("SKVM class %q initialization previously failed", className)
	}
	runtime.initState = classInitializing
	if runtime.class.SuperName != "" {
		if err := vm.ensureInitialized(ctx, runtime.class.SuperName, budget); err != nil {
			var yielded *threadYield
			if errors.As(err, &yielded) {
				// The superclass initializer will finish from its worker
				// continuation. Retry this class from the triggering opcode.
				runtime.initState = classUninitialized
				return &classInitYield{cause: yielded}
			}
			runtime.initState = classFailed
			return err
		}
	}
	if initializer, exists := runtime.class.Method("<clinit>", "()V"); exists {
		if _, _, err := vm.execute(ctx, runtime.class, initializer, 0, nil, budget); err != nil {
			var yielded *threadYield
			if errors.As(err, &yielded) {
				// The worker's continuation still contains the initializer. A
				// cooperative yield is not a failed Java class initialization.
				return &classInitYield{cause: yielded}
			}
			runtime.initState = classFailed
			return err
		}
	}
	runtime.initState = classInitialized
	return nil
}

func (vm *VM) allocateObject(className string) (uint32, error) {
	if _, ok := vm.classes[className]; !ok {
		if _, host := vm.hostSupers[className]; !host {
			return 0, fmt.Errorf("SKVM class %q is unavailable", className)
		}
	}
	reference := vm.NewObject(className, nil)
	object := vm.heap[reference]
	for current := className; current != ""; current = vm.superName(current) {
		runtime, ok := vm.classes[current]
		if !ok {
			continue
		}
		for _, field := range runtime.class.Fields {
			if field.AccessFlags&AccessStatic != 0 {
				continue
			}
			value, err := zeroValue(field.Descriptor)
			if err != nil {
				return 0, err
			}
			object.Fields[fieldStorageKey(current, field.Name, field.Descriptor)] = value
		}
	}
	return reference, nil
}

func (vm *VM) newArray(descriptor string, elements []Value) uint32 {
	vm.arrayElementsSinceCollect += len(elements)
	reference := vm.NewObject(descriptor, nil)
	vm.heap[reference].Array = &Array{
		Descriptor: descriptor,
		Elements:   elements,
	}
	return reference
}

func (vm *VM) resolveDeclaredMethod(
	className, name, descriptor string,
) (*Class, Method, error) {
	runtime, ok := vm.classes[className]
	if !ok {
		return nil, Method{}, fmt.Errorf("SKVM class %q is unavailable", className)
	}
	method, ok := runtime.class.Method(name, descriptor)
	if !ok {
		return nil, Method{}, fmt.Errorf(
			"%w: %s.%s%s",
			ErrMethodNotFound,
			className,
			name,
			descriptor,
		)
	}
	return runtime.class, method, nil
}

func (vm *VM) resolveVirtualMethod(
	className, name, descriptor string,
) (*Class, Method, error) {
	if class, method, ok := vm.lookupVirtualMethod(className, name, descriptor); ok {
		return class, method, nil
	}
	return nil, Method{}, fmt.Errorf(
		"%w: %s.%s%s",
		ErrMethodNotFound,
		className,
		name,
		descriptor,
	)
}

// Invocation falls back to host natives when no guest method is present.
// Answer that routine miss without building an error that it would discard.
func (vm *VM) lookupVirtualMethod(
	className, name, descriptor string,
) (*Class, Method, bool) {
	for current := className; current != ""; current = vm.superName(current) {
		runtime, ok := vm.classes[current]
		if !ok {
			continue
		}
		if method, exists := runtime.class.Method(name, descriptor); exists {
			return runtime.class, method, true
		}
	}
	return nil, Method{}, false
}

func (vm *VM) superName(className string) string {
	if runtime, ok := vm.classes[className]; ok {
		return runtime.class.SuperName
	}
	return vm.hostSupers[className]
}

func (vm *VM) constantValue(constant Constant) (Value, error) {
	switch constant.Kind {
	case ConstantInteger:
		return IntValue(constant.Integer), nil
	case ConstantFloat:
		return FloatValue(constant.Float), nil
	case ConstantLong:
		return LongValue(constant.Long), nil
	case ConstantDouble:
		return DoubleValue(constant.Double), nil
	case ConstantString:
		return ReferenceValue(vm.NewString(constant.String)), nil
	case ConstantClass:
		return ReferenceValue(vm.NewObject("java/lang/Class", constant.Class)), nil
	default:
		return Value{}, fmt.Errorf("unsupported constant kind %q", constant.Kind)
	}
}

func (vm *VM) newThrowable(class string, message string) *thrown {
	reference := vm.NewObject(class, message)
	return &thrown{reference: reference, class: class, message: message}
}

func (vm *VM) throwableMatches(reference uint32, catchType string) bool {
	return catchType == "" || vm.IsInstance(reference, catchType)
}

func fieldStorageKey(class, name, descriptor string) string {
	return class + "\x00" + name + "\x00" + descriptor
}

// fieldOwner resolves the declaring class of a Fieldref. Java bytecode may
// name a subclass while the field is stored in its superclass or interface.
func (vm *VM) fieldOwner(reference Reference) string {
	return vm.resolveField(reference).owner
}

func (vm *VM) resolveField(reference Reference) resolvedField {
	if resolved, ok := vm.fieldOwners[reference]; ok {
		return resolved
	}
	visited := make(map[string]bool)
	var find func(string) string
	find = func(name string) string {
		if name == "" || visited[name] {
			return ""
		}
		visited[name] = true
		runtime := vm.classes[name]
		if runtime == nil {
			return ""
		}
		for _, field := range runtime.class.Fields {
			if field.Name == reference.Name && field.Descriptor == reference.Descriptor {
				return name
			}
		}
		for _, parent := range runtime.class.Interfaces {
			if owner := find(parent); owner != "" {
				return owner
			}
		}
		return find(runtime.class.SuperName)
	}
	owner := find(reference.Class)
	if owner == "" {
		// Host fields retain their existing reference-class storage key.
		owner = reference.Class
	}
	if vm.fieldOwners == nil {
		vm.fieldOwners = make(map[Reference]resolvedField)
	}
	resolved := resolvedField{owner: owner, key: fieldStorageKey(owner, reference.Name, reference.Descriptor)}
	vm.fieldOwners[reference] = resolved
	return resolved
}

func defaultHostSupers() map[string]string {
	return map[string]string{
		"java/lang/Object":                                     "",
		"java/lang/Class":                                      "java/lang/Object",
		"java/lang/Math":                                       "java/lang/Object",
		"java/lang/System":                                     "java/lang/Object",
		"java/lang/Runnable":                                   "java/lang/Object",
		"java/lang/String":                                     "java/lang/Object",
		"java/lang/StringBuffer":                               "java/lang/Object",
		"java/lang/Thread":                                     "java/lang/Object",
		"java/lang/Runtime":                                    "java/lang/Object",
		"java/lang/Integer":                                    "java/lang/Object",
		"java/lang/Byte":                                       "java/lang/Object",
		"java/lang/Long":                                       "java/lang/Object",
		"java/lang/Boolean":                                    "java/lang/Object",
		"java/lang/Character":                                  "java/lang/Object",
		"java/lang/Short":                                      "java/lang/Object",
		"java/lang/Float":                                      "java/lang/Object",
		"java/lang/Double":                                     "java/lang/Object",
		"java/util/Random":                                     "java/lang/Object",
		"java/util/Vector":                                     "java/lang/Object",
		"java/util/Stack":                                      "java/util/Vector",
		"java/util/Hashtable":                                  "java/lang/Object",
		"java/util/Enumeration":                                "java/lang/Object",
		"java/util/Date":                                       "java/lang/Object",
		"java/util/Calendar":                                   "java/lang/Object",
		"java/util/TimeZone":                                   "java/lang/Object",
		"java/util/Timer":                                      "java/lang/Object",
		"java/util/TimerTask":                                  "java/lang/Object",
		"java/io/InputStream":                                  "java/lang/Object",
		"java/io/OutputStream":                                 "java/lang/Object",
		"java/io/PrintStream":                                  "java/io/OutputStream",
		"java/io/ByteArrayInputStream":                         "java/io/InputStream",
		"java/io/ByteArrayOutputStream":                        "java/io/OutputStream",
		"java/io/DataInputStream":                              "java/io/InputStream",
		"java/io/DataOutputStream":                             "java/io/OutputStream",
		"java/io/DataInput":                                    "java/lang/Object",
		"java/io/DataOutput":                                   "java/lang/Object",
		"java/io/Reader":                                       "java/lang/Object",
		"java/io/InputStreamReader":                            "java/io/Reader",
		"java/io/Writer":                                       "java/lang/Object",
		"java/io/OutputStreamWriter":                           "java/io/Writer",
		"java/lang/ref/Reference":                              "java/lang/Object",
		"java/lang/ref/WeakReference":                          "java/lang/ref/Reference",
		"javax/microedition/io/Connection":                     "java/lang/Object",
		"javax/microedition/io/Connector":                      "java/lang/Object",
		"javax/microedition/io/Datagram":                       "java/lang/Object",
		"javax/microedition/io/DatagramConnection":             "java/lang/Object",
		"javax/microedition/io/InputConnection":                "java/lang/Object",
		"javax/microedition/io/OutputConnection":               "java/lang/Object",
		"javax/microedition/io/StreamConnection":               "java/lang/Object",
		"javax/microedition/io/StreamConnectionNotifier":       "java/lang/Object",
		"javax/microedition/io/ContentConnection":              "java/lang/Object",
		"javax/microedition/io/ConnectionNotFoundException":    "java/io/IOException",
		"javax/microedition/io/HttpConnection":                 "java/lang/Object",
		"javax/microedition/io/SocketConnection":               "java/lang/Object",
		"javax/microedition/io/SecureConnection":               "javax/microedition/io/SocketConnection",
		"javax/microedition/io/SecurityInfo":                   "java/lang/Object",
		"javax/microedition/io/HttpsConnection":                "javax/microedition/io/HttpConnection",
		"javax/microedition/io/UDPDatagramConnection":          "javax/microedition/io/DatagramConnection",
		"javax/microedition/io/ServerSocketConnection":         "javax/microedition/io/StreamConnectionNotifier",
		"javax/microedition/io/CommConnection":                 "java/lang/Object",
		"javax/microedition/io/PushRegistry":                   "java/lang/Object",
		"javax/microedition/pki/Certificate":                   "java/lang/Object",
		"javax/microedition/pki/CertificateException":          "java/io/IOException",
		"javax/microedition/midlet/MIDlet":                     "java/lang/Object",
		"javax/microedition/midlet/MIDletStateChangeException": "java/lang/Exception",
		"javax/microedition/lcdui/Display":                     "java/lang/Object",
		"javax/microedition/lcdui/Displayable":                 "java/lang/Object",
		"javax/microedition/lcdui/Canvas":                      "javax/microedition/lcdui/Displayable",
		"javax/microedition/lcdui/Graphics":                    "java/lang/Object",
		"javax/microedition/lcdui/Image":                       "java/lang/Object",
		"javax/microedition/lcdui/Font":                        "java/lang/Object",
		"javax/microedition/lcdui/Screen":                      "javax/microedition/lcdui/Displayable",
		"javax/microedition/lcdui/Alert":                       "javax/microedition/lcdui/Screen",
		"javax/microedition/lcdui/AlertType":                   "java/lang/Object",
		"javax/microedition/lcdui/Choice":                      "java/lang/Object",
		"javax/microedition/lcdui/ChoiceGroup":                 "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/Command":                     "java/lang/Object",
		"javax/microedition/lcdui/CommandListener":             "java/lang/Object",
		"javax/microedition/lcdui/CustomItem":                  "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/DateField":                   "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/Form":                        "javax/microedition/lcdui/Screen",
		"javax/microedition/lcdui/Gauge":                       "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/ImageItem":                   "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/Item":                        "java/lang/Object",
		"javax/microedition/lcdui/ItemCommandListener":         "java/lang/Object",
		"javax/microedition/lcdui/ItemStateListener":           "java/lang/Object",
		"javax/microedition/lcdui/List":                        "javax/microedition/lcdui/Screen",
		"javax/microedition/lcdui/Spacer":                      "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/StringItem":                  "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/TextBox":                     "javax/microedition/lcdui/Screen",
		"javax/microedition/lcdui/TextField":                   "javax/microedition/lcdui/Item",
		"javax/microedition/lcdui/Ticker":                      "java/lang/Object",
		"javax/microedition/lcdui/game/GameCanvas":             "javax/microedition/lcdui/Canvas",
		"javax/microedition/lcdui/game/Layer":                  "java/lang/Object",
		"javax/microedition/lcdui/game/LayerManager":           "java/lang/Object",
		"javax/microedition/lcdui/game/Sprite":                 "javax/microedition/lcdui/game/Layer",
		"javax/microedition/lcdui/game/TiledLayer":             "javax/microedition/lcdui/game/Layer",
		"javax/microedition/media/Control":                     "java/lang/Object",
		"javax/microedition/media/Controllable":                "java/lang/Object",
		"javax/microedition/media/Manager":                     "java/lang/Object",
		"javax/microedition/media/MediaException":              "java/lang/Exception",
		"javax/microedition/media/Player":                      "java/lang/Object",
		"javax/microedition/media/PlayerListener":              "java/lang/Object",
		"javax/microedition/media/control/ToneControl":         "java/lang/Object",
		"javax/microedition/media/control/VolumeControl":       "java/lang/Object",
		"javax/microedition/rms/InvalidRecordIDException":      "javax/microedition/rms/RecordStoreException",
		"javax/microedition/rms/RecordComparator":              "java/lang/Object",
		"javax/microedition/rms/RecordEnumeration":             "java/lang/Object",
		"javax/microedition/rms/RecordFilter":                  "java/lang/Object",
		"javax/microedition/rms/RecordListener":                "java/lang/Object",
		"javax/microedition/rms/RecordStoreFullException":      "javax/microedition/rms/RecordStoreException",
		"javax/microedition/rms/RecordStoreNotFoundException":  "javax/microedition/rms/RecordStoreException",
		"javax/microedition/rms/RecordStoreNotOpenException":   "javax/microedition/rms/RecordStoreException",
		"javax/microedition/rms/RecordStore":                   "java/lang/Object",
		"com/skt/m/AudioClip":                                  "java/lang/Object",
		"com/skt/m/Graphics2D":                                 "java/lang/Object",
		"com/skt/m/ProgressBar":                                "java/lang/Object",
		"com/sun/midp/lcdui/InputMethodHandler":                "java/lang/Object",
		"com/xce/io/XFile":                                     "java/lang/Object",
		"com/xce/io/FileInputStream":                           "java/io/InputStream",
		"com/xce/io/FileOutputStream":                          "java/io/OutputStream",
		"com/xce/io/ByteToCharConverter":                       "java/lang/Object",
		"com/xce/io/ByteToCharEUC_KR":                          "com/xce/io/ByteToCharConverter",
		"com/xce/lcdui/XTextField":                             "java/lang/Object",
		"com/xce/lcdui/TextComponentHandler":                   "java/lang/Object",
		"org/kwis/msp/io/File":                                 "java/lang/Object",
		"org/kwis/msp/io/FileSystem":                           "java/lang/Object",
		"org/kwis/msp/lcdui/Jlet":                              "java/lang/Object",
		"org/kwis/msp/lcdui/Card":                              "java/lang/Object",
		"org/kwis/msp/lcdui/Display":                           "java/lang/Object",
		"org/kwis/msp/lcdui/Graphics":                          "java/lang/Object",
		"org/kwis/msp/lcdui/Image":                             "java/lang/Object",
		"org/kwis/msp/lcdui/Font":                              "java/lang/Object",
		"org/kwis/msf/io/Network":                              "java/lang/Object",
		"org/kwis/msf/io/Socket":                               "java/lang/Object",
		"org/kwis/msf/io/URL":                                  "java/lang/Object",
		"java/lang/Throwable":                                  "java/lang/Object",
		"java/lang/Exception":                                  "java/lang/Throwable",
		"java/lang/Error":                                      "java/lang/Throwable",
		"java/lang/VirtualMachineError":                        "java/lang/Error",
		"java/lang/OutOfMemoryError":                           "java/lang/VirtualMachineError",
		"java/lang/StackOverflowError":                         "java/lang/VirtualMachineError",
		"java/lang/RuntimeException":                           "java/lang/Exception",
		"java/lang/NullPointerException":                       "java/lang/RuntimeException",
		"java/lang/ArithmeticException":                        "java/lang/RuntimeException",
		"java/lang/ArrayIndexOutOfBoundsException":             "java/lang/RuntimeException",
		"java/lang/NegativeArraySizeException":                 "java/lang/RuntimeException",
		"java/lang/ClassCastException":                         "java/lang/RuntimeException",
		"java/lang/ArrayStoreException":                        "java/lang/RuntimeException",
		"java/lang/IllegalArgumentException":                   "java/lang/RuntimeException",
		"java/lang/NumberFormatException":                      "java/lang/IllegalArgumentException",
		"java/lang/IllegalStateException":                      "java/lang/RuntimeException",
		"java/lang/IllegalThreadStateException":                "java/lang/IllegalArgumentException",
		"java/lang/IllegalMonitorStateException":               "java/lang/RuntimeException",
		"java/lang/SecurityException":                          "java/lang/RuntimeException",
		"java/lang/UnsupportedOperationException":              "java/lang/RuntimeException",
		"java/lang/ClassNotFoundException":                     "java/lang/Exception",
		"java/lang/IllegalAccessException":                     "java/lang/Exception",
		"java/lang/InstantiationException":                     "java/lang/Exception",
		"java/lang/InterruptedException":                       "java/lang/Exception",
		"java/lang/Cloneable":                                  "java/lang/Object",
		"java/lang/CloneNotSupportedException":                 "java/lang/Exception",
		"java/lang/NoClassDefFoundError":                       "java/lang/Error",
		"java/util/NoSuchElementException":                     "java/lang/RuntimeException",
		"java/util/EmptyStackException":                        "java/lang/RuntimeException",
		"java/lang/IndexOutOfBoundsException":                  "java/lang/RuntimeException",
		"java/lang/StringIndexOutOfBoundsException":            "java/lang/IndexOutOfBoundsException",
		"java/io/IOException":                                  "java/lang/Exception",
		"java/io/EOFException":                                 "java/io/IOException",
		"java/io/InterruptedIOException":                       "java/io/IOException",
		"java/io/UTFDataFormatException":                       "java/io/IOException",
		"java/io/UnsupportedEncodingException":                 "java/io/IOException",
		"javax/microedition/rms/RecordStoreException":          "java/lang/Exception",
	}
}
