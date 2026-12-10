package ktf

import (
	"context"
	"errors"
	"fmt"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"sort"
	"strings"

	"github.com/mirusu400/aram-core/cpu"
)

func (r *Runtime) ensureJavaVTableIndex(
	classAddress uint32,
	vtableAddress uint32,
) (uint32, error) {
	if vtableAddress != 0 {
		r.javaVTableClasses[vtableAddress] = classAddress
	}
	if _, registered := r.javaVTables[classAddress]; registered && r.javaClassBridges[classAddress] == 0 {
		if bridge := r.existingJavaClassBridge(classAddress, vtableAddress); bridge != 0 {
			if r.javaClassBridges == nil {
				r.javaClassBridges = make(map[uint32]uint32)
			}
			r.javaClassBridges[classAddress] = bridge
		}
	}
	if bridge := r.javaClassBridges[classAddress]; bridge != 0 {
		if err := r.WriteU32(bridge+12, vtableAddress); err != nil {
			return 0, err
		}
	}
	if index, ok := r.javaVTables[classAddress]; ok {
		if err := r.writeJavaVTable(index, vtableAddress); err != nil {
			return 0, err
		}
		return index, nil
	}
	// Synthesized platform classes put a bridge in every object header, so
	// their packed JVM slot can be reused. This also covers classes reclaimed
	// from an older save: the bridge survives in javaVTableClasses even though
	// the derived javaClassBridges cache does not.
	if r.hostJavaClass[classAddress] && !r.imagePointer(classAddress, 20) &&
		r.existingJavaClassBridge(classAddress, vtableAddress) != 0 {
		return 0, nil
	}
	if len(r.javaVTables) >= 128 {
		// Older saves assigned slots to platform classes before their bridges
		// existed. Reclaim one such slot only after checking its live bridge;
		// guest AOT classes must keep their compact indices (#206).
		reclaimedClass, reclaimedIndex := uint32(0), uint32(128)
		for candidate, index := range r.javaVTables {
			if !r.hostJavaClass[candidate] || r.imagePointer(candidate, 20) ||
				index >= reclaimedIndex {
				continue
			}
			words, err := r.ReadWords(candidate, 4)
			if err != nil || r.existingJavaClassBridge(candidate, words[3]) == 0 {
				continue
			}
			reclaimedClass, reclaimedIndex = candidate, index
		}
		if reclaimedClass == 0 {
			return 0, errors.New("KTF Java vtable registry exhausted")
		}
		delete(r.javaVTables, reclaimedClass)
	}
	// A reclaimed slot can be anywhere in the table. len(javaVTables) is
	// therefore no longer the next free index.
	used := [128]bool{}
	for _, index := range r.javaVTables {
		if index < 128 {
			used[index] = true
		}
	}
	index := uint32(0)
	for index < uint32(len(used)) && used[index] {
		index++
	}
	if index == uint32(len(used)) {
		return 0, errors.New("KTF Java vtable registry exhausted")
	}
	r.javaVTables[classAddress] = index
	if err := r.writeJavaVTable(index, vtableAddress); err != nil {
		return 0, err
	}
	return index, nil
}

// existingJavaClassBridge recovers the compact object-header target from the
// persistent vtable-to-class registry. RestoreState clears the derived forward
// cache, but a late compatibility method can grow a class vtable before another
// object allocation has had a chance to rebuild that cache.
func (r *Runtime) existingJavaClassBridge(classAddress, vtableAddress uint32) uint32 {
	var bridge uint32
	for candidate, target := range r.javaVTableClasses {
		if target != classAddress || candidate == vtableAddress {
			continue
		}
		candidateWords, readErr := r.ReadWords(candidate, 3)
		if readErr != nil || candidateWords[0] != candidate+4 ||
			candidateWords[2] != candidate+5*4 {
			continue
		}
		parent, readErr := r.ReadU32(candidateWords[2] + 8)
		if readErr == nil && parent == classAddress &&
			(bridge == 0 || candidate < bridge) {
			bridge = candidate
		}
	}
	return bridge
}

func (r *Runtime) writeJavaVTable(index, address uint32) error {
	if index >= 128 {
		return fmt.Errorf("KTF Java vtable index %d exceeds registry", index)
	}
	if r.JvmContext == 0 {
		return nil
	}
	return r.WriteU32(r.JvmContext+12+index*4, address)
}

// javaObjectClassHeader builds the tagged class reference KTF AOT stores in
// the first word of an object's field block. The runtime helpers compiled
// into a title decode that word relative to JvmContext as a class object:
// virtual dispatch reads its vtable at +12, while the checkcast, aastore and
// protected-field access helpers follow +8 -> descriptor +8 -> parent, and
// the call-by-name helper hands it to get_java_method as the class to search.
// A packed JvmContext vtable slot satisfies only the first reader; its +8 and
// +0 are the neighbouring slots' vtables.
//
// Every class therefore gets an independent bridge, whether the host
// synthesized it or the title compiled it. Its vtable is the real class's
// table and its synthetic parent is the real class, so dispatch and type
// walking both work. 천공의 기사단 walks the receiver's ancestry for a
// protected field written across packages; the packed slot sent that walk
// into a vtable and faulted. 생과일타이쿤파이널 calls a method by name on its
// own card, and the packed slot resolved it against another class, so its
// first paint threw and the title never drew a frame. The bridge is never
// published as the instance's Java class pointer.
func (r *Runtime) javaObjectClassHeader(
	class JavaClass,
	vtableIndex uint32,
) (uint32, error) {
	if r.JvmContext == 0 {
		// Unit-level hosts that do not initialize the guest JVM never decode the
		// header. Preserve the legacy value for those synthetic runtimes.
		return (vtableIndex * 4) << 5, nil
	}
	bridge, err := r.ensureJavaClassBridge(class)
	if err != nil {
		return 0, err
	}
	delta := int64(bridge) - int64(r.JvmContext)
	if delta < -(1<<26) || delta >= 1<<26 {
		return 0, fmt.Errorf(
			"KTF Java class bridge 0x%08x is outside compact range of JVM context 0x%08x",
			bridge,
			r.JvmContext,
		)
	}
	header := uint32(int32(delta) << 5)
	decoded := r.JvmContext + uint32(int32(header)>>5)
	if decoded != bridge {
		return 0, fmt.Errorf(
			"KTF Java class bridge 0x%08x is not compact-reference aligned",
			bridge,
		)
	}
	return header, nil
}

