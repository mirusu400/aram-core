package raptor

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"strings"

	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
)

// errRaptorGuestHeapExhausted is the cause NewRaptorJavaObject wraps when
// guest.Heap.Allocate answers (0, nil): the allocator found no fault, only no
// free block large enough. A test can tell that apart from a real I/O error
// with errors.Is.
var errRaptorGuestHeapExhausted = errors.New("guest heap exhausted")

func (r *Runtime) NewRaptorJavaObject(holder uint32) (uint32, error) {
	java, err := r.ensureJavaRuntime()
	if err != nil {
		return 0, err
	}
	class := r.raptorJavaClassForObject(java, holder)
	if class != nil {
		holder = class.Holder
	}
	class, err = r.inspectRaptorJavaClass(java, holder)
	if err != nil {
		if host := java.classes[holder]; host != nil {
			class = host
		} else {
			return 0, err
		}
	}
	// Build the vtable unless it is already one we linked (a heap allocation).
	// An unlinked class's descriptor+0x0c still holds the guest's own value (0
	// or a module/descriptor address), whose method slots are not populated for
	// host dispatch; instantiating it and dispatching through it branches to a
	// null slot (훼밀리마트타이쿤 constructs an object whose vtable is a raw descriptor
	// pointer and calls vtable+8).
	if class.vtable < raptorJavaHeapBase && len(java.flatVirtual) != 0 {
		if err := r.buildRaptorJavaVTable(java, class, uint32(len(java.flatVirtual))); err != nil {
			return 0, err
		}
	}
	// Stage 2 of issue #200's heap-lifetime fix: go through the shared host's
	// collect-and-retry allocator rather than r.Public.Heap.Allocate directly,
	// so a title whose live set has genuinely grown past the heap gets the
	// same chance to reclaim garbage a KTF-mirror allocation already had.
	// Safe only because stage 1 first taught that collector Raptor's own
	// roots (classes, the current card, thread contexts) and gave
	// lgtToKTF/ktfToLGT weak-table treatment - without that, a collection
	// reached from here would free live Raptor state the moment nothing else
	// in scanned guest memory happened to reference it.
	instance, err := java.Host.AllocateJavaHeapBytes(12, true)
	if err != nil || instance == 0 {
		if err == nil {
			err = errRaptorGuestHeapExhausted
		}
		return 0, fmt.Errorf("allocate Raptor Java object (12 bytes): %w", err)
	}
	// instance is not reachable from any real root until the writes below
	// link it (its vtable/holder/fields words are still whatever
	// AllocateJavaHeapBytes' clear left them), so a collection the very next
	// allocation's retry-after-collect triggers would otherwise free it out
	// from under this function and hand the same address to fields, aliasing
	// the two. Pin it for exactly as long as that window is open.
	java.constructing[instance] = true
	defer delete(java.constructing, instance)
	fieldBytes := max(uint32(4), class.fieldSize*4)
	fields, err := java.Host.AllocateJavaHeapBytes(fieldBytes, true)
	if err != nil || fields == 0 {
		if err == nil {
			err = errRaptorGuestHeapExhausted
		}
		// class.fieldSize came off the guest's own class descriptor: naming it
		// here lets a report tell "the heap is genuinely full" apart from "this
		// class's field count is nonsense", which a bare error could not.
		return 0, fmt.Errorf("allocate Raptor Java object fields (%d bytes, class %q fieldSize=%d): %w",
			fieldBytes, class.Name, class.fieldSize, err)
	}
	if err := r.Public.WriteU32(instance, class.vtable); err != nil {
		return 0, err
	}
	if err := r.Public.WriteU32(instance+4, holder); err != nil {
		return 0, err
	}
	if err := r.Public.WriteU32(instance+8, fields); err != nil {
		return 0, err
	}
	hostName := class.Name
	if class.hostClass == 0 {
		hostName = class.parentName
	}
	for hostName != "" && java.ClassByName[hostName] != nil &&
		java.ClassByName[hostName].hostClass == 0 {
		hostName = java.ClassByName[hostName].parentName
	}
	if hostName == "" {
		hostName = "java/lang/Object"
	}
	hostClass, err := java.Host.EnsureJavaClass(hostName)
	if err != nil {
		return 0, err
	}
	hostInfo, err := java.Host.InspectJavaClass(hostClass)
	if err != nil {
		return 0, err
	}
	mirror, err := java.Host.NewJavaInstanceForClass(hostInfo)
	if err != nil {
		return 0, err
	}
	java.lgtToKTF[instance] = mirror
	java.ktfToLGT[mirror] = instance
	if class.vtable != 0 {
		if err := r.Public.WriteU32(instance, class.vtable); err != nil {
			return 0, err
		}
	}
	return instance, nil
}

// NewRaptorJavaMainObject constructs the Jlet selected for launch and binds it
// to both halves of the bridge before guest code can run its constructor.
//
// Raptor and its embedded KTF Java host share one guest heap. A constructor is
// allowed to call System.gc() or Runtime.gc(), but the extra root walker only
// knows the launch object through JavaRuntime.MainInstance. Returning an
// unbound object to the launch path therefore opens a collection window where
// the live Jlet and its KTF mirror can be reclaimed before <init> returns.
func (r *Runtime) NewRaptorJavaMainObject(holder uint32) (uint32, error) {
	instance, err := r.NewRaptorJavaObject(holder)
	if err != nil {
		return 0, err
	}
	if err := r.SetRaptorJavaMainInstance(instance); err != nil {
		return 0, err
	}
	return instance, nil
}

