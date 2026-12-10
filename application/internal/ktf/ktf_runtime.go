package ktf

import (
	"context"
	"errors"
	"fmt"
	"github.com/mirusu400/aram-core/internal/ime"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/loader/ktf"
	shared "github.com/mirusu400/aram-core/runtime"
)

const (
	ImageBase = uint32(0x00100000)
	HostBase  = uint32(0x01200000)
	HostSize  = uint32(0x00010000)
	// LowWorkRAM covers the low-address application RAM a KTF handset kept
	// above the host-call page and below the megabyte-aligned heap. ARAM's map
	// otherwise leaves that span unmapped, but titles address it absolutely:
	// 티어즈 오브 메탈 ships a /res/save.sav whose stored pointer (0x01d14250)
	// falls here, reads it back, and dereferences it directly, so an unmapped
	// span aborts the whole VM the moment the save loads. Backing it with plain
	// RAM lets those titles run.
	LowWorkRAMBase             = uint32(0x01300000)
	LowWorkRAMSize             = uint32(0x00d00000)
	ktfReturnSentinel          = HostBase
	ktfBootstrapInstructionMax = uint64(100_000_000)
	// ktfJavaNativeInstructionMax bounds one call into a Clet's own native
	// code, and one guest Java method invoked from a host call. Both share
	// the property that matters here: each runs to completion inside the
	// host call that made it - nothing about either is resumable - so the
	// bound has to cover the longest single piece of work a title does, not
	// a frame's worth. Two titles have proved the bootstrap bound too small
	// for that: 이노티아연대기2 spends 113.5 million instructions in the one
	// Clet.handleInput that loads a scenario from its own files (issue
	// #147), 투스워즈 spends 122.3 million in the one Java call that
	// preloads all 39 of its sound resources (issue #163), and KTF
	// 미니게임천국5 (AID 0104261C) spends more than 282 million in
	// startClet while unpacking its resources. Keep enough headroom above the
	// longest measured call without making an accidental infinite loop
	// effectively unbounded.
	ktfJavaNativeInstructionMax = uint64(384_000_000)
	// ktfRelocatableDescriptorWords covers the load descriptor a relocatable
	// client image begins with, through the slot naming its entry point.
	ktfRelocatableDescriptorWords = 10
	ktfTaskStackSize              = uint32(0x00010000)
	RunBudgetMin                  = uint64(10_000)
	MaxTasks                      = int(guest.DefaultStackSize / ktfTaskStackSize)
	ktfMaxPendingJavaCalls        = 4096
	ktfHostVirtualSlotBase        = uint16(256)
	ktfHostVirtualTableReserve    = uint32(512)

	// ktfHostReservedFieldOffset is where the *instance* fields a host model
	// declares (ktfHostJavaClassSpec.fields) start inside an object's fields
	// block. addHostJavaField never has a real guest offset to hand out for
	// such a field: the declaring class is entirely host-fabricated (issue
	// #168/#156's TextComponent has no guest-compiled descriptor at all),
	// and its concrete subclasses are real guest classes whose own fields
	// already fill their whole declared FieldSize starting at offset 0 -
	// there is no low offset that does not alias a real field on some
	// subclass. Placing the reserved fields far above any FieldSize seen in
	// the corpus (the largest measured, a framework Canvas subclass, is 1800
	// bytes) avoids that collision by construction: guest code compiled
	// against any subclass only ever touches offsets below its own
	// FieldSize, so it can never reach here on its own, and each declaring
	// class is a single host class, so its field sits at the same offset in
	// every receiver regardless of the concrete subclass.
	ktfHostReservedFieldOffset = uint32(0x8000)

	// KTF games commonly start their render thread before startApp has
	// published the images that thread paints. The handset scheduler let the
	// starting task continue much longer than ARAM's small host-facing slice.
	// Allow a longer initialization window until the first card is published,
	// then use a small cap so permanent loops cannot starve child threads.
	ktfThreadStartGrace        = uint64(128 * 1024)
	ktfInitialThreadStartGrace = uint64(2 * 1024 * 1024)

	ktfDisplayWidth      = uint32(240)
	ktfDisplayHeight     = uint32(320)
	ktfAnnunciatorHeight = int32(20)

	ktfJavaClassInitializing = uint8(1)
	ktfJavaClassInitialized  = uint8(2)
	ktfJavaTimerScheduled    = uint8(1)
	ktfJavaTimerExecuted     = uint8(2)
	ktfJavaTimerCancelled    = uint8(3)

	// KWIS EventQueue key event types, as Card.keyNotify receives them.
	KeyPressed  = uint32(1)
	KeyReleased = uint32(2)
	KeyRepeated = uint32(3)

	ktfDialogTypeNone     = int32(0)
	ktfDialogTypeOK       = int32(1)
	ktfDialogTypeOKCancel = int32(2)
	ktfDialogTimeout      = int32(10)
	ktfDialogOK           = int32(11)
	ktfDialogCancel       = int32(12)
	ktfDialogOKButton     = int32(20)
	ktfDialogCancelButton = int32(21)

	// KTF's Java execution environment ends with native state fields at
	// offsets 0x24 and 0x28. The current exception-frame pointer is at 0x20.
	ktfJavaEnvironmentWords = 11
)

