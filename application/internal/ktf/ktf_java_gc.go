package ktf

import (
	"encoding/binary"
	"reflect"
	"sort"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// KTF Java has no collector of its own: every object, array and String a host
// handler builds comes out of the guest heap and used to stay there for as long
// as the title ran. A title that formats a string in its draw loop allocates a
// few hundred blocks a frame, so the 32 MiB heap was gone in about two and a
// half minutes and the title died where a handset would simply have carried on.
//
// This is a conservative mark-sweep. It runs after allocation failure and on
// explicit Java System.gc/Runtime.gc requests. Explicit requests can occur in
// healthy titles, so every collection must preserve all reachable allocations.
//
// Conservative means a word that happens to hold a value inside a live block
// keeps that block, whether or not it is really a pointer. It also means an
// interior pointer counts - guest code walking an array holds a pointer past
// its start, and treating that as a reference is the difference between
// retaining a little garbage and freeing something still in use.
//
// The one thing that is not a root is a host table keyed by a guest object:
// those record something *about* an object the guest reaches by its own route,
// so their keys are weak and their values live only for as long as their key
// does. See weakTables - treating those keys as roots kept every Java object a
// title ever made alive, which is what this collector was written to stop.

// ktfHeapBlock is one allocation, as a half-open address range.
type ktfHeapBlock struct {
	start uint32
	end   uint32
}

// ktfHeapLookup indexes one sorted collection snapshot. The envelope rejects
// obvious non-pointers before paying for a binary search for every scanned word.
// Containment still uses the original half-open block test, including interior
// pointers and gaps. It changes neither roots nor when collection runs.
type ktfHeapLookup struct {
	blocks []ktfHeapBlock
	lower  uint32
	upper  uint32
}

func newKTFHeapLookup(blocks []ktfHeapBlock) ktfHeapLookup {
	lookup := ktfHeapLookup{blocks: blocks}
	if len(blocks) != 0 {
		lookup.lower = blocks[0].start
		for _, block := range blocks {
			lookup.upper = max(lookup.upper, block.end)
		}
	}
	return lookup
}

func (lookup ktfHeapLookup) find(address uint32) int {
	if address < lookup.lower || address >= lookup.upper {
		return -1
	}
	index := sort.Search(len(lookup.blocks), func(index int) bool {
		return lookup.blocks[index].start > address
	}) - 1
	if index < 0 || address >= lookup.blocks[index].end {
		return -1
	}
	return index
}

// ktfGCScanLimit bounds one region read, so scanning does not build a copy of
// a whole 13 MiB region in one allocation.
const ktfGCScanLimit = 1 << 20

// ktfGCGrowthBeforeRetry is how many allocations must accumulate after one
// collection before another is worth its cost. A string-building title
// allocates a few hundred blocks a frame, so this is several seconds of guest
// time rather than a stall on every allocation.
const ktfGCGrowthBeforeRetry = 65536

// pinJavaConstruction keeps an allocation alive until its constructor can
// publish it to the guest. Constructors can allocate and collect recursively.
func (r *Runtime) pinJavaConstruction(address uint32) func() {
	count := len(r.javaConstructionRoots)
	r.javaConstructionRoots = append(r.javaConstructionRoots, address)
	return func() {
		// Inside a hold the outermost hold releases everything at once.
		if r.javaConstructionHolds == 0 {
			r.javaConstructionRoots = r.javaConstructionRoots[:count]
		}
	}
}

// holdJavaConstruction keeps every block allocated from now until the returned
// function runs. It is for a builder that makes several blocks and links them
// only at the end - a class with its name, tables and records, a method record
// with its name - where a collection started by the second allocation would
// otherwise free the first. Holds nest; the outermost one releases. A held
// stretch must not run guest code: nothing the guest allocates meanwhile could
// be reclaimed.
func (r *Runtime) holdJavaConstruction() func() {
	count := len(r.javaConstructionRoots)
	r.javaConstructionHolds++
	return func() {
		r.javaConstructionHolds--
		if r.javaConstructionHolds == 0 {
			r.javaConstructionRoots = r.javaConstructionRoots[:count]
		}
	}
}

// holdJavaHostCall is the hold every host handler runs under. A handler builds
// its result in host code - a Calendar and then its TimeZone, an array and then
// its element class - and the guest sees none of it until the handler returns,
// so no stack, register or field refers to the first block while the next
// allocation collects. Unlike holdJavaConstruction it releases only what its
// own handler allocated: a handler may call back into the guest, and each host
// call made from there holds and releases its own blocks, so guest allocation
// under a long-running handler stays collectable.
func (r *Runtime) holdJavaHostCall() func() {
	count := len(r.javaConstructionRoots)
	r.javaConstructionHolds++
	return func() {
		r.javaConstructionHolds--
		r.javaConstructionRoots = r.javaConstructionRoots[:count]
	}
}

// heldJavaAllocation records a new block for the current hold, if any.
func (r *Runtime) heldJavaAllocation(address uint32) {
	if address != 0 && r.javaConstructionHolds > 0 {
		r.javaConstructionRoots = append(r.javaConstructionRoots, address)
	}
}

// ktfGCBytesBeforeRetry is the other way a second collection earns its cost:
// by how many bytes have been asked for since the last one, the failed request
// included. Block count alone misses a title that drops and rebuilds a few
// large arrays - it refills the heap in a handful of allocations, and refusing
// to collect then ended it with reclaimable memory still in place (issue #659).
const ktfGCBytesBeforeRetry = 256 << 10

// allocateJavaHeapBytes allocates from the guest heap, collecting once and
// retrying if the heap is full.
func (r *Runtime) allocateJavaHeapBytes(size uint32, clear bool) (uint32, error) {
	r.javaHeapRequestedSinceGC += uint64(size)
	address, err := r.Heap.Allocate(size, clear)
	if err != nil {
		return 0, err
	}
	if address != 0 {
		r.heldJavaAllocation(address)
		return address, nil
	}
	// A collection costs a scan of every mapped region and every live block, so
	// a title whose live set genuinely fills the heap must not pay for one on
	// every allocation from here on. Wait until it has allocated its way
	// meaningfully past the last collection, in blocks or in bytes, before
	// trying again.
	live := len(r.Heap.Root().Allocations)
	if r.javaHeapCollected != 0 &&
		live < r.javaHeapCollected+ktfGCGrowthBeforeRetry &&
		r.javaHeapRequestedSinceGC < ktfGCBytesBeforeRetry {
		return 0, nil
	}
	freed := r.collectJavaHeap()
	r.javaHeapCollected = len(r.Heap.Root().Allocations)
	if freed == 0 {
		return 0, nil
	}
	address, err = r.Heap.Allocate(size, clear)
	r.heldJavaAllocation(address)
	return address, err
}

// requestJavaHeapCollection handles the advisory System.gc and Runtime.gc
// methods. A guest may request collection in every animation pass, but a full
// conservative collection scans the client image, stacks, low RAM, every live
// heap block, and every host-side root. Repeating that work before the heap has
// materially grown cannot discover enough new garbage to justify the cost.
// Allocation failure remains authoritative and independently attempts a
// collection in allocateJavaHeapBytes.
func (r *Runtime) requestJavaHeapCollection() {
	live := len(r.Heap.Root().Allocations)
	if r.javaHeapExplicitReady &&
		live < r.javaHeapExplicitCollected+ktfGCGrowthBeforeRetry {
		return
	}
	r.collectJavaHeap()
	r.javaHeapExplicitCollected = len(r.Heap.Root().Allocations)
	r.javaHeapExplicitReady = true
}

// AllocateJavaHeapBytes exports allocateJavaHeapBytes unchanged, for a caller
// that shares this runtime's heap but builds its own objects outside this
// package (Raptor's NewRaptorJavaObject, whose two allocations - the object
// header and its field block - are stage 2 of issue #200's heap-lifetime fix:
// stage 1 made this collector aware of Raptor's roots and mirror maps, and
// this is what actually gives a title's own allocation a chance to reclaim
// before failing, rather than only ever benefiting from a collection some
// unrelated KTF-mirror allocation happened to trigger first).
func (r *Runtime) AllocateJavaHeapBytes(size uint32, clear bool) (uint32, error) {
	return r.allocateJavaHeapBytes(size, clear)
}

// collectJavaHeap frees every heap block no root can reach, and answers how
// many it freed.
func (r *Runtime) collectJavaHeap() int {
	r.javaImageBytesSinceGC = 0
	r.javaHeapRequestedSinceGC = 0
	root := r.Heap.Root()
	if len(root.Allocations) == 0 {
		return 0
	}
	blocks := make([]ktfHeapBlock, 0, len(root.Allocations))
	for address, size := range root.Allocations {
		blocks = append(blocks, ktfHeapBlock{start: address, end: address + size})
	}
	sort.Slice(blocks, func(i, j int) bool {
		return blocks[i].start < blocks[j].start
	})
	lookup := newKTFHeapLookup(blocks)

	marked := make([]bool, len(blocks))
	pending := make([]int, 0, 1024)
	mark := func(address uint32) {
		index := lookup.find(address)
		if index < 0 || marked[index] {
			return
		}
		marked[index] = true
		pending = append(pending, index)
	}

	weak := r.weakTables()
	skip := make(map[uintptr]bool, len(weak))
	for _, table := range weak {
		skip[table.Pointer()] = true
	}
	r.markHostRoots(mark, skip)
	r.markRegionRoots(mark, lookup.lower, lookup.upper)
	r.markSoundingClips(mark)

	// Transitive closure: a marked block's own words are references too.
	scratch := make([]byte, 0, 4096)
	drainPending := func() {
		for len(pending) != 0 {
			index := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			block := blocks[index]
			size := block.end - block.start
			if size > uint32(cap(scratch)) {
				scratch = make([]byte, size)
			}
			buffer := scratch[:size]
			if err := r.CPU.ReadMemory(block.start, buffer); err != nil {
				// A block we cannot read is a block we cannot prove dead.
				continue
			}
			scanWordsInHeapEnvelope(buffer, mark, lookup.lower, lookup.upper)
		}
	}
	drainPending()

	// A weak table's key is not a root, so its entries are settled only once
	// the strong closure is complete: an entry whose key survived it holds
	// values that are live, and an entry whose key did not is itself garbage.
	// Marking a value can revive another table's key, so this repeats until a
	// pass adds nothing.
	dead := func(address uint32) bool {
		index := lookup.find(address)
		// An address that is no heap block of ours is not something this
		// collection can prove dead.
		return index >= 0 && !marked[index]
	}
	seen := make(map[uintptr]bool)
	seenWeak := make(map[weakEntry]bool)
	for {
		progress := false
		// A Thread started on a Runnable runs as a task on the Runnable. While
		// the Runnable is alive its Thread is too, whether or not the title
		// kept a reference: Thread.currentThread() is found through this
		// entry.
		for thread, target := range r.ThreadTargets {
			if target == 0 || dead(target) || !dead(thread) {
				continue
			}
			mark(thread)
			progress = true
		}
		drainPending()
		for _, table := range weak {
			iterator := table.MapRange()
			for iterator.Next() {
				key := uint32(iterator.Key().Uint())
				if dead(key) {
					continue
				}
				entry := weakEntry{table: table.Pointer(), key: key}
				if seenWeak[entry] {
					continue
				}
				seenWeak[entry] = true
				markValue(iterator.Value(), mark, seen, 1, skip)
				progress = true
			}
		}
		if !progress {
			break
		}
		drainPending()
	}

	// The entries left over describe objects nothing can reach. Dropping them
	// is what lets the block go, and it keeps the host-side table from growing
	// for as long as the title runs.
	r.releaseUnreachableJavaImageServices(dead)
	r.releaseUnreachableJavaHandles(dead)
	pruned := 0
	for _, table := range weak {
		for _, key := range table.MapKeys() {
			if !dead(uint32(key.Uint())) {
				continue
			}
			table.SetMapIndex(key, reflect.Value{})
			pruned++
		}
	}

	deadBlocks := make([]uint32, 0, len(blocks))
	for index, block := range blocks {
		if !marked[index] {
			deadBlocks = append(deadBlocks, block.start)
		}
	}
	freed := root.ReleaseAll(deadBlocks)
	r.tracef("java_heap_collect:blocks=%d:freed=%d:pruned=%d", len(blocks), freed, pruned)
	return freed
}

// AddGCRootRegion names an additional guest memory range markRegionRoots
// scans for live heap pointers, alongside the client image, the stack, and
// low work RAM.
//
// A shared Java host (the Raptor bridge builds one with a one-byte dummy
// Client, since the real image belongs to the Raptor runtime that owns the
// address space) has no client image of its own for markRegionRoots to
// cover, so any reference the collector can only reach through Raptor's own
// statics - its .data and .bss sections - was invisible to the root walk.
// The collector could then reclaim a heap block a live Raptor object field
// still named, and reading it back later found whatever unrelated data had
// since been written there instead (당신은골프왕 crashes dereferencing a
// vtable pointer that reads as unrelated heap bytes for exactly this reason).
func (r *Runtime) AddGCRootRegion(base, size uint32) {
	if size == 0 {
		return
	}
	r.incrementalMemory = append(
		r.incrementalMemory,
		ktfIncrementalMemoryRegion{base: base, size: size},
	)
}

// AddGCRootWalker registers a callback markHostRoots invokes on every
// collection, after its own built-in roots. It exists for a runtime that
// shares this Java heap (Raptor) but keeps its live state - a class table, an
// active card, a Java thread's saved registers - in a struct this package
// cannot name without importing it back. Leaving Raptor's state out of the
// walk entirely is what issue #145's history warns against: a block only a
// class's own vtable slot or a suspended thread's register named would look
// unreferenced and be freed while a live object still pointed to it.
func (r *Runtime) AddGCRootWalker(walker func(mark func(uint32))) {
	if walker == nil {
		return
	}
	r.gcExtraRootWalkers = append(r.gcExtraRootWalkers, walker)
}

// AddGCWeakTable registers an additional guest-address-keyed map with the
// same treatment as weakTables' own candidates: not a root, settled by the
// ephemeron pass once the strong closure is complete. It exists for the same
// reason as AddGCRootWalker - Raptor's lgtToKTF/ktfToLGT mirror maps record
// what a KTF-mirrored object *is*, not a reference the guest can reach on its
// own, and registering their keys as ordinary roots would keep every mirror a
// title ever built alive for the run, the exact mistake weakTables exists to
// avoid.
func (r *Runtime) AddGCWeakTable(table any) {
	if table == nil {
		return
	}
	r.gcExtraWeakTables = append(r.gcExtraWeakTables, table)
}

// ScanWords marks every 4-byte little-endian word of buffer as a possible
// reference. Exported so an AddGCRootWalker callback can hand it a saved
// thread context - a []byte the reflective walk in markValue skips outright -
// the same way markHostRoots already does for this runtime's own Task.Context.
func ScanWords(buffer []byte, mark func(uint32)) {
	scanWords(buffer, mark)
}

// markRegionRoots scans every mapped region that is not the heap itself. The
// client image holds the title's statics, the stack holds every live frame,
// and low work RAM is where KTF titles keep their own structures.
func (r *Runtime) markRegionRoots(mark func(uint32), lower, upper uint32) {
	regions := []ktfIncrementalMemoryRegion{
		{base: ImageBase, size: r.ImageSz},
		{base: guest.DefaultStackBase, size: guest.DefaultStackSize},
		{base: LowWorkRAMBase, size: LowWorkRAMSize},
	}
	regions = append(regions, r.incrementalMemory...)
	buffer := make([]byte, ktfGCScanLimit)
	for _, region := range regions {
		if region.size == 0 {
			continue
		}
		for offset := uint32(0); offset < region.size; {
			count := min(uint32(len(buffer)), region.size-offset)
			window := buffer[:count]
			if err := r.CPU.ReadMemory(region.base+offset, window); err != nil {
				break
			}
			scanWordsInHeapEnvelope(window, mark, lower, upper)
			offset += count
		}
	}
}

// markHostRoots walks the runtime itself. Dozens of host-side maps are keyed by
// a guest object's address - the images, the clips, the graphics contexts, the
// timer tasks - and every one of them is a reference the guest can still reach.
// Walking by reflection rather than by hand is deliberate: a map added later is
// a root the moment it exists, where a hand-written list would quietly stop
// being complete. The weak tables are the exception and are named by hand, so
// skip carries them and the ephemeron pass settles them instead.
func (r *Runtime) markHostRoots(mark func(uint32), skip map[uintptr]bool) {
	// A task's registers live in the backend's own context until they are
	// marshalled, and a suspended task's receiver may be held in nothing else.
	for _, task := range r.Tasks {
		if task == nil {
			continue
		}
		_ = r.materializeTaskContext(task)
		// A suspended task's whole register file lives in these bytes, and a
		// receiver it is about to return to may be held in nothing else. The
		// reflective walk skips byte slices, so this one is scanned by hand.
		scanWords(task.Context, mark)
	}
	for index := uint32(0); index <= 15; index++ {
		if value, err := r.CPU.ReadRegister(index); err == nil {
			mark(value)
		}
	}
	seen := make(map[uintptr]bool)
	markValue(reflect.ValueOf(r), mark, seen, 0, skip)
	// The annunciator is the handset's status bar, not a component the title
	// owns: whether it is shown decides the card's height for as long as the
	// title runs, whether or not the title kept the object it set that on.
	// lwcComponents is otherwise a weak table.
	for instance, state := range r.lwcComponents {
		if state != nil && state.annunciator {
			mark(instance)
		}
	}
	for _, walker := range r.gcExtraRootWalkers {
		walker(mark)
	}
}

// markValue is the reflective walk. It reads only, so unexported fields are
// fine; it never calls Interface() or Set.
func markValue(
	value reflect.Value,
	mark func(uint32),
	seen map[uintptr]bool,
	depth int,
	skip map[uintptr]bool,
) {
	if depth > 8 || !value.IsValid() {
		return
	}
	switch value.Kind() {
	case reflect.Uint32:
		mark(uint32(value.Uint()))
	case reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			return
		}
		if value.Kind() == reflect.Pointer {
			address := value.Pointer()
			if seen[address] {
				return
			}
			seen[address] = true
		}
		markValue(value.Elem(), mark, seen, depth+1, skip)
	case reflect.Struct:
		// The heap's own allocation table lists every block by address, so
		// walking it would mark the entire heap and collect nothing.
		// The SMS inbox contains only host-owned bytes, which can arrive
		// concurrently while the guest collects.
		if value.Type() == reflect.TypeOf(guest.Heap{}) || value.Type() == reflect.TypeOf(smsInbox{}) {
			return
		}
		for index := 0; index < value.NumField(); index++ {
			markValue(value.Field(index), mark, seen, depth+1, skip)
		}
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice && value.IsNil() {
			return
		}
		switch value.Type().Elem().Kind() {
		case reflect.Uint32, reflect.Pointer, reflect.Interface, reflect.Struct,
			reflect.Array, reflect.Slice, reflect.Map:
			// Only these kinds can reach the Uint32 case above. In
			// particular, Media retains decoded audio as []int16 and the
			// synthesizer uses floating-point buffers. Walking every PCM
			// sample only to discard it in this switch made a Java GC
			// request cost proportional to already decoded music.
		default:
			return
		}
		for index := 0; index < value.Len(); index++ {
			markValue(value.Index(index), mark, seen, depth+1, skip)
		}
	case reflect.Map:
		if value.IsNil() {
			return
		}
		if skip[value.Pointer()] {
			// A weak table. Its keys are not roots and its values are live
			// only for as long as their key is, so the ephemeron pass in
			// collectJavaHeap settles it once the strong closure is done.
			return
		}
		iterator := value.MapRange()
		for iterator.Next() {
			markValue(iterator.Key(), mark, seen, depth+1, skip)
			markValue(iterator.Value(), mark, seen, depth+1, skip)
		}
	}
}