// SetRaptorJavaMainInstance binds the Raptor main Jlet to its KTF mirror.
// KTF's Jlet host methods return KTF object addresses, which the bridge then
// maps back to Raptor objects. Storing the Raptor address there instead makes
// the bridge parse a Raptor header as a KTF class when getCurrentJlet returns.
func (r *Runtime) SetRaptorJavaMainInstance(instance uint32) error {
	if r == nil || r.Java == nil || r.Java.Host == nil {
		return errors.New("Raptor Java runtime is absent")
	}
	mirror := r.Java.lgtToKTF[instance]
	if mirror == 0 {
		return fmt.Errorf("Raptor Java main instance 0x%08x has no KTF mirror", instance)
	}
	r.Java.MainInstance = instance
	r.Java.Host.MainJlet = mirror
	return nil
}

func (r *Runtime) ensureRaptorJavaClassObject(
	java *JavaRuntime,
	class *raptorJavaClass,
) (uint32, error) {
	if class.classObject != 0 {
		return class.classObject, nil
	}
	object, err := r.Public.Heap.Allocate(12, true)
	if err != nil || object == 0 {
		return 0, errors.New("allocate Raptor Java class object")
	}
	// Class data includes eight VM bookkeeping words followed by storage whose
	// high-water mark is described independently from instance field size.
	// AOT code addresses static fields through staticBase; ignoring it lets a
	// large class overwrite the allocation that follows its class object.
	dataWords := max(class.fieldSize, class.staticBase) + 8
	data, err := r.Public.Heap.Allocate(dataWords*4, true)
	if err != nil || data == 0 {
		return 0, errors.New("allocate Raptor Java class data")
	}
	if err := r.Public.WriteU32(object+4, class.Holder); err != nil {
		return 0, err
	}
	if err := r.Public.WriteU32(object+8, data); err != nil {
		return 0, err
	}
	// AOT check-cast sequences read the VM type token from the third
	// bookkeeping word. Keep it stable and non-null even though the host-side
	// type check currently only needs to distinguish initialized classes.
	if err := r.Public.WriteU32(data+8, class.Holder); err != nil {
		return 0, err
	}
	class.classObject = object
	if err := r.writeRaptorJavaClassState(class, 3); err != nil {
		return 0, err
	}
	return object, nil
}

func (r *Runtime) writeRaptorJavaClassState(
	class *raptorJavaClass,
	state uint16,
) error {
	if class.classObject == 0 {
		return errors.New("Raptor Java class object is absent")
	}
	data, err := r.Public.ReadU32(class.classObject + 8)
	if err != nil {
		return err
	}
	var encoded [2]byte
	binary.LittleEndian.PutUint16(encoded[:], state)
	return r.CPU.WriteMemory(data+0x10, encoded[:])
}

func (r *Runtime) raptorJavaClassForObject(
	java *JavaRuntime,
	object uint32,
) *raptorJavaClass {
	if object == 0 {
		return nil
	}
	if class := java.classes[object]; class != nil {
		return class
	}
	// Lowest holder wins rather than whichever the map produced first: two
	// classes can carry the same class object, and answering a different one
	// from run to run is the same replay-breaking nondeterminism
	// raptorJavaLinkOrder exists to remove.
	var byClassObject *raptorJavaClass
	for _, class := range java.classes {
		if class.classObject != 0 && class.classObject == object {
			if byClassObject == nil || class.Holder < byClassObject.Holder {
				byClassObject = class
			}
		}
	}
	if byClassObject != nil {
		return byClassObject
	}
	holder, err := r.Public.ReadU32(object + 4)
	if err != nil {
		return nil
	}
	return java.classes[holder]
}