// LowROM stands in for the boot ROM a KTF handset maps at address 0. The
// SPH-W8300 memory dump shows the ARM exception vectors there, followed by more
// ROM, so native code that reads through a null pointer gets nonzero ROM words
// back rather than an abort. 질주쾌감 스케쳐 (상위버전) releases a sound handle
// by loading the handle word through every slot's pointer, null ones included,
// and relies on that read matching nothing. The page is never executable, so a
// branch through a null pointer still faults.
const (
	LowROMBase = uint32(0)
	LowROMSize = uint32(0x1000)
	// lowROMWord fills the page. The real ROM bytes are firmware and cannot
	// ship, so every word is the generic ARM vector "ldr pc, [pc, #0x18]":
	// titles depend on reading a nonzero ROM word, not a particular one.
	lowROMWord = uint32(0xe59ff018)
)

type Runtime struct {
	CPU         cpu.Backend
	Pkg         ktf.Package
	Mapped      bool
	ImageSz     uint32
	clientImage []byte
	Exe         ktfExecutable
	Heap        guest.Heap

	mainThreadLivenessCompat bool
	dataInputStreamJavaABI   bool
	makjangCopyGuard         bool
	astonishiaDecisionLabels bool
	inotiaRewardHandle       []inotiaRewardEdit

	// gcExtraWeakTables and gcExtraRootWalkers let a runtime that shares this
	// Java heap (Raptor) extend the collector without this package importing
	// that one: Raptor's own class table, current card, and Java thread
	// contexts live in a raptor.JavaRuntime the reflective walk of *Runtime
	// cannot reach, and its lgtToKTF/ktfToLGT mirror maps need the same weak
	// treatment as this runtime's own side tables. See AddGCRootWalker and
	// AddGCWeakTable.
	gcExtraWeakTables  []any
	gcExtraRootWalkers []func(mark func(uint32))

	// javaHeapCollected is how many blocks were live just after the last
	// collection, so the next one waits for real growth rather than running
	// again on the very next allocation.
	javaHeapCollected         int
	javaHeapExplicitCollected int
	javaHeapExplicitReady     bool
	javaImageBytesSinceGC     uint64
	// javaHeapRequestedSinceGC counts the bytes asked of the Java heap since
	// the last collection, failed requests included.
	javaHeapRequestedSinceGC uint64
	javaConstructionRoots    []uint32
	javaConstructionHolds    int

	Services      *shared.Services
	serviceConfig shared.Config
	ServiceOwner  shared.OwnerID
	serviceName   string
	imageServices map[uint32]shared.ServiceID
	// imageSurfaceUse orders the image mirrors by how recently something drew
	// through them, so the ones a title has moved on from are the ones dropped
	// when the mirror budget is reached. It is a cache index, not state: a
	// restored session starts it empty and fills it again as it draws.
	imageSurfaceUse  map[uint32]uint64
	imageSurfaceTick uint64

	javaAssetServices    map[uint32]shared.ServiceID
	FontServices         map[uint32]shared.ServiceID
	GraphicsServices     map[uint32]shared.ServiceID
	wipicSurfaceServices map[uint32]shared.ServiceID
	wipicAssetServices   map[uint32]shared.ServiceID
	wipicTimerServices   map[uint32]shared.ServiceID
	wipicMediaServices   map[uint32]shared.ServiceID
	clipServices         map[uint32]shared.ServiceID
	javaCall             ktfCall
	DatabaseServices     map[string]shared.ServiceID
	fileServices         map[uint32]shared.ServiceID
	wipicFileServices    map[uint32]shared.ServiceID

	nextHostCall     uint32
	hostCalls        map[uint32]ktfHostCall
	HostTrace        []string
	HostTraceDropped int
	traceMode        KTFTraceMode
	LastHostCall     string
	traceSamples     []ktfTraceSample
	traceSampleNext  uint64
	// traceScratch is the reusable buffer traceJavaMethodCall formats into.
	traceScratch     []byte
	HostCallCount    uint64
	hostTraceSamples map[string]uint64

	knlInterface         uint32
	jbInterface          uint32
	wipicInterface       uint32
	wipicInputModes      uint32
	wipicInput           ktfWIPICInputState
	mxUserMemInterface   uint32
	incrementalMemory    []ktfIncrementalMemoryRegion
	incrementalHeaps     map[uint32]*guest.Heap
	JavaClasses          map[string]uint32
	javaClassGeneration  uint64
	nativeSignatures     map[uint32]*ktfNativeSignatureMatches
	nativeSignatureGen   uint64
	javaClassInspections map[uint32]*ktfJavaClassInspection
	// Inspection reads decode their bytes before doing any more runtime work.
	// Keep that buffer here so passing it to a backend does not allocate on
	// every read. A backend may re-enter an inspection while reading, so a
	// nested call uses its own buffer until the outer read releases this one.
	javaInspectionScratch     [36]byte
	javaInspectionScratchBusy bool
	// textSurfaceScratch is the reusable RGBA conversion buffer the text draw
	// path reads a surface back through.
	textSurfaceScratch []byte
	// inspectMemo short-circuits class inspection for as long as the guest CPU
	// is stopped inside a host call. See ktfInspectMemo.
	inspectMemo           ktfInspectMemo
	javaMethodInspections map[uint32]*ktfJavaMethodInspection
	javaInspectGen        uint64
	JavaStrings           map[uint32]string
	// internedStrings owns canonical String instances for the lifetime of the
	// VM, as required by String.intern. Unlike JavaStrings this is a strong
	// table: an interned String remains reachable even when guest code drops
	// every other reference to it.
	internedStrings         map[string]uint32
	javaClassObjs           map[uint32]uint32
	classObjTarget          map[uint32]uint32
	hostJavaClass           map[uint32]bool
	javaClassInit           map[uint32]uint8
	JvmContext              uint32
	exceptionContext        uint32
	javaEnvironment         uint32
	javaVTables             map[uint32]uint32
	javaClassBridges        map[uint32]uint32
	javaVTableCapacity      map[uint32]uint32
	javaVTableClasses       map[uint32]uint32
	hostJavaVirtualSlots    map[uint32]uint16
	nextHostVirtualSlot     uint16
	LastJavaMethod          string
	LastJavaReturn          uint32
	lastJavaJump            uint32
	LastJavaCallLR          uint32
	FirstJavaThrowName      string
	FirstJavaThrowRegisters []uint32
	FirstJavaThrowSP        uint32
	FirstJavaThrowStack     []uint32
	LastJavaThrowName       string
	LastJavaThrowRegisters  []uint32
	LastJavaThrowSP         uint32
	LastJavaThrowStack      []uint32
	JavaReturnHigh          uint32
	JavaExceptionFrames     []string
	// IsolatedTaskFaults records every unhandled guest Java exception that was
	// isolated to its own task instead of hard-faulting the session (issue
	// #152). Without this the isolation is silent outside full-trace mode, so a
	// title that soft-locks because the isolated task was the one it was
	// waiting on (a loader worker) produced a debug bundle indistinguishable
	// from a clean hang - the crash class and site were lost. Retained so the
	// debug snapshot can surface them.
	IsolatedTaskFaults       []KTFIsolatedTaskFault
	UnimplementedJava        map[string]uint64
	LastUnimplementedJava    string
	randomSeeds              map[uint32]uint64
	integerValues            map[uint32]int32
	longValues               map[uint32]int64
	throwableMessages        map[uint32]uint32
	dates                    map[uint32]int64
	timeZones                map[uint32]ktfTimeZone
	calendarZones            map[uint32]uint32
	Vectors                  map[uint32][]uint32
	vectorCapacities         map[uint32]uint32
	vectorCapacityIncrements map[uint32]uint32
	hashtables               map[uint32]map[string]ktfHashtableEntry
	enumerations             map[uint32]*ktfEnumeration
	clips                    map[uint32]*ktfClip
	mediaVolume              int32
	mediaMute                map[int32]bool
	mediaDefaultVolumes      map[int32]int32
	listeners                map[uint32]uint32
	lwcEventData             map[uint32]uint32
	lwcChildren              map[uint32][]uint32
	lwcMaxLengths            map[uint32]int32
	// lwcTextInput is the keypad input method behind each editable LWC field.
	// It holds only a half-composed glyph, which the next press rebuilds, so it
	// is a live cache rather than part of the save state.
	lwcTextInput       map[uint32]*ime.Automata
	inputConstraints   map[uint32]int32
	inputListeners     map[uint32]uint32
	inputModes         map[uint32]int32
	inputSymbolBounds  map[uint32][4]int32
	lwcComponents      map[uint32]*ktfLWCComponent
	databases          map[uint32]*Database
	DatabaseStores     map[string]*Database
	defaultRuntime     uint32
	DefaultDisplay     uint32
	MainJlet           uint32
	eventQueue         uint32
	eventQueueEvents   []ktfJavaEvent
	eventHooks         map[uint32]uint32
	jletEventListeners []uint32
	grabbedKeys        map[int32]uint32
	sharedBuffers      map[string]uint32
	redispatchActive   map[string]bool
	DisplayCards       map[uint32]uint32
	// mnInterface, mnGOT and mnContext belong to a relocatable MN module: the
	// callback table it asked for, and the two callee-saved registers its code
	// expects a caller to have set. See ktf_mn_module.go.
	mnInterface uint32
	mnGOT       uint32
	mnContext   uint32
	mnMembers   map[string]uint32
	// mnLinkedLayouts makes the destructive MN field-offset/vtable link pass
	// idempotent if bootstrap or a focused loader retry revisits a class.
	mnLinkedLayouts map[uint32]bool
	// mnCallParameterWords records descriptor arity for executable entry points.
	// MN's short veneers branch directly to those entries, so the method record
	// that normally carries the descriptor is no longer available at call time.
	mnCallParameterWords map[uint32]int
	// mnCallFrames preserves r2/r3 while slot 25 uses their two-word scratch
	// frame to publish a first-call entry point. It is consumed synchronously by
	// helper slot 0 and is never live at a machine boundary.
	mnCallFrames map[uint32]mnCallFrame
	// cardOwnsScreen is set once a title blits a frame at least as large as
	// the handset screen into the card, which is how it says the card is the
	// whole screen rather than the area below the annunciator.
	cardOwnsScreen      bool
	ThreadTargets       map[uint32]uint32
	javaTimerTasks      map[uint32]*Task
	javaTimerTaskStates map[uint32]uint8
	currentThread       uint32
	stringBuffers       map[uint32]string
	stringBufferCaps    map[uint32]uint32
	// stringBuffersConsumed marks a StringBuffer whose value was read out by
	// toString(). The LGT Raptor AOT compiler inlines StringBuffer.setLength(0)
	// as a direct native write to the buffer object's guest memory, which never
	// reaches this Go-backed handler, so a reused buffer would otherwise keep
	// its old text and accumulate (놈3 builds resource names in one buffer:
	// box.pzx -> box.pzxmenu.pzx -> ... so every .pzx lookup after the first
	// misses and loading never completes). Treating toString() as the consume
	// point and clearing on the next append models build->toString->reset->build.
	stringBuffersConsumed map[uint32]bool
	inputStreams          map[uint32]*ktfInputStream
	socketServices        map[uint32]shared.ServiceID
	smsInbox              smsInbox
	// Embedded Java hosts deliver sent messages to their enclosing handset.
	SMSOutbox             func(string, []byte) error
	smsReader             uint32
	smsCursor             int
	inputTargets          map[uint32]uint32
	outputStreams         map[uint32][]byte
	outputTargets         map[uint32]uint32
	printStreamErrors     map[uint32]bool
	files                 map[uint32]*ktfFile
	FileData              map[string][]byte
	fileStreamTargets     map[uint32]uint32
	wipi2IODevices        map[uint32]*ktfWIPI2IODevice
	wipi2SMSMessages      map[uint32][]byte
	wipi2ResourceGroups   map[uint32]*ktfWIPI2ResourceGroup
	wipi2Resources        map[string]map[string]*ktfWIPI2Resource
	wipi2AddressBook      uint32
	wipi2AddressBookLock  int
	wipi2AddressGroups    []uint32
	wipi2Addresses        map[int]*ktfWIPI2Address
	wipi2AddressObjects   map[uint32]int
	wipi2AddressShortcuts map[int][2]int
	wipi2NextAddressID    int
	wipi2GPSConfigs       map[uint32]ktfWIPI2GPSConfig
	wipi2GPSConfig        ktfWIPI2GPSConfig
	wipi2GPSListener      uint32
	wipi2GPSLocations     map[uint32]ktfWIPI2GPSLocation
	wipi2StationLocations map[uint32]ktfWIPI2StationLocation
	systemInputStream     uint32
	systemPrintStream     uint32
	// hostReservedFieldClass named the one class whose invented imHandler
	// field forced a reserved slot. Nothing reads it now: which instances
	// reserve the region follows from the host classes that declare
	// instance fields (ktfHostInstanceFieldOffsets), not from whichever
	// class a title happened to resolve a field on first. The field and its
	// save-state slot stay so an existing state still restores.
	hostReservedFieldClass   uint32
	sharedInputMethodHandler uint32
	images                   map[uint32]image.Image
	animateImages            map[uint32]*ktfAnimateImage
	// blitCaches holds, per Image instance, the 16-bit premultiplied source
	// pixels drawKTFJavaImageFast reuses across frames instead of asking
	// image/draw to recompute them from the *image.NRGBA source on every
	// blit (issue #217). It carries no host resource, so - like images
	// itself - it is not a weak table (see weakTables' comment): entries are
	// dropped explicitly by invalidateKTFBlitCache, never by the collector.
	// A restored session starts it empty and fills it again as it draws,
	// the same as imageSurfaceUse.
	blitCaches             map[uint32]*ktfBlitCache
	defaultFont            uint32
	frame                  *image.RGBA
	Graphics               map[uint32]*ktfGraphics
	graphicsRGBScratch     []byte
	ScreenGraphics         uint32
	menuForegroundCompat   *ktfMenuForegroundCompat
	javaImageOrigin        image.Point
	wipicFramebuffers      map[uint32]*ktfWIPICFramebuffer
	WipicScreenFramebuffer uint32
	WipicScreenPending     bool
	wipicImages            map[uint32]*ktfWIPICImage
	wipicResources         map[uint32][]byte
	wipicResourceIDs       map[string]uint32
	wipicMemory            map[uint32]ktfWIPICMemory
	wipicTimers            map[uint32]*ktfWIPICTimer
	wipicMediaClips        map[uint32]*ktfWIPICMediaClip
	pendingMediaCallbacks  []ktfPendingMediaCallback
	raisingOutOfMemory     bool
	pendingNetCallbacks    []ktfPendingNetCallback
	wipicSockets           map[uint32]ktfWIPICSocket
	wipicSystemProperties  map[string]string
	wipicFiles             map[uint32]*ktfFile
	nextWIPICFile          uint32
	wipicDatabases         map[uint32]string
	nextWIPICDatabase      uint32
	wipicPixelOpResults    map[ktfWIPICPixelOpKey]uint16
	brokenWIPICPixelOps    map[uint32]bool
	// reservedFieldOwners caches, per class address, the host-modelled
	// ancestors that declare instance fields.
	reservedFieldOwners map[uint32][]string
	// InputWaiting is set by the machine before each task slice when it holds
	// a key event that is due and has not reached the card yet. paintCard
	// consults it so a repaint the card requested from inside its own paint
	// does not queue the next paint ahead of that key: the handset's event
	// queue is FIFO, so a key that arrived before the repaint request runs
	// first. It is transient scheduling input, not saved state - the machine
	// recomputes it before every slice.
	InputWaiting bool

	dirtyCards            map[uint32]bool
	paintInitializedCards map[uint32]bool
	PaintTasks            map[uint32]*Task
	PaintStalled          bool
	deferredPaintCards    map[*Task][]uint32
	deferredShownCards    map[*Task]map[uint32]bool
	PresentCount          uint32
	TickMS                uint64
	// The clock fields break a guest busy-wait on the millisecond clock. Virtual
	// time only advances between presentation quanta, so a title that spins
	// reading the clock inside one host call (헬싱's handleInput busy-delay)
	// never sees time move and burns its whole instruction budget.
	// monotonicReadMS credits the ActiveInstructions run between two clock reads
	// as elapsed time so the wait ends, and clockReadBaseTick resets the credit
	// whenever a quantum moves TickMS.
	TotalInstructions uint64
	clockReadBaseTick uint64
	clockReadInstrs   uint64
	clockReadOffset   uint64
	clockReadFloor    uint64

	NativeParameterBase uint32
	parameterScratch    [4]byte
	DeferThreads        bool
	// LenientMissingRead makes a read-only open of a missing private file
	// succeed with empty contents instead of raising IOException. The Raptor
	// AOT-Java host sets this because it has no guest exception unwinding: a
	// shipped title's first-run "open config read-only" would otherwise fault
	// the machine where a real device catches the exception and falls back to
	// defaults (월드장기체스 opens /CCCcfg before it is ever written).
	LenientMissingRead bool
	// ConsumeStringBufferOnToString treats a StringBuffer as reset once its
	// value has been read out by toString(): the next append starts a fresh
	// value. Only the Raptor AOT-Java host sets this, because that compiler
	// inlines StringBuffer.setLength(0) as a native write this handler never
	// sees, so a reused builder would otherwise accumulate. A plain KTF title
	// keeps exact Java semantics (its setLength(0) reaches the handler). See
	// stringBuffersConsumed.
	ConsumeStringBufferOnToString bool
	yieldRequested                bool
	terminationRequested          bool
	Tasks                         []*Task
	PendingJavaCalls              []ktfPendingJavaCall
	taskCursor                    int
	activeTask                    *Task
	ActiveInstructions            uint64
	executionDepth                int
	hostCallScopes                [16]ktfHostCallScope
	hostCallDepth                 int
	nestedCallContexts            []cpu.ScopedContext
}