func (r *Runtime) ensureJavaClassBridge(class JavaClass) (uint32, error) {
	defer r.holdJavaConstruction()()
	if r.javaClassBridges == nil {
		r.javaClassBridges = make(map[uint32]uint32)
	}
	classWords, err := r.ReadWords(class.Address, 5)
	if err != nil {
		return 0, err
	}
	descriptorWords, err := r.ReadWords(classWords[2], 9)
	if err != nil {
		return 0, err
	}
	bridge := r.javaClassBridges[class.Address]
	if bridge == 0 {
		bridge = r.existingJavaClassBridge(class.Address, classWords[3])
		if bridge != 0 {
			r.javaClassBridges[class.Address] = bridge
		}
	}
	created := bridge == 0
	if created {
		bridge, err = r.AllocateWords(5 + 9)
		if err != nil {
			return 0, err
		}
		r.javaClassBridges[class.Address] = bridge
		// javaVTableClasses is already persistent state and a strong GC root.
		// A bridge is also a valid method-resolution alias for its real class,
		// so recording it here preserves both properties without changing the
		// state schema. ensureJavaClassBridge recognizes the full bridge shape
		// and rebuilds the derived forward cache after restore.
		r.javaVTableClasses[bridge] = class.Address
	}
	descriptor := bridge + 5*4
	classWords[0] = bridge + 4
	classWords[2] = descriptor
	// The bridge is an internal subclass of the real class. This makes exact
	// type checks reach the real class on the first ancestry hop and then use
	// the title/framework's own parent chain unchanged.
	descriptorWords[2] = class.Address
	if err := r.writeWords(bridge, classWords); err != nil {
		if created {
			delete(r.javaClassBridges, class.Address)
			delete(r.javaVTableClasses, bridge)
		}
		return 0, err
	}
	if err := r.writeWords(descriptor, descriptorWords); err != nil {
		if created {
			delete(r.javaClassBridges, class.Address)
			delete(r.javaVTableClasses, bridge)
		}
		return 0, err
	}
	return bridge, nil
}

func (r *Runtime) rebuildHostJavaVTable(classAddress uint32) error {
	defer r.holdJavaConstruction()()
	class, err := r.InspectJavaClass(classAddress)
	if err != nil {
		return err
	}
	hierarchy := make([]JavaClass, 0, 8)
	for depth := 0; ; depth++ {
		if depth >= 256 {
			return fmt.Errorf("Java class hierarchy for %q exceeds limit", class.Name)
		}
		hierarchy = append(hierarchy, class)
		if class.Parent == 0 {
			break
		}
		class, err = r.InspectJavaClass(class.Parent)
		if err != nil {
			return err
		}
	}
	methods := make([]JavaMethod, 0)
	for index := len(hierarchy) - 1; index >= 0; index-- {
		for _, method := range hierarchy[index].Methods {
			if _, compatibilitySlot := r.hostJavaVirtualSlots[method.Address]; compatibilitySlot {
				continue
			}
			replaced := false
			for current := range methods {
				if methods[current].Name == method.Name &&
					methods[current].Descriptor == method.Descriptor {
					methods[current] = method
					replaced = true
					break
				}
			}
			if !replaced {
				methods = append(methods, method)
			}
		}
	}
	logicalSize := uint32(len(methods))
	for _, slot := range r.hostJavaVirtualSlots {
		if size := uint32(slot) + 1; size > logicalSize {
			logicalSize = size
		}
	}
	capacity := uint32(len(methods) + 1)
	if existing := r.javaVTableCapacity[classAddress]; existing > capacity {
		capacity = existing
	}
	if capacity < logicalSize {
		capacity = ktfHostVirtualTableReserve
		for capacity < logicalSize {
			if capacity > uint32(^uint16(0))/2 {
				capacity = logicalSize
				break
			}
			capacity *= 2
		}
	}
	entries := make([]uint32, capacity)
	for index, method := range methods {
		entries[index] = method.Address
		flags, err := r.ReadU32(method.Address + 20)
		if err != nil {
			return err
		}
		if err := r.WriteU32(
			method.Address+20,
			flags&0xffff0000|uint32(index),
		); err != nil {
			return err
		}
	}
	for methodAddress, slot := range r.hostJavaVirtualSlots {
		if entries[slot] != 0 && entries[slot] != methodAddress {
			method, inspectErr := r.InspectJavaMethod(methodAddress)
			if inspectErr != nil {
				return inspectErr
			}
			compatible, hierarchyErr := r.javaClassExtends(
				classAddress,
				method.DeclaringClass,
			)
			if hierarchyErr != nil {
				return hierarchyErr
			}
			if !compatible {
				r.tracef(
					"java_compat_vtable_collision:class=%s:slot=%d:"+
						"guest=0x%08x:host=0x%08x:preserved",
					hierarchy[0].Name,
					slot,
					entries[slot],
					methodAddress,
				)
				continue
			}
		}
		entries[slot] = methodAddress
		flags, err := r.ReadU32(methodAddress + 20)
		if err != nil {
			return err
		}
		if err := r.WriteU32(
			methodAddress+20,
			flags&0xffff0000|uint32(slot),
		); err != nil {
			return err
		}
	}
	vtable, err := r.AllocateWords(uint32(len(entries)))
	if err != nil {
		return err
	}
	if err := r.writeWords(vtable, entries); err != nil {
		return err
	}
	if err := r.WriteU32(classAddress+12, vtable); err != nil {
		return err
	}
	classFlags, err := r.ReadU32(classAddress + 16)
	if err != nil {
		return err
	}
	if err := r.WriteU32(
		classAddress+16,
		classFlags&0xffff0000|logicalSize,
	); err != nil {
		return err
	}
	r.javaVTableCapacity[classAddress] = capacity
	vtableIndex, err := r.ensureJavaVTableIndex(classAddress, vtable)
	if err == nil {
		// KTF AOT code can use a class definition itself as the receiver for
		// framework-owned methods. ptr_next points at this word, so encode the
		// class vtable in the same form used by an instance fields header.
		var header uint32
		header, err = r.javaObjectClassHeader(hierarchy[0], vtableIndex)
		if err == nil {
			err = r.WriteU32(classAddress+4, header)
		}
	}
	if err == nil {
		r.tracef(
			"java_vtable:%s:class=0x%08x:slot=%d@0x%08x[%d]",
			hierarchy[0].Name,
			classAddress,
			vtableIndex,
			vtable,
			len(methods),
		)
	}
	return err
}

const (
	ktfKnlInterfaceSlotCount = 65
	ktfFastRelaySlotCount    = 13
)

func (r *Runtime) buildKnlInterface() (uint32, error) {
	defer r.holdJavaConstruction()()
	if r.knlInterface != 0 {
		return r.knlInterface, nil
	}
	slots := make([]uint32, ktfKnlInterfaceSlotCount+ktfFastRelaySlotCount)
	for index := range ktfKnlInterfaceSlotCount {
		handler := ktfNoop
		switch index {
		case 1:
			handler = ktfKernelSprintk
		case 7:
			handler = ktfKernelExit
		case 13:
			handler = ktfKernelGetAccessLevel
		case 14:
			handler = ktfKernelGetProgramName
		// On the handset MC_knlCalloc is a branch to MC_knlAlloc, and the
		// allocator under both clears every block it hands out (SPH-W8300).
		// Titles read fields of a fresh MC_knlAlloc block without setting
		// them; a recycled block must not show them its previous contents.
		case 20, 21:
			handler = ktfKernelAllocate(true)
		case 22:
			handler = ktfKernelFree
		case 23:
			handler = ktfTotalMemory
		case 24:
			handler = ktfFreeMemory
		case 25:
			handler = ktfKernelDefineTimer
		case 26:
			handler = ktfKernelSetTimer
		case 27:
			handler = ktfKernelUnsetTimer
		case 28:
			handler = ktfKernelCurrentTime
		case 29:
			handler = ktfKernelGetSystemProperty
		case 30:
			handler = ktfKernelSetSystemProperty
		case 31:
			handler = ktfGetResourceID
		case 32:
			handler = ktfGetResource
		case 33:
			handler = ktfGetWIPICInterface
		case 36:
			handler = ktfKernelGetDLLInterface
		}
		slots[index] = r.RegisterHostCall(
			fmt.Sprintf("wipic.knl.%d", index),
			handler,
		)
	}
	// Keep the dynamic FastRelay provider in the same allocation as the kernel
	// vector so its address remains derivable from the saved knlInterface
	// pointer without adding adapter-only save-state metadata.
	for index := range ktfFastRelaySlotCount {
		slots[ktfKnlInterfaceSlotCount+index] = r.RegisterHostCall(
			fmt.Sprintf("fastrelay.%d", index),
			ktfFastRelayHandler(index),
		)
	}
	address, err := r.AllocateWords(uint32(len(slots)))
	if err != nil {
		return 0, err
	}
	if err := r.writeWords(address, slots); err != nil {
		return 0, err
	}
	r.knlInterface = address
	return address, nil
}

