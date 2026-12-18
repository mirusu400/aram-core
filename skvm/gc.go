package skvm

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	shared "github.com/mirusu400/aram-core/runtime"
)

// collectGarbage reclaims guest objects that are no longer reachable from
// Java-visible VM roots. Native payloads which contain guest references are
// traversed explicitly because those edges are not represented by Object.Fields.
func (vm *VM) collectGarbage() error {
	return vm.collectGarbageWithRoots(nil)
}

// autoCollectMinimumObjects is the smallest heap worth an unrequested
// collection.
const autoCollectMinimumObjects = 65536

// autoCollectArrayElements is the least array storage, in elements, that
// earns an unrequested collection by itself. Every element is a 16-byte
// Value whatever its Java type, so this is 64 MiB of host memory.
const autoCollectArrayElements = 4 << 20

// CollectIfGrown collects once the heap has doubled since the last collection.
// Most MIDlets never call System.gc, so without it every temporary String,
// array and exception a title made stayed for the whole session: the heap
// walks slowed with it, and at 4,000,000 objects the state could no longer be
// saved (issue #662). The host calls this between frames, where every live
// reference is in a static, a parked thread or a pending event.
//
// The object count is not the only way a heap grows. A title that drops a
// screen-sized int[] every frame adds one object and over a megabyte of host
// memory each time, and reached hundreds of megabytes long before 65,536
// objects had gone by (issue #681). Array storage therefore earns a
// collection too, once as much has been allocated as survived the last one.
func (vm *VM) CollectIfGrown() error {
	if len(vm.heap) < max(vm.collectAt, autoCollectMinimumObjects) &&
		vm.arrayElementsSinceCollect < max(vm.arrayCollectAt, autoCollectArrayElements) {
		return nil
	}
	return vm.collectGarbage()
}

// SetApplicationReference names the MIDlet instance after a state restore,
// which rebuilds the VM without it.
func (vm *VM) SetApplicationReference(reference uint32) {
	vm.applicationReference = reference
}