type ktfHostCallScope struct {
	frame         cpu.HostCallFrame
	arguments     [cpu.MaxHostCallWords]uint32
	argumentWords uint32
	native        bool
	parameterBase uint32
}

type ktfHostHandler func(context.Context, *Runtime) (uint32, error)

type ktfHostCall struct {
	name    string
	handler ktfHostHandler
}

type ktfExecutable struct {
	WipiExeAddress      uint32
	ExeInterfaceAddress uint32
	FunctionsAddress    uint32
	Name                string
	ExecutableInit      uint32
	InterfaceInit       uint32
	GetDefaultDLL       uint32
	GetClass            uint32
	InterfaceUnknown2   uint32
	InterfaceUnknown3   uint32
}

type JavaClass struct {
	Address     uint32
	Name        string
	Parent      uint32
	VTable      uint32
	FieldSize   uint16
	AccessFlags uint16
	Methods     []JavaMethod
}

type JavaMethod struct {
	Address           uint32
	DeclaringClass    uint32
	Name              string
	Descriptor        string
	Body              uint32
	NativeBody        uint32
	VTableIndex       uint16
	AccessFlags       uint16
	ExceptionCount    uint16
	ExceptionTableRaw uint32
}

// ktfJavaClassInspection caches a parsed class so the Java bridge does not
// re-read every method name out of guest memory on each host call. The raw
// header words are re-read and compared on every hit, so a class whose
// descriptor, vtable, or size words change in place is re-parsed. Host-side
// method-body patches bump javaClassGeneration instead, which drops the whole
// cache.
type ktfJavaClassInspection struct {
	class           JavaClass
	classWords      [5]uint32
	descriptorWords [9]uint32
	// registerTrace is the host-trace line for registering this class, built
	// on first use. A guest can register the same class thousands of times a
	// second, and the line names every method, so formatting it per call was
	// the single most expensive thing a Java-heavy title did. The cache is
	// keyed with the inspection itself, so a class whose words change is
	// re-inspected and its line rebuilt.
	registerTrace string
}