func (r *Runtime) buildFastRelayInterface() (uint32, error) {
	defer r.holdJavaConstruction()()
	address, err := r.buildKnlInterface()
	if err != nil {
		return 0, err
	}
	return address + ktfKnlInterfaceSlotCount*4, nil
}

func (r *Runtime) buildJBInterface() (uint32, error) {
	defer r.holdJavaConstruction()()
	if r.jbInterface != 0 {
		return r.jbInterface, nil
	}
	const slotCount = 13
	slots := make([]uint32, slotCount)
	for index := 1; index < slotCount; index++ {
		handler := ktfUnsupportedJavaCallback(fmt.Sprintf("java bridge slot %d", index))
		switch index {
		case 1:
			handler = ktfJavaJump(1)
		case 2:
			handler = ktfJavaJump(2)
		case 3:
			handler = ktfJavaJump(3)
		case 4:
			handler = ktfGetJavaMethod
		case 5:
			handler = ktfGetJavaField
		case 6, 7, 8, 9:
			handler = ktfNoop
		case 10:
			handler = ktfRegisterJavaClass
		case 11:
			handler = ktfRegisterJavaString
		case 12:
			handler = ktfCallNative
		}
		slots[index] = r.RegisterHostCall(
			fmt.Sprintf("java.bridge.%d", index),
			handler,
		)
	}
	address, err := r.AllocateWords(slotCount)
	if err != nil {
		return 0, err
	}
	if err := r.writeWords(address, slots); err != nil {
		return 0, err
	}
	r.jbInterface = address
	return address, nil
}

func ktfGetJavaMethod(ctx context.Context, runtime *Runtime) (uint32, error) {
	class, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	nameAddress, err := runtime.parameter(1)
	if err != nil {
		return 0, err
	}
	name, descriptor, err := runtime.ReadJavaFullName(nameAddress)
	if err != nil {
		parameters := make([]uint32, 4)
		for index := range parameters {
			parameters[index], _ = runtime.parameter(uint32(index))
		}
		return 0, fmt.Errorf(
			"resolve Java method class=0x%08x name=0x%08x parameters=%08x: %w",
			class,
			nameAddress,
			parameters,
			err,
		)
	}
	method, err := runtime.resolveJavaMethod(class, name, descriptor)
	if err != nil {
		return 0, fmt.Errorf(
			"resolve Java method %s%s from 0x%08x: %w",
			name,
			descriptor,
			class,
			err,
		)
	}
	if repaired, ok := runtime.repairJavaStaticMethodCollision(
		method,
		name,
		descriptor,
	); ok {
		method = repaired
	}
	if repaired, ok := runtime.repairJavaVirtualMethodFromReceiver(
		method,
		name,
		descriptor,
	); ok {
		method = repaired
	}
	resolved, err := runtime.InspectJavaMethod(method)
	if err != nil {
		return 0, err
	}
	if resolved.AccessFlags&0x0008 != 0 {
		methodWords, err := runtime.ReadWords(method, 2)
		if err != nil {
			return 0, err
		}
		declaring, err := runtime.InspectJavaClass(methodWords[1])
		if err != nil {
			return 0, err
		}
		if err := runtime.ensureJavaClassInitialized(ctx, declaring); err != nil {
			return 0, err
		}
	}
	runtime.LastJavaMethod = name + descriptor
	if methodWords, methodErr := runtime.ReadWords(method, 2); methodErr == nil {
		if declaring, classErr := runtime.InspectJavaClass(
			methodWords[1],
		); classErr == nil {
			runtime.LastJavaMethod = declaring.Name + "." +
				runtime.LastJavaMethod
		}
	}
	lr, _ := runtime.CPU.ReadRegister(cpu.RegisterLR)
	runtime.tracef(
		"java_method:%s%s@0x%08x:from=0x%08x:lr=0x%08x",
		name,
		descriptor,
		method,
		class,
		lr,
	)
	return method, nil
}

// repairJavaVirtualMethodFromReceiver covers KTF AOT images whose object
// header is interpreted through two different class registries. A host-created
// header can be valid in the framework registry while selecting an unrelated
// application class in the image-local registry. The virtual-call helper keeps
// the receiver in r4 across the bridge call, so an unrelated resolution can be
// repaired without changing valid superclass, constructor, private, or static
// dispatch.
func (r *Runtime) repairJavaVirtualMethodFromReceiver(
	method uint32,
	name, descriptor string,
) (uint32, bool) {
	if strings.HasPrefix(name, "<") {
		return method, false
	}
	resolved, err := r.InspectJavaMethod(method)
	if err != nil || resolved.AccessFlags&(0x0002|0x0008) != 0 {
		return method, false
	}
	receiver, err := r.CPU.ReadRegister(cpu.RegisterR4)
	if err != nil || receiver == 0 {
		return method, false
	}
	receiverWords, err := r.ReadWords(receiver, 2)
	if err != nil || receiverWords[1] == 0 {
		return method, false
	}
	actual, err := r.InspectJavaClass(receiverWords[1])
	if err != nil || actual.Address == resolved.DeclaringClass {
		return method, false
	}
	if compatible, hierarchyErr := r.javaClassExtends(
		actual.Address,
		resolved.DeclaringClass,
	); hierarchyErr == nil && compatible {
		declaring, inspectErr := r.InspectJavaClass(resolved.DeclaringClass)
		if inspectErr != nil ||
			!r.hostJavaClass[resolved.DeclaringClass] ||
			ktfHostSpecDeclaresJavaMethod(declaring.Name, name, descriptor) {
			return method, false
		}
	}
	repaired, err := r.resolveJavaMethod(actual.Address, name, descriptor)
	if err != nil || repaired == method {
		return method, false
	}
	candidate, err := r.InspectJavaMethod(repaired)
	if err != nil || candidate.AccessFlags&(0x0002|0x0008) != 0 {
		return method, false
	}
	r.tracef(
		"java_virtual_header_repair:%s%s:actual=%s:from=0x%08x:to=0x%08x",
		name,
		descriptor,
		actual.Name,
		method,
		repaired,
	)
	return repaired, true
}

func ktfHostSpecDeclaresJavaMethod(className, name, descriptor string) bool {
	_, ok := ktfHostSpecJavaMethodAccess(className, name, descriptor)
	return ok
}