func (r *Runtime) newRaptorJavaArray(element, count uint32) (uint32, error) {
	if count > 1<<24 {
		return 0, fmt.Errorf("Raptor Java array length %d exceeds limit", count)
	}
	elementSize := uint32(4)
	if width, primitive := raptorJavaPrimitiveArrayElementSize(element); primitive {
		elementSize = width
	}
	java, err := r.ensureJavaRuntime()
	if err != nil {
		return 0, err
	}
	instance, err := java.Host.AllocateJavaHeapBytes(12, true)
	if err != nil || instance == 0 {
		if err == nil {
			err = errRaptorGuestHeapExhausted
		}
		return 0, fmt.Errorf("allocate Raptor Java array: %w", err)
	}
	// The header is not reachable from guest roots until its body and vtable are
	// linked. A collection while allocating either one must retain it.
	java.constructing[instance] = true
	defer delete(java.constructing, instance)
	body, err := java.Host.AllocateJavaHeapBytes(4+count*elementSize, true)
	if err != nil || body == 0 {
		if err == nil {
			err = errRaptorGuestHeapExhausted
		}
		return 0, fmt.Errorf("allocate Raptor Java array body (%d bytes): %w", 4+count*elementSize, err)
	}
	if err := r.Public.WriteU32(instance+8, body); err != nil {
		return 0, err
	}
	if err := r.Public.WriteU32(body, count); err != nil {
		return 0, err
	}
	className := "[Ljava/lang/Object;"
	_, primitive := raptorJavaPrimitiveArrayElementSize(element)
	if primitive {
		className = "[" + string(byte(element))
	} else if rank := raptorPrimitiveArrayRank(element); rank > 1 {
		className = strings.Repeat("[", int(rank)) + string(byte(element))
	}
	// A failure here is a KTF-side mirror the LGT array will simply run
	// without, not a reason to discard the array the two allocations above
	// already built. It happens when the element class's KTF object has
	// been collected out from under a still-live reference (issue #145):
	// EnsureJavaClass hands back a cached address whose descriptor now
	// reads zero (슈퍼액션히어로 hits this while sizing a later array, well
	// after the class it names first resolved cleanly).
	if mirror, err := java.Host.NewJavaArray(className, count, elementSize); err == nil && mirror != 0 {
		java.lgtToKTF[instance] = mirror
		java.ktfToLGT[mirror] = instance
		if primitive {
			r.noteRaptorPrimitiveArray(java, mirror, elementSize)
		}
	}
	// Give the array an object header so a guest that virtual-dispatches on an
	// array reference (Java array types extend Object; some AOT call sites also
	// treat an array-typed local as a receiver) loads a real vtable instead of
	// the zero header, which would branch to address 0. The shared array vtable
	// is all no-op stubs, so the call returns 0 without touching the array body
	// (간호사타이쿤2 dispatches a method on a 12-element array during construct).
	if arrayVTable, vtErr := r.raptorJavaArrayVTable(java); vtErr == nil && arrayVTable != 0 {
		if err := r.Public.WriteU32(instance, arrayVTable); err != nil {
			return 0, err
		}
	}
	return instance, nil
}

// newRaptorJavaMultiArray allocates a multi-dimensional Java array, mirroring
// the JVM multianewarray primitive that the LGT AOT compiler emits as Java
// host ordinal 17. r0 carries the innermost element descriptor, r1 points at a
// contiguous block of `dimensions` 32-bit counts (outermost first), and r2 is
// the dimension count. The outer levels are reference arrays whose slots hold
// the freshly allocated inner arrays, so a guest access like board[i][j] finds
// a real nested array instead of the null that an unhandled ordinal leaves
// behind (SD?쒓뎅?꾩웳 builds its board with new X[5][10] during startApp).
func (r *Runtime) newRaptorJavaMultiArray(
	element, dimensionsPtr, dimensions uint32,
) (uint32, error) {
	if dimensions == 0 {
		return 0, nil
	}
	if dimensions > 8 {
		return 0, fmt.Errorf("Raptor Java multi-array rank %d exceeds limit", dimensions)
	}
	counts := make([]uint32, dimensions)
	for i := uint32(0); i < dimensions; i++ {
		count, err := r.Public.ReadU32(dimensionsPtr + i*4)
		if err != nil {
			return 0, err
		}
		counts[i] = count
	}
	return r.buildRaptorJavaMultiArray(element, counts)
}

func (r *Runtime) buildRaptorJavaMultiArray(
	element uint32, counts []uint32,
) (uint32, error) {
	if len(counts) == 1 {
		return r.newRaptorJavaArray(element, counts[0])
	}
	// Outer levels are object/reference arrays holding the nested arrays. A zero
	// count leaves an empty outer array, matching the JVM (no inner allocation).
	outerElement, innerElement := uint32(0), element
	if rank := raptorPrimitiveArrayRank(element); rank > 1 {
		outerElement = element
		innerElement = element - 1<<8
		if rank == 2 {
			innerElement = element & 0xff
		}
	}
	outer, err := r.newRaptorJavaArray(outerElement, counts[0])
	if err != nil {
		return 0, err
	}
	// Until this returns the outer array is in no guest register, stack slot
	// or field: only this function names it. Building an inner array can
	// collect, and that collection took the outer array and every inner
	// array already stored in it (issue #693).
	java, err := r.ensureJavaRuntime()
	if err != nil {
		return 0, err
	}
	if !java.constructing[outer] {
		java.constructing[outer] = true
		defer delete(java.constructing, outer)
	}
	for index := uint32(0); index < counts[0]; index++ {
		inner, innerErr := r.buildRaptorJavaMultiArray(innerElement, counts[1:])
		if innerErr != nil {
			return 0, innerErr
		}
		if storeErr := r.storeRaptorJavaArray(outer, index, inner); storeErr != nil {
			return 0, storeErr
		}
	}
	return outer, nil
}