type ktfJavaMethodInspection struct {
	method JavaMethod
	words  [7]uint32
}

type ktfHostJavaMethodSpec struct {
	name          string
	descriptor    string
	access        uint16
	compatibility bool
}

type ktfHostJavaClassSpec struct {
	Parent string
	access uint16
	// nativeMethods marks methods implemented entirely by host traps. Some
	// carrier AOT resolvers inspect ACC_NATIVE before choosing java.bridge.12.
	nativeMethods bool
	// compatibilityVTable keeps declared virtual methods in the reserved
	// host compatibility range instead of inserting them into the handset's
	// compact vtable. KTF AOT binaries hard-code the latter's slots for LWC
	// subclasses, whose exact vendor layout is not represented by our host
	// declarations.
	compatibilityVTable bool
	fieldSize           uint16
	methods             []ktfHostJavaMethodSpec
	// fields names the *instance* fields the handset class really declares.
	// A host-modelled class carries no guest field table, so a title that
	// reads one of its fields makes addHostJavaField invent the record. An
	// invented record has to publish an offset, and offset 0 is a real field
	// of every guest subclass, so an undeclared field is answered as a class
	// constant instead. Naming a field here says "the guest reads this
	// through a receiver", and gives it a reserved per-instance slot that no
	// subclass layout can reach. See ktfHostReservedFieldOffset.
	fields []ktfHostJavaFieldSpec
}