func ktfHostSpecJavaMethodAccess(
	className, name, descriptor string,
) (uint16, bool) {
	spec, ok := HostJavaClassSpecs[className]
	if !ok {
		return 0, false
	}
	for _, method := range spec.methods {
		if method.name == name && method.descriptor == descriptor {
			access := method.access
			if access == 0 {
				access = 0x0001
			}
			if spec.nativeMethods {
				access |= 0x0100
			}
			return access, true
		}
	}
	return 0, false
}

// repairJavaStaticMethodCollision handles the static counterpart of the
// image-local header collision above. A collision can make a guest static call
// appear to target a method synthesized on a host-owned class, and there is no
// receiver to recover it from. Only redirect a method absent from the host
// specification when exactly one registered guest class directly declares an
// executable static method with the same signature.
func (r *Runtime) repairJavaStaticMethodCollision(
	method uint32,
	name, descriptor string,
) (uint32, bool) {
	resolved, err := r.InspectJavaMethod(method)
	if err != nil || !r.hostJavaClass[resolved.DeclaringClass] {
		return method, false
	}
	if _, hostBody := r.hostCalls[resolved.Body&^1]; !hostBody {
		return method, false
	}
	declaring, err := r.InspectJavaClass(resolved.DeclaringClass)
	if err != nil {
		return method, false
	}
	if spec, ok := HostJavaClassSpecs[declaring.Name]; ok {
		for _, declared := range spec.methods {
			if declared.name == name && declared.descriptor == descriptor {
				return method, false
			}
		}
	}
	candidates := make(map[uint32]JavaMethod)
	for _, classAddress := range r.JavaClasses {
		if r.hostJavaClass[classAddress] {
			continue
		}
		class, inspectErr := r.InspectJavaClass(classAddress)
		if inspectErr != nil {
			continue
		}
		candidate, found := findKTFDeclaredJavaMethod(class, name, descriptor)
		if !found || candidate.AccessFlags&0x0008 == 0 || candidate.Body == 0 {
			continue
		}
		if _, hostBody := r.hostCalls[candidate.Body&^1]; hostBody {
			continue
		}
		candidates[candidate.Address] = candidate
		if len(candidates) > 1 {
			return method, false
		}
	}
	for address, candidate := range candidates {
		r.tracef(
			"java_static_header_repair:%s%s:actual=0x%08x:from=0x%08x:to=0x%08x",
			name,
			descriptor,
			candidate.DeclaringClass,
			method,
			address,
		)
		return address, true
	}
	return method, false
}

func ktfGetJavaField(ctx context.Context, runtime *Runtime) (uint32, error) {
	classAddress, err := runtime.parameter(0)
	if err != nil {
		return 0, err
	}
	nameAddress, err := runtime.parameter(1)
	if err != nil {
		return 0, err
	}
	name, descriptor, err := runtime.ReadJavaFullName(nameAddress)
	if err != nil {
		return 0, err
	}
	class, err := runtime.InspectJavaClass(classAddress)
	if err != nil {
		return 0, err
	}
	field, err := runtime.ResolveJavaField(class, name, descriptor)
	if err != nil {
		return 0, err
	}
	fieldWords, err := runtime.ReadWords(field, 4)
	if err != nil {
		return 0, err
	}
	if fieldWords[0]&0x0008 != 0 {
		declaring, err := runtime.InspectJavaClass(fieldWords[1])
		if err != nil {
			return 0, err
		}
		if err := runtime.ensureJavaClassInitialized(ctx, declaring); err != nil {
			return 0, err
		}
	}
	runtime.tracef(
		"java_field:%s.%s%s@0x%08x",
		class.Name,
		name,
		descriptor,
		field,
	)
	return field, nil
}

func (r *Runtime) ReadJavaFullName(address uint32) (string, string, error) {
	if address == 0 {
		return "", "", errors.New("Java full-name pointer is null")
	}
	value, err := r.readCString(address+1, 4096)
	if err != nil {
		return "", "", err
	}
	separator := strings.IndexByte(value, '+')
	if separator < 0 {
		return "", "", fmt.Errorf("malformed Java full name %q", value)
	}
	return value[separator+1:], value[:separator], nil
}

func (r *Runtime) ResolveJavaField(
	class JavaClass,
	name string,
	descriptor string,
) (uint32, error) {
	defer r.holdJavaConstruction()()
	classWords, err := r.ReadWords(class.Address, 5)
	if err != nil {
		return 0, err
	}
	descriptorWords, err := r.ReadWords(classWords[2], 9)
	if err != nil {
		return 0, err
	}
	if !strings.HasPrefix(class.Name, "[") && descriptorWords[5] != 0 {
		for index := uint32(0); index < 4096; index++ {
			field, err := r.ReadU32(descriptorWords[5] + index*4)
			if err != nil {
				return 0, err
			}
			if field == 0 {
				break
			}
			words, err := r.ReadWords(field, 4)
			if err != nil {
				return 0, err
			}
			fieldName, fieldDescriptor, err := r.ReadJavaFullName(words[2])
			if err != nil {
				return 0, err
			}
			if fieldName == name && fieldDescriptor == descriptor {
				return field, nil
			}
		}
	}
	if r.hostJavaClass[class.Address] {
		return r.addHostJavaField(class, name, descriptor)
	}
	if class.Parent != 0 {
		parent, parentErr := r.InspectJavaClass(class.Parent)
		if parentErr != nil {
			return 0, parentErr
		}
		if field, parentErr := r.ResolveJavaField(
			parent,
			name,
			descriptor,
		); parentErr == nil {
			return field, nil
		}
	}
	return 0, fmt.Errorf(
		"Java field %s.%s%s was not found",
		class.Name,
		name,
		descriptor,
	)
}

func (r *Runtime) addHostJavaField(
	class JavaClass,
	name string,
	descriptor string,
) (uint32, error) {
	defer r.holdJavaConstruction()()
	if name == "" || descriptor == "" {
		return 0, errors.New("host Java field name or descriptor is empty")
	}
	fullName := append([]byte{0}, []byte(descriptor+"+"+name)...)
	nameAddress, err := r.allocateBytes(fullName, true)
	if err != nil {
		return 0, err
	}
	fieldWords := uint32(4)
	if descriptor == "J" || descriptor == "D" {
		fieldWords = 5
	}
	field, err := r.AllocateWords(fieldWords)
	if err != nil {
		return 0, err
	}
	// A field the host model declares as an instance field is read through a
	// receiver (this.fields[+4+offset]), so its record has to publish an
	// offset no subclass layout can reach; every other invented field keeps
	// the static-value convention, where the same word is the value itself.
	// See ktfHostReservedFieldOffset for why the fallback offset 0 is not
	// available to an instance field.
	if offset, declared := ktfHostInstanceFieldOffset(
		class.Name,
		name,
		descriptor,
	); declared {
		if err := r.writeWords(field, []uint32{
			0x0001,
			class.Address,
			nameAddress,
			offset,
		}); err != nil {
			return 0, err
		}
	} else {
		if err := r.writeWords(field, []uint32{
			0x0009,
			class.Address,
			nameAddress,
			0,
		}); err != nil {
			return 0, err
		}
		value, err := r.hostJavaStaticFieldValue(class.Name, name)
		if err != nil {
			return 0, err
		}
		if err := r.WriteU32(field+12, value); err != nil {
			return 0, err
		}
		if fieldWords == 5 {
			high, err := r.hostJavaStaticFieldHighValue(class.Name, name)
			if err != nil {
				return 0, err
			}
			if err := r.WriteU32(field+16, high); err != nil {
				return 0, err
			}
		}
	}
	classWords, err := r.ReadWords(class.Address, 5)
	if err != nil {
		return 0, err
	}
	descriptorWords, err := r.ReadWords(classWords[2], 9)
	if err != nil {
		return 0, err
	}
	fields := make([]uint32, 0, 8)
	if descriptorWords[5] != 0 {
		for index := uint32(0); index < 4096; index++ {
			value, err := r.ReadU32(descriptorWords[5] + index*4)
			if err != nil {
				return 0, err
			}
			if value == 0 {
				break
			}
			fields = append(fields, value)
		}
	}
	fields = append(fields, field, 0)
	table, err := r.AllocateWords(uint32(len(fields)))
	if err != nil {
		return 0, err
	}
	if err := r.writeWords(table, fields); err != nil {
		return 0, err
	}
	if err := r.WriteU32(classWords[2]+20, table); err != nil {
		return 0, err
	}
	return field, nil
}