func (r *Runtime) storeRaptorJavaArray(
	array, index, value uint32,
) error {
	if array == 0 {
		// Storing into a null array is a NullPointerException on a device, which
		// the guest catches or guards; the Raptor bridge cannot deliver that
		// exception, so faulting the machine is worse than the device behavior.
		// Treat it as a no-op (일지매영웅전기 stores into a null array during startup).
		return nil
	}
	body, err := r.Public.ReadU32(array + 8)
	if err != nil || body == 0 {
		return errors.New("Raptor Java array body is null")
	}
	length, err := r.Public.ReadU32(body)
	if err != nil {
		return err
	}
	if index >= length {
		// An out-of-bounds store is an ArrayIndexOutOfBoundsException on a device,
		// which the guest catches or guards, exactly like the null-array store
		// above; the Raptor bridge cannot deliver that exception, so dropping the
		// write matches the device's caught-exception path better than faulting
		// the whole machine (서든어택포켓 stores past a zero-length array during
		// construct).
		return nil
	}
	if err := r.Public.WriteU32(body+4+index*4, value); err != nil {
		return err
	}
	java, err := r.ensureJavaRuntime()
	if err != nil {
		return err
	}
	if mirror := java.lgtToKTF[array]; mirror != 0 {
		mirrorWords, readErr := java.Host.ReadWords(mirror, 2)
		if readErr != nil {
			return readErr
		}
		if mirrorWords[0] == 0 {
			// The KTF-side mirror can be collected out from under a live LGT
			// reference (issue #145): its body word reads back zero even
			// though lgtToKTF still names it. The LGT-side store above
			// already landed, so the array is not lost - only the mirror
			// copy the KTF-hosted half of the bridge reads is stale. That
			// mismatch is real but not fatal; dereferencing the stale
			// pointer is (체스마스터, 슈퍼액션히어로 both hit this mid-loop).
			return nil
		}
		if mapped := java.lgtToKTF[value]; mapped != 0 {
			value = mapped
		}
		return java.Host.WriteU32(mirrorWords[0]+8+index*4, value)
	}
	return nil
}

func (r *Runtime) checkRaptorJavaType() (guest.WIPIReturn, string, bool, error) {
	const name = "RAPTOR.java.checkType"
	// The AOT caller loads the actual class from the object's vtable into r0,
	// then resolves the required class into r1. Reversing them rejects valid
	// subclass-to-parent casts and accepts the invalid parent-to-subclass cast.
	actual, err := r.CPU.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return guest.WIPIReturn{}, name, true, err
	}
	target, err := r.CPU.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return guest.WIPIReturn{}, name, true, err
	}
	if actual == 0 {
		// Raptor array vtables deliberately keep their class-holder slot zero
		// (see raptorJavaArrayVTable), so the AOT cast sequence passes zero as
		// the actual class even for a non-null primitive array. Ordinal 14
		// supplies the target as its compact primitive-array token. Accept that
		// pair; a real null checked against an ordinary class holder still
		// follows the false path below.
		if _, primitive := raptorJavaPrimitiveArrayElementSize(target); primitive ||
			raptorPrimitiveArrayRank(target) != 0 {
			return guest.WIPIReturn{Low: 1}, name, true, nil
		}
		return guest.WIPIReturn{}, name, true, nil
	}
	if target == 0 || target == actual {
		return guest.WIPIReturn{Low: 1}, name, true, nil
	}

	java, err := r.ensureJavaRuntime()
	if err != nil {
		return guest.WIPIReturn{}, name, true, err
	}
	targetClass := r.raptorJavaClassForObject(java, target)
	actualClass := r.raptorJavaClassForObject(java, actual)
	if targetClass == nil || actualClass == nil {
		// Raptor also uses this ordinal with compact, non-class tokens. Preserve
		// the historical non-null result when either form cannot be resolved.
		return guest.WIPIReturn{Low: 1}, name, true, nil
	}
	if r.raptorClassImplements(java, actualClass, targetClass.Name) {
		return guest.WIPIReturn{Low: 1}, name, true, nil
	}

	// Legend of Master casts the selected inventory entry before assigning it
	// to an equipment slot. Treating every non-null class token as compatible
	// allowed sibling types such as potions to replace the selected equipment.
	return guest.WIPIReturn{}, name, true, nil
}

// resolveRaptorJavaOverload re-selects an overloaded host method from the actual
// runtime argument type. The AOT class method table can route an overloaded host
// method to the wrong descriptor: all four org/kwis/msp/lcdui/Image.createImage
// overloads share the name, and the slot our linker filled resolved to the (II)
// blank-image variant, so a createImage(String)/([BII)/(Image) call was treated
// as createImage(width,height) with the object pointer as the width (메이플스토리2007
// loads sprites via createImage(String) and faulted with an "invalid image size").
func (r *Runtime) resolveRaptorJavaOverload(java *JavaRuntime, method raptorJavaMethod) raptorJavaMethod {
	if method.className != "org/kwis/msp/lcdui/Image" || method.Name != "createImage" ||
		method.descriptor != "(II)Lorg/kwis/msp/lcdui/Image;" {
		return method
	}
	// createImage is static, so argument 0 is r0. A small value is a real width;
	// only a heap reference indicates a different (object-argument) overload.
	arg0, err := r.CPU.ReadRegister(cpu.RegisterR0)
	if err != nil || arg0 < raptorJavaHeapBase {
		return method
	}
	if class := r.raptorJavaClassForObject(java, arg0); class != nil {
		switch class.Name {
		case "java/lang/String":
			method.descriptor = "(Ljava/lang/String;)Lorg/kwis/msp/lcdui/Image;"
		case "org/kwis/msp/lcdui/Image":
			method.descriptor = "(Lorg/kwis/msp/lcdui/Image;)Lorg/kwis/msp/lcdui/Image;"
		case "[B":
			method.descriptor = "([BII)Lorg/kwis/msp/lcdui/Image;"
		}
	}
	return method
}

