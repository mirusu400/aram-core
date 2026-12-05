package ktf

import (
	"fmt"
	"image"
	"image/color"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/internal/ime"
	shared "github.com/mirusu400/aram-core/runtime"
)

func validateKTFMetadata(
	r *Runtime,
	services *shared.Services,
	owner shared.OwnerID,
	meta ktfMetadataSnapshot,
	externalClips bool,
) error {
	counts := []int{
		len(meta.HostCalls), len(meta.IncrementalMemory),
		len(meta.ImageServices), len(meta.JavaAssetServices),
		len(meta.FontServices), len(meta.GraphicsServices),
		len(meta.WIPICSurfaceServices), len(meta.WIPICAssetServices),
		len(meta.WIPICTimerServices), len(meta.ClipServices),
		len(meta.DatabaseServices), len(meta.FileServices),
		len(meta.WIPICFileServices), len(meta.JavaClasses),
		len(meta.JavaStrings), len(meta.JavaClassObjs),
		len(meta.ClassObjTarget), len(meta.HostJavaClass),
		len(meta.JavaClassInit), len(meta.JavaVTables),
		len(meta.JavaVTableCapacity), len(meta.JavaVTableClasses),
		len(meta.HostJavaVirtualSlots), len(meta.UnimplementedJava),
		len(meta.RandomSeeds), len(meta.IntegerValues),
		len(meta.LongValues), len(meta.ThrowableMessages),
		len(meta.Dates), len(meta.TimeZones), len(meta.CalendarZones),
		len(meta.Vectors), len(meta.VectorCapacities),
		len(meta.VectorCapacityIncrements), len(meta.Hashtables),
		len(meta.Enumerations), len(meta.Clips), len(meta.Listeners),
		len(meta.LWCEventData), len(meta.LWCChildren),
		len(meta.LWCMaxLengths), len(meta.LWCComponents),
		len(meta.Databases), len(meta.DatabaseStores),
		len(meta.DisplayCards), len(meta.ThreadTargets),
		len(meta.StringBuffers), len(meta.InputStreams),
		len(meta.InputTargets), len(meta.OutputStreams),
		len(meta.OutputTargets), len(meta.Files), len(meta.FileData),
		len(meta.FileStreamTargets), len(meta.WIPI2IODevices),
		len(meta.WIPI2SMSMessages), len(meta.WIPI2ResourceGroups),
		len(meta.WIPI2Resources), len(meta.WIPI2Handset.Addresses),
		len(meta.WIPI2Handset.AddressObjects),
		len(meta.WIPI2Handset.AddressShortcuts),
		len(meta.WIPI2Handset.GPSConfigs),
		len(meta.WIPI2Handset.GPSLocations),
		len(meta.WIPI2Handset.StationLocations),
		len(meta.Images), len(meta.AnimateImages), len(meta.Graphics),
		len(meta.WIPICFramebuffers), len(meta.WIPICImages),
		len(meta.WIPICResources), len(meta.WIPICResourceIDs),
		len(meta.WIPICMemory), len(meta.WIPICTimers),
		len(meta.WIPICSystemProperties), len(meta.WIPICFiles),
		len(meta.DirtyCards), len(meta.PaintInitializedCards),
		len(meta.PaintTasks), len(meta.DeferredPaintCards),
		len(meta.DeferredShownCards), len(meta.PendingJavaCalls),
	}
	for _, count := range counts {
		if count > maxKTFStateEntries {
			return fmt.Errorf("metadata table has %d entries", count)
		}
	}
	if len(meta.HostCalls) > maxKTFStateHostCalls ||
		len(meta.Tasks) > MaxTasks ||
		meta.ExecutionDepth != 0 ||
		meta.NativeParameterBase != 0 ||
		meta.NextHostCall < HostBase+4 ||
		meta.NextHostCall > HostBase+HostSize ||
		meta.NextHostCall&3 != 0 ||
		meta.NextHostVirtualSlot < ktfHostVirtualSlotBase {
		return fmt.Errorf("invalid KTF scheduler or host-call limits")
	}
	if meta.TaskCursor < 0 ||
		(len(meta.Tasks) == 0 && meta.TaskCursor != 0) ||
		(len(meta.Tasks) != 0 && meta.TaskCursor >= int32(len(meta.Tasks))) ||
		meta.ActiveTask < -1 || meta.ActiveTask >= int32(len(meta.Tasks)) {
		return fmt.Errorf("invalid KTF task cursor")
	}
	if ktfCallState(meta.JavaCall.State) > ktfCallEnded ||
		len(meta.JavaCall.Number) > 64 ||
		strings.IndexByte(meta.JavaCall.Number, 0) >= 0 {
		return fmt.Errorf("invalid KTF Java call state")
	}
	for instance, zone := range meta.TimeZones {
		if instance == 0 || len(zone.ID) > 64 ||
			strings.IndexByte(zone.ID, 0) >= 0 ||
			zone.RawOffset < -24*60*60*1000 ||
			zone.RawOffset > 24*60*60*1000 {
			return fmt.Errorf("invalid KTF Java time zone")
		}
	}
	for calendar, zone := range meta.CalendarZones {
		if calendar == 0 || meta.TimeZones[zone].ID == "" {
			return fmt.Errorf("invalid KTF Java calendar time zone")
		}
	}
	for index, task := range meta.Tasks {
		if len(task.Context) > guest.MaxStateContext ||
			task.StartBlocker < -1 ||
			task.StartBlocker >= int32(len(meta.Tasks)) ||
			task.StartBlocker == int32(index) {
			return fmt.Errorf("invalid task %d", index)
		}
	}
	for _, call := range meta.PendingJavaCalls {
		if len(call.Args) > maxKTFStateEntries ||
			len(call.Name) > 4096 || len(call.Descriptor) > 4096 {
			return fmt.Errorf("invalid pending Java call")
		}
	}
	for index, call := range meta.HostCalls {
		if call.Address < HostBase ||
			call.Address >= meta.NextHostCall ||
			call.Address&3 != 0 ||
			call.Name == "" || len(call.Name) > 4096 ||
			(index != 0 &&
				call.Address <= meta.HostCalls[index-1].Address) {
			return fmt.Errorf("invalid host-call entry %d", index)
		}
	}
	if meta.TickMS != uint64(
		services.Clock.Monotonic()/1_000_000,
	) {
		return fmt.Errorf("KTF clock mirror does not match shared clock")
	}
	if meta.Exe.WipiExeAddress != r.Exe.WipiExeAddress ||
		meta.Exe.ExeInterfaceAddress != r.Exe.ExeInterfaceAddress ||
		meta.Exe.FunctionsAddress != r.Exe.FunctionsAddress ||
		meta.Exe.Name != r.Exe.Name {
		return fmt.Errorf("KTF executable identity mismatch")
	}
	for _, mapping := range []struct {
		name   string
		values map[uint32]shared.ServiceID
		kind   shared.ObjectKind
	}{
		{"image surface", meta.ImageServices, shared.KindSurface},
		{"Java asset", meta.JavaAssetServices, shared.KindImage},
		{"font", meta.FontServices, shared.KindFont},
		{"graphics", meta.GraphicsServices, shared.KindSurface},
		{"WIPI-C surface", meta.WIPICSurfaceServices, shared.KindSurface},
		{"WIPI-C asset", meta.WIPICAssetServices, shared.KindImage},
		{"WIPI-C timer", meta.WIPICTimerServices, shared.KindTimer},
		{"clip", meta.ClipServices, shared.KindClip},
		{"file", meta.FileServices, shared.KindFile},
		{"WIPI-C file", meta.WIPICFileServices, shared.KindFile},
	} {
		for guest, id := range mapping.values {
			if guest == 0 || id == 0 ||
				!(externalClips && mapping.kind == shared.KindClip) &&
					services.Registry.Validate(id, owner, mapping.kind) != nil {
				return fmt.Errorf("%s mapping 0x%08x is invalid", mapping.name, guest)
			}
		}
	}
	for name, id := range meta.DatabaseServices {
		if strings.TrimSpace(name) == "" ||
			services.Registry.Validate(id, owner, shared.KindRecordBase) != nil {
			return fmt.Errorf("database service mapping %q is invalid", name)
		}
	}
	// An Image needs no service surface: the mirror is a cache the budget
	// drops when a title works through more Images than fit, and the pixels
	// of one without a mirror travel in the save's own image block.
	images := make(map[uint32]bool, len(meta.Images))
	for _, object := range meta.Images {
		if object == 0 {
			return fmt.Errorf("image 0x%08x is invalid", object)
		}
		images[object] = true
	}
	for instance, graphics := range meta.Graphics {
		if !graphics.Screen && !images[graphics.Target] {
			return fmt.Errorf("graphics 0x%08x has an invalid target", instance)
		}
		if graphics.Clip[2] < graphics.Clip[0] ||
			graphics.Clip[3] < graphics.Clip[1] {
			return fmt.Errorf("graphics 0x%08x has an invalid clip", instance)
		}
	}
	// A WIPI-C framebuffer needs no service surface either, for the same
	// reason an Image does not: ensureWIPICSurface mirrors one lazily, only
	// when a framebuffer is actually presented, merged into the Java frame,
	// or encoded (issue #68 - hundreds of live sprites exhausted the surface
	// limit when every one was mirrored eagerly). Its pixels live in guest
	// memory at framebuffer.pixels, which the save already carries, so an
	// unmirrored framebuffer restores fine and gets its surface back the
	// next time anything actually reads it.
	for handle, framebuffer := range meta.WIPICFramebuffers {
		if handle == 0 || framebuffer.Object != handle ||
			framebuffer.Width <= 0 || framebuffer.Height <= 0 ||
			framebuffer.Stride < framebuffer.Width*2 ||
			framebuffer.Bits != 16 {
			return fmt.Errorf("invalid WIPI-C framebuffer 0x%08x", handle)
		}
	}
	if meta.WIPICScreenFramebuffer != 0 {
		framebuffer, ok := meta.WIPICFramebuffers[meta.WIPICScreenFramebuffer]
		if !ok || !framebuffer.Screen {
			return fmt.Errorf("invalid WIPI-C screen framebuffer")
		}
	}
	for object, value := range meta.WIPICImages {
		assetID := meta.WIPICAssetServices[object]
		if object == 0 || value.Object != object ||
			meta.WIPICFramebuffers[value.Framebuffer].Object == 0 ||
			assetID == 0 {
			return fmt.Errorf("invalid WIPI-C image 0x%08x", object)
		}
		if value.Source != 0 {
			if _, ok := meta.WIPICMemory[value.Source]; !ok {
				return fmt.Errorf("invalid WIPI-C image 0x%08x source", object)
			}
		}
		asset, err := services.Assets.Info(owner, assetID)
		if err != nil || value.FrameIndex >= uint32(len(asset.Frames)) {
			return fmt.Errorf("invalid WIPI-C image 0x%08x frame", object)
		}
	}
	for instance, name := range meta.Databases {
		if instance == 0 || meta.DatabaseStores[name].Name != name {
			return fmt.Errorf("invalid database instance 0x%08x", instance)
		}
	}
	for name, database := range meta.DatabaseStores {
		// The runtime lets one database hold ktfWIPICDBRecordLimit records, so a
		// save must accept as many.
		if name == "" || database.Name != name ||
			len(database.Records) > ktfWIPICDBRecordLimit {
			return fmt.Errorf("invalid database store %q", name)
		}
		for _, record := range database.Records {
			if len(record) > int(services.Config.Limits.Storage.MaxRecordBytes) {
				return fmt.Errorf("database store %q record exceeds limit", name)
			}
		}
	}
	for _, reference := range meta.PaintTasks {
		if reference.Task < 0 || reference.Task >= int32(len(meta.Tasks)) {
			return fmt.Errorf("invalid paint-task reference")
		}
	}
	for _, reference := range meta.DeferredPaintCards {
		if reference.Task < 0 || reference.Task >= int32(len(meta.Tasks)) {
			return fmt.Errorf("invalid deferred-paint task reference")
		}
	}
	for _, reference := range meta.DeferredShownCards {
		if reference.Task < 0 || reference.Task >= int32(len(meta.Tasks)) {
			return fmt.Errorf("invalid deferred-shown task reference")
		}
	}
	return nil
}

