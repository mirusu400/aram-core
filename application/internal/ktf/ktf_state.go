package ktf

import (
	"bytes"
	"fmt"
	"github.com/mirusu400/aram-core/cpu"
	"image"
	"reflect"
	"sort"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

const (
	ktfStateSchemaV2  = uint32(2)
	ktfStateSchemaV3  = uint32(3)
	ktfStateSchemaV4  = uint32(4)
	ktfStateSchemaV5  = uint32(5)
	ktfStateSchemaV6  = uint32(6)
	ktfStateSchemaV7  = uint32(7)
	ktfStateSchemaV8  = uint32(8)
	ktfStateSchemaV9  = uint32(9)
	ktfStateSchemaV10 = uint32(10)
	ktfStateSchemaV11 = uint32(11)
	ktfStateSchemaV12 = uint32(12)
	ktfStateSchemaV13 = uint32(13)
	ktfStateSchemaV14 = uint32(14)
	ktfStateSchemaV15 = uint32(15)
	ktfStateSchemaV16 = uint32(16)
	ktfStateSchemaV17 = uint32(17)
	ktfStateSchemaV18 = uint32(18)
	ktfStateSchemaV19 = uint32(19)
	ktfStateSchemaV20 = uint32(20)
	ktfStateSchemaV21 = uint32(21)
	ktfStateSchemaV22 = uint32(22)
	// Schema 23 appends the native media clip tables, their undelivered
	// callbacks and the termination flag. Earlier states load without them.
	ktfStateSchemaV23 = uint32(23)
	// Schema 24 appends the relocatable MN client's link tables.
	ktfStateSchema       = uint32(24)
	maxKTFStateMetadata  = uint32(64 << 20)
	maxKTFStateEntries   = 16_384
	maxKTFStateHostCalls = int(HostSize / 4)
	// maxKTFStateImageEdge bounds one saved Image, which is what a handset
	// screen allows several times over. It exists so a corrupt save cannot
	// ask the host for an unbounded allocation.
	maxKTFStateImageEdge = uint32(8192)
)

type ktfClipBufferSnapshot struct{ Array, Front uint32 }

type SavedState struct {
	inferredWidths     map[string]bool
	smsEntries         []smsEntry
	smsReceipts        [][32]byte
	smsReader          uint32
	smsCursor          int
	socketServices     map[uint32]shared.ServiceID
	wipicSockets       map[uint32]ktfWIPICSocket
	netCallbacks       []ktfPendingNetCallback
	media              ktfWIPICMediaState
	mn                 ktfMNState
	clipBuffers        map[uint32]ktfClipBufferSnapshot
	owner              shared.OwnerID
	name               string
	Services           *shared.Services
	hostMemory         []byte
	heapMemory         []byte
	heapAllocations    []guest.Block
	incrementalHeaps   []ktfIncrementalHeapSnapshot
	metadata           ktfMetadataSnapshot
	taskWakeAtMS       []uint64
	pendingTimers      []*ktfPendingTimer
	javaTimers         *ktfJavaTimersSnapshot
	WipicScreenPending bool
	resolvedHostCalls  map[uint32]ktfHostCall
	// imagePixels carries the Images no service surface mirrors. A save from
	// before this block has none: every Image it holds had a mirror, so its
	// pixels come back from the surface store instead.
	imagePixels map[uint32]*image.RGBA
	// taskThreads names the java/lang/Thread each task runs, in task order.
	// An older save has none and its tasks fall back to the Jlet's thread.
	taskThreads     []uint32
	taskJoinThreads []uint32
	taskMonitorWait []uint32
	wipicInputModes uint32
	wipicInput      ktfWIPICInputState
	// taskSerialAfter is each task's serialAfter as a task index, -1 for
	// none. An older save has none.
	taskSerialAfter []int32
}

type ktfPersistentState struct {
	smsEntries     []smsEntry
	smsReceipts    [][32]byte
	owner          shared.OwnerID
	storage        shared.StoragePersistenceState
	FileData       map[string][]byte
	DatabaseStores map[string]*Database
}

func (r *Runtime) CapturePersistentState() (ktfPersistentState, error) {
	if r == nil || r.Services == nil {
		return ktfPersistentState{}, fmt.Errorf("KTF services are missing")
	}
	entries, receipts := r.smsInbox.snapshot()
	state := ktfPersistentState{
		smsEntries:     entries,
		smsReceipts:    receipts,
		owner:          r.ServiceOwner,
		storage:        r.Services.Storage.ExportPersistence(),
		FileData:       make(map[string][]byte),
		DatabaseStores: make(map[string]*Database),
	}
	for _, file := range state.storage.Files {
		if file.Namespace == shared.NamespacePrivate {
			state.FileData[file.Path] = append([]byte(nil), file.Data...)
		}
	}
	if len(state.storage.RecordStores) != len(r.DatabaseStores) {
		return ktfPersistentState{}, fmt.Errorf(
			"KTF database persistence count differs",
		)
	}
	for _, saved := range state.storage.RecordStores {
		database := r.DatabaseStores[saved.Name]
		if saved.Owner != state.owner || database == nil ||
			database.Name != saved.Name {
			return ktfPersistentState{}, fmt.Errorf(
				"KTF database %q has invalid persistent metadata",
				saved.Name,
			)
		}
		expectedNext := uint32(len(saved.Records))
		if expectedNext == 0 {
			expectedNext = 1
		}
		if saved.NextID != expectedNext {
			return ktfPersistentState{}, fmt.Errorf(
				"KTF database %q has non-contiguous persistent records",
				saved.Name,
			)
		}
		clone := &Database{
			Name:          saved.Name,
			RecordSize:    database.RecordSize,
			widthInferred: database.widthInferred,
			Records:       make([][]byte, len(saved.Records)),
		}
		for index, record := range saved.Records {
			if record.ID != uint32(index) {
				return ktfPersistentState{}, fmt.Errorf(
					"KTF database %q has non-contiguous record %d",
					saved.Name,
					record.ID,
				)
			}
			clone.Records[index] = bytes.Clone(record.Data)
		}
		state.DatabaseStores[saved.Name] = clone
	}
	return state, nil
}

func (r *Runtime) RestorePersistentState(state ktfPersistentState) error {
	if r == nil || r.Services == nil {
		return fmt.Errorf("KTF services are missing")
	}
	for index := range state.storage.RecordStores {
		if state.storage.RecordStores[index].Owner != state.owner {
			return fmt.Errorf(
				"KTF record store %q belongs to owner %d, want %d",
				state.storage.RecordStores[index].Name,
				state.storage.RecordStores[index].Owner,
				state.owner,
			)
		}
		state.storage.RecordStores[index].Owner = r.ServiceOwner
	}
	if err := r.Services.Storage.ImportPersistence(state.storage); err != nil {
		return fmt.Errorf("restore KTF persistence: %w", err)
	}
	r.FileData = guest.CloneSliceMap(state.FileData)
	r.smsInbox.restore(state.smsEntries, state.smsReceipts)
	r.DatabaseStores = make(
		map[string]*Database,
		len(state.DatabaseStores),
	)
	r.DatabaseServices = make(
		map[string]shared.ServiceID,
		len(state.DatabaseStores),
	)
	for _, name := range guest.SortedStringKeys(state.DatabaseStores) {
		database := state.DatabaseStores[name]
		r.DatabaseStores[name] = &Database{
			Name:          database.Name,
			RecordSize:    database.RecordSize,
			widthInferred: database.widthInferred,
			Records:       guest.CloneByteSlices(database.Records),
		}
		serviceID, err := r.Services.Storage.OpenRecordStore(
			r.ServiceOwner,
			name,
		)
		if err != nil {
			return fmt.Errorf(
				"reopen KTF database %q after reset: %w",
				name,
				err,
			)
		}
		r.DatabaseServices[name] = serviceID
	}
	return nil
}

type ktfExecutableSnapshot struct {
	WipiExeAddress, ExeInterfaceAddress, FunctionsAddress uint32
	Name                                                  string
	ExecutableInit, InterfaceInit, GetDefaultDLL          uint32
	GetClass, InterfaceUnknown2, InterfaceUnknown3        uint32
}

type ktfHostCallSnapshot struct {
	Address uint32
	Name    string
}

type ktfIncrementalHeapSnapshot struct {
	Base        uint32
	Size        uint32
	Allocations []heapBlockSnapshot
}

type ktfIncrementalMemoryRegionSnapshot struct {
	Base uint32
	Size uint32
}

type heapBlockSnapshot struct {
	Address uint32
	Size    uint32
}

type ktfHashtableEntrySnapshot struct {
	Key   uint32
	Value uint32
}

type ktfEnumerationSnapshot struct {
	Values []uint32
	Index  uint32
}

type ktfClipSnapshot struct {
	Volume                     int32
	Listener                   uint32
	Playing                    bool
	Capacity                   int32
	BufferSet                  bool
	Data                       []byte
	CameraMode, CameraProperty int32
	CameraRect                 [4]int32
	OEMDisplay, Preview        bool
	StopTime                   int32
	MediaModeValues            map[string]int32
	WaterMark                  int32
	WaterMarkActive            bool
}

type ktfCallSnapshot struct {
	State           uint8
	Number          string
	RequestSequence uint64
	PPP             bool
}

type ktfTimeZoneSnapshot struct {
	ID                        string
	RawOffset                 int32
	Daylight                  bool
	StartYear                 int32
	StartMonth, StartWeek     int32
	StartDayOfWeek, StartTime int32
	EndMonth, EndWeek         int32
	EndDayOfWeek, EndTime     int32
}

type ktfLWCSnapshot struct {
	X, Y, Width, Height                                 int32
	PreferredWidth, PreferredHeight                     int32
	Background, Foreground, Parent, Card                uint32
	Title, Command, Work, Focus, Text                   uint32
	Gap, ProgressValue, ProgressMax                     int32
	ProgressStep, ProgressTop                           int32
	ProgressBottom, DialogType                          int32
	DialogTimeout, DialogAction                         int32
	DialogOK, DialogCancel                              uint32
	Font, Image, ImageActive                            uint32
	Group, Date, TimeZone, GrabListener, GrabObject     uint32
	ItemImages                                          []uint32
	SelectedItems                                       []int32
	GrabbedKeys                                         []int32
	Mode, Layout, Minimum, ViewAmount                   int32
	ChangeAmount, Delay, ActiveIndex                    int32
	Shown, Valid, Focused, BackgroundSet                bool
	Vertical, Packed, Framed, CommandGrabs, Annunciator bool
	Transparent, ProgressInput, Selected                bool
	NumberVisible                                       bool
}

type ktfDatabaseSnapshot struct {
	Name       string
	RecordSize uint32
	Records    [][]byte
}

type ktfInputStreamSnapshot struct {
	Data     []byte
	Position uint32
	Mark     uint32
}

type ktfFileSnapshot struct {
	Namespace uint8
	Name      string
	Position  uint32
	Mode      uint32
	Closed    bool
}

type ktfGraphicsSnapshot struct {
	Target    uint32
	Screen    bool
	Clip      [4]int32
	Color     [4]uint8
	Translate [2]int32
	Origin    [2]int32
}

type ktfWIPICFramebufferSnapshot struct {
	Object, Body, PixelObject, PixelHeader, Pixels uint32
	Width, Height, Stride, Bits                    int32
	Screen                                         bool
}

type ktfWIPICImageSnapshot struct {
	Object, Body, Framebuffer, Source uint32
	FrameIndex                        uint32
}

type ktfWIPICMemorySnapshot struct {
	Base, Data, Size uint32
}

type ktfWIPICTimerSnapshot struct {
	Callback, Parameter uint32
	Deadline            uint64
	Active              bool
}

type ktfTaskSnapshot struct {
	Context                     []byte
	ExceptionFrame              uint32
	LastJavaMethod              string
	Done, PresentOnReturn       bool
	BestEffortPaint, WIPICTimer bool
	PaintCard, KeyCard          uint32
	LayoutOnReturn              uint32
	StartBlocker                int32
	ChildStartGrace             uint64
}

type ktfPendingJavaCallSnapshot struct {
	Instance   uint32
	Name       string
	Descriptor string
	Args       []uint32
}

type ktfTaskMapSnapshot struct {
	Key  uint32
	Task int32
}

type ktfDeferredCardsSnapshot struct {
	Task  int32
	Cards []uint32
}

type ktfDeferredShownSnapshot struct {
	Task  int32
	Cards []uint32
}

// ktfMetadataSnapshot contains guest-neutral encodings of adapter-owned
// handles and continuation metadata. Large mapped memories and the shared
// service container are encoded separately so they remain fixed-width binary
// fields instead of expanding in the metadata representation.
type ktfMetadataSnapshot struct {
	Started bool
	Exe     ktfExecutableSnapshot

	NextHostCall uint32
	HostCalls    []ktfHostCallSnapshot

	KnlInterface, JBInterface, WIPICInterface uint32
	MXUserMemInterface                        uint32
	IncrementalMemory                         []ktfIncrementalMemoryRegionSnapshot

	ImageServices, JavaAssetServices         map[uint32]shared.ServiceID
	FontServices, GraphicsServices           map[uint32]shared.ServiceID
	WIPICSurfaceServices, WIPICAssetServices map[uint32]shared.ServiceID
	WIPICTimerServices, ClipServices         map[uint32]shared.ServiceID
	DatabaseServices                         map[string]shared.ServiceID
	FileServices, WIPICFileServices          map[uint32]shared.ServiceID

	JavaClasses          map[string]uint32
	JavaStrings          map[uint32]string
	InternedStrings      map[string]uint32
	JavaClassObjs        map[uint32]uint32
	ClassObjTarget       map[uint32]uint32
	HostJavaClass        map[uint32]bool
	JavaClassInit        map[uint32]uint8
	JVMContext           uint32
	ExceptionContext     uint32
	JavaEnvironment      uint32
	JavaVTables          map[uint32]uint32
	JavaVTableCapacity   map[uint32]uint32
	JavaVTableClasses    map[uint32]uint32
	HostJavaVirtualSlots map[uint32]uint16
	NextHostVirtualSlot  uint16

	LastJavaMethod          string
	LastJavaReturn          uint32
	LastJavaJump            uint32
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
	UnimplementedJava       map[string]uint64
	LastUnimplementedJava   string

	RandomSeeds              map[uint32]uint64
	IntegerValues            map[uint32]int32
	LongValues               map[uint32]int64
	ThrowableMessages        map[uint32]uint32
	Dates                    map[uint32]int64
	TimeZones                map[uint32]ktfTimeZoneSnapshot
	CalendarZones            map[uint32]uint32
	Vectors                  map[uint32][]uint32
	VectorCapacities         map[uint32]uint32
	VectorCapacityIncrements map[uint32]uint32
	Hashtables               map[uint32]map[string]ktfHashtableEntrySnapshot
	Enumerations             map[uint32]ktfEnumerationSnapshot
	Clips                    map[uint32]ktfClipSnapshot
	MediaVolume              int32
	MediaMute                map[int32]bool
	MediaDefaultVolumes      map[int32]int32
	JavaCall                 ktfCallSnapshot
	Listeners                map[uint32]uint32
	LWCEventData             map[uint32]uint32
	LWCChildren              map[uint32][]uint32
	LWCMaxLengths            map[uint32]int32
	InputConstraints         map[uint32]int32
	InputListeners           map[uint32]uint32
	InputModes               map[uint32]int32
	InputSymbolBounds        map[uint32][4]int32
	LWCComponents            map[uint32]ktfLWCSnapshot
	Databases                map[uint32]string
	DatabaseStores           map[string]ktfDatabaseSnapshot
	DefaultRuntime           uint32
	DefaultDisplay           uint32
	MainJlet                 uint32
	EventQueue               uint32
	EventQueueEvents         []ktfJavaEvent
	EventHooks               map[uint32]uint32
	JletEventListeners       []uint32
	GrabbedKeys              map[int32]uint32
	SharedBuffers            map[string]uint32
	DisplayCards             map[uint32]uint32
	ThreadTargets            map[uint32]uint32
	CurrentThread            uint32
	StringBuffers            map[uint32]string
	StringBufferCapacities   map[uint32]uint32
	InputStreams             map[uint32]ktfInputStreamSnapshot
	InputTargets             map[uint32]uint32
	OutputStreams            map[uint32][]byte
	OutputTargets            map[uint32]uint32
	PrintStreamErrors        map[uint32]bool
	Files                    map[uint32]ktfFileSnapshot
	FileData                 map[string][]byte
	FileStreamTargets        map[uint32]uint32
	WIPI2IODevices           map[uint32]ktfWIPI2IODeviceSnapshot
	WIPI2SMSMessages         map[uint32][]byte
	WIPI2ResourceGroups      map[uint32]ktfWIPI2ResourceGroupSnapshot
	WIPI2Resources           map[string]map[string]ktfWIPI2ResourceSnapshot
	WIPI2Handset             ktfWIPI2HandsetSnapshot
	SystemInputStream        uint32
	SystemPrintStream        uint32
	HostReservedFieldClass   uint32
	SharedInputMethodHandler uint32

	Images                 []uint32
	AnimateImages          map[uint32]ktfAnimateImageSnapshot
	DefaultFont            uint32
	Graphics               map[uint32]ktfGraphicsSnapshot
	ScreenGraphics         uint32
	WIPICFramebuffers      map[uint32]ktfWIPICFramebufferSnapshot
	WIPICScreenFramebuffer uint32
	WIPICImages            map[uint32]ktfWIPICImageSnapshot
	WIPICResources         map[uint32][]byte
	WIPICResourceIDs       map[string]uint32
	WIPICMemory            map[uint32]ktfWIPICMemorySnapshot
	WIPICTimers            map[uint32]ktfWIPICTimerSnapshot
	WIPICSystemProperties  map[string]string
	WIPICFiles             map[uint32]ktfFileSnapshot
	NextWIPICFile          uint32
	WIPICDatabases         map[uint32]string
	NextWIPICDatabase      uint32

	DirtyCards            map[uint32]bool
	PaintInitializedCards map[uint32]bool
	PaintTasks            []ktfTaskMapSnapshot
	DeferredPaintCards    []ktfDeferredCardsSnapshot
	DeferredShownCards    []ktfDeferredShownSnapshot
	PresentCount          uint32
	TickMS                uint64

	NativeParameterBase uint32
	DeferThreads        bool
	YieldRequested      bool
	Tasks               []ktfTaskSnapshot
	PendingJavaCalls    []ktfPendingJavaCallSnapshot
	TaskCursor          int32
	ActiveTask          int32
	ActiveInstructions  uint64
	ExecutionDepth      int32
}

func WriteState(r *Runtime, backend cpu.Backend, started bool, writer *guest.StateWriter) error {
	return writeState(r, backend, started, writer, false)
}

func writeState(r *Runtime, backend cpu.Backend, started bool, writer *guest.StateWriter, externalClips bool) error {
	if r == nil {
		writer.U8(0)
		writer.Write([]byte{0, 0, 0})
		return nil
	}
	if r.executionDepth != 0 || r.activeTask != nil {
		return fmt.Errorf("save KTF state while an adapter continuation is active")
	}
	for index, task := range r.Tasks {
		if err := r.materializeTaskContext(task); err != nil {
			return fmt.Errorf("materialize KTF task %d context: %w", index, err)
		}
	}
	// The tables that describe Java objects are pruned only by a collection,
	// and one runs only when the heap fills. A title that makes many short-lived
	// objects in a large heap passes the saved-table limit long before that, so
	// drop the dead entries here rather than refuse the save (issue #660).
	for _, table := range r.weakTables() {
		if table.Len() > maxKTFStateEntries {
			r.collectJavaHeap()
			break
		}
	}
	for _, instance := range guest.SortedUint32Keys(r.Graphics) {
		if err := r.syncKTFGraphics(instance); err != nil {
			return fmt.Errorf(
				"sync KTF graphics 0x%08x before save: %w",
				instance,
				err,
			)
		}
	}
	serviceState, err := r.Services.MarshalBinary()
	if err != nil {
		return fmt.Errorf("save KTF shared services: %w", err)
	}
	metadata, err := snapshotKTFMetadata(r, started)
	if err != nil {
		return err
	}
	incremental := sortedKTFIncrementalHeaps(r)
	if err := validateKTFIncrementalMemory(
		metadata.IncrementalMemory,
		incremental,
	); err != nil {
		return fmt.Errorf("validate KTF incremental memory: %w", err)
	}
	if err := validateKTFMetadata(
		r,
		r.Services,
		r.ServiceOwner,
		metadata,
		externalClips,
	); err != nil {
		return fmt.Errorf("validate KTF adapter state: %w", err)
	}
	if err := validateKTFLocalSockets(r.Services, r.ServiceOwner, r.socketServices, metadata); err != nil {
		return fmt.Errorf("validate KTF local sockets: %w", err)
	}
	if err := validateWIPICSocketState(r.Services, r.ServiceOwner, r.socketServices, r.wipicSockets, r.pendingNetCallbacks); err != nil {
		return fmt.Errorf("validate KTF WIPI-C sockets: %w", err)
	}
	metadataBytes, err := shared.MarshalStateComponent(metadata)
	if err != nil {
		return fmt.Errorf("encode KTF adapter metadata: %w", err)
	}
	if len(metadataBytes) > int(maxKTFStateMetadata) {
		return fmt.Errorf(
			"save KTF adapter metadata: %d bytes exceeds limit",
			len(metadataBytes),
		)
	}
	if uint64(len(serviceState)) > uint64(^uint32(0)) {
		return fmt.Errorf("save KTF services: state is too large")
	}

	writer.U8(1)
	writer.Write([]byte{0, 0, 0})
	// Keep version 19 readable by older releases unless a legacy database
	// still needs its declared width from the next guest open.
	schema := ktfStateSchemaV19
	for name := range metadata.DatabaseStores {
		if r.DatabaseStores[name].widthInferred {
			schema = ktfStateSchemaV20
			break
		}
	}
	entries, receipts := r.smsInbox.snapshot()
	if len(receipts) != 0 {
		schema = ktfStateSchemaV21
	}
	if len(r.wipicSockets) != 0 || len(r.pendingNetCallbacks) != 0 {
		schema = ktfStateSchemaV22
	}
	if r.hasWIPICMediaState() {
		schema = ktfStateSchemaV23
	}
	if r.hasMNState() {
		schema = ktfStateSchema
	}
	writer.U32(schema)
	writer.U32(uint32(r.ServiceOwner))
	writer.String16(r.serviceName)
	writer.U32(uint32(len(serviceState)))
	writer.Write(serviceState)
	if err := guest.WriteMemoryState(writer, backend, HostBase, HostSize); err != nil {
		return fmt.Errorf("save KTF host memory: %w", err)
	}
	guest.WriteHeapAllocations(writer, r.Heap.Root().Allocations)
	if err := guest.WriteMemoryState(writer, backend, guest.HeapBase, guest.HeapSize); err != nil {
		return fmt.Errorf("save KTF heap memory: %w", err)
	}
	writer.U32(uint32(len(incremental)))
	for _, current := range incremental {
		writer.U32(current.Base)
		writer.U32(current.Size)
		allocations := make(map[uint32]uint32, len(current.Allocations))
		for _, block := range current.Allocations {
			allocations[block.Address] = block.Size
		}
		guest.WriteHeapAllocations(writer, allocations)
	}
	writer.U32(uint32(len(metadataBytes)))
	writer.Write(metadataBytes)
	writer.U32(uint32(len(r.Tasks)))
	for _, task := range r.Tasks {
		writer.U64(task.WakeAtMS)
	}
	if r.WipicScreenPending {
		writer.U8(1)
	} else {
		writer.U8(0)
	}
	writer.Write([]byte{0, 0, 0})
	// A parked java.util.Timer schedule carries what its Task will be given
	// once a slot frees. The pending-call snapshot has no room for it, so it
	// travels alongside, one entry per pending call.
	writer.U32(uint32(len(r.PendingJavaCalls)))
	for _, call := range r.PendingJavaCalls {
		if call.timer == nil {
			writer.U8(0)
			writer.Write([]byte{0, 0, 0})
			continue
		}
		writer.U8(1)
		if call.timer.fixedRate {
			writer.U8(1)
		} else {
			writer.U8(0)
		}
		writer.Write([]byte{0, 0})
		writer.U32(call.timer.owner)
		writer.U64(call.timer.periodMS)
		writer.U64(call.timer.deadlineMS)
		writer.U64(call.timer.wakeAtMS)
	}
	// An Image's service surface is a mirror the host draws through, and the
	// mirror budget drops the ones a title has moved on from, so the surface
	// store is no longer where every Image's pixels can be read back from.
	// The Images without one carry their own.
	mirrorless := mirrorlessKTFImages(r)
	writer.U32(uint32(len(mirrorless)))
	for _, object := range mirrorless {
		bounds := r.images[object].Bounds()
		writer.U32(object)
		writer.U32(uint32(bounds.Dx()))
		writer.U32(uint32(bounds.Dy()))
		pixels := ktfRGBABytes(r.images[object])
		writer.U32(uint32(len(pixels)))
		writer.Write(pixels)
	}
	// Which java/lang/Thread each task runs. Thread.currentThread() answers
	// with it, so a restored session has to keep the identity a title checks
	// its own worker against.
	for _, task := range r.Tasks {
		writer.U32(task.javaThread)
	}
	// The input-method provider returns a stable pointer to its static mode
	// table, so preserve that identity across save/restore.
	writer.U32(r.wipicInputModes)
	// Thread.join() is a scheduler wait rather than guest heap state.
	for _, task := range r.Tasks {
		writer.U32(task.joinThread)
	}
	// Object.wait() is also scheduler state, including indefinite waits whose
	// WakeAtMS is zero.
	for _, task := range r.Tasks {
		writer.U32(task.monitorWait)
	}
	for _, word := range r.wipicInput.words() {
		writer.U32(word)
	}
	aliases := make([]uint32, 0)
	for instance, clip := range r.clips {
		if clip != nil && clip.bufferArray != 0 {
			aliases = append(aliases, instance)
		}
	}
	sort.Slice(aliases, func(i, j int) bool { return aliases[i] < aliases[j] })
	writer.U32(uint32(len(aliases)))
	for _, instance := range aliases {
		clip := r.clips[instance]
		writer.U32(instance)
		writer.U32(clip.bufferArray)
		writer.U32(uint32(clip.bufferFront))
	}
	writer.U32(uint32(len(r.socketServices)))
	for _, object := range guest.SortedUint32Keys(r.socketServices) {
		writer.U32(object)
		writer.U64(uint64(r.socketServices[object]))
	}
	if err := r.writeJavaTimerState(writer); err != nil {
		return err
	}
	// A callSerially Runnable still waiting for its paint.
	for _, task := range r.Tasks {
		writer.U32(uint32(r.taskIndexOf(task.serialAfter)))
	}
	r.writeSMSState(writer, entries)
	if schema > ktfStateSchemaV19 {
		for _, name := range guest.SortedStringKeys(metadata.DatabaseStores) {
			if r.DatabaseStores[name].widthInferred {
				writer.U8(1)
			} else {
				writer.U8(0)
			}
		}
	}
	if schema > ktfStateSchemaV20 {
		writer.U8(uint8(len(receipts)))
		for _, receipt := range receipts {
			writer.Write(receipt[:])
		}
	}
	if schema > ktfStateSchemaV21 {
		r.writeWIPICSocketState(writer)
	}
	if schema > ktfStateSchemaV22 {
		r.writeWIPICMediaState(writer)
	}
	if schema > ktfStateSchemaV23 {
		r.writeMNState(writer)
	}
	return nil
}

// taskIndexOf names a task something still waits on by its slot in the task
// table, or -1 once it has finished or left the table.
func (r *Runtime) taskIndexOf(task *Task) int32 {
	if task == nil || task.Done {
		return -1
	}
	for index, candidate := range r.Tasks {
		if candidate == task {
			return int32(index)
		}
	}
	return -1
}

// WriteEmbeddedJavaState serializes a Java host sharing its address space with
// another adapter. The host scans that adapter's mapped sections for GC roots,
// but those sections are not heaps managed by KTF. The ordinary KTF state
// format pairs every scanned region with heap metadata, so add empty metadata
// for these sections while writing and discard it again afterward.
func WriteEmbeddedJavaState(r *Runtime, backend cpu.Backend, writer *guest.StateWriter) error {
	if r == nil {
		return fmt.Errorf("save embedded Java state: runtime is absent")
	}
	original := r.incrementalHeaps
	originalTick := r.TickMS
	r.TickMS = uint64(r.Services.Clock.Monotonic() / 1_000_000)
	defer func() { r.TickMS = originalTick }()
	withSections := make(map[uint32]*guest.Heap, len(original)+len(r.incrementalMemory))
	for base, heap := range original {
		withSections[base] = heap
	}
	for _, region := range r.incrementalMemory {
		if withSections[region.base] == nil {
			heap := guest.NewHeap(r.CPU, region.base, region.size)
			withSections[region.base] = &heap
		}
	}
	r.incrementalHeaps = withSections
	defer func() { r.incrementalHeaps = original }()
	return writeState(r, backend, false, writer, true)
}

// EmbeddedHeapBases identifies actual KTF-managed regions. A shared Java host
// also scans its parent adapter's sections, which WriteEmbeddedJavaState adds
// as empty placeholder heaps solely to satisfy the KTF state format.
func (r *Runtime) EmbeddedHeapBases() []uint32 {
	return guest.SortedUint32Keys(r.incrementalHeaps)
}

// mirrorlessKTFImages lists, in a stable order, the Images whose pixels no
// service surface holds.
func mirrorlessKTFImages(r *Runtime) []uint32 {
	objects := make([]uint32, 0, len(r.images))
	for _, object := range guest.SortedUint32Keys(r.images) {
		if r.imageServices[object] == 0 {
			objects = append(objects, object)
		}
	}
	return objects
}

func ParseState(r *Runtime,
	decoder *guest.StateDecoder,
) (*SavedState, error) {
	return parseState(r, decoder, false)
}

func ParseEmbeddedJavaState(r *Runtime,
	decoder *guest.StateDecoder,
) (*SavedState, error) {
	return parseState(r, decoder, true)
}

func parseState(r *Runtime,
	decoder *guest.StateDecoder,
	externalClips bool,
) (*SavedState, error) {
	present := decoder.U8()
	decoder.Reserved(3)
	if present > 1 {
		return nil, decoder.Fail("invalid KTF state presence")
	}
	if present == 0 {
		if r != nil {
			return nil, decoder.Fail("KTF state component is missing")
		}
		return nil, nil
	}
	if r == nil {
		return nil, decoder.Fail("unexpected KTF state component")
	}
	schema := decoder.U32()
	if schema < ktfStateSchemaV2 || schema > ktfStateSchema {
		return nil, decoder.Fail(fmt.Sprintf("unsupported KTF state schema %d", schema))
	}
	owner := shared.OwnerID(decoder.U32())
	name := decoder.String16()
	serviceSize := decoder.U32()
	if uint64(serviceSize) > shared.MaxServicesStateBytes {
		return nil, decoder.Fail("KTF shared service state exceeds limit")
	}
	serviceData := decoder.Bytes(int(serviceSize))
	candidate, err := shared.NewServices(shared.Config{})
	if err != nil {
		return nil, decoder.Fail(fmt.Sprintf("initialize KTF service candidate: %v", err))
	}
	networkSchema, err := candidate.UnmarshalBinaryWithNetworkSchema(serviceData)
	if err != nil {
		return nil, decoder.Fail(fmt.Sprintf("invalid KTF shared Services: %v", err))
	}
	// Two writers used schema 18. The mainline writer tracked image ownership
	// with network schema 3. The SMS writer used network schema 4 and appended
	// the inbox, but still recorded borrowed image IDs.
	// No schema-18 writer used a later network schema, so anything past 3 is
	// that branch.
	smsBranchV18 := schema == ktfStateSchemaV18 && networkSchema >= 4
	if owner != r.ServiceOwner || name != r.serviceName ||
		!reflect.DeepEqual(candidate.Config, r.serviceConfig) {
		return nil, decoder.Fail("KTF service identity or configuration mismatch")
	}
	adapter, err := candidate.Coordinator.Adapter(owner)
	if err != nil || adapter.Name != name {
		return nil, decoder.Fail("KTF coordinator adapter mismatch")
	}
	hostMemory := append([]byte(nil), decoder.Bytes(int(HostSize))...)
	heapAllocations, err := guest.ReadHeapAllocations(
		decoder,
		guest.HeapBase,
		guest.HeapSize,
	)
	if err != nil {
		return nil, err
	}
	heapMemory := append([]byte(nil), decoder.Bytes(int(guest.HeapSize))...)
	incrementalCount := decoder.U32()
	if incrementalCount > maxKTFStateEntries {
		return nil, decoder.Fail("KTF incremental heap count exceeds limit")
	}
	incremental := make([]ktfIncrementalHeapSnapshot, 0, incrementalCount)
	var previousBase uint32
	for index := uint32(0); index < incrementalCount; index++ {
		base, size := decoder.U32(), decoder.U32()
		if size == 0 || (index != 0 && base <= previousBase) {
			return nil, decoder.Fail("invalid KTF incremental heap geometry")
		}
		blocks, readErr := guest.ReadHeapAllocations(decoder, base, size)
		if readErr != nil {
			return nil, readErr
		}
		current := ktfIncrementalHeapSnapshot{Base: base, Size: size}
		for _, block := range blocks {
			current.Allocations = append(current.Allocations, heapBlockSnapshot{
				Address: block.Address,
				Size:    block.Size,
			})
		}
		incremental = append(incremental, current)
		previousBase = base
	}
	metadataSize := decoder.U32()
	if metadataSize > maxKTFStateMetadata {
		return nil, decoder.Fail("KTF adapter metadata exceeds limit")
	}
	metadataBytes := decoder.Bytes(int(metadataSize))
	var metadata ktfMetadataSnapshot
	if err := shared.UnmarshalStateComponent(metadataBytes, &metadata); err != nil {
		return nil, decoder.Fail(fmt.Sprintf("invalid KTF adapter metadata: %v", err))
	}
	if schema <= ktfStateSchemaV17 || smsBranchV18 {
		// These saves also recorded borrowed and already-freed IDs. They
		// cannot establish ownership of the allocation currently at that ID.
		for object, image := range metadata.WIPICImages {
			image.Source = 0
			metadata.WIPICImages[object] = image
		}
	}
	if err := validateKTFIncrementalMemory(metadata.IncrementalMemory, incremental); err != nil {
		return nil, decoder.Fail(fmt.Sprintf("invalid KTF incremental memory graph: %v", err))
	}
	if err := validateKTFMetadata(r, candidate, owner, metadata, externalClips); err != nil {
		return nil, decoder.Fail(fmt.Sprintf("invalid KTF adapter graph: %v", err))
	}
	var taskWakeAtMS []uint64
	if schema >= ktfStateSchemaV3 {
		taskCount := decoder.U32()
		if taskCount > maxKTFStateEntries ||
			int(taskCount) != len(metadata.Tasks) {
			return nil, decoder.Fail("KTF sleeping task count differs")
		}
		taskWakeAtMS = make([]uint64, taskCount)
		for index := range taskWakeAtMS {
			taskWakeAtMS[index] = decoder.U64()
		}
	}
	var wipicScreenPending bool
	if schema >= ktfStateSchemaV4 {
		pending := decoder.U8()
		decoder.Reserved(3)
		if pending > 1 {
			return nil, decoder.Fail("invalid pending KTF WIPI-C screen state")
		}
		wipicScreenPending = pending != 0
		if wipicScreenPending && metadata.WIPICScreenFramebuffer == 0 {
			return nil, decoder.Fail(
				"pending KTF WIPI-C screen state has no framebuffer",
			)
		}
	}
	var pendingTimers []*ktfPendingTimer
	if schema >= ktfStateSchemaV5 {
		count := decoder.U32()
		if count > maxKTFStateEntries ||
			int(count) != len(metadata.PendingJavaCalls) {
			return nil, decoder.Fail("KTF pending timer count differs")
		}
		pendingTimers = make([]*ktfPendingTimer, count)
		for index := range pendingTimers {
			present := decoder.U8()
			fixedRate := decoder.U8()
			decoder.Reserved(2)
			if present > 1 || fixedRate > 1 {
				return nil, decoder.Fail("invalid KTF pending timer state")
			}
			if present == 0 {
				if fixedRate != 0 {
					return nil, decoder.Fail("invalid KTF pending timer state")
				}
				continue
			}
			pendingTimers[index] = &ktfPendingTimer{
				fixedRate: fixedRate != 0,
			}
			pendingTimers[index].owner = decoder.U32()
			pendingTimers[index].periodMS = decoder.U64()
			pendingTimers[index].deadlineMS = decoder.U64()
			pendingTimers[index].wakeAtMS = decoder.U64()
		}
	}
	imagePixels := make(map[uint32]*image.RGBA)
	if schema >= ktfStateSchemaV6 {
		count := decoder.U32()
		if count > maxKTFStateEntries {
			return nil, decoder.Fail("KTF saved image count exceeds limit")
		}
		for index := uint32(0); index < count; index++ {
			object := decoder.U32()
			width := decoder.U32()
			height := decoder.U32()
			size := decoder.U32()
			if decoder.Err != nil {
				return nil, decoder.Err
			}
			if object == 0 || width == 0 || height == 0 ||
				width > maxKTFStateImageEdge ||
				height > maxKTFStateImageEdge ||
				size != width*height*4 {
				return nil, decoder.Fail(
					fmt.Sprintf("invalid saved KTF image 0x%08x", object),
				)
			}
			if _, duplicate := imagePixels[object]; duplicate {
				return nil, decoder.Fail(
					fmt.Sprintf("duplicate saved KTF image 0x%08x", object),
				)
			}
			pixels := decoder.Bytes(int(size))
			if decoder.Err != nil {
				return nil, decoder.Err
			}
			restored := image.NewRGBA(
				image.Rect(0, 0, int(width), int(height)),
			)
			copy(restored.Pix, pixels)
			imagePixels[object] = restored
		}
	}
	taskThreads := make([]uint32, 0, len(metadata.Tasks))
	if schema >= ktfStateSchemaV7 {
		for range metadata.Tasks {
			taskThreads = append(taskThreads, decoder.U32())
		}
		if decoder.Err != nil {
			return nil, decoder.Err
		}
	}
	wipicInputModes := uint32(0)
	if schema >= ktfStateSchemaV8 {
		wipicInputModes = decoder.U32()
		if decoder.Err != nil {
			return nil, decoder.Err
		}
	}
	var taskJoinThreads []uint32
	if schema >= ktfStateSchemaV9 {
		taskJoinThreads = make([]uint32, len(metadata.Tasks))
		for index := range taskJoinThreads {
			taskJoinThreads[index] = decoder.U32()
		}
		if decoder.Err != nil {
			return nil, decoder.Err
		}
	}
	var taskMonitorWait []uint32
	if schema >= ktfStateSchemaV10 {
		taskMonitorWait = make([]uint32, len(metadata.Tasks))
		for index := range taskMonitorWait {
			taskMonitorWait[index] = decoder.U32()
		}
		if decoder.Err != nil {
			return nil, decoder.Err
		}
	}
	var input ktfWIPICInputState
	if schema >= 13 {
		var words [11]uint32
		for i := range words {
			words[i] = decoder.U32()
		}
		if decoder.Err != nil {
			return nil, decoder.Err
		}
		var err error
		input, err = ktfWIPICInputFromWords(words)
		if err != nil {
			return nil, decoder.Fail(err.Error())
		}
	}
	clipBuffers := make(map[uint32]ktfClipBufferSnapshot)
	if schema >= 14 {
		count := decoder.U32()
		if count > uint32(len(metadata.Clips)) {
			return nil, decoder.Fail("retained clip count exceeds clips")
		}
		var previous uint32
		for i := uint32(0); i < count; i++ {
			instance, array, front := decoder.U32(), decoder.U32(), decoder.U32()
			clip, exists := metadata.Clips[instance]
			if decoder.Err != nil {
				return nil, decoder.Err
			}
			if !exists || instance == 0 || (i > 0 && instance <= previous) || array == 0 || !clip.BufferSet || clip.Capacity < 0 || uint64(len(clip.Data)) > uint64(clip.Capacity) || (clip.Capacity == 0 && front != 0) || (clip.Capacity > 0 && front >= uint32(clip.Capacity)) {
				return nil, decoder.Fail("invalid retained clip geometry")
			}
			clipBuffers[instance] = ktfClipBufferSnapshot{Array: array, Front: front}
			previous = instance
		}
	}
	savedImages := make(map[uint32]bool, len(metadata.Images))
	for _, object := range metadata.Images {
		savedImages[object] = true
		_, carried := imagePixels[object]
		if metadata.ImageServices[object] == 0 && !carried {
			return nil, decoder.Fail(fmt.Sprintf(
				"KTF image 0x%08x has neither a surface nor pixels",
				object,
			))
		}
		if metadata.ImageServices[object] != 0 && carried {
			return nil, decoder.Fail(fmt.Sprintf(
				"KTF image 0x%08x is saved twice",
				object,
			))
		}
	}
	for object := range imagePixels {
		if !savedImages[object] {
			return nil, decoder.Fail(fmt.Sprintf(
				"saved KTF image 0x%08x belongs to no Image",
				object,
			))
		}
	}
	sockets := make(map[uint32]shared.ServiceID)
	if schema >= 15 {
		count := decoder.U32()
		if count > maxKTFStateEntries {
			return nil, decoder.Fail("KTF socket mapping quota")
		}
		var previous uint32
		for i := uint32(0); i < count; i++ {
			object, id := decoder.U32(), shared.ServiceID(decoder.U64())
			if decoder.Err != nil {
				return nil, decoder.Err
			}
			if object == 0 || (i > 0 && object <= previous) {
				return nil, decoder.Fail("noncanonical KTF socket mappings")
			}
			sockets[object], previous = id, object
		}
		if err := validateKTFLocalSockets(candidate, owner, sockets, metadata); err != nil {
			return nil, decoder.Fail("invalid KTF socket mappings")
		}
	}
	var javaTimers *ktfJavaTimersSnapshot
	if schema >= 16 {
		javaTimers, err = readJavaTimerState(decoder, metadata.Tasks)
		if err != nil {
			return nil, err
		}
	}
	var taskSerialAfter []int32
	if schema >= 17 {
		taskSerialAfter = make([]int32, len(metadata.Tasks))
		for index := range taskSerialAfter {
			after := int32(decoder.U32())
			if after < -1 || after >= int32(len(metadata.Tasks)) ||
				after == int32(index) {
				return nil, decoder.Fail("invalid KTF serial task order")
			}
			taskSerialAfter[index] = after
		}
		if decoder.Err != nil {
			return nil, decoder.Err
		}
	}
	var smsEntries []smsEntry
	var smsReader uint32
	var smsCursor int
	if schema > ktfStateSchemaV18 || smsBranchV18 {
		smsEntries, smsReader, smsCursor, err = readSMSState(decoder, metadata)
		if err != nil {
			return nil, err
		}
	}
	var inferredWidths map[string]bool
	if schema > ktfStateSchemaV19 {
		inferredWidths = make(map[string]bool)
		for _, name := range guest.SortedStringKeys(metadata.DatabaseStores) {
			switch decoder.U8() {
			case 0:
			case 1:
				inferredWidths[name] = true
			default:
				return nil, decoder.Fail("invalid KTF database width flag")
			}
		}
	}
	var receipts [][32]byte
	if schema > ktfStateSchemaV20 {
		seen := make(map[[32]byte]bool)
		for range int(decoder.U8()) {
			var receipt [32]byte
			copy(receipt[:], decoder.Bytes(32))
			if receipt == ([32]byte{}) || seen[receipt] {
				return nil, decoder.Fail("invalid virtual SMS receipt")
			}
			seen[receipt] = true
			receipts = append(receipts, receipt)
		}
	}
	var wipicSockets map[uint32]ktfWIPICSocket
	var netCallbacks []ktfPendingNetCallback
	if schema > ktfStateSchemaV21 {
		wipicSockets, netCallbacks, err = readWIPICSocketState(decoder, candidate, owner, sockets)
		if err != nil {
			return nil, err
		}
	}
	var media ktfWIPICMediaState
	if schema > ktfStateSchemaV22 {
		media, err = readWIPICMediaState(decoder, candidate, owner)
		if err != nil {
			return nil, err
		}
	}
	var mn ktfMNState
	if schema > ktfStateSchemaV23 {
		mn, err = readMNState(decoder)
		if err != nil {
			return nil, err
		}
	}
	resolvedCalls, err := resolveKTFHostCalls(r, metadata.HostCalls)
	if err != nil {
		return nil, decoder.Fail(fmt.Sprintf("invalid KTF host-call graph: %v", err))
	}
	if decoder.Err != nil {
		return nil, decoder.Err
	}
	return &SavedState{
		inferredWidths:     inferredWidths,
		socketServices:     sockets,
		wipicSockets:       wipicSockets,
		netCallbacks:       netCallbacks,
		media:              media,
		mn:                 mn,
		clipBuffers:        clipBuffers,
		owner:              owner,
		name:               name,
		Services:           candidate,
		hostMemory:         hostMemory,
		heapMemory:         heapMemory,
		heapAllocations:    heapAllocations,
		incrementalHeaps:   incremental,
		metadata:           metadata,
		smsEntries:         smsEntries,
		smsReceipts:        receipts,
		smsReader:          smsReader,
		smsCursor:          smsCursor,
		taskWakeAtMS:       taskWakeAtMS,
		pendingTimers:      pendingTimers,
		javaTimers:         javaTimers,
		WipicScreenPending: wipicScreenPending,
		resolvedHostCalls:  resolvedCalls,
		imagePixels:        imagePixels,
		taskThreads:        taskThreads,
		taskJoinThreads:    taskJoinThreads,
		taskMonitorWait:    taskMonitorWait,
		taskSerialAfter:    taskSerialAfter,
		wipicInputModes:    wipicInputModes,
		wipicInput:         input,
	}, nil
}

func snapshotKTFMetadata(
	r *Runtime,
	started bool,
) (ktfMetadataSnapshot, error) {
	taskIndices := make(map[*Task]int32, len(r.Tasks))
	for index, task := range r.Tasks {
		if task == nil {
			return ktfMetadataSnapshot{}, fmt.Errorf(
				"save KTF state: task %d is nil",
				index,
			)
		}
		taskIndices[task] = int32(index)
	}
	taskIndex := func(task *Task) (int32, error) {
		if task == nil {
			return -1, nil
		}
		index, ok := taskIndices[task]
		if !ok {
			return -1, fmt.Errorf("task pointer is outside the task table")
		}
		return index, nil
	}
	incrementalMemory := make(
		[]ktfIncrementalMemoryRegionSnapshot,
		len(r.incrementalMemory),
	)
	for index, region := range r.incrementalMemory {
		incrementalMemory[index] = ktfIncrementalMemoryRegionSnapshot{
			Base: region.base,
			Size: region.size,
		}
	}
	sort.Slice(incrementalMemory, func(i, j int) bool {
		return incrementalMemory[i].Base < incrementalMemory[j].Base
	})

	meta := ktfMetadataSnapshot{
		Started: started,
		Exe: ktfExecutableSnapshot{
			WipiExeAddress:      r.Exe.WipiExeAddress,
			ExeInterfaceAddress: r.Exe.ExeInterfaceAddress,
			FunctionsAddress:    r.Exe.FunctionsAddress,
			Name:                r.Exe.Name,
			ExecutableInit:      r.Exe.ExecutableInit,
			InterfaceInit:       r.Exe.InterfaceInit,
			GetDefaultDLL:       r.Exe.GetDefaultDLL,
			GetClass:            r.Exe.GetClass,
			InterfaceUnknown2:   r.Exe.InterfaceUnknown2,
			InterfaceUnknown3:   r.Exe.InterfaceUnknown3,
		},
		NextHostCall: r.nextHostCall,

		KnlInterface:       r.knlInterface,
		JBInterface:        r.jbInterface,
		WIPICInterface:     r.wipicInterface,
		MXUserMemInterface: r.mxUserMemInterface,
		IncrementalMemory:  incrementalMemory,

		ImageServices:        guest.CloneMap(r.imageServices),
		JavaAssetServices:    guest.CloneMap(r.javaAssetServices),
		FontServices:         guest.CloneMap(r.FontServices),
		GraphicsServices:     guest.CloneMap(r.GraphicsServices),
		WIPICSurfaceServices: guest.CloneMap(r.wipicSurfaceServices),
		WIPICAssetServices:   guest.CloneMap(r.wipicAssetServices),
		WIPICTimerServices:   guest.CloneMap(r.wipicTimerServices),
		ClipServices:         guest.CloneMap(r.clipServices),
		DatabaseServices:     guest.CloneMap(r.DatabaseServices),
		FileServices:         guest.CloneMap(r.fileServices),
		WIPICFileServices:    guest.CloneMap(r.wipicFileServices),

		JavaClasses:          guest.CloneMap(r.JavaClasses),
		JavaStrings:          guest.CloneMap(r.JavaStrings),
		InternedStrings:      guest.CloneMap(r.internedStrings),
		JavaClassObjs:        guest.CloneMap(r.javaClassObjs),
		ClassObjTarget:       guest.CloneMap(r.classObjTarget),
		HostJavaClass:        guest.CloneMap(r.hostJavaClass),
		JavaClassInit:        guest.CloneMap(r.javaClassInit),
		JVMContext:           r.JvmContext,
		ExceptionContext:     r.exceptionContext,
		JavaEnvironment:      r.javaEnvironment,
		JavaVTables:          guest.CloneMap(r.javaVTables),
		JavaVTableCapacity:   guest.CloneMap(r.javaVTableCapacity),
		JavaVTableClasses:    guest.CloneMap(r.javaVTableClasses),
		HostJavaVirtualSlots: guest.CloneMap(r.hostJavaVirtualSlots),
		NextHostVirtualSlot:  r.nextHostVirtualSlot,

		LastJavaMethod:          r.LastJavaMethod,
		LastJavaReturn:          r.LastJavaReturn,
		LastJavaJump:            r.lastJavaJump,
		LastJavaCallLR:          r.LastJavaCallLR,
		FirstJavaThrowName:      r.FirstJavaThrowName,
		FirstJavaThrowRegisters: append([]uint32(nil), r.FirstJavaThrowRegisters...),
		FirstJavaThrowSP:        r.FirstJavaThrowSP,
		FirstJavaThrowStack:     append([]uint32(nil), r.FirstJavaThrowStack...),
		LastJavaThrowName:       r.LastJavaThrowName,
		LastJavaThrowRegisters:  append([]uint32(nil), r.LastJavaThrowRegisters...),
		LastJavaThrowSP:         r.LastJavaThrowSP,
		LastJavaThrowStack:      append([]uint32(nil), r.LastJavaThrowStack...),
		JavaReturnHigh:          r.JavaReturnHigh,
		JavaExceptionFrames:     append([]string(nil), r.JavaExceptionFrames...),
		UnimplementedJava:       guest.CloneMap(r.UnimplementedJava),
		LastUnimplementedJava:   r.LastUnimplementedJava,

		RandomSeeds:              guest.CloneMap(r.randomSeeds),
		IntegerValues:            guest.CloneMap(r.integerValues),
		LongValues:               guest.CloneMap(r.longValues),
		ThrowableMessages:        guest.CloneMap(r.throwableMessages),
		Dates:                    guest.CloneMap(r.dates),
		CalendarZones:            guest.CloneMap(r.calendarZones),
		Vectors:                  guest.CloneSliceMap(r.Vectors),
		VectorCapacities:         guest.CloneMap(r.vectorCapacities),
		VectorCapacityIncrements: guest.CloneMap(r.vectorCapacityIncrements),
		MediaVolume:              r.mediaVolume,
		MediaMute:                guest.CloneMap(r.mediaMute),
		MediaDefaultVolumes:      guest.CloneMap(r.mediaDefaultVolumes),
		Listeners:                guest.CloneMap(r.listeners),
		LWCEventData:             guest.CloneMap(r.lwcEventData),
		LWCChildren:              guest.CloneSliceMap(r.lwcChildren),
		LWCMaxLengths:            guest.CloneMap(r.lwcMaxLengths),
		InputConstraints:         guest.CloneMap(r.inputConstraints),
		InputListeners:           guest.CloneMap(r.inputListeners),
		InputModes:               guest.CloneMap(r.inputModes),
		InputSymbolBounds:        guest.CloneMap(r.inputSymbolBounds),
		DefaultRuntime:           r.defaultRuntime,
		DefaultDisplay:           r.DefaultDisplay,
		MainJlet:                 r.MainJlet,
		EventQueue:               r.eventQueue,
		EventQueueEvents:         append([]ktfJavaEvent(nil), r.eventQueueEvents...),
		EventHooks:               guest.CloneMap(r.eventHooks),
		JletEventListeners:       append([]uint32(nil), r.jletEventListeners...),
		GrabbedKeys:              guest.CloneMap(r.grabbedKeys),
		SharedBuffers:            guest.CloneMap(r.sharedBuffers),
		DisplayCards:             guest.CloneMap(r.DisplayCards),
		ThreadTargets:            guest.CloneMap(r.ThreadTargets),
		CurrentThread:            r.currentThread,
		StringBuffers:            guest.CloneMap(r.stringBuffers),
		StringBufferCapacities:   guest.CloneMap(r.stringBufferCaps),
		InputTargets:             guest.CloneMap(r.inputTargets),
		OutputStreams:            guest.CloneSliceMap(r.outputStreams),
		OutputTargets:            guest.CloneMap(r.outputTargets),
		PrintStreamErrors:        guest.CloneMap(r.printStreamErrors),
		FileData:                 guest.CloneSliceMap(r.FileData),
		FileStreamTargets:        guest.CloneMap(r.fileStreamTargets),
		WIPI2IODevices:           snapshotWIPI2IODevices(r.wipi2IODevices),
		WIPI2SMSMessages:         guest.CloneSliceMap(r.wipi2SMSMessages),
		WIPI2ResourceGroups:      snapshotWIPI2ResourceGroups(r.wipi2ResourceGroups),
		WIPI2Resources:           snapshotWIPI2Resources(r.wipi2Resources),
		WIPI2Handset:             snapshotWIPI2Handset(r),
		SystemInputStream:        r.systemInputStream,
		SystemPrintStream:        r.systemPrintStream,
		HostReservedFieldClass:   r.hostReservedFieldClass,
		SharedInputMethodHandler: r.sharedInputMethodHandler,

		DefaultFont:            r.defaultFont,
		AnimateImages:          snapshotKTFAnimateImages(r.animateImages),
		ScreenGraphics:         r.ScreenGraphics,
		WIPICScreenFramebuffer: r.WipicScreenFramebuffer,
		WIPICResources:         guest.CloneSliceMap(r.wipicResources),
		WIPICResourceIDs:       guest.CloneMap(r.wipicResourceIDs),
		WIPICSystemProperties:  guest.CloneMap(r.wipicSystemProperties),
		NextWIPICFile:          r.nextWIPICFile,
		WIPICDatabases:         guest.CloneMap(r.wipicDatabases),
		NextWIPICDatabase:      r.nextWIPICDatabase,

		DirtyCards:            guest.CloneMap(r.dirtyCards),
		PaintInitializedCards: guest.CloneMap(r.paintInitializedCards),
		PresentCount:          r.PresentCount,
		TickMS:                r.TickMS,

		NativeParameterBase: r.NativeParameterBase,
		DeferThreads:        r.DeferThreads,
		YieldRequested:      r.yieldRequested,
		TaskCursor:          int32(r.taskCursor),
		ActiveTask:          -1,
		ActiveInstructions:  r.ActiveInstructions,
		ExecutionDepth:      int32(r.executionDepth),
		JavaCall: ktfCallSnapshot{
			State: uint8(r.javaCall.state), Number: r.javaCall.number,
			RequestSequence: r.javaCall.requestSequence, PPP: r.javaCall.ppp,
		},
	}
	if r.activeTask != nil {
		index, err := taskIndex(r.activeTask)
		if err != nil {
			return ktfMetadataSnapshot{}, fmt.Errorf("save KTF active task: %w", err)
		}
		meta.ActiveTask = index
	}
	meta.TimeZones = make(map[uint32]ktfTimeZoneSnapshot, len(r.timeZones))
	for instance, zone := range r.timeZones {
		meta.TimeZones[instance] = ktfTimeZoneSnapshot{
			ID: zone.id, RawOffset: zone.rawOffset, Daylight: zone.daylight,
			StartYear: zone.startYear, StartMonth: zone.startMonth,
			StartWeek: zone.startWeek, StartDayOfWeek: zone.startDayOfWeek,
			StartTime: zone.startTime, EndMonth: zone.endMonth,
			EndWeek: zone.endWeek, EndDayOfWeek: zone.endDayOfWeek,
			EndTime: zone.endTime,
		}
	}

	hostAddresses := guest.SortedUint32Keys(r.hostCalls)
	meta.HostCalls = make([]ktfHostCallSnapshot, 0, len(hostAddresses))
	for _, address := range hostAddresses {
		meta.HostCalls = append(meta.HostCalls, ktfHostCallSnapshot{
			Address: address,
			Name:    r.hostCalls[address].name,
		})
	}

	meta.Hashtables = make(
		map[uint32]map[string]ktfHashtableEntrySnapshot,
		len(r.hashtables),
	)
	for instance, table := range r.hashtables {
		saved := make(map[string]ktfHashtableEntrySnapshot, len(table))
		for key, entry := range table {
			saved[key] = ktfHashtableEntrySnapshot{
				Key: entry.key, Value: entry.value,
			}
		}
		meta.Hashtables[instance] = saved
	}
	meta.Enumerations = make(
		map[uint32]ktfEnumerationSnapshot,
		len(r.enumerations),
	)
	for instance, enumeration := range r.enumerations {
		if enumeration == nil {
			continue
		}
		meta.Enumerations[instance] = ktfEnumerationSnapshot{
			Values: append([]uint32(nil), enumeration.values...),
			Index:  enumeration.index,
		}
	}
	meta.Clips = make(map[uint32]ktfClipSnapshot, len(r.clips))
	for instance, clip := range r.clips {
		if clip == nil {
			continue
		}
		meta.Clips[instance] = ktfClipSnapshot{
			Volume: clip.volume, Listener: clip.listener,
			Playing: clip.playing, Capacity: int32(clip.capacity),
			BufferSet: clip.bufferSet, Data: append([]byte(nil), clip.data...),
			CameraMode: clip.cameraMode, CameraProperty: clip.cameraProperty,
			CameraRect: clip.cameraRect, OEMDisplay: clip.oemDisplay,
			Preview: clip.preview, StopTime: clip.stopTime,
			MediaModeValues: guest.CloneMap(clip.mediaModeValues),
			WaterMark:       clip.waterMark, WaterMarkActive: clip.waterMarkActive,
		}
	}
	meta.LWCComponents = make(map[uint32]ktfLWCSnapshot, len(r.lwcComponents))
	for instance, component := range r.lwcComponents {
		if component != nil {
			meta.LWCComponents[instance] = snapshotKTFLWC(component)
		}
	}
	meta.DatabaseStores = make(
		map[string]ktfDatabaseSnapshot,
		len(r.DatabaseStores),
	)
	for name, database := range r.DatabaseStores {
		if database != nil {
			meta.DatabaseStores[name] = snapshotKTFDatabase(database)
		}
	}
	meta.Databases = make(map[uint32]string, len(r.databases))
	for instance, database := range r.databases {
		if database != nil {
			meta.Databases[instance] = database.Name
		}
	}
	meta.InputStreams = make(
		map[uint32]ktfInputStreamSnapshot,
		len(r.inputStreams),
	)
	for instance, stream := range r.inputStreams {
		if stream != nil {
			meta.InputStreams[instance] = ktfInputStreamSnapshot{
				Data:     append([]byte(nil), stream.data...),
				Position: stream.position,
				Mark:     stream.mark,
			}
		}
	}
	meta.Files = snapshotKTFFiles(r.files)
	meta.WIPICFiles = snapshotKTFFiles(r.wipicFiles)

	meta.Images = guest.SortedUint32Keys(r.images)
	meta.Graphics = make(map[uint32]ktfGraphicsSnapshot, len(r.Graphics))
	for instance, graphics := range r.Graphics {
		if graphics == nil {
			continue
		}
		target, screen, err := ktfGraphicsTarget(r, graphics.Target)
		if err != nil {
			return ktfMetadataSnapshot{}, fmt.Errorf(
				"save KTF graphics 0x%08x: %w",
				instance,
				err,
			)
		}
		meta.Graphics[instance] = ktfGraphicsSnapshot{
			Target: target,
			Screen: screen,
			Clip: [4]int32{
				int32(graphics.clip.Min.X),
				int32(graphics.clip.Min.Y),
				int32(graphics.clip.Max.X),
				int32(graphics.clip.Max.Y),
			},
			Color: [4]uint8{
				graphics.color.R,
				graphics.color.G,
				graphics.color.B,
				graphics.color.A,
			},
			Translate: [2]int32{
				int32(graphics.translate.X),
				int32(graphics.translate.Y),
			},
			Origin: [2]int32{
				int32(graphics.origin.X),
				int32(graphics.origin.Y),
			},
		}
	}
	meta.WIPICFramebuffers = make(
		map[uint32]ktfWIPICFramebufferSnapshot,
		len(r.wipicFramebuffers),
	)
	for handle, framebuffer := range r.wipicFramebuffers {
		if framebuffer != nil {
			meta.WIPICFramebuffers[handle] =
				snapshotKTFWIPICFramebuffer(framebuffer)
		}
	}
	meta.WIPICImages = make(
		map[uint32]ktfWIPICImageSnapshot,
		len(r.wipicImages),
	)
	for object, value := range r.wipicImages {
		if value != nil {
			meta.WIPICImages[object] = ktfWIPICImageSnapshot{
				Object: value.object, Body: value.body,
				Framebuffer: value.framebuffer, Source: value.ownedSource,
				FrameIndex: value.frameIndex,
			}
		}
	}
	meta.WIPICMemory = make(
		map[uint32]ktfWIPICMemorySnapshot,
		len(r.wipicMemory),
	)
	for handle, value := range r.wipicMemory {
		meta.WIPICMemory[handle] = ktfWIPICMemorySnapshot{
			Base: value.base, Data: value.data, Size: value.size,
		}
	}
	meta.WIPICTimers = make(
		map[uint32]ktfWIPICTimerSnapshot,
		len(r.wipicTimers),
	)
	for handle, timer := range r.wipicTimers {
		if timer != nil {
			meta.WIPICTimers[handle] = ktfWIPICTimerSnapshot{
				Callback: timer.callback, Parameter: timer.parameter,
				Deadline: timer.deadline, Active: timer.active,
			}
		}
	}

	meta.Tasks = make([]ktfTaskSnapshot, len(r.Tasks))
	for index, task := range r.Tasks {
		blocker, err := taskIndex(task.startBlocker)
		if err != nil {
			return ktfMetadataSnapshot{}, fmt.Errorf(
				"save KTF task %d blocker: %w",
				index,
				err,
			)
		}
		meta.Tasks[index] = ktfTaskSnapshot{
			Context:         append([]byte(nil), task.Context...),
			ExceptionFrame:  task.exceptionFrame,
			LastJavaMethod:  task.LastJavaMethod,
			Done:            task.Done,
			PresentOnReturn: task.presentOnReturn,
			BestEffortPaint: task.bestEffortPaint,
			WIPICTimer:      task.WipicTimer,
			PaintCard:       task.paintCard,
			KeyCard:         task.KeyCard,
			LayoutOnReturn:  task.layoutOnReturn,
			StartBlocker:    blocker,
			ChildStartGrace: task.childStartGrace,
		}
	}
	meta.PendingJavaCalls = make(
		[]ktfPendingJavaCallSnapshot,
		len(r.PendingJavaCalls),
	)
	for index, call := range r.PendingJavaCalls {
		meta.PendingJavaCalls[index] = ktfPendingJavaCallSnapshot{
			Instance:   call.instance,
			Name:       call.name,
			Descriptor: call.descriptor,
			Args:       append([]uint32(nil), call.args...),
		}
	}
	for card, task := range r.PaintTasks {
		index, err := taskIndex(task)
		if err != nil {
			return ktfMetadataSnapshot{}, fmt.Errorf(
				"save KTF paint task 0x%08x: %w", card, err,
			)
		}
		meta.PaintTasks = append(meta.PaintTasks, ktfTaskMapSnapshot{
			Key: card, Task: index,
		})
	}
	sort.Slice(meta.PaintTasks, func(i, j int) bool {
		return meta.PaintTasks[i].Key < meta.PaintTasks[j].Key
	})
	for task, cards := range r.deferredPaintCards {
		index, err := taskIndex(task)
		if err != nil {
			return ktfMetadataSnapshot{}, fmt.Errorf(
				"save KTF deferred paint cards: %w", err,
			)
		}
		meta.DeferredPaintCards = append(
			meta.DeferredPaintCards,
			ktfDeferredCardsSnapshot{
				Task:  index,
				Cards: append([]uint32(nil), cards...),
			},
		)
	}
	sort.Slice(meta.DeferredPaintCards, func(i, j int) bool {
		return meta.DeferredPaintCards[i].Task < meta.DeferredPaintCards[j].Task
	})
	for task, cards := range r.deferredShownCards {
		index, err := taskIndex(task)
		if err != nil {
			return ktfMetadataSnapshot{}, fmt.Errorf(
				"save KTF deferred shown cards: %w", err,
			)
		}
		values := make([]uint32, 0, len(cards))
		for card, shown := range cards {
			if shown {
				values = append(values, card)
			}
		}
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		meta.DeferredShownCards = append(
			meta.DeferredShownCards,
			ktfDeferredShownSnapshot{Task: index, Cards: values},
		)
	}
	sort.Slice(meta.DeferredShownCards, func(i, j int) bool {
		return meta.DeferredShownCards[i].Task < meta.DeferredShownCards[j].Task
	})
	return meta, nil
}

func sortedKTFIncrementalHeaps(r *Runtime) []ktfIncrementalHeapSnapshot {
	keys := guest.SortedUint32Keys(r.incrementalHeaps)
	result := make([]ktfIncrementalHeapSnapshot, 0, len(keys))
	for _, key := range keys {
		heap := r.incrementalHeaps[key]
		if heap == nil {
			continue
		}
		size := uint32(0)
		for _, region := range r.incrementalMemory {
			if region.base == key {
				size = region.size
				break
			}
		}
		current := ktfIncrementalHeapSnapshot{Base: key, Size: size}
		addresses := guest.SortedUint32Keys(heap.Allocations)
		for _, address := range addresses {
			current.Allocations = append(
				current.Allocations,
				heapBlockSnapshot{
					Address: address,
					Size:    heap.Allocations[address],
				},
			)
		}
		result = append(result, current)
	}
	return result
}

func snapshotKTFLWC(value *ktfLWCComponent) ktfLWCSnapshot {
	result := ktfLWCSnapshot{
		X: value.x, Y: value.y, Width: value.width, Height: value.height,
		PreferredWidth:  value.preferredWidth,
		PreferredHeight: value.preferredHeight,
		Background:      value.background, Foreground: value.foreground,
		Parent: value.Parent, Card: value.card, Title: value.title,
		Command: value.command, Work: value.work, Focus: value.focus,
		Text: value.text, Gap: value.gap, Shown: value.shown,
		Valid: value.valid, Focused: value.focused,
		BackgroundSet: value.backgroundSet,
		Vertical:      value.vertical, Packed: value.packed,
		Annunciator: value.annunciator, Transparent: value.transparent,
		ProgressValue: value.progressValue,
		ProgressMax:   value.progressMax, ProgressStep: value.progressStep,
		ProgressTop: value.progressTop, ProgressBottom: value.progressBottom,
		DialogType: value.dialogType, DialogTimeout: value.dialogTimeout,
		DialogAction: value.dialogAction,
		DialogOK:     value.dialogOK, DialogCancel: value.dialogCancel,
		ProgressInput: value.progressInput,
		Font:          value.font, Image: value.image,
		ImageActive: value.imageActive, Group: value.group,
		Date: value.date, TimeZone: value.timeZone,
		ItemImages:   append([]uint32(nil), value.itemImages...),
		GrabListener: value.grabListener,
		GrabObject:   value.grabObject,
		Mode:         value.mode, Layout: value.layout, Minimum: value.minimum,
		ViewAmount: value.viewAmount, ChangeAmount: value.changeAmount,
		Delay: value.delay, ActiveIndex: value.activeIndex,
		Framed: value.framed, CommandGrabs: value.commandGrabs,
		Selected: value.selected, NumberVisible: value.numberVisible,
	}
	for index, selected := range value.selectedItems {
		if selected {
			result.SelectedItems = append(result.SelectedItems, index)
		}
	}
	sort.Slice(result.SelectedItems, func(i, j int) bool {
		return result.SelectedItems[i] < result.SelectedItems[j]
	})
	for key, grabbed := range value.grabbedKeys {
		if grabbed {
			result.GrabbedKeys = append(result.GrabbedKeys, key)
		}
	}
	sort.Slice(result.GrabbedKeys, func(i, j int) bool {
		return result.GrabbedKeys[i] < result.GrabbedKeys[j]
	})
	return result
}

func snapshotKTFDatabase(value *Database) ktfDatabaseSnapshot {
	return ktfDatabaseSnapshot{
		Name:       value.Name,
		RecordSize: value.RecordSize,
		Records:    guest.CloneByteSlices(value.Records),
	}
}

func snapshotKTFFiles(values map[uint32]*ktfFile) map[uint32]ktfFileSnapshot {
	result := make(map[uint32]ktfFileSnapshot, len(values))
	for handle, file := range values {
		if file != nil {
			result[handle] = ktfFileSnapshot{
				Namespace: uint8(file.namespace),
				Name:      file.name, Position: file.position,
				Mode: file.mode, Closed: file.closed,
			}
		}
	}
	return result
}

func snapshotKTFWIPICFramebuffer(
	value *ktfWIPICFramebuffer,
) ktfWIPICFramebufferSnapshot {
	return ktfWIPICFramebufferSnapshot{
		Object: value.object, Body: value.body,
		PixelObject: value.pixelObject, PixelHeader: value.pixelHeader,
		Pixels: value.pixels, Width: int32(value.width),
		Height: int32(value.height), Stride: int32(value.stride),
		Bits: int32(value.bits), Screen: value.screen,
	}
}

func ktfGraphicsTarget(
	r *Runtime,
	target image.Image,
) (uint32, bool, error) {
	if target == r.frame {
		return 0, true, nil
	}
	for instance, candidate := range r.images {
		if candidate == target {
			return instance, false, nil
		}
	}
	return 0, false, fmt.Errorf("graphics target is not a saved image")
}