// copyRaptorArrayBodies performs System.arraycopy directly on the Raptor array
// bodies (obj+8 -> length word, then elements), which the AOT code reads and
// writes with plain loads and stores. Both operands are Raptor arrays here, so
// their element size is taken from the KTF mirror class. A missing body or
// out-of-range read is treated as a no-op rather than a fault, matching the
// host VM leniency the rest of the bridge relies on.
func (r *Runtime) copyRaptorArrayBodies(java *JavaRuntime, arguments []uint32) error {
	source, sourcePos := arguments[0], arguments[1]
	target, targetPos, count := arguments[2], arguments[3], arguments[4]
	if source == 0 || target == 0 || count == 0 {
		return nil
	}
	sourceBody, err := r.Public.ReadU32(source + 8)
	if err != nil || sourceBody == 0 {
		return nil
	}
	targetBody, err := r.Public.ReadU32(target + 8)
	if err != nil || targetBody == 0 {
		return nil
	}
	sourceLength, err := r.Public.ReadU32(sourceBody)
	if err != nil {
		return nil
	}
	targetLength, err := r.Public.ReadU32(targetBody)
	if err != nil {
		return nil
	}
	// Java rejects negative indices and copies extending past either array.
	// Positions arrive as uint32, so a negative one would otherwise wrap the
	// address calculation and can write into an adjacent object header.
	if sourcePos > sourceLength || targetPos > targetLength ||
		count > sourceLength-sourcePos || count > targetLength-targetPos {
		return nil
	}
	element := uint32(4)
	if size, sizeErr := java.Host.ArrayElementSize(java.lgtToKTF[target]); sizeErr == nil && size != 0 {
		element = size
	}
	if count > maxRaptorArraySyncElements || uint64(count)*uint64(element) > uint64(^uint32(0)) {
		return nil
	}
	buffer := make([]byte, count*element)
	if err := r.CPU.ReadMemory(sourceBody+4+sourcePos*element, buffer); err != nil {
		return nil
	}
	return r.CPU.WriteMemory(targetBody+4+targetPos*element, buffer)
}