func validateKTFIncrementalMemory(
	regions []ktfIncrementalMemoryRegionSnapshot,
	heaps []ktfIncrementalHeapSnapshot,
) error {
	if len(regions) != len(heaps) {
		return fmt.Errorf(
			"region count %d does not match heap count %d",
			len(regions),
			len(heaps),
		)
	}
	var previousEnd uint64
	for index, region := range regions {
		end := uint64(region.Base) + uint64(region.Size)
		if region.Base == 0 || region.Size == 0 ||
			end > uint64(^uint32(0))+1 ||
			(index != 0 &&
				(region.Base <= regions[index-1].Base ||
					uint64(region.Base) < previousEnd)) ||
			region.Base != heaps[index].Base ||
			region.Size != heaps[index].Size {
			return fmt.Errorf("invalid incremental region %d", index)
		}
		previousEnd = end
	}
	return nil
}

func resolveKTFHostCalls(
	r *Runtime,
	saved []ktfHostCallSnapshot,
) (map[uint32]ktfHostCall, error) {
	byName := make(map[string]ktfHostHandler, len(r.hostCalls))
	for _, call := range r.hostCalls {
		if call.name != "" && call.handler != nil {
			byName[call.name] = call.handler
		}
	}
	result := make(map[uint32]ktfHostCall, len(saved))
	for _, current := range saved {
		handler := byName[current.Name]
		if handler == nil {
			var err error
			handler, err = deriveKTFHostHandler(current.Name)
			if err != nil {
				return nil, err
			}
		}
		result[current.Address] = ktfHostCall{
			name:    current.Name,
			handler: handler,
		}
	}
	return result, nil
}