// Native allocations can request collection while their receiver has already
// been popped from the Java stack. Keep those arguments live for that collection.
func (vm *VM) collectGarbageWithRoots(extraRoots []uint32) error {
	reachable := make(map[uint32]struct{}, len(vm.heap))
	pending := make([]uint32, 0, len(vm.heap))
	surfaceImages := make(map[shared.ServiceID][]uint32)
	// A suspended audio call retains only a service ID. Keep the owning
	// Java clips alive until the waiting thread can resume.
	audioClips := make(map[shared.ServiceID][]uint32)
	fileReferences := make(map[*xFileState]uint32)
	nativeAliases := make(map[any][]uint32)

	for reference, object := range vm.heap {
		value := reflect.ValueOf(object.Native)
		if value.IsValid() && value.Kind() == reflect.Pointer && !value.IsNil() {
			nativeAliases[object.Native] = append(
				nativeAliases[object.Native],
				reference,
			)
		}
		switch state := object.Native.(type) {
		case *audioClipState:
			if state.clip != 0 {
				audioClips[state.clip] = append(audioClips[state.clip], reference)
			}
		case *imageState:
			if state.surface != 0 {
				surfaceImages[state.surface] = append(
					surfaceImages[state.surface],
					reference,
				)
			}
		case *xFileState:
			fileReferences[state] = reference
		}
	}

	markReference := func(reference uint32) {
		if reference == 0 {
			return
		}
		if _, exists := vm.heap[reference]; !exists {
			return
		}
		if _, marked := reachable[reference]; marked {
			return
		}
		reachable[reference] = struct{}{}
		pending = append(pending, reference)
	}
	markValue := func(value Value) {
		if value.Kind == ValueReference {
			markReference(uint32(value.bits))
		}
	}
	for _, reference := range extraRoots {
		markReference(reference)
	}
	for _, values := range vm.nativeRoots {
		for _, value := range values {
			markValue(value)
		}
	}

	for _, current := range vm.classes {
		for _, value := range current.static {
			markValue(value)
		}
	}
	for _, value := range vm.hostStatic {
		markValue(value)
	}
	for _, current := range vm.frames {
		for _, value := range current.locals {
			markValue(value)
		}
		for _, value := range current.stack {
			markValue(value)
		}
	}
	for _, reference := range []uint32{
		vm.displayReference,
		vm.currentDisplay,
		vm.screenGraphics,
		vm.runningThread,
		vm.applicationReference,
	} {
		markReference(reference)
	}

	// Open stores, running threads and scheduled tasks retain their Java identity
	// even when application code drops its last explicit reference.
	for reference, object := range vm.heap {
		switch state := object.Native.(type) {
		case *recordStoreState:
			if state.id != 0 {
				markReference(reference)
			}
		case *threadState:
			if state.active {
				markReference(reference)
			}
		case *timerTaskState:
			if state.timer != 0 && !state.cancelled {
				markReference(reference)
			}
		}
	}

	// A Runnable handed to Display.callSerially (and a Timer callback) lives only
	// as a reference inside the shared event bus until Advance dispatches its
	// run(). The guest may drop its own reference the instant it schedules the
	// work, so without rooting the pending events here a mid-flight System.gc
	// would reclaim the Runnable and the later dispatch would fault on a stale
	// receiver.
	for _, event := range vm.services.Events.Snapshot().Events {
		if event.Owner != vm.serviceOwner ||
			event.Value <= 0 || event.Value > int64(^uint32(0)) {
			continue
		}
		switch {
		case event.Kind == shared.EventApplication &&
			event.Name == callSeriallyEventName:
			markReference(uint32(event.Value))
		case event.Kind == shared.EventTimer:
			markReference(uint32(event.Value))
		}
	}

	for len(pending) != 0 {
		reference := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		object := vm.heap[reference]
		if object == nil {
			continue
		}
		nativeValue := reflect.ValueOf(object.Native)
		if nativeValue.IsValid() && nativeValue.Kind() == reflect.Pointer &&
			!nativeValue.IsNil() {
			for _, alias := range nativeAliases[object.Native] {
				markReference(alias)
			}
		}
		for name, value := range object.Fields {
			// java.lang.ref.Reference is deliberately a non-strong edge. A live
			// WeakReference must not keep its referent alive.
			if name == referenceValueField &&
				vm.IsInstance(reference, "java/lang/ref/Reference") {
				continue
			}
			markValue(value)
		}
		if object.Array != nil {
			for _, value := range object.Array.Elements {
				markValue(value)
			}
		}
		switch state := object.Native.(type) {
		case *threadState:
			markReference(state.target)
			markReference(state.waitingOn)
			for _, ref := range audioClips[state.blockedClip] {
				markReference(ref)
			}
			for _, current := range state.continuation {
				for _, value := range current.locals {
					markValue(value)
				}
				for _, value := range current.stack {
					markValue(value)
				}
			}
		case *textComponentHandlerState:
			markReference(state.component)
		case *inputStreamState:
			markReference(state.connection)
		case *inputStreamReaderState:
			markReference(state.stream)
		case *dataInputState:
			markReference(state.stream)
		case *dataOutputState:
			markReference(state.stream)
		case *vectorState:
			for _, value := range state.values {
				markReference(value)
			}
		case *hashtableState:
			for _, value := range state.values {
				markReference(value)
			}
			for _, key := range state.keys {
				markReference(key)
			}
		case *outputStreamState:
			markReference(fileReferences[state.file])
			markReference(state.connection)
		case *graphicsState:
			// Image.getGraphics and Graphics2D aliases retain the image surface
			// even though their native link is a service ID rather than a Java
			// field.
			for _, image := range surfaceImages[state.surface] {
				markReference(image)
			}
		}
	}

	// Clear weak referents before reclaiming them so a surviving Reference.get
	// never exposes a dangling VM handle.
	for reference, object := range vm.heap {
		if _, live := reachable[reference]; !live ||
			!vm.IsInstance(reference, "java/lang/ref/Reference") {
			continue
		}
		value, ok := object.Fields[referenceValueField]
		if !ok || value.Kind != ValueReference {
			continue
		}
		referent := uint32(value.bits)
		if referent != 0 {
			if _, live := reachable[referent]; !live {
				object.Fields[referenceValueField] = ReferenceValue(0)
			}
		}
	}

	// A service that is already gone has nothing left to release. Treating
	// that as a failure stopped the sweep part-way and faulted the VM over an
	// object it was about to drop anyway.
	releaseFailed := func(err error) bool {
		return err != nil && !errors.Is(err, shared.ErrNotFound) && !errors.Is(err, shared.ErrStaleID)
	}
	liveArrayElements := 0
	for reference, object := range vm.heap {
		if _, marked := reachable[reference]; marked {
			if object.Array != nil {
				liveArrayElements += len(object.Array.Elements)
			}
			continue
		}
		if state, ok := object.Native.(*imageState); ok {
			if err := vm.releaseImage(state); releaseFailed(err) {
				return fmt.Errorf("collect SKVM image %d: %w", reference, err)
			}
		}
		if state, ok := object.Native.(*audioClipState); ok && state.clip != 0 {
			info, err := vm.services.Media.Info(vm.serviceOwner, state.clip)
			if releaseFailed(err) {
				return fmt.Errorf("collect SKVM media %d: %w", reference, err)
			}
			if err == nil && info.State != shared.ClipStopped {
				if err := vm.services.Media.StopForRelease(vm.serviceOwner, state.clip); releaseFailed(err) {
					return fmt.Errorf("collect SKVM media %d: %w", reference, err)
				}
			}
			if err := vm.services.Media.DestroyClip(vm.serviceOwner, state.clip, vm.services.Events); releaseFailed(err) {
				return fmt.Errorf("collect SKVM media %d: %w", reference, err)
			}
			state.clip = 0
		}
		if state, ok := object.Native.(*socketConnectionState); ok &&
			!state.closed && state.socket != 0 {
			if err := vm.services.Network.CloseSocket(
				vm.serviceOwner,
				state.socket,
				vm.services.Events,
			); releaseFailed(err) {
				return fmt.Errorf("collect SKVM socket %d: %w", reference, err)
			}
			state.closed = true
			state.socket = 0
		}
		if state, ok := object.Native.(*httpConnectionState); ok &&
			!state.closed && state.request != 0 {
			if err := vm.services.Network.CloseHTTP(
				vm.serviceOwner,
				state.request,
				vm.services.Events,
			); releaseFailed(err) {
				return fmt.Errorf("collect SKVM HTTP connection %d: %w", reference, err)
			}
			state.closed = true
			state.request = 0
		}
		if state, ok := object.Native.(*serialConnectionState); ok &&
			!state.closed && state.serial != 0 {
			if err := vm.services.Network.CloseSerial(vm.serviceOwner, state.serial, vm.services.Events); releaseFailed(err) {
				return fmt.Errorf("collect SKVM serial connection %d: %w", reference, err)
			}
			state.closed = true
			state.serial = 0
		}
		delete(vm.heap, reference)
		delete(vm.threadObjects, reference)
	}
	vm.collectAt = 2 * len(vm.heap)
	vm.arrayCollectAt = liveArrayElements
	vm.arrayElementsSinceCollect = 0
	return nil
}

func (vm *VM) releaseImage(state *imageState) error {
	if state == nil {
		return nil
	}
	if state.asset != 0 {
		if err := vm.services.Assets.Release(
			vm.serviceOwner,
			state.asset,
		); err != nil {
			return err
		}
		state.asset = 0
		state.surface = 0
		return nil
	}
	if state.surface == 0 || state.surface == vm.screenSurface {
		return nil
	}
	if err := vm.services.Graphics.DestroySurface(
		vm.serviceOwner,
		state.surface,
	); err != nil {
		return err
	}
	state.surface = 0
	return nil
}

// callNative runs a native method with its receiver and arguments held as
// collection roots. The interpreter has already popped them, so a native that
// allocates - and collects to make room - would otherwise free the very
// objects it was called with and go on to use them.
func (vm *VM) callNative(
	ctx context.Context,
	native NativeFunc,
	receiver uint32,
	args []Value,
) (Value, bool, error) {
	held := args
	if receiver != 0 {
		held = append([]Value{ReferenceValue(receiver)}, args...)
	}
	vm.nativeRoots = append(vm.nativeRoots, held)
	defer func() { vm.nativeRoots = vm.nativeRoots[:len(vm.nativeRoots)-1] }()
	return native(ctx, vm, receiver, args)
}