// ktfHostInstanceFieldOffsets maps every instance field a host-modelled class
// declares to its reserved slot inside an object's field block. The slots are
// handed out in sorted key order so the layout is a property of the build and
// not of the order a title happens to resolve its fields in: the offsets end
// up inside guest memory, which a save state captures.
var ktfHostInstanceFieldOffsets = buildKTFHostInstanceFieldOffsets()

// ktfHostReservedFieldLimit is the first byte past the reserved region.
var ktfHostReservedFieldLimit = ktfHostReservedFieldOffset +
	uint32(len(ktfHostInstanceFieldOffsets))*8

// ktfHostInstanceFieldClasses names the host-modelled classes that declare at
// least one instance field, so an allocation can decide whether to reserve the
// region by walking names it already has.
var ktfHostInstanceFieldClasses = buildKTFHostInstanceFieldClasses()

func buildKTFHostInstanceFieldOffsets() map[string]uint32 {
	keys := make([]string, 0, 8)
	for className, spec := range HostJavaClassSpecs {
		for _, field := range spec.fields {
			keys = append(
				keys,
				className+"."+field.name+field.descriptor,
			)
		}
	}
	sort.Strings(keys)
	offsets := make(map[string]uint32, len(keys))
	for index, key := range keys {
		offsets[key] = ktfHostReservedFieldOffset + uint32(index)*8
	}
	return offsets
}

func buildKTFHostInstanceFieldClasses() map[string]bool {
	classes := make(map[string]bool, 4)
	for className, spec := range HostJavaClassSpecs {
		if len(spec.fields) != 0 {
			classes[className] = true
		}
	}
	return classes
}

// ktfHostInstanceFieldOffset answers the reserved offset for a declared host
// instance field.
func ktfHostInstanceFieldOffset(
	className, name, descriptor string,
) (uint32, bool) {
	offset, ok := ktfHostInstanceFieldOffsets[className+"."+name+descriptor]
	return offset, ok
}

// hostJavaInstanceFieldValue is the value a freshly allocated instance starts
// a declared host instance field at. It mirrors hostJavaStaticFieldValue for
// per-receiver state; a field with no host model stays zero, which is the null
// or 0 a handset field starts at anyway.
func (r *Runtime) hostJavaInstanceFieldValue(
	className, name string,
) (uint32, error) {
	if className == "org/kwis/msp/lwc/TextComponent" && name == "imHandler" {
		return r.sharedHostInputMethodHandler()
	}
	if className == "org/kwis/msp/lwc/TextComponent" && name == "m_td" {
		// Compiled subclasses read this backing array before their first edit.
		// An empty text component owns an empty array, rather than a null field.
		return r.NewJavaArray("[C", 0, 2)
	}
	return 0, nil
}

func (r *Runtime) hostJavaStaticFieldValue(
	className, name string,
) (uint32, error) {
	bits, ok := javaStaticConstantBits(className, name)
	if ok {
		return uint32(bits), nil
	}
	if className == "java/lang/Thread" {
		switch name {
		case "MIN_PRIORITY":
			return 1, nil
		case "NORM_PRIORITY":
			return 5, nil
		case "MAX_PRIORITY":
			return 10, nil
		}
	}
	if className == "java/lang/System" {
		switch name {
		case "in":
			if r.systemInputStream == 0 {
				instance, err := r.NewHostJavaObject("java/io/InputStream")
				if err != nil {
					return 0, err
				}
				r.systemInputStream = instance
				r.inputStreams[instance] = &ktfInputStream{}
			}
			return r.systemInputStream, nil
		case "out", "err":
			if r.systemPrintStream == 0 {
				instance, err := r.NewHostJavaObject("java/io/PrintStream")
				if err != nil {
					return 0, err
				}
				r.systemPrintStream = instance
			}
			return r.systemPrintStream, nil
		}
	}
	if className == "org/kwis/msp/lcdui/Font" {
		switch name {
		case "STYLE_BOLD":
			return 1, nil
		case "STYLE_ITALIC":
			return 2, nil
		case "STYLE_UNDERLINED":
			return 4, nil
		case "SIZE_SMALL":
			return 8, nil
		case "SIZE_LARGE":
			return 16, nil
		case "FACE_MONOSPACE":
			return 32, nil
		case "FACE_PROPORTIONAL":
			return 64, nil
		}
	}
	if className == "org/kwis/msp/lcdui/Graphics" {
		switch name {
		case "HCENTER":
			return 1, nil
		case "VCENTER":
			return 2, nil
		case "LEFT":
			return 4, nil
		case "RIGHT":
			return 8, nil
		case "TOP":
			return 16, nil
		case "BOTTOM":
			return 32, nil
		case "BASELINE":
			return 64, nil
		}
	}
	if className == "org/kwis/msp/io/FileSystem" && name == "MAX_FILENAME_LENGTH" {
		return uint32(min(
			r.Services.Config.Limits.Storage.MaxPathBytes,
			uint32(0x7fffffff),
		)), nil
	}
	return 0, nil
}

func (r *Runtime) hostJavaStaticFieldHighValue(
	className, name string,
) (uint32, error) {
	bits, ok := javaStaticConstantBits(className, name)
	if ok {
		return uint32(bits >> 32), nil
	}
	return 0, nil
}