func deriveKTFHostHandler(name string) (ktfHostHandler, error) {
	if strings.HasPrefix(name, "java.method.") {
		signature := strings.TrimPrefix(name, "java.method.")
		open := strings.IndexByte(signature, '(')
		if open <= 0 {
			return nil, fmt.Errorf("malformed Java host call %q", name)
		}
		dot := strings.LastIndexByte(signature[:open], '.')
		if dot <= 0 || dot+1 >= open {
			return nil, fmt.Errorf("malformed Java host call %q", name)
		}
		return HostJavaMethod(
			signature[:dot],
			signature[dot+1:open],
			signature[open:],
		), nil
	}
	if strings.HasPrefix(name, "wipic.") {
		parts := strings.Split(name, ".")
		if len(parts) == 3 {
			table, tableErr := strconv.Atoi(parts[1])
			slot, slotErr := strconv.Atoi(parts[2])
			if tableErr == nil && slotErr == nil &&
				table >= 0 && table < 17 && slot >= 0 && slot < 64 {
				return ktfWIPICHandler(table, slot), nil
			}
		}
	}
	return nil, fmt.Errorf("cannot reconstruct host call %q", name)
}

func RestoreState(r *Runtime, backend cpu.Backend, saved *SavedState, started *bool) error {
	if r == nil {
		if saved != nil {
			return fmt.Errorf("restore KTF state: adapter is absent")
		}
		return nil
	}
	if saved == nil {
		return fmt.Errorf("restore KTF state: component is missing")
	}
	meta := saved.metadata
	if err := backend.WriteMemory(HostBase, saved.hostMemory); err != nil {
		return fmt.Errorf("restore KTF host memory: %w", err)
	}
	if err := backend.WriteMemory(guest.HeapBase, saved.heapMemory); err != nil {
		return fmt.Errorf("restore KTF heap memory: %w", err)
	}
	if err := guest.RestoreHeapMetadata(
		&r.Heap,
		guest.HeapBase,
		guest.HeapSize,
		saved.heapAllocations,
	); err != nil {
		return fmt.Errorf("restore KTF heap metadata: %w", err)
	}
	// Explicit-GC coalescing is derived from the current heap population. A
	// restored heap must establish a fresh baseline on its next advisory request.
	r.javaHeapCollected = 0
	r.javaHeapExplicitCollected = 0
	r.javaHeapExplicitReady = false
	r.incrementalHeaps = make(
		map[uint32]*guest.Heap,
		len(saved.incrementalHeaps),
	)
	for _, current := range saved.incrementalHeaps {
		heap := guest.NewHeap(r.CPU, current.Base, current.Size)
		blocks := make([]guest.Block, len(current.Allocations))
		for index, block := range current.Allocations {
			blocks[index] = guest.Block{
				Address: block.Address,
				Size:    block.Size,
			}
		}
		if err := guest.RestoreHeapMetadata(
			&heap,
			current.Base,
			current.Size,
			blocks,
		); err != nil {
			return fmt.Errorf(
				"restore KTF incremental heap 0x%08x: %w",
				current.Base,
				err,
			)
		}
		r.incrementalHeaps[current.Base] = &heap
	}

	saved.Services.HTTPRoutes, saved.Services.RankingExchange = r.Services.HTTPRoutes, r.Services.RankingExchange
	saved.Services.SocketExchange = r.Services.SocketExchange
	r.Services = saved.Services
	r.smsInbox.restore(saved.smsEntries, saved.smsReceipts)
	r.smsReader, r.smsCursor = saved.smsReader, saved.smsCursor
	r.socketServices = guest.CloneMap(saved.socketServices)
	r.wipicSockets = guest.CloneMap(saved.wipicSockets)
	r.pendingNetCallbacks = append([]ktfPendingNetCallback(nil), saved.netCallbacks...)
	r.restoreWIPICMediaState(saved.media)
	r.restoreMNState(saved.mn)
	r.serviceConfig = saved.Services.Config
	r.ServiceOwner = saved.owner
	r.serviceName = saved.name
	r.imageServices = guest.CloneMap(meta.ImageServices)
	r.javaAssetServices = guest.CloneMap(meta.JavaAssetServices)
	r.FontServices = guest.CloneMap(meta.FontServices)
	r.GraphicsServices = guest.CloneMap(meta.GraphicsServices)
	r.wipicSurfaceServices = guest.CloneMap(meta.WIPICSurfaceServices)
	r.wipicAssetServices = guest.CloneMap(meta.WIPICAssetServices)
	r.wipicTimerServices = guest.CloneMap(meta.WIPICTimerServices)
	r.clipServices = guest.CloneMap(meta.ClipServices)
	r.javaCall = ktfCall{
		state: ktfCallState(meta.JavaCall.State), number: meta.JavaCall.Number,
		requestSequence: meta.JavaCall.RequestSequence, ppp: meta.JavaCall.PPP,
	}
	r.DatabaseServices = guest.CloneMap(meta.DatabaseServices)
	r.fileServices = guest.CloneMap(meta.FileServices)
	r.wipicFileServices = guest.CloneMap(meta.WIPICFileServices)

	r.Exe = ktfExecutable{
		WipiExeAddress:      meta.Exe.WipiExeAddress,
		ExeInterfaceAddress: meta.Exe.ExeInterfaceAddress,
		FunctionsAddress:    meta.Exe.FunctionsAddress,
		Name:                meta.Exe.Name,
		ExecutableInit:      meta.Exe.ExecutableInit,
		InterfaceInit:       meta.Exe.InterfaceInit,
		GetDefaultDLL:       meta.Exe.GetDefaultDLL,
		GetClass:            meta.Exe.GetClass,
		InterfaceUnknown2:   meta.Exe.InterfaceUnknown2,
		InterfaceUnknown3:   meta.Exe.InterfaceUnknown3,
	}
	r.nextHostCall = meta.NextHostCall
	r.hostCalls = saved.resolvedHostCalls
	r.knlInterface = meta.KnlInterface
	r.jbInterface = meta.JBInterface
	r.wipicInterface = meta.WIPICInterface
	r.wipicInputModes = saved.wipicInputModes
	r.wipicInput = saved.wipicInput
	r.mxUserMemInterface = meta.MXUserMemInterface
	r.incrementalMemory = make(
		[]ktfIncrementalMemoryRegion,
		len(meta.IncrementalMemory),
	)
	for index, region := range meta.IncrementalMemory {
		r.incrementalMemory[index] = ktfIncrementalMemoryRegion{
			base: region.Base,
			size: region.Size,
		}
	}

	r.JavaClasses = guest.CloneMap(meta.JavaClasses)
	// A restored class set invalidates any resolved native signature. The
	// counter is host bookkeeping, so it stays out of the save format.
	r.javaClassGeneration++
	r.JavaStrings = guest.CloneMap(meta.JavaStrings)
	r.internedStrings = guest.CloneMap(meta.InternedStrings)
	if r.internedStrings == nil {
		r.internedStrings = make(map[string]uint32)
	}
	r.javaClassObjs = guest.CloneMap(meta.JavaClassObjs)
	r.classObjTarget = guest.CloneMap(meta.ClassObjTarget)
	r.hostJavaClass = guest.CloneMap(meta.HostJavaClass)
	if err := r.relinkHostJavaMethodStubs(); err != nil {
		return fmt.Errorf("relink KTF host Java method stubs: %w", err)
	}
	r.javaClassInit = guest.CloneMap(meta.JavaClassInit)
	r.JvmContext = meta.JVMContext
	r.exceptionContext = meta.ExceptionContext
	r.javaEnvironment = meta.JavaEnvironment
	r.javaVTables = guest.CloneMap(meta.JavaVTables)
	r.javaClassBridges = make(map[uint32]uint32)
	r.javaVTableCapacity = guest.CloneMap(meta.JavaVTableCapacity)
	r.javaVTableClasses = guest.CloneMap(meta.JavaVTableClasses)
	r.hostJavaVirtualSlots = guest.CloneMap(meta.HostJavaVirtualSlots)
	r.nextHostVirtualSlot = meta.NextHostVirtualSlot
	r.LastJavaMethod = meta.LastJavaMethod
	r.LastJavaReturn = meta.LastJavaReturn
	r.lastJavaJump = meta.LastJavaJump
	r.LastJavaCallLR = meta.LastJavaCallLR
	r.FirstJavaThrowName = meta.FirstJavaThrowName
	r.FirstJavaThrowRegisters = append(
		[]uint32(nil),
		meta.FirstJavaThrowRegisters...,
	)
	r.FirstJavaThrowSP = meta.FirstJavaThrowSP
	r.FirstJavaThrowStack = append([]uint32(nil), meta.FirstJavaThrowStack...)
	r.LastJavaThrowName = meta.LastJavaThrowName
	r.LastJavaThrowRegisters = append(
		[]uint32(nil),
		meta.LastJavaThrowRegisters...,
	)
	r.LastJavaThrowSP = meta.LastJavaThrowSP
	r.LastJavaThrowStack = append([]uint32(nil), meta.LastJavaThrowStack...)
	r.JavaReturnHigh = meta.JavaReturnHigh
	r.JavaExceptionFrames = append([]string(nil), meta.JavaExceptionFrames...)
	r.UnimplementedJava = guest.CloneMap(meta.UnimplementedJava)
	r.LastUnimplementedJava = meta.LastUnimplementedJava

	r.randomSeeds = guest.CloneMap(meta.RandomSeeds)
	r.integerValues = guest.CloneMap(meta.IntegerValues)
	r.longValues = guest.CloneMap(meta.LongValues)
	r.throwableMessages = guest.CloneMap(meta.ThrowableMessages)
	r.dates = guest.CloneMap(meta.Dates)
	r.timeZones = make(map[uint32]ktfTimeZone, len(meta.TimeZones))
	for instance, zone := range meta.TimeZones {
		r.timeZones[instance] = ktfTimeZone{
			id: zone.ID, rawOffset: zone.RawOffset, daylight: zone.Daylight,
			startYear: zone.StartYear, startMonth: zone.StartMonth,
			startWeek: zone.StartWeek, startDayOfWeek: zone.StartDayOfWeek,
			startTime: zone.StartTime, endMonth: zone.EndMonth,
			endWeek: zone.EndWeek, endDayOfWeek: zone.EndDayOfWeek,
			endTime: zone.EndTime,
		}
	}
	r.calendarZones = guest.CloneMap(meta.CalendarZones)
	if r.timeZones == nil {
		r.timeZones = make(map[uint32]ktfTimeZone)
	}
	if r.calendarZones == nil {
		r.calendarZones = make(map[uint32]uint32)
	}
	r.Vectors = guest.CloneSliceMap(meta.Vectors)
	r.vectorCapacities = guest.CloneMap(meta.VectorCapacities)
	r.vectorCapacityIncrements = guest.CloneMap(meta.VectorCapacityIncrements)
	r.hashtables = make(
		map[uint32]map[string]ktfHashtableEntry,
		len(meta.Hashtables),
	)
	for instance, table := range meta.Hashtables {
		restored := make(map[string]ktfHashtableEntry, len(table))
		// The saved name is re-derived from the key object, because a save
		// written before boxed keys compared by value named them by address.
		// Sorted order keeps the survivor of two such keys deterministic.
		for _, name := range slices.Sorted(maps.Keys(table)) {
			entry := table[name]
			restored[r.javaHashtableKey(entry.Key)] = ktfHashtableEntry{
				key: entry.Key, value: entry.Value,
			}
		}
		r.hashtables[instance] = restored
	}
	r.enumerations = make(
		map[uint32]*ktfEnumeration,
		len(meta.Enumerations),
	)
	for instance, enumeration := range meta.Enumerations {
		r.enumerations[instance] = &ktfEnumeration{
			values: append([]uint32(nil), enumeration.Values...),
			index:  enumeration.Index,
		}
	}
	r.clips = make(map[uint32]*ktfClip, len(meta.Clips))
	for instance, clip := range meta.Clips {
		r.clips[instance] = &ktfClip{
			bufferArray: saved.clipBuffers[instance].Array, bufferFront: int(saved.clipBuffers[instance].Front),
			volume: clip.Volume, listener: clip.Listener,
			playing: clip.Playing, capacity: int(clip.Capacity),
			bufferSet: clip.BufferSet, data: append([]byte(nil), clip.Data...),
			cameraMode: clip.CameraMode, cameraProperty: clip.CameraProperty,
			cameraRect: clip.CameraRect, oemDisplay: clip.OEMDisplay,
			preview: clip.Preview, stopTime: clip.StopTime,
			mediaModeValues: guest.CloneMap(clip.MediaModeValues),
			waterMark:       clip.WaterMark, waterMarkActive: clip.WaterMarkActive,
		}
	}
	r.mediaVolume = meta.MediaVolume
	if r.mediaVolume == 0 && meta.MediaDefaultVolumes == nil && meta.MediaMute == nil {
		// Saves from before the WIPI 2 Volume model used no metadata fields.
		r.mediaVolume = 100
	}
	r.mediaMute = guest.CloneMap(meta.MediaMute)
	if r.mediaMute == nil {
		r.mediaMute = make(map[int32]bool)
	}
	r.mediaDefaultVolumes = guest.CloneMap(meta.MediaDefaultVolumes)
	if r.mediaDefaultVolumes == nil {
		r.mediaDefaultVolumes = make(map[int32]int32)
	}
	r.listeners = guest.CloneMap(meta.Listeners)
	r.lwcEventData = guest.CloneMap(meta.LWCEventData)
	r.lwcChildren = guest.CloneSliceMap(meta.LWCChildren)
	r.lwcMaxLengths = guest.CloneMap(meta.LWCMaxLengths)
	r.inputConstraints = guest.CloneMap(meta.InputConstraints)
	if r.inputConstraints == nil {
		r.inputConstraints = make(map[uint32]int32)
	}
	r.inputListeners = guest.CloneMap(meta.InputListeners)
	if r.inputListeners == nil {
		r.inputListeners = make(map[uint32]uint32)
	}
	r.inputModes = guest.CloneMap(meta.InputModes)
	if r.inputModes == nil {
		r.inputModes = make(map[uint32]int32)
	}
	r.inputSymbolBounds = guest.CloneMap(meta.InputSymbolBounds)
	if r.inputSymbolBounds == nil {
		r.inputSymbolBounds = make(map[uint32][4]int32)
	}
	// The field input methods are a live cache of a half-composed glyph, so a
	// restore starts them empty rather than carrying the previous run's.
	r.lwcTextInput = make(map[uint32]*ime.Automata)
	r.lwcComponents = make(
		map[uint32]*ktfLWCComponent,
		len(meta.LWCComponents),
	)
	for instance, component := range meta.LWCComponents {
		r.lwcComponents[instance] = restoreKTFLWC(component)
	}
	r.DatabaseStores = make(
		map[string]*Database,
		len(meta.DatabaseStores),
	)
	for name, database := range meta.DatabaseStores {
		r.DatabaseStores[name] = restoreKTFDatabase(database)
		r.DatabaseStores[name].widthInferred = saved.inferredWidths[name]
	}
	r.databases = make(map[uint32]*Database, len(meta.Databases))
	for instance, name := range meta.Databases {
		r.databases[instance] = r.DatabaseStores[name]
	}
	r.defaultRuntime = meta.DefaultRuntime
	r.DefaultDisplay = meta.DefaultDisplay
	r.MainJlet = meta.MainJlet
	r.eventQueue = meta.EventQueue
	r.eventQueueEvents = append([]ktfJavaEvent(nil), meta.EventQueueEvents...)
	r.eventHooks = guest.CloneMap(meta.EventHooks)
	if r.eventHooks == nil {
		r.eventHooks = make(map[uint32]uint32)
	}
	r.jletEventListeners = append([]uint32(nil), meta.JletEventListeners...)
	r.grabbedKeys = guest.CloneMap(meta.GrabbedKeys)
	if r.grabbedKeys == nil {
		r.grabbedKeys = make(map[int32]uint32)
	}
	r.sharedBuffers = guest.CloneMap(meta.SharedBuffers)
	if r.sharedBuffers == nil {
		r.sharedBuffers = make(map[string]uint32)
	}
	r.DisplayCards = guest.CloneMap(meta.DisplayCards)
	r.ThreadTargets = guest.CloneMap(meta.ThreadTargets)
	r.currentThread = meta.CurrentThread
	r.stringBuffers = guest.CloneMap(meta.StringBuffers)
	r.stringBufferCaps = guest.CloneMap(meta.StringBufferCapacities)
	if r.stringBufferCaps == nil {
		r.stringBufferCaps = make(map[uint32]uint32)
	}
	r.inputStreams = make(
		map[uint32]*ktfInputStream,
		len(meta.InputStreams),
	)
	for instance, stream := range meta.InputStreams {
		r.inputStreams[instance] = &ktfInputStream{
			data:     append([]byte(nil), stream.Data...),
			position: stream.Position,
			mark:     stream.Mark,
		}
	}
	r.inputTargets = guest.CloneMap(meta.InputTargets)
	r.outputStreams = guest.CloneSliceMap(meta.OutputStreams)
	r.outputTargets = guest.CloneMap(meta.OutputTargets)
	r.printStreamErrors = guest.CloneMap(meta.PrintStreamErrors)
	if r.printStreamErrors == nil {
		r.printStreamErrors = make(map[uint32]bool)
	}
	r.files = restoreKTFFiles(meta.Files)
	r.FileData = guest.CloneSliceMap(meta.FileData)
	r.fileStreamTargets = guest.CloneMap(meta.FileStreamTargets)
	r.wipi2IODevices = restoreWIPI2IODevices(meta.WIPI2IODevices)
	r.wipi2SMSMessages = guest.CloneSliceMap(meta.WIPI2SMSMessages)
	r.wipi2ResourceGroups = restoreWIPI2ResourceGroups(meta.WIPI2ResourceGroups)
	r.wipi2Resources = restoreWIPI2Resources(meta.WIPI2Resources)
	restoreWIPI2Handset(r, meta.WIPI2Handset)
	r.systemInputStream = meta.SystemInputStream
	r.systemPrintStream = meta.SystemPrintStream
	r.hostReservedFieldClass = meta.HostReservedFieldClass
	r.sharedInputMethodHandler = meta.SharedInputMethodHandler

	if err := restoreKTFImagesAndGraphics(r, meta, saved.imagePixels); err != nil {
		return err
	}
	r.animateImages = restoreKTFAnimateImages(meta.AnimateImages)
	r.defaultFont = meta.DefaultFont
	r.ScreenGraphics = meta.ScreenGraphics
	r.wipicFramebuffers = restoreKTFWIPICFramebuffers(meta.WIPICFramebuffers)
	r.WipicScreenFramebuffer = meta.WIPICScreenFramebuffer
	r.WipicScreenPending = saved.WipicScreenPending
	r.wipicImages = make(
		map[uint32]*ktfWIPICImage,
		len(meta.WIPICImages),
	)
	for object, value := range meta.WIPICImages {
		r.wipicImages[object] = &ktfWIPICImage{
			object: value.Object, body: value.Body,
			framebuffer: value.Framebuffer, ownedSource: value.Source,
			frameIndex: value.FrameIndex,
			// Transparency is derived from the restored asset and pixels
			// rather than serialized, so an older save without the field still
			// keys its sprites correctly after loading.
			alpha: r.wipicRestoredImageAlpha(
				r.wipicAssetServices[object],
				value.FrameIndex,
				value.Framebuffer,
			),
		}
	}
	r.wipicResources = guest.CloneSliceMap(meta.WIPICResources)
	r.wipicResourceIDs = guest.CloneMap(meta.WIPICResourceIDs)
	r.wipicMemory = make(
		map[uint32]ktfWIPICMemory,
		len(meta.WIPICMemory),
	)
	for handle, value := range meta.WIPICMemory {
		r.wipicMemory[handle] = ktfWIPICMemory{
			base: value.Base, data: value.Data, size: value.Size,
		}
	}
	for _, image := range meta.WIPICImages {
		if image.Source != 0 {
			allocation := r.wipicMemory[image.Source]
			allocation.imageRefs++
			r.wipicMemory[image.Source] = allocation
		}
	}
	r.wipicTimers = make(
		map[uint32]*ktfWIPICTimer,
		len(meta.WIPICTimers),
	)
	for handle, timer := range meta.WIPICTimers {
		r.wipicTimers[handle] = &ktfWIPICTimer{
			callback: timer.Callback, parameter: timer.Parameter,
			deadline: timer.Deadline, active: timer.Active,
		}
	}
	r.wipicSystemProperties = guest.CloneMap(meta.WIPICSystemProperties)
	r.wipicFiles = restoreKTFFiles(meta.WIPICFiles)
	r.nextWIPICFile = meta.NextWIPICFile
	r.wipicDatabases = guest.CloneMap(meta.WIPICDatabases)
	if r.wipicDatabases == nil {
		r.wipicDatabases = make(map[uint32]string)
	}
	r.nextWIPICDatabase = max(uint32(1), meta.NextWIPICDatabase)
	r.dirtyCards = guest.CloneMap(meta.DirtyCards)
	r.paintInitializedCards = guest.CloneMap(meta.PaintInitializedCards)
	r.PresentCount = meta.PresentCount
	r.TickMS = meta.TickMS
	// The guest clock's busy-wait credit and its never-backwards floor describe
	// the timeline being replaced. Kept, the floor held the clock at the later
	// time until the restored one caught up with it.
	r.clockReadBaseTick = meta.TickMS
	r.clockReadInstrs = r.TotalInstructions
	r.clockReadOffset = 0
	r.clockReadFloor = 0

	r.NativeParameterBase = meta.NativeParameterBase
	r.DeferThreads = meta.DeferThreads
	r.yieldRequested = meta.YieldRequested
	r.Tasks = make([]*Task, len(meta.Tasks))
	for index, task := range meta.Tasks {
		r.Tasks[index] = &Task{
			Context:         append([]byte(nil), task.Context...),
			exceptionFrame:  task.ExceptionFrame,
			LastJavaMethod:  task.LastJavaMethod,
			Done:            task.Done,
			presentOnReturn: task.PresentOnReturn,
			bestEffortPaint: task.BestEffortPaint,
			WipicTimer:      task.WIPICTimer,
			paintCard:       task.PaintCard,
			KeyCard:         task.KeyCard,
			layoutOnReturn:  task.LayoutOnReturn,
			childStartGrace: task.ChildStartGrace,
		}
		if len(saved.taskWakeAtMS) != 0 {
			r.Tasks[index].WakeAtMS = saved.taskWakeAtMS[index]
		}
		if index < len(saved.taskThreads) {
			r.Tasks[index].javaThread = saved.taskThreads[index]
		}
		if index < len(saved.taskJoinThreads) {
			r.Tasks[index].joinThread = saved.taskJoinThreads[index]
		}
		if index < len(saved.taskMonitorWait) {
			r.Tasks[index].monitorWait = saved.taskMonitorWait[index]
		}
	}
	for index, task := range meta.Tasks {
		if task.StartBlocker >= 0 {
			r.Tasks[index].startBlocker = r.Tasks[task.StartBlocker]
		}
	}
	for index, after := range saved.taskSerialAfter {
		if after >= 0 && index < len(r.Tasks) {
			r.Tasks[index].serialAfter = r.Tasks[after]
		}
	}
	r.restoreJavaTimerState(saved.javaTimers)
	r.PendingJavaCalls = make(
		[]ktfPendingJavaCall,
		len(meta.PendingJavaCalls),
	)
	for index, call := range meta.PendingJavaCalls {
		r.PendingJavaCalls[index] = ktfPendingJavaCall{
			instance: call.Instance, name: call.Name,
			descriptor: call.Descriptor,
			args:       append([]uint32(nil), call.Args...),
		}
		if index < len(saved.pendingTimers) && saved.pendingTimers[index] != nil {
			timer := *saved.pendingTimers[index]
			r.PendingJavaCalls[index].timer = &timer
			if saved.javaTimers == nil {
				// Legacy states carry pending schedules, but no status map.
				r.javaTimerTaskStates[call.Instance] = ktfJavaTimerScheduled
			}
		}
	}
	r.taskCursor = int(meta.TaskCursor)
	r.activeTask = nil
	if meta.ActiveTask >= 0 {
		r.activeTask = r.Tasks[meta.ActiveTask]
	}
	r.ActiveInstructions = meta.ActiveInstructions
	r.executionDepth = int(meta.ExecutionDepth)
	r.PaintTasks = make(map[uint32]*Task, len(meta.PaintTasks))
	for _, value := range meta.PaintTasks {
		r.PaintTasks[value.Key] = r.Tasks[value.Task]
	}
	r.deferredPaintCards = make(
		map[*Task][]uint32,
		len(meta.DeferredPaintCards),
	)
	for _, value := range meta.DeferredPaintCards {
		r.deferredPaintCards[r.Tasks[value.Task]] =
			append([]uint32(nil), value.Cards...)
	}
	r.deferredShownCards = make(
		map[*Task]map[uint32]bool,
		len(meta.DeferredShownCards),
	)
	for _, value := range meta.DeferredShownCards {
		cards := make(map[uint32]bool, len(value.Cards))
		for _, card := range value.Cards {
			cards[card] = true
		}
		r.deferredShownCards[r.Tasks[value.Task]] = cards
	}
	*started = meta.Started
	return nil
}