// scanWordsInHeapEnvelope avoids an indirect mark call for words that the
// collector's immutable allocation snapshot already proves are not pointers.
// Preserve scanWords for exported/custom root walkers, whose callbacks may have
// effects even for non-pointers. Collection order and interior pointers are
// unchanged; the collection's mark closure rejects the same half-open envelope.
func scanWordsInHeapEnvelope(buffer []byte, mark func(uint32), lower, upper uint32) {
	for offset := 0; offset+4 <= len(buffer); offset += 4 {
		address := binary.LittleEndian.Uint32(buffer[offset:])
		if address >= lower && address < upper {
			mark(address)
		}
	}
}

func scanWords(buffer []byte, mark func(uint32)) {
	for offset := 0; offset+4 <= len(buffer); offset += 4 {
		mark(binary.LittleEndian.Uint32(buffer[offset:]))
	}
}

// CollectJavaHeapForTest runs a collection on demand without depending on heap
// exhaustion or an explicit Java GC request, so tests can verify reachability.
func (r *Runtime) CollectJavaHeapForTest() int { return r.collectJavaHeap() }

// weakEntry names one entry of one weak table, so the ephemeron pass can tell
// an entry it has already followed from one a later round revived.
type weakEntry struct {
	table uintptr
	key   uint32
}