type ktfHostJavaFieldSpec struct {
	name       string
	descriptor string
}

type Database struct {
	widthInferred bool
	Name          string
	RecordSize    uint32
	Records       [][]byte
}

type ktfInputStream struct {
	data     []byte
	position uint32
	mark     uint32
}

type ktfFile struct {
	namespace shared.Namespace
	name      string
	position  uint32
	mode      uint32
	closed    bool
}

const (
	ktfFileReadOnly   uint32 = 1
	ktfFileWrite      uint32 = 2
	ktfFileWriteTrunc uint32 = 3
	ktfFileReadWrite  uint32 = 4
)

type ktfHashtableEntry struct {
	key   uint32
	value uint32
}

type ktfEnumeration struct {
	values []uint32
	index  uint32
}

type ktfJavaEvent [4]uint32

type ktfCallState uint8

const (
	ktfCallIdle ktfCallState = iota
	ktfCallCalling
	ktfCallConnected
	ktfCallRejected
	ktfCallIncoming
	ktfCallWaiting
	ktfCallTransferred
	ktfCallEnded
)

type ktfCall struct {
	state           ktfCallState
	number          string
	requestSequence uint64
	ppp             bool
}

type ktfTimeZone struct {
	id                        string
	rawOffset                 int32
	daylight                  bool
	startYear                 int32
	startMonth, startWeek     int32
	startDayOfWeek, startTime int32
	endMonth, endWeek         int32
	endDayOfWeek, endTime     int32
}