func javaStaticConstantBits(className, name string) (uint64, bool) {
	switch className + "." + name {
	case "java/lang/Byte.MIN_VALUE":
		return uint64(^uint32(127)), true
	case "java/lang/Byte.MAX_VALUE":
		return 127, true
	case "java/lang/Short.MIN_VALUE":
		return uint64(^uint32(32767)), true
	case "java/lang/Short.MAX_VALUE":
		return 32767, true
	case "java/lang/Character.MIN_VALUE":
		return 0, true
	case "java/lang/Character.MAX_VALUE":
		return 0xffff, true
	case "java/lang/Character.MIN_RADIX":
		return 2, true
	case "java/lang/Character.MAX_RADIX":
		return 36, true
	case "java/lang/Integer.MIN_VALUE":
		return uint64(uint32(0x80000000)), true
	case "java/lang/Integer.MAX_VALUE":
		return 0x7fffffff, true
	case "java/lang/Long.MIN_VALUE":
		return uint64(1) << 63, true
	case "java/lang/Long.MAX_VALUE":
		return uint64(1)<<63 - 1, true
	case "java/lang/Float.MIN_VALUE":
		return 0x00000001, true
	case "java/lang/Float.MAX_VALUE":
		return 0x7f7fffff, true
	case "java/lang/Float.NaN":
		return 0x7fc00000, true
	case "java/lang/Float.NEGATIVE_INFINITY":
		return 0xff800000, true
	case "java/lang/Float.POSITIVE_INFINITY":
		return 0x7f800000, true
	case "java/lang/Double.MIN_VALUE":
		return 0x0000000000000001, true
	case "java/lang/Double.MAX_VALUE":
		return 0x7fefffffffffffff, true
	case "java/lang/Double.NaN":
		return 0x7ff8000000000000, true
	case "java/lang/Double.NEGATIVE_INFINITY":
		return 0xfff0000000000000, true
	case "java/lang/Double.POSITIVE_INFINITY":
		return 0x7ff0000000000000, true
	case "java/lang/Math.E":
		return 0x4005bf0a8b145769, true
	case "java/lang/Math.PI":
		return 0x400921fb54442d18, true
	case "org/kwis/msp/io/SMSMessage.SHORT_MESSAGE":
		return 0, true
	case "org/kwis/msp/io/SMSMessage.UNKNOWN":
		return 1, true
	case "org/kwis/msp/io/ResourceGroup.GROUP_UNLOCKED",
		"org/kwis/msp/io/ResourceGroup.UNLOCKED":
		return 0, true
	case "org/kwis/msp/io/ResourceGroup.GROUP_LOCKED",
		"org/kwis/msp/io/ResourceGroup.LOCKED":
		return 1, true
	case "org/kwis/msp/handset/AddressBook.SEARCH_NAME",
		"org/kwis/msp/handset/AddressBook.TYPE_INT",
		"org/kwis/msp/handset/GPSConfig.OPT_SPEED",
		"org/kwis/msp/handset/GPSConfig.SERVER_TCPIP",
		"org/kwis/msp/handset/GPSConfig.MS_ASSISTED",
		"org/kwis/msp/handset/GPSProvider.REQUEST_ONCE":
		return 0, true
	case "org/kwis/msp/handset/AddressBook.SEARCH_PHONE_NO",
		"org/kwis/msp/handset/AddressBook.TYPE_STRING",
		"org/kwis/msp/handset/GPSConfig.OPT_ACCURACY",
		"org/kwis/msp/handset/GPSConfig.SERVER_DBURST",
		"org/kwis/msp/handset/GPSConfig.MS_BASED":
		return 1, true
	case "org/kwis/msp/handset/AddressBook.SEARCH_EMAIL",
		"org/kwis/msp/handset/AddressBook.TYPE_IMAGE":
		return 2, true
	case "org/kwis/msp/handset/AddressBook.SEARCH_GROUP",
		"org/kwis/msp/handset/AddressBook.TYPE_SOUND":
		return 3, true
	case "org/kwis/msp/handset/AddressBook.TYPE_BINARY":
		return 4, true
	case "org/kwis/msp/handset/GPSProvider.REQUEST_STOP":
		return uint64(^uint32(0)), true
	case "org/kwis/msp/io/File.READ_ONLY",
		"org/kwis/msp/io/FileSystem.PRIVATE_ACCESS":
		return 1, true
	case "org/kwis/msp/io/File.WRITE",
		"org/kwis/msp/io/FileSystem.SHARED_ACCESS":
		return 2, true
	case "org/kwis/msp/io/File.WRITE_TRUNC",
		"org/kwis/msp/io/FileSystem.SYSTEM_ACCESS":
		return 3, true
	case "org/kwis/msp/io/File.READ_WRITE":
		return 4, true
	case "org/kwis/msp/lwc/ListComponent.SELECT_IMPLICIT",
		"org/kwis/msp/media/Volume.VOLTYPE_GENERAL":
		return 0, true
	case "org/kwis/msp/lwc/ListComponent.SELECT_EXCLUSIVE",
		"org/kwis/msp/media/Volume.VOLTYPE_VOICE":
		return 1, true
	case "org/kwis/msp/lwc/ListComponent.SELECT_MULTIPLE",
		"org/kwis/msp/media/Volume.VOLTYPE_RING":
		return 2, true
	case "org/kwis/msp/media/Volume.VOLTYPE_KEYTONE":
		return 3, true
	case "org/kwis/msp/media/Volume.VOLTYPE_MESSAGE":
		return 4, true
	case "org/kwis/msp/media/Volume.VOLTYPE_ALARM":
		return 5, true
	case "org/kwis/msp/media/Volume.VOLTYPE_ALERT":
		return 6, true
	case "org/kwis/msp/media/Volume.VOLTYPE_MMEDIA":
		return 7, true
	case "org/kwis/msp/media/Volume.VOLTYPE_GAME":
		return 8, true
	case "org/kwis/msp/media/PlayListener.ERROR",
		"org/kwis/msp/media/PlayerListener.ERROR":
		return uint64(^uint32(0)), true
	case "org/kwis/msp/media/PlayListener.END_OF_DATA",
		"org/kwis/msp/media/PlayerListener.END_OF_DATA":
		return 1, true
	case "org/kwis/msp/media/PlayListener.START",
		"org/kwis/msp/media/PlayListener.STARTED",
		"org/kwis/msp/media/PlayerListener.START",
		"org/kwis/msp/media/PlayerListener.STARTED":
		return 2, true
	case "org/kwis/msp/media/PlayListener.STOP",
		"org/kwis/msp/media/PlayListener.STOPPED",
		"org/kwis/msp/media/PlayerListener.STOP",
		"org/kwis/msp/media/PlayerListener.STOPPED":
		return 3, true
	case "org/kwis/msp/media/PlayListener.PAUSE",
		"org/kwis/msp/media/PlayListener.PAUSED",
		"org/kwis/msp/media/PlayerListener.PAUSE",
		"org/kwis/msp/media/PlayerListener.PAUSED":
		return 4, true
	case "org/kwis/msp/media/PlayListener.RESUME",
		"org/kwis/msp/media/PlayListener.RESUMED",
		"org/kwis/msp/media/PlayerListener.RESUME",
		"org/kwis/msp/media/PlayerListener.RESUMED":
		return 5, true
	case "org/kwis/msp/media/PlayListener.RECORD",
		"org/kwis/msp/media/PlayListener.RECORDED",
		"org/kwis/msp/media/PlayerListener.RECORD",
		"org/kwis/msp/media/PlayerListener.RECORDED":
		return 6, true
	case "org/kwis/msp/media/PlayListener.FULL_OF_DATA",
		"org/kwis/msp/media/PlayerListener.FULL_OF_DATA":
		return 7, true
	case "org/kwis/msp/media/Camera.DETECT",
		"org/kwis/msp/media/Camera.NORMAL":
		return 0, true
	case "org/kwis/msp/media/Camera.MODEL",
		"org/kwis/msp/media/Camera.HORZ_REVERSE":
		return 1, true
	case "org/kwis/msp/media/Camera.GET_MODE_LIST",
		"org/kwis/msp/media/Camera.VERT_REVERSE":
		return 2, true
	case "org/kwis/msp/media/Camera.SET_MODE",
		"org/kwis/msp/media/Camera.BOTH_REVERSE":
		return 3, true
	case "org/kwis/msp/media/Camera.SET_AXIS",
		"org/kwis/msp/media/Camera.ROTATE90":
		return 4, true
	case "org/kwis/msp/media/Camera.PREVIEW_START",
		"org/kwis/msp/media/Camera.ROTATE180":
		return 5, true
	case "org/kwis/msp/media/Camera.PREVIEW_STOP",
		"org/kwis/msp/media/Camera.ROTATE270":
		return 6, true
	case "org/kwis/msp/media/Camera.CAPTRUE_INTERVAL",
		"org/kwis/msp/media/Camera.CAPTURE_INTERVAL":
		return 7, true
	default:
		return 0, false
	}
}