// PruneEmbeddedJavaHeaps removes the placeholder heap metadata written for a
// parent adapter's mapped sections. The regions remain registered for GC scans.
func (r *Runtime) PruneEmbeddedJavaHeaps(real []uint32) error {
	keep := make(map[uint32]bool, len(real))
	for _, base := range real {
		if r.incrementalHeaps[base] == nil || keep[base] {
			return fmt.Errorf("invalid embedded Java heap base 0x%08x", base)
		}
		keep[base] = true
	}
	for base := range r.incrementalHeaps {
		if !keep[base] {
			delete(r.incrementalHeaps, base)
		}
	}
	return nil
}

func restoreKTFLWC(value ktfLWCSnapshot) *ktfLWCComponent {
	result := &ktfLWCComponent{
		x: value.X, y: value.Y, width: value.Width, height: value.Height,
		preferredWidth:  value.PreferredWidth,
		preferredHeight: value.PreferredHeight,
		background:      value.Background, foreground: value.Foreground,
		Parent: value.Parent, card: value.Card, title: value.Title,
		command: value.Command, work: value.Work, focus: value.Focus,
		text: value.Text, gap: value.Gap, shown: value.Shown,
		valid: value.Valid, focused: value.Focused,
		backgroundSet: value.BackgroundSet,
		vertical:      value.Vertical, packed: value.Packed,
		annunciator: value.Annunciator, transparent: value.Transparent,
		progressValue: value.ProgressValue,
		progressMax:   value.ProgressMax, progressStep: value.ProgressStep,
		progressTop: value.ProgressTop, progressBottom: value.ProgressBottom,
		dialogType: value.DialogType, dialogTimeout: value.DialogTimeout,
		dialogAction: value.DialogAction,
		dialogOK:     value.DialogOK, dialogCancel: value.DialogCancel,
		progressInput: value.ProgressInput,
		font:          value.Font, image: value.Image,
		imageActive: value.ImageActive, group: value.Group,
		date: value.Date, grabListener: value.GrabListener,
		timeZone:   value.TimeZone,
		itemImages: append([]uint32(nil), value.ItemImages...),
		grabObject: value.GrabObject,
		mode:       value.Mode, layout: value.Layout, minimum: value.Minimum,
		viewAmount: value.ViewAmount, changeAmount: value.ChangeAmount,
		delay: value.Delay, activeIndex: value.ActiveIndex,
		framed: value.Framed, commandGrabs: value.CommandGrabs,
		selected: value.Selected, numberVisible: value.NumberVisible,
	}
	if len(value.SelectedItems) != 0 {
		result.selectedItems = make(map[int32]bool, len(value.SelectedItems))
		for _, index := range value.SelectedItems {
			result.selectedItems[index] = true
		}
	}
	if len(value.GrabbedKeys) != 0 {
		result.grabbedKeys = make(map[int32]bool, len(value.GrabbedKeys))
		for _, key := range value.GrabbedKeys {
			result.grabbedKeys[key] = true
		}
	}
	return result
}