type ktfClip struct {
	// A caller-supplied byte[] is the internal buffer, not a constructor-time
	// snapshot. data remains the logical byte count and shared-decoder cache;
	// bufferFront addresses that logical window in the retained array.
	bufferArray uint32
	bufferFront int

	volume                     int32
	listener                   uint32
	playing                    bool
	capacity                   int
	bufferSet                  bool
	data                       []byte
	cameraMode, cameraProperty int32
	cameraRect                 [4]int32
	oemDisplay, preview        bool
	stopTime                   int32
	mediaModeValues            map[string]int32
	waterMark                  int32
	waterMarkActive            bool
}

var ktfJavaExceptionParents = map[string]string{
	"java/lang/Throwable":                       "",
	"java/lang/Error":                           "java/lang/Throwable",
	"java/lang/Exception":                       "java/lang/Throwable",
	"java/lang/RuntimeException":                "java/lang/Exception",
	"java/lang/ArithmeticException":             "java/lang/RuntimeException",
	"java/lang/IllegalArgumentException":        "java/lang/RuntimeException",
	"java/lang/IllegalStateException":           "java/lang/RuntimeException",
	"java/lang/IndexOutOfBoundsException":       "java/lang/RuntimeException",
	"java/lang/ArrayIndexOutOfBoundsException":  "java/lang/IndexOutOfBoundsException",
	"java/lang/ArrayStoreException":             "java/lang/RuntimeException",
	"java/lang/StringIndexOutOfBoundsException": "java/lang/IndexOutOfBoundsException",
	"java/lang/NullPointerException":            "java/lang/RuntimeException",
	"java/lang/NumberFormatException":           "java/lang/IllegalArgumentException",
	"java/lang/SecurityException":               "java/lang/RuntimeException",
	"java/io/IOException":                       "java/lang/Exception",
	"java/io/EOFException":                      "java/io/IOException",
	"java/io/UTFDataFormatException":            "java/io/IOException",
	"org/kwis/msp/db/DataBaseException":         "java/lang/Exception",
	"org/kwis/msp/db/DataBaseRecordException":   "org/kwis/msp/db/DataBaseException",
}

type ktfGraphics struct {
	Target draw.Image
	// image names the Image this Graphics draws into, so the mirror the
	// service surface holds can be dropped and made again from the Image's
	// own pixels. The screen Graphics draws the frame instead and leaves it
	// zero.
	image uint32
	clip  image.Rectangle
	color color.RGBA
	// translate is the guest's own Graphics.translate offset, in card
	// coordinates. The guest reads it back with getTranslateX/Y, so it must
	// never carry a host-imposed offset.
	translate image.Point
	// origin places the card inside the physical framebuffer. A handset that
	// shows an annunciator lays the card out below it, so every guest-issued
	// coordinate is drawn origin lower than it asks for while the guest still
	// sees a card whose top-left is (0, 0).
	origin image.Point
	// surface bounds every clip this Graphics can express. It is the card
	// rectangle for the screen Graphics, so a guest clip that reaches above
	// the card cannot spill into the annunciator strip. The zero value means
	// the whole target.
	surface     image.Rectangle
	xorMode     bool
	PixelsDirty bool
}

// drawable is the region of Target this Graphics may touch.
func (g *ktfGraphics) drawable() image.Rectangle {
	if g.surface.Empty() {
		return g.Target.Bounds()
	}
	return g.surface
}

// offset converts a guest card coordinate to a framebuffer coordinate.
func (g *ktfGraphics) offset() image.Point {
	return g.translate.Add(g.origin)
}

// plot writes one pixel honoring XOR paint mode. Vector-drawn titles (놈3 renders
// its whole UI with drawLine while setXORMode(true) is active, inverting the
// white background to draw dark strokes) leave nothing visible if XOR is
// ignored, because the strokes are painted with a color that XORs to a visible
// value but overwrites to white.
func (g *ktfGraphics) plot(x, y int) {
	if target, ok := g.Target.(*image.RGBA); ok {
		if !g.xorMode {
			target.SetRGBA(x, y, g.color)
			return
		}
		old := target.RGBAAt(x, y)
		target.SetRGBA(x, y, color.RGBA{
			R: old.R ^ g.color.R,
			G: old.G ^ g.color.G,
			B: old.B ^ g.color.B,
			A: 255,
		})
		return
	}
	if !g.xorMode {
		g.Target.Set(x, y, g.color)
		return
	}
	old := color.RGBAModel.Convert(g.Target.At(x, y)).(color.RGBA)
	g.Target.Set(x, y, color.RGBA{
		R: old.R ^ g.color.R,
		G: old.G ^ g.color.G,
		B: old.B ^ g.color.B,
		A: 255,
	})
}