func (r *Runtime) callJavaHostMethod(
	ctx context.Context,
	method raptorJavaMethod,
) (guest.WIPIReturn, error) {
	java, err := r.ensureJavaRuntime()
	if err != nil {
		return guest.WIPIReturn{}, err
	}
	if method.Name == "<class>" {
		class := java.ClassByName[method.className]
		if class == nil {
			return guest.WIPIReturn{}, fmt.Errorf(
				"Raptor Java host class %q is absent",
				method.className,
			)
		}
		return guest.WIPIReturn{Low: class.Holder}, nil
	}
	if method.Name == "<noop>" {
		// Placeholder installed in a vtable own-method slot that no source
		// resolved. A real device ships a complete runtime vtable; we lack this
		// specific entry. Return 0 rather than branch through a null slot.
		return guest.WIPIReturn{}, nil
	}
	method = r.resolveRaptorJavaOverload(java, method).compile()
	if method.className == "java/lang/Thread" && method.Name == "sleep" &&
		method.descriptor == "(J)V" {
		return r.sleepRaptorJavaTask(java)
	}
	if method.className == "java/lang/Object" && method.Name == "wait" &&
		(method.descriptor == "()V" || method.descriptor == "(J)V" ||
			method.descriptor == "(JI)V") {
		return r.waitRaptorJavaTask(java, method.descriptor)
	}
	var argumentBuffer [16]uint32
	arguments := argumentBuffer[:]
	if method.compiled.argumentCount > len(argumentBuffer) {
		arguments = make([]uint32, method.compiled.argumentCount)
	} else {
		arguments = arguments[:method.compiled.argumentCount]
	}
	if err := r.readRaptorJavaArgumentsInto(arguments); err != nil {
		return guest.WIPIReturn{}, err
	}
	// The AOT bridge cannot return a host Java exception to a guest catch block.
	// These exact clients continue when the observed invalid call returns zero.
	if r.nullParseIntZero && method.isStatic && method.className == "java/lang/Integer" && method.Name == "parseInt" &&
		method.descriptor == "(Ljava/lang/String;)I" && len(arguments) == 1 &&
		arguments[0] == 0 {
		return guest.WIPIReturn{}, nil
	}
	if r.negativeVectorElementNull && !method.isStatic && method.className == "java/util/Vector" && method.Name == "elementAt" &&
		method.descriptor == "(I)Ljava/lang/Object;" && len(arguments) == 2 &&
		arguments[1] == ^uint32(0) {
		return guest.WIPIReturn{}, nil
	}
	if !method.isStatic && method.className == "java/util/Stack" && method.Name == "peek" &&
		method.descriptor == "()Ljava/lang/Object;" && len(arguments) == 1 {
		// Empty Stack.peek raises EmptyStackException in Java. Raptor's AOT
		// bridge cannot unwind a host-side exception into the guest catch block,
		// so propagating it faults the whole Clet. Returning null matches the
		// bridge's handled-exception fallback and lets the caller recover
		// (issues #519 and #520).
		if mirror := java.lgtToKTF[arguments[0]]; mirror != 0 &&
			len(java.Host.Vectors[mirror]) == 0 {
			return guest.WIPIReturn{}, nil
		}
	}
	if method.className == "org/kwis/msp/io/File" && method.Name == "write" &&
		strings.HasPrefix(method.descriptor, "([B") && len(arguments) >= 2 &&
		arguments[1] == 0 {
		// A device raises NullPointerException here and lets the title's Java
		// first-run path handle it. The Raptor bridge cannot unwind a host Java
		// exception into AOT guest frames, so forwarding the null mirror instead
		// faults the whole machine before its first frame (issue #339). Match the
		// handled path with a zero-byte write, narrowly for this File overload.
		return guest.WIPIReturn{}, nil
	}
	if err := r.prepareRaptorStringByteArray(java, method, arguments); err != nil {
		return guest.WIPIReturn{}, err
	}
	if method.className == "java/lang/System" && method.Name == "arraycopy" &&
		len(arguments) >= 5 && java.lgtToKTF[arguments[0]] != 0 && java.lgtToKTF[arguments[2]] != 0 {
		// System.arraycopy between two Raptor arrays must copy the Raptor array
		// bodies the AOT code reads and writes directly. Forwarding to the KTF
		// host instead copies the KTF mirror arrays, which the AOT never reads,
		// so a game that arraycopies computed data (놈3 freezes a game screen's
		// element layout by copying its target-position arrays into the live
		// base arrays on open-animation completion) would keep reading the stale
		// zero-filled body and render every element collapsed at the origin.
		if err := r.copyRaptorArrayBodies(java, arguments); err != nil {
			return guest.WIPIReturn{}, err
		}
		return guest.WIPIReturn{}, nil
	}
	if method.className == "org/kwis/msp/lcdui/Image" && method.Name == "createImage" &&
		method.descriptor == "(II)Lorg/kwis/msp/lcdui/Image;" && len(arguments) >= 2 {
		width, height := arguments[0], arguments[1]
		if width == 0 || height == 0 || width > 4096 || height > 4096 {
			// A blank-image request with an out-of-range dimension is an
			// IllegalArgumentException on a device, which the guest catches or
			// guards, like the null/out-of-bounds array leniency elsewhere; the
			// Raptor bridge cannot deliver that exception, so returning a null
			// image matches the caught-exception path better than faulting the
			// machine (메이플스토리2007 passes a stale object reference as the height
			// through a mis-linked instance field, which would otherwise be read
			// as a ~268-million-pixel image and fault the whole title).
			return guest.WIPIReturn{}, nil
		}
	}
	if !method.isStatic && len(arguments) != 0 {
		receiver := arguments[0]
		switch method.compiled.signature {
		case "org/kwis/msp/lcdui/Card.repaint()V",
			"org/kwis/msp/lcdui/Card.repaint(IIII)V":
			r.queueRaptorJavaCardRepaint(java, receiver, arguments[1:])
			return guest.WIPIReturn{}, nil
		case "org/kwis/msp/lcdui/Card.serviceRepaints()V":
			if !java.dirtyCards[receiver] {
				return guest.WIPIReturn{}, nil
			}
			delete(java.dirtyCards, receiver)
			return guest.WIPIReturn{}, r.paintRaptorJavaCard(ctx, java, receiver)
		case "org/kwis/msp/lcdui/Card.getWidth()I":
			return guest.WIPIReturn{Low: java.Host.DisplayWidth()}, nil
		case "org/kwis/msp/lcdui/Card.getHeight()I":
			// The card the screen Graphics paints stops above the annunciator
			// strip, so this has to report the same height. Answering with the
			// whole framebuffer instead made 붕어빵타이쿤3 lay its title art
			// out over 320 rows and lose the bottom twenty to the card clip
			// (issue #74).
			return guest.WIPIReturn{Low: java.Host.DefaultCardHeight()}, nil
		case "org/kwis/msp/lcdui/Display.getDockedCard()Lorg/kwis/msp/lcdui/Card;":
			return guest.WIPIReturn{Low: java.currentCard}, nil
		case "org/kwis/msp/lcdui/Display.pushCard(Lorg/kwis/msp/lcdui/Card;)V":
			if len(arguments) < 2 {
				return guest.WIPIReturn{}, errors.New("Raptor Java pushCard has no card")
			}
			java.currentCard = arguments[1]
			if java.currentCard == 0 {
				return guest.WIPIReturn{}, nil
			}
			return guest.WIPIReturn{}, r.paintRaptorJavaCard(ctx, java, java.currentCard)
		case "java/lang/Thread.start()V":
			target := uint32(0)
			if mirror := java.lgtToKTF[receiver]; mirror != 0 {
				target = java.ktfToLGT[java.Host.ThreadTargets[mirror]]
			}
			if target == 0 {
				target = receiver
			}
			java.startTask(target, r.raptorJavaThreadRun(java, target))
			return guest.WIPIReturn{}, nil
		case "org/kwis/msp/lcdui/Display.callSerially(Ljava/lang/Runnable;)V",
			"org/kwis/msp/lcdui/Display.callSerially(Ljava/lang/Runnable;I)V":
			// The Runnable is a Raptor Java object; resolve and run its run()
			// through the Raptor runtime, whose vtable matches the guest. Routing
			// it through the KTF mirror (the default path below) resolves run() to
			// a bogus body because the mirror lacks the linked method table.
			if len(arguments) < 2 || arguments[1] == 0 {
				return guest.WIPIReturn{}, nil
			}
			runnable := arguments[1]
			class := r.raptorJavaClassForObject(java, runnable)
			for depth := 0; class != nil && depth < 256; depth++ {
				if run, found := DeclaredMethod(class, "run", "()V"); found && run.Body != 0 {
					callback := wipirt.GuestCallback{
						Procedure: run.Body,
						Args:      [4]uint32{runnable},
					}
					// callSerially hands the runnable to the event loop; it
					// does not run it inside the caller. The distinction only
					// matters for the loop idiom - a run() that re-arms itself
					// with callSerially before returning - which running the
					// runnable inline turns into unbounded recursion:
					// 스파이더맨3's launch class re-arms on every pass and hit
					// the host-call nesting limit before its first frame.
					// Titles that call it once still see the runnable run in
					// the same call, which is what every existing Raptor
					// result was measured with.
					if java.callSerially > 0 {
						r.CallbackTasks = append(r.CallbackTasks, &CallbackTask{
							Callback: callback,
						})
						return guest.WIPIReturn{}, nil
					}
					if r.Public.InvokeSync == nil {
						break
					}
					java.callSerially++
					_, callErr := r.Public.InvokeSync(ctx, callback)
					java.callSerially--
					return guest.WIPIReturn{}, callErr
				}
				class = java.ClassByName[class.parentName]
			}
			return guest.WIPIReturn{}, nil
		}
	}
	for index, value := range arguments {
		if mirror := java.lgtToKTF[value]; mirror != 0 {
			arguments[index] = mirror
		}
	}
	r.syncRaptorArrayArguments(java, arguments, true)
	// A message socket's data buffer is nested inside its Message argument.
	// recv writes and send reads that same array even when the title keeps
	// using its original byte[] reference.
	var messageBuffer [1]uint32
	if len(arguments) == 2 && method.className == "org/kwis/msf/io/Socket" &&
		method.descriptor == "(Lorg/kwis/msf/io/Message;)V" && (method.Name == "send" || method.Name == "recv") {
		messageBuffer[0] = java.Host.MSFMessageBuffer(arguments[1])
		r.syncRaptorArrayArguments(java, messageBuffer[:], true)
	}
	data := java.callData[:]
	if len(arguments)*4 > len(java.callData) {
		data = make([]byte, len(arguments)*4)
	} else {
		data = data[:len(arguments)*4]
	}
	for index, value := range arguments {
		binary.LittleEndian.PutUint32(data[index*4:], value)
	}
	if err := r.CPU.WriteMemory(java.scratch, data); err != nil {
		return guest.WIPIReturn{}, err
	}
	parameterBase := java.Host.NativeParameterBase
	java.Host.NativeParameterBase = java.scratch
	handler := method.compiled.handler
	if java.Host.TraceMode() == ktfrt.KTFTraceFull {
		// Preserve the old per-invocation detailed trace sampling lifecycle.
		handler = ktfrt.HostJavaMethod(method.className, method.Name, method.descriptor)
	}
	value, callErr := handler(ctx, java.Host)
	java.Host.NativeParameterBase = parameterBase
	r.syncRaptorArrayArguments(java, arguments, false)
	if messageBuffer[0] != 0 && method.Name == "recv" && callErr == nil {
		r.syncRaptorArrayArguments(java, messageBuffer[:], false)
	}
	if callErr != nil {
		if errors.Is(callErr, cpu.ErrInvalidAddress) {
			// The KTF-hosted half of a call can dereference an object the
			// collector has already reclaimed even though a live LGT
			// reference still names it (issue #145): the mirror lookup above
			// hands back a mirror address that used to be valid. On a device
			// this class of state loss surfaces as a Java exception the
			// caller catches or the platform tolerates; Raptor has no guest
			// exception unwinding to deliver that with, so failing the whole
			// machine is worse than answering as if the call quietly did
			// nothing (당신은골프왕 and 슈퍼액션히어로 both hit this well
			// past startup, on String and DataBase calls that have nothing
			// else in common).
			return guest.WIPIReturn{}, nil
		}
		return guest.WIPIReturn{}, callErr
	}
	if method.compiled.returnsReference && value != 0 {
		value, err = r.wrapRaptorJavaObject(java, value)
		if err != nil {
			return guest.WIPIReturn{}, err
		}
	}
	return guest.WIPIReturn{Low: value, High: java.Host.JavaReturnHigh}, nil
}