func restoreKTFDatabase(value ktfDatabaseSnapshot) *Database {
	return &Database{
		Name:       value.Name,
		RecordSize: value.RecordSize,
		Records:    guest.CloneByteSlices(value.Records),
	}
}

func restoreKTFFiles(values map[uint32]ktfFileSnapshot) map[uint32]*ktfFile {
	result := make(map[uint32]*ktfFile, len(values))
	for handle, file := range values {
		namespace := shared.Namespace(file.Namespace)
		if !namespace.Valid() {
			namespace = shared.NamespacePrivate
		}
		result[handle] = &ktfFile{
			namespace: namespace,
			name:      file.Name, position: file.Position,
			mode: file.Mode, closed: file.Closed,
		}
	}
	return result
}

func restoreKTFWIPICFramebuffers(
	values map[uint32]ktfWIPICFramebufferSnapshot,
) map[uint32]*ktfWIPICFramebuffer {
	result := make(map[uint32]*ktfWIPICFramebuffer, len(values))
	for handle, value := range values {
		result[handle] = &ktfWIPICFramebuffer{
			object: value.Object, body: value.Body,
			pixelObject: value.PixelObject, pixelHeader: value.PixelHeader,
			pixels: value.Pixels, width: int(value.Width),
			height: int(value.Height), stride: int(value.Stride),
			bits: int(value.Bits), screen: value.Screen,
		}
	}
	return result
}