func (r *Runtime) resolveJavaMethod(
	classOrVTable uint32,
	name string,
	descriptor string,
) (uint32, error) {
	defer r.holdJavaConstruction()()
	if classAddress := r.javaVTableClasses[classOrVTable]; classAddress != 0 {
		return r.resolveJavaMethod(classAddress, name, descriptor)
	}
	first, err := r.ReadU32(classOrVTable)
	if err != nil {
		return 0, err
	}
	if first != classOrVTable+4 {
		// The reference may be a holder cell whose first word points at a
		// vtable the runtime has already registered. That mapping is
		// unambiguous and must win over the object-reference heuristic
		// below: holder cells live in tables of vtable pointers, so the
		// word at +4 is the next table entry, which can parse as a class
		// and hijack virtual dispatch toward an unrelated host class.
		if classAddress := r.javaVTableClasses[first]; classAddress != 0 {
			return r.resolveJavaMethod(classAddress, name, descriptor)
		}
		// KTF AOT virtual-call helpers may pass an object reference directly
		// instead of its class descriptor. Object references are two words:
		// fields pointer followed by the actual class pointer. Prefer that
		// unambiguous route before treating the first word as a raw vtable.
		if classAddress, classErr := r.ReadU32(classOrVTable + 4); classErr == nil &&
			classAddress != 0 {
			if _, inspectErr := r.InspectJavaClass(classAddress); inspectErr == nil {
				return r.resolveJavaMethod(classAddress, name, descriptor)
			}
		}
		// Application class descriptors can store their parent as a one-word
		// indirection whose first word is the actual class definition. This is
		// distinct from an object reference and is common when a guest class
		// extends a framework class loaded through java_class_load.
		if first != 0 {
			if _, inspectErr := r.InspectJavaClass(first); inspectErr == nil {
				return r.resolveJavaMethod(first, name, descriptor)
			}
		}
		table := first
		// Some AOT call sites pass the vtable itself, whose first word is
		// already a Java method descriptor, while others pass a holder whose
		// first word points at that table.
		if _, methodErr := r.InspectJavaMethod(first); methodErr == nil {
			table = classOrVTable
		}
		for index := uint32(0); index < 4096; index++ {
			methodAddress, err := r.ReadU32(table + index*4)
			if err != nil {
				return 0, err
			}
			if methodAddress == 0 {
				break
			}
			method, err := r.InspectJavaMethod(methodAddress)
			if err != nil {
				referenceWords, _ := r.ReadWords(classOrVTable, 4)
				tableWords, _ := r.ReadWords(table, 4)
				return 0, fmt.Errorf(
					"inspect Java vtable method %d at 0x%08x "+
						"(reference=0x%08x words=%08x "+
						"table=0x%08x words=%08x): %w",
					index,
					methodAddress,
					classOrVTable,
					referenceWords,
					table,
					tableWords,
					err,
				)
			}
			if method.Name == name && method.Descriptor == descriptor {
				return method.Address, nil
			}
		}
		return 0, fmt.Errorf(
			"Java method %s%s is absent from vtable 0x%08x",
			name,
			descriptor,
			table,
		)
	}

	class, err := r.InspectJavaClass(classOrVTable)
	if err != nil {
		return 0, err
	}
	if method, ok := findKTFJavaMethod(class, name, descriptor); ok {
		if method.Body != 0 || method.NativeBody != 0 ||
			!r.hostJavaClass[class.Address] {
			return method.Address, nil
		}
	}
	if r.hostJavaClass[class.Address] {
		// A missing host declaration may be inherited, not an unsupported
		// method on this class. In particular Card.getClass/wait/notify must
		// use Object's implementation rather than a synthesized Card no-op.
		// Only search existing declarations: recursively creating a fallback
		// on the parent would incorrectly move genuinely unknown selectors.
		if !strings.HasPrefix(name, "<") &&
			!ktfHostSpecDeclaresJavaMethod(class.Name, name, descriptor) {
			parent := class.Parent
			for depth := 0; parent != 0 && depth < 256; depth++ {
				ancestor, err := r.InspectJavaClass(parent)
				if err != nil {
					return 0, err
				}
				if _, ok := findKTFJavaMethod(ancestor, name, descriptor); ok {
					return r.resolveJavaMethod(parent, name, descriptor)
				}
				parent = ancestor.Parent
			}
		}
		return r.addHostJavaMethod(class, name, descriptor)
	}
	if class.Parent != 0 {
		if method, parentErr := r.resolveJavaMethod(class.Parent, name, descriptor); parentErr == nil {
			return method, nil
		}
	}
	return 0, fmt.Errorf(
		"Java method %s.%s%s was not found",
		class.Name,
		name,
		descriptor,
	)
}