// An absent region means a full repaint. Partial requests accumulate until paint
// consumes them; a full request takes precedence. Clamp in wide arithmetic so
// guest coordinates cannot wrap on 32-bit hosts.
func (r *Runtime) queueRaptorJavaCardRepaint(java *JavaRuntime, card uint32, arguments []uint32) {
	if len(arguments) == 4 {
		x, y := int64(int32(arguments[0])), int64(int32(arguments[1]))
		width, height := int64(int32(arguments[2])), int64(int32(arguments[3]))
		if width <= 0 || height <= 0 {
			return
		}
		left, top := max(int64(0), x), max(int64(0), y)
		right := min(int64(java.Host.DisplayWidth()), x+width)
		bottom := min(int64(java.Host.ActiveCardHeight()), y+height)
		if left >= right || top >= bottom {
			return
		}
		region := image.Rect(int(left), int(top), int(right), int(bottom))
		if previous, partial := java.dirtyCardRegions[card]; partial {
			java.dirtyCardRegions[card] = previous.Union(region)
		} else if !java.dirtyCards[card] {
			if java.dirtyCardRegions == nil {
				java.dirtyCardRegions = make(map[uint32]image.Rectangle)
			}
			java.dirtyCardRegions[card] = region
		}
	} else {
		delete(java.dirtyCardRegions, card)
	}
	java.dirtyCards[card] = true
}