func restoreKTFImagesAndGraphics(
	r *Runtime,
	meta ktfMetadataSnapshot,
	pixels map[uint32]*image.RGBA,
) error {
	r.blitCaches = nil
	r.javaImageBytesSinceGC = 0
	r.images = make(map[uint32]image.Image, len(meta.Images))
	for _, object := range meta.Images {
		if carried := pixels[object]; carried != nil {
			r.images[object] = carried
			continue
		}
		surface := meta.ImageServices[object]
		descriptor, err := r.Services.Graphics.Descriptor(r.ServiceOwner, surface)
		if err != nil {
			return fmt.Errorf("restore KTF image 0x%08x: %w", object, err)
		}
		pixels, err := r.Services.Graphics.RGBA(r.ServiceOwner, surface)
		if err != nil {
			return fmt.Errorf("restore KTF image 0x%08x pixels: %w", object, err)
		}
		restored := image.NewRGBA(image.Rect(
			0,
			0,
			int(descriptor.Width),
			int(descriptor.Height),
		))
		copy(restored.Pix, pixels)
		r.images[object] = restored
	}
	r.Graphics = make(map[uint32]*ktfGraphics, len(meta.Graphics))
	for instance, value := range meta.Graphics {
		var target image.Image = r.frame
		if !value.Screen {
			target = r.images[value.Target]
		}
		drawTarget, ok := target.(interface {
			image.Image
			Set(int, int, color.Color)
		})
		if !ok {
			return fmt.Errorf(
				"restore KTF graphics 0x%08x: target is not drawable",
				instance,
			)
		}
		graphicsImage := value.Target
		if value.Screen {
			graphicsImage = 0
		}
		r.Graphics[instance] = &ktfGraphics{
			Target: drawTarget,
			image:  graphicsImage,
			clip: image.Rect(
				int(value.Clip[0]),
				int(value.Clip[1]),
				int(value.Clip[2]),
				int(value.Clip[3]),
			),
			color: color.RGBA{
				R: value.Color[0], G: value.Color[1],
				B: value.Color[2], A: value.Color[3],
			},
			origin: image.Pt(
				int(value.Origin[0]),
				int(value.Origin[1]),
			),
			translate: image.Pt(
				int(value.Translate[0]),
				int(value.Translate[1]),
			),
		}
	}
	if r.menuForegroundCompat != nil {
		// The compatibility cache is derived from live image objects and draw
		// calls. Rebuild it after restoring those objects instead of retaining
		// coordinates from the state that was active before this load.
		r.menuForegroundCompat.overlayImage = 0
		r.menuForegroundCompat.pending = nil
	}
	return nil
}