// weakTables are the host-side tables keyed by a guest object's address that
// hold state *about* an object rather than a reference *to* it: the text behind
// a String, the pixels behind a Graphics, the elements of a Vector. The guest
// reaches these objects through its own fields and stack; the table is only how
// the host finds what it recorded. Treating a key here as a root is what kept
// every Java object a title ever made alive - 트랜스포머 calls
// Image.getGraphics() a few hundred times a frame, and two million dead
// Graphics filled the heap while the collector was unable to touch one of them.
//
// A weak table is keyed by a Java object. If a value owns a runtime service,
// its dead entries must release that service before the table is pruned.
func (r *Runtime) weakTables() []reflect.Value {
	candidates := []any{
		r.JavaStrings,
		r.stringBuffers,
		r.stringBufferCaps,
		r.stringBuffersConsumed,
		r.printStreamErrors,
		r.integerValues,
		r.longValues,
		r.dates,
		r.timeZones,
		r.calendarZones,
		r.randomSeeds,
		// Completed TimerTask status belongs to the guest object, not a root
		// retaining every callback ever scheduled. Live tasks remain strong roots.
		r.javaTimerTaskStates,
		r.throwableMessages,
		r.wipi2IODevices,
		r.wipi2SMSMessages,
		r.wipi2ResourceGroups,
		r.wipi2AddressObjects,
		r.wipi2GPSConfigs,
		r.wipi2GPSLocations,
		r.wipi2StationLocations,
		r.lwcTextInput,
		r.inputConstraints,
		r.inputListeners,
		r.inputModes,
		r.inputSymbolBounds,
		r.Vectors,
		r.vectorCapacities,
		r.vectorCapacityIncrements,
		r.hashtables,
		r.enumerations,
		r.Graphics,
		r.GraphicsServices,
		r.images,
		r.imageServices,
		r.imageSurfaceUse,
		r.javaAssetServices,
		r.blitCaches,
		r.animateImages,
		// A stream's buffered bytes and the stream it wraps describe that
		// stream object. None of these owns a runtime service: a socket or a
		// file keeps its handle in its own strong table. Left as roots they
		// kept every stream a title ever opened, and each card it ever painted
		// with everything that card reached (issue #661).
		r.inputStreams,
		r.inputTargets,
		r.outputStreams,
		r.outputTargets,
		r.fileStreamTargets,
		r.paintInitializedCards,
		// These own a runtime service or name a file or database. An entry
		// for an object nothing can reach is unusable, and
		// releaseUnreachableJavaHandles closes its service before the entry
		// goes. A clip that is sounding and a thread whose Runnable is alive
		// are kept by the collector's own marks.
		r.socketServices,
		r.files,
		r.fileServices,
		r.clips,
		r.clipServices,
		r.databases,
		r.ThreadTargets,
		// What the toolkit knows about a component belongs to that
		// component. A container on screen is reached from the card stack,
		// its children through lwcChildren and their state through
		// lwcComponents, so everything shown stays; as roots these kept
		// every component a title ever built, and each listener, image and
		// string its state named (issue #661).
		r.lwcComponents,
		r.lwcChildren,
		r.lwcEventData,
		r.lwcMaxLengths,
		r.listeners,
	}
	candidates = append(candidates, r.gcExtraWeakTables...)
	tables := make([]reflect.Value, 0, len(candidates))
	for _, candidate := range candidates {
		value := reflect.ValueOf(candidate)
		if !value.IsValid() || value.IsNil() {
			continue
		}
		tables = append(tables, value)
	}
	return tables
}

// WeakTableEntriesForTest answers how many entries the weak host tables hold,
// so a test can watch a collection drop the dead ones.
func (r *Runtime) WeakTableEntriesForTest() int {
	total := 0
	for _, table := range r.weakTables() {
		total += table.Len()
	}
	return total
}