const (
	ktfJavaFontFaceSystem       = uint32(0)
	ktfJavaFontFaceMonospace    = uint32(32)
	ktfJavaFontFaceProportional = uint32(64)
	ktfJavaFontStyleMask        = uint32(7)
	ktfJavaFontSizeMedium       = uint32(0)
	JavaFontSizeSmall           = uint32(8)
	ktfJavaFontSizeLarge        = uint32(16)
)

// KTF Font objects retain WIPI's abstract face/style/size values in their
// guest fields. The selected Graphics font therefore survives save states
// without a second host-only state table.
type JavaFont struct {
	Face  uint32
	Style uint32
	Size  uint32
}

func (font JavaFont) valid() bool {
	switch font.Face {
	case ktfJavaFontFaceSystem,
		ktfJavaFontFaceMonospace,
		ktfJavaFontFaceProportional:
	default:
		return false
	}
	if font.Style&^ktfJavaFontStyleMask != 0 {
		return false
	}
	switch font.Size {
	case ktfJavaFontSizeMedium,
		JavaFontSizeSmall,
		ktfJavaFontSizeLarge:
		return true
	default:
		return false
	}
}

func (font JavaFont) descriptor() shared.FontDescriptor {
	height := int32(12)
	switch font.Size {
	case JavaFontSizeSmall:
		height = 8
	case ktfJavaFontSizeLarge:
		height = 16
	}
	var style shared.FontStyle
	if font.Style&1 != 0 {
		style |= shared.FontBold
	}
	if font.Style&2 != 0 {
		style |= shared.FontItalic
	}
	if font.Style&4 != 0 {
		style |= shared.FontUnderlined
	}
	return shared.FontDescriptor{
		Family: "aram-fallback",
		Size:   height,
		Style:  style,
	}
}

// ktfWIPICFramebuffer describes the provider-private MC_GRP object layout
// exposed by KTF handsets. Native Clet code does not treat MC_GrpFrameBuffer as
// an opaque integer: it follows object->body and reads the surface dimensions,
// stride, depth, and the nested pixel storage directly.
type ktfWIPICFramebuffer struct {
	object      uint32
	body        uint32
	pixelObject uint32
	pixelHeader uint32
	pixels      uint32
	width       int
	height      int
	stride      int
	bits        int
	screen      bool
}

type ktfWIPICImage struct {
	object      uint32
	body        uint32
	framebuffer uint32
	ownedSource uint32
	frameIndex  uint32
	// alpha carries the transparency the 16bpp image framebuffer cannot hold.
	alpha ktfWIPICImageAlpha
}

// ktfWIPICImageAlpha describes how a painted MC_GrpImage frame keeps the
// transparency its RGB565 framebuffer dropped. A handset stores a separate
// mask framebuffer next to the color one, which is why the provider-private
// image body reserves a slot for it; mask mirrors that storage, one bit per
// pixel, set where the decoded source pixel was fully transparent.
//
// key is the older, weaker model: the single RGB565 value a color-keyed
// bitmap reserves for its background. It still covers sources that reach us
// without alpha at all — a magenta-keyed native sprite sheet — and stays the
// fallback when no mask could be built.
type ktfWIPICImageAlpha struct {
	key    int32
	mask   []uint64
	width  int
	height int
}

type ktfWIPICMemory struct {
	imageRefs uint32 // Animated images that own this allocation.
	base      uint32
	data      uint32
	size      uint32
}

type ktfIncrementalMemoryRegion struct {
	base uint32
	size uint32
}

type ktfWIPICTimer struct {
	callback  uint32
	parameter uint32
	deadline  uint64
	active    bool
}

type ktfWIPICMediaClip struct {
	mediaType string
	capacity  uint32
	callback  uint32
	data      []byte
	volume    int32
	state     uint8
	repeat    bool
	// rewindPending marks a clip whose playback has ended, either because the
	// title stopped it or because it ran out. The next MC_mdaClipPutData then
	// starts a fresh sound instead of appending to the one that just
	// finished; see ktfWIPICMediaPutData.
	rewindPending bool
	// endedUnstopped marks a clip whose playback ran out on its own and that
	// the title has not stopped since. MC_mdaStop on such a clip still owes
	// the title its STOP callback; see ktfWIPICMediaStop.
	endedUnstopped bool
	// lastTracedState dedups the GetState host trace: a title polls GetState in
	// a tight loop, so only a change (notably the playing->stopped edge when an
	// effect finishes) is worth an entry.
	lastTracedState uint8
	tracedState     bool
}

type ktfPendingMediaCallback struct {
	handle uint32
	event  int32
}