// relinkHostJavaMethodStubs fills the empty body slot of every host-provided
// method whose other slot already holds a host stub. A state saved before
// issue #172 carries host methods with the stub in one slot only, and the
// title's cached call sites keep reading the other; the guest heap comes back
// verbatim, so the save would fault with a null native target the moment such
// a site ran again.
func (r *Runtime) relinkHostJavaMethodStubs() error {
	patched := false
	seen := make(map[uint32]bool, len(r.JavaClasses))
	for _, classAddress := range r.JavaClasses {
		if classAddress == 0 || seen[classAddress] || !r.hostJavaClass[classAddress] {
			continue
		}
		seen[classAddress] = true
		class, err := r.InspectJavaClass(classAddress)
		if err != nil {
			continue
		}
		for _, method := range class.Methods {
			words, err := r.ReadWords(method.Address, 3)
			if err != nil {
				return err
			}
			body, nativeBody := words[0], words[2]
			var stub uint32
			var offset uint32
			switch {
			case body != 0 && nativeBody == 0:
				stub, offset = body, 8
			case nativeBody != 0 && body == 0:
				stub, offset = nativeBody, 0
			default:
				continue
			}
			if _, host := r.hostCalls[stub&^1]; !host {
				continue
			}
			if err := r.WriteU32(method.Address+offset, stub); err != nil {
				return err
			}
			patched = true
		}
	}
	if patched {
		r.javaClassGeneration++
	}
	return nil
}