// RepaintDirtyJavaCard paints the card the title has asked to repaint and
// reports whether it painted one.
//
// Card.repaint() only marks the card dirty: on a handset the platform performs
// the repaint on its own thread, and a title is free to never call
// serviceRepaints. 현영맞고2006 does exactly that - it asks for a repaint tens
// of thousands of times and never once services it - so the frame step has to
// be the thing that services it (issue #79).
func (r *Runtime) RepaintDirtyJavaCard(ctx context.Context) (bool, error) {
	if r.Java == nil || r.Java.currentCard == 0 {
		return false, nil
	}
	card := r.Java.currentCard
	if !r.Java.dirtyCards[card] {
		return false, nil
	}
	delete(r.Java.dirtyCards, card)
	return true, r.paintRaptorJavaCard(ctx, r.Java, card)
}

// raptorJavaThreadRun resolves the run()V body for a started thread. Compact
// classes can omit the named method table while their interface map still
// locates Runnable.run in the receiver's original vtable.
func (r *Runtime) raptorJavaThreadRun(java *JavaRuntime, target uint32) uint32 {
	receiver := r.raptorJavaClassForObject(java, target)
	var runnableSlot uint32
	for class, depth := receiver, 0; class != nil && depth < 256; depth++ {
		if run, found := DeclaredMethod(class, "run", "()V"); found && run.Body != 0 {
			return run.Body
		}
		if runnableSlot == 0 {
			layout, err := r.Public.ReadU32(class.descriptor + 0x24)
			if err == nil {
				runnableSlot = r.runnableMethodSlot(class, layout>>16)
			}
		}
		class = java.ClassByName[class.parentName]
	}
	for class, depth := receiver, 0; class != nil && depth < 256; depth++ {
		if class.guestVTable != 0 {
			slot := runnableSlot
			if slot == 0 {
				slot = raptorJavaThreadRunSlot
				// Older classes without interface metadata sometimes expose
				// only one Object subclass slot. That slot is their run().
				if class.parentName == "java/lang/Object" {
					layout, err := r.Public.ReadU32(class.descriptor + 0x24)
					if err == nil && layout>>16 == 11 {
						slot = 0x2c
					}
				}
			}
			body, err := r.Public.ReadU32(class.guestVTable + slot)
			if err == nil && body != 0 && body != class.Holder {
				return body
			}
		}
		class = java.ClassByName[class.parentName]
	}
	return 0
}

// Each interface record in an AOT class names the interface and lists its
// implementation's virtual indices. Runnable declares just run()V.
func (r *Runtime) runnableMethodSlot(class *raptorJavaClass, slots uint32) uint32 {
	table, err := r.Public.ReadU32(class.descriptor + 0x14)
	if err != nil || table == 0 {
		return 0
	}
	count, err := r.Public.ReadU32(table)
	if err != nil || count > 256 {
		return 0
	}
	for i := uint32(0); i < count; i++ {
		record, err := r.Public.ReadU32(table + 4 + i*4)
		if err != nil || record == 0 {
			continue
		}
		name, err := r.Public.ReadU32(record)
		if err != nil {
			continue
		}
		value, err := r.Public.ReadCString(name)
		if err == nil && string(value) == "java/lang/Runnable" {
			index, err := r.Public.ReadU32(record + 4)
			if err == nil && index < slots {
				return (index + 1) * 4
			}
		}
	}
	return 0
}

func (r *Runtime) paintRaptorJavaCard(
	ctx context.Context,
	java *JavaRuntime,
	card uint32,
) error {
	class := r.raptorJavaClassForObject(java, card)
	var paint raptorJavaDeclaredMethod
	found := false
	for depth := 0; class != nil && depth < 256; depth++ {
		if paint, found = DeclaredMethod(
			class,
			"paint",
			"(Lorg/kwis/msp/lcdui/Graphics;)V",
		); found {
			break
		}
		class = java.ClassByName[class.parentName]
	}
	if !found || paint.Body == 0 {
		return nil
	}
	graphicsMirror, err := java.Host.EnsureScreenGraphics()
	if err != nil {
		return err
	}
	java.Host.ResetScreenGraphics(graphicsMirror)
	if region, partial := java.dirtyCardRegions[card]; partial {
		delete(java.dirtyCardRegions, card)
		java.Host.ClipScreenGraphics(graphicsMirror, region)
	}
	graphics, err := r.wrapRaptorJavaObject(java, graphicsMirror)
	if err != nil {
		return err
	}
	if r.Public.InvokeSync == nil {
		return errors.New("Raptor Java callback bridge is unavailable")
	}
	if _, err := r.Public.InvokeSync(ctx, wipirt.GuestCallback{
		Procedure: paint.Body,
		Args:      [4]uint32{card, graphics},
	}); err != nil {
		return err
	}
	if err := java.Host.RecordPresentation(); err != nil {
		return err
	}
	// java.Host is the shared KTF runtime, whose own PresentCount only feeds
	// KTF's internal scheduler yield check. WIPIFrameStats (what the probe
	// and corpus sweep actually read as "present_count") is served from
	// r.Public.Stats - the *wipirt.Runtime this machine also exposes as
	// m.wipi - so a Raptor title that presents exclusively through this
	// Java Card paint path (no native Clet.Paint entry) never counted a
	// single presentation externally, no matter how many frames it drew.
	// 당신은골프왕 drew and presented correctly 46,656 times in 60 seconds
	// (confirmed by instrumenting this function directly) while every
	// external report read present_count 0 the whole time - not a hang.
	r.Public.Stats.PresentCount++
	return nil
}