type ktfLWCComponent struct {
	x               int32
	y               int32
	width           int32
	height          int32
	preferredWidth  int32
	preferredHeight int32
	background      uint32
	foreground      uint32
	Parent          uint32
	card            uint32
	title           uint32
	command         uint32
	work            uint32
	focus           uint32
	text            uint32
	gap             int32
	progressValue   int32
	progressMax     int32
	progressStep    int32
	progressTop     int32
	progressBottom  int32
	dialogType      int32
	dialogTimeout   int32
	dialogAction    int32
	dialogOK        uint32
	dialogCancel    uint32
	font            uint32
	image           uint32
	imageActive     uint32
	group           uint32
	date            uint32
	timeZone        uint32
	itemImages      []uint32
	selectedItems   map[int32]bool
	grabListener    uint32
	grabObject      uint32
	grabbedKeys     map[int32]bool
	mode            int32
	layout          int32
	minimum         int32
	viewAmount      int32
	changeAmount    int32
	delay           int32
	activeIndex     int32
	shown           bool
	valid           bool
	focused         bool
	backgroundSet   bool
	vertical        bool
	packed          bool
	framed          bool
	commandGrabs    bool
	annunciator     bool
	transparent     bool
	progressInput   bool
	selected        bool
	numberVisible   bool
}

type Task struct {
	Context          []byte
	executionContext cpu.ExecutionContext
	contextDirty     bool
	exceptionFrame   uint32
	LastJavaMethod   string
	instructions     uint64
	slices           uint64
	yields           uint64
	lastYieldReason  string
	WakeAtMS         uint64
	timerTask        uint32
	timerOwner       uint32
	timerPeriodMS    uint64
	timerDeadlineMS  uint64
	timerFixedRate   bool
	timerStarted     bool
	// javaThread is the java/lang/Thread this task runs, which is what
	// Thread.currentThread() has to answer while the task is on the CPU. A
	// task that is not a started thread - a paint, a key event, a timer -
	// leaves it zero and falls back to the Jlet's own thread.
	javaThread uint32
	// joinThread parks this task until the named java/lang/Thread no longer
	// has a live or pending run() execution.
	joinThread uint32
	// monitorWait is the Object whose wait() call parked this task. A zero
	// WakeAtMS means an indefinite wait; a nonzero value is its timeout.
	monitorWait     uint32
	Done            bool
	presentOnReturn bool
	bestEffortPaint bool
	WipicTimer      bool
	paintCard       uint32
	KeyCard         uint32
	layoutOnReturn  uint32
	startBlocker    *Task
	childStartGrace uint64
	// serialAfter is the card paint a Display.callSerially Runnable waits
	// for. The handset runs that Runnable on its event thread after the
	// pending repaint, so it cannot start while the paint is still running,
	// even when the paint is asleep in Thread.sleep.
	serialAfter *Task
}

// waitsForSerialPaint reports whether task is a callSerially Runnable whose
// paint has not returned yet.
func (t *Task) waitsForSerialPaint() bool {
	if t.serialAfter != nil && t.serialAfter.Done {
		t.serialAfter = nil
	}
	return t.serialAfter != nil
}

func (t *Task) Instructions() uint64 {
	if t == nil {
		return 0
	}
	return t.instructions
}

func (t *Task) Slices() uint64 {
	if t == nil {
		return 0
	}
	return t.slices
}

func (t *Task) Yields() uint64 {
	if t == nil {
		return 0
	}
	return t.yields
}

func (t *Task) LastYieldReason() string {
	if t == nil {
		return ""
	}
	return t.lastYieldReason
}

type ktfPendingJavaCall struct {
	instance   uint32
	name       string
	descriptor string
	args       []uint32
	// timer is set when the call is a java.util.Timer schedule that had to
	// wait for a task slot. It carries what the Task would have been given had
	// there been room, so activation produces the same timer the immediate
	// path does.
	timer *ktfPendingTimer
}

type ktfPendingTimer struct {
	owner      uint32
	periodMS   uint64
	deadlineMS uint64
	wakeAtMS   uint64
	fixedRate  bool
}

type ktfJavaExceptionTarget struct {
	contextBase uint32
	handler     uint32
	restore     uint32
}

type ktfJavaExceptionUnwind struct {
	Target ktfJavaExceptionTarget
}

func (e *ktfJavaExceptionUnwind) Error() string {
	return fmt.Sprintf(
		"KTF Java exception unwind through 0x%08x to handler 0x%08x",
		e.Target.restore,
		e.Target.handler,
	)
}

type ktfUnhandledJavaException struct {
	name    string
	detail  uint32
	Context string
}

func (e *ktfUnhandledJavaException) Error() string {
	return fmt.Sprintf(
		"KTF Java exception %s (detail=0x%08x, %s)",
		e.name,
		e.detail,
		e.Context,
	)
}

// UnhandledJavaException reports the class of the Java exception err carries
// when no guest handler caught it. Another runtime that shares this host
// (Raptor) uses it to apply its own uncaught-exception policy.
func UnhandledJavaException(err error) (string, bool) {
	var unhandled *ktfUnhandledJavaException
	if !errors.As(err, &unhandled) {
		return "", false
	}
	return unhandled.name, true
}

// KTFIsolatedTaskFault is one unhandled guest Java exception that terminated a
// single task while the session kept running (issue #152). It carries the same
// diagnostic the hard-fault path puts in its error string - the exception class
// and the caller/PC context - so a soft-locked title's debug bundle names the
// crash instead of looking like a clean loading-screen hang.
type KTFIsolatedTaskFault struct {
	TaskIndex int
	Class     string
	Context   string
}

func ktfNoop(context.Context, *Runtime) (uint32, error) {
	return 0, nil
}