func (r *Runtime) addHostJavaMethod(
	class JavaClass,
	name string,
	descriptor string,
) (uint32, error) {
	defer r.holdJavaConstruction()()
	stub := r.RegisterHostCall(
		fmt.Sprintf("java.method.%s.%s%s", class.Name, name, descriptor),
		HostJavaMethod(class.Name, name, descriptor),
	)
	fullName := append([]byte{0}, []byte(descriptor+"+"+name)...)
	nameAddress, err := r.allocateBytes(fullName, true)
	if err != nil {
		return 0, err
	}
	methodAddress, err := r.AllocateWords(7)
	if err != nil {
		return 0, err
	}
	accessFlags := uint16(1)
	declaredByHostSpec := false
	compatibilityVTable := false
	if spec, ok := HostJavaClassSpecs[class.Name]; ok {
		compatibilityVTable = spec.compatibilityVTable
		for _, method := range spec.methods {
			if method.name == name && method.descriptor == descriptor {
				if method.access != 0 {
					accessFlags = method.access
				}
				compatibilityVTable = compatibilityVTable ||
					method.compatibility
				declaredByHostSpec = true
				break
			}
		}
		// ED3 calls DataInputStream through the Java ABI; ACC_NATIVE shifts
		// its arguments and makes the read receiver null.
		if spec.nativeMethods &&
			!(class.Name == "java/io/DataInputStream" && r.dataInputStreamJavaABI) {
			accessFlags |= 0x0100
		}
	}
	// The stub goes into both the Java body slot (+0) and the native body
	// slot (+8). A KTF AOT title decides at compile time which slot a call
	// site reads: its native-call helpers read +8 and hand the word to
	// java.bridge.12, its Java-call helpers read +0 and jump there. The
	// host's own access flags cannot predict which declaration the title was
	// compiled against - String.valueOf([CII) and Vibrator.on(II)V are
	// natives to the handset's String and Vibrator - so a stub placed in one
	// slot only left the other reading 0. The first such call survived
	// through the name-keyed override in ktfCallNative, but a cached call
	// site on a later task arrives with no tracked method name and faulted
	// with "native method target is null" (issue #172).
	if err := r.writeWords(methodAddress, []uint32{
		stub,
		class.Address,
		stub,
		nameAddress,
		0,
		uint32(accessFlags) << 16,
		0,
	}); err != nil {
		return 0, err
	}
	classWords, err := r.ReadWords(class.Address, 5)
	if err != nil {
		return 0, err
	}
	descriptorWords, err := r.ReadWords(classWords[2], 9)
	if err != nil {
		return 0, err
	}
	oldCount := uint16(descriptorWords[6])
	methods := make([]uint32, 0, int(oldCount)+2)
	for index := uint16(0); index < oldCount; index++ {
		value, err := r.ReadU32(descriptorWords[3] + uint32(index)*4)
		if err != nil {
			return 0, err
		}
		methods = append(methods, value)
	}
	methods = append(methods, methodAddress, 0)
	table, err := r.AllocateWords(uint32(len(methods)))
	if err != nil {
		return 0, err
	}
	if err := r.writeWords(table, methods); err != nil {
		return 0, err
	}
	if err := r.WriteU32(classWords[2]+12, table); err != nil {
		return 0, err
	}
	countAndFields := descriptorWords[6]&0xffff0000 | uint32(oldCount+1)
	if err := r.WriteU32(classWords[2]+24, countAndFields); err != nil {
		return 0, err
	}
	compatibilityVirtual := (!declaredByHostSpec || compatibilityVTable) &&
		accessFlags&(0x0002|0x0008) == 0 &&
		!strings.HasPrefix(name, "<")
	if compatibilityVirtual {
		if err := r.registerHostJavaVirtualMethod(methodAddress); err != nil {
			return 0, err
		}
	}
	if err := r.rebuildHostJavaVTable(class.Address); err != nil {
		return 0, err
	}
	if compatibilityVirtual {
		if err := r.installHostJavaVirtualMethod(methodAddress); err != nil {
			return 0, err
		}
	}
	return methodAddress, nil
}

func (r *Runtime) registerHostJavaVirtualMethod(methodAddress uint32) error {
	if _, exists := r.hostJavaVirtualSlots[methodAddress]; exists {
		return nil
	}
	if r.nextHostVirtualSlot == ^uint16(0) {
		return errors.New("KTF host Java compatibility vtable exhausted")
	}
	slot := r.nextHostVirtualSlot
	r.nextHostVirtualSlot++
	r.hostJavaVirtualSlots[methodAddress] = slot
	flags, err := r.ReadU32(methodAddress + 20)
	if err != nil {
		return err
	}
	return r.WriteU32(
		methodAddress+20,
		flags&0xffff0000|uint32(slot),
	)
}

func (r *Runtime) installHostJavaVirtualMethod(methodAddress uint32) error {
	slot, ok := r.hostJavaVirtualSlots[methodAddress]
	if !ok {
		return fmt.Errorf(
			"KTF host Java method 0x%08x has no compatibility vtable slot",
			methodAddress,
		)
	}
	classes := make(map[uint32]bool, len(r.javaVTables))
	for classAddress := range r.javaVTables {
		classes[classAddress] = true
	}
	// Reclaimed platform classes still have live bridges and vtables. A late
	// compatibility method must update them even without a packed JVM slot.
	for bridge, classAddress := range r.javaVTableClasses {
		if !r.hostJavaClass[classAddress] || r.imagePointer(classAddress, 20) {
			continue
		}
		if words, err := r.ReadWords(bridge, 3); err == nil &&
			words[0] == bridge+4 && words[2] == bridge+5*4 {
			if parent, err := r.ReadU32(words[2] + 8); err == nil && parent == classAddress {
				classes[classAddress] = true
			}
		}
	}
	for classAddress := range classes {
		if err := r.installHostJavaVirtualMethodForClass(
			classAddress,
			methodAddress,
			slot,
		); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) installHostJavaVirtualMethodForClass(
	classAddress uint32,
	methodAddress uint32,
	slot uint16,
) error {
	defer r.holdJavaConstruction()()
	classWords, err := r.ReadWords(classAddress, 5)
	if err != nil {
		return err
	}
	required := uint32(slot) + 1
	logicalSize := classWords[4] & 0xffff
	capacity := r.javaVTableCapacity[classAddress]
	if capacity < required {
		newCapacity := ktfHostVirtualTableReserve
		requiredCapacity := max(required, logicalSize)
		for newCapacity < requiredCapacity {
			if newCapacity > uint32(^uint16(0))/2 {
				newCapacity = requiredCapacity
				break
			}
			newCapacity *= 2
		}
		entries := make([]uint32, newCapacity)
		copyCount := logicalSize
		if copyCount > capacity && capacity != 0 {
			copyCount = capacity
		}
		if copyCount != 0 {
			existing, err := r.ReadWords(classWords[3], int(copyCount))
			if err != nil {
				return err
			}
			copy(entries, existing)
		}
		vtable, err := r.AllocateWords(newCapacity)
		if err != nil {
			return err
		}
		if err := r.writeWords(vtable, entries); err != nil {
			return err
		}
		if err := r.WriteU32(classAddress+12, vtable); err != nil {
			return err
		}
		if _, err := r.ensureJavaVTableIndex(classAddress, vtable); err != nil {
			return err
		}
		r.javaVTableClasses[vtable] = classAddress
		r.javaVTableCapacity[classAddress] = newCapacity
		classWords[3] = vtable
	}
	existing, err := r.ReadU32(classWords[3] + uint32(slot)*4)
	if err != nil {
		return err
	}
	if existing != 0 && existing != methodAddress {
		className := fmt.Sprintf("0x%08x", classAddress)
		if class, inspectErr := r.InspectJavaClass(classAddress); inspectErr == nil {
			className = class.Name
		}
		method, inspectErr := r.InspectJavaMethod(methodAddress)
		if inspectErr != nil {
			return inspectErr
		}
		compatible, hierarchyErr := r.javaClassExtends(
			classAddress,
			method.DeclaringClass,
		)
		if hierarchyErr != nil {
			return hierarchyErr
		}
		if !compatible {
			r.tracef(
				"java_compat_vtable_collision:class=%s:slot=%d:"+
					"guest=0x%08x:host=0x%08x:preserved",
				className,
				slot,
				existing,
				methodAddress,
			)
			return nil
		}
	}
	if err := r.WriteU32(
		classWords[3]+uint32(slot)*4,
		methodAddress,
	); err != nil {
		return err
	}
	if logicalSize < required {
		if err := r.WriteU32(
			classAddress+16,
			classWords[4]&0xffff0000|required,
		); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) javaClassExtends(classAddress, parentAddress uint32) (bool, error) {
	for depth := 0; classAddress != 0; depth++ {
		if depth >= 256 {
			return false, errors.New("KTF Java class hierarchy exceeds limit")
		}
		if classAddress == parentAddress {
			return true, nil
		}
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			return false, err
		}
		classAddress = class.Parent
	}
	return false, nil
}
