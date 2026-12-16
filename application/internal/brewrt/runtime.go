package brewrt

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	shared "github.com/mirusu400/aram-core/runtime"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/transform"
)

const (
	// Qualcomm's elf2mod linker emits position-independent code but keeps the
	// writable image at its low, link-time addresses. Loading the module at
	// 0x10000 preserves those absolute data references while leaving room for
	// the two loader words immediately before the entry veneer.
	moduleBase            = uint32(0x00010000)
	moduleBSSSlack        = uint32(1 << 20)
	helperBase            = uint32(0x02000000)
	helperTableBase       = helperBase + 0x4000
	allocTrap             = helperBase + 0x800
	returnTrap            = helperBase + 0x802
	shellTrap             = helperBase + 0x804
	freeTrap              = helperBase + 0x806
	addRefTrap            = helperBase + 0x808
	releaseTrap           = helperBase + 0x80a
	resumeCancelTrap      = helperBase + 0x80c
	displayTrapBase       = helperBase + 0x900
	shellMethodTrapBase   = helperBase + 0xa00
	heapTrapBase          = helperBase + 0xb00
	helperMethodTrapBase  = helperTableBase + 0x400
	displayMeasureAnchor  = helperBase + 0xd00
	deviceModelTrap       = helperBase + 0xd40
	soundTrapBase         = helperBase + 0xe00
	shellObject           = helperBase + 0x100
	shellVTable           = helperBase + 0x200
	displayObject         = helperBase + 0x300
	displayVTable         = helperBase + 0x400
	heapObject            = helperBase + 0x500
	heapVTable            = helperBase + 0x600
	deviceModelObject     = helperBase + 0x700
	deviceModelVTable     = helperBase + 0x720
	ktfServiceObject      = helperBase + 0x7a0
	ktfServiceVTable      = helperBase + 0x7b0
	ktfServiceTrapBase    = helperBase + 0xd60
	ktfServiceMethodCount = uint32(6)
	soundObject           = helperBase + 0x740
	soundVTable           = helperBase + 0x760
	displayMethodCount    = uint32(26)
	shellMethodCount      = uint32(52)
	heapMethodCount       = uint32(9)
	soundMethodCount      = uint32(15)
	// BREW 4.x exposes well over 64 AEEStdLib entries. Keep the complete table
	// in its own page so later entries cannot alias the shell object and other
	// runtime state that historically starts at helperBase+0x100.
	helperMethodCount       = uint32(160)
	helperMemmoveSlot       = uint32(0)
	helperMemsetSlot        = uint32(1)
	helperStrcpySlot        = uint32(2)
	helperStrcatSlot        = uint32(3)
	helperStrcmpSlot        = uint32(4)
	helperStrlenSlot        = uint32(5)
	helperStrchrSlot        = uint32(6)
	helperStrrchrSlot       = uint32(7)
	helperSprintfSlot       = uint32(8)
	helperWStrcpySlot       = uint32(9)
	helperWStrcatSlot       = uint32(10)
	helperWStrcmpSlot       = uint32(11)
	helperWStrlenSlot       = uint32(12)
	helperWStrchrSlot       = uint32(13)
	helperWSprintfSlot      = uint32(15)
	helperStrToWStrSlot     = uint32(16)
	helperWStrToStrSlot     = uint32(17)
	helperFloatToWStrSlot   = uint32(19)
	helperSetupImageSlot    = uint32(25)
	helperWStrDupSlot       = uint32(28)
	helperReallocSlot       = uint32(29)
	helperWStrSizeSlot      = uint32(31)
	helperWStrNCopyNSlot    = uint32(32)
	helperOEMStrLenSlot     = uint32(33)
	helperOEMStrSizeSlot    = uint32(34)
	helperAtoiSlot          = uint32(36)
	helperFloatOpSlot       = uint32(37)
	helperFloatCmpSlot      = uint32(38)
	helperGetAEEVersionSlot = uint32(35)
	helperDbgPrintfSlot     = uint32(39)
	helperWStrCompressSlot  = uint32(40)
	helperGetRandSlot       = uint32(42)
	helperGetTimeMSSlot     = uint32(43)
	helperGetUpTimeMSSlot   = uint32(44)
	helperGetSecondsSlot    = uint32(45)
	helperGetJulianDateSlot = uint32(46)
	helperSysFreeSlot       = uint32(47)
	helperCurrentAppletSlot = uint32(0x30)
	helperStrtoulSlot       = uint32(49)
	helperStrncpySlot       = uint32(50)
	helperStrncmpSlot       = uint32(51)
	helperStricmpSlot       = uint32(52)
	helperStrstrSlot        = uint32(54)
	helperMemcmpSlot        = uint32(55)
	helperStrExpandSlot     = uint32(57)
	helperStristrSlot       = uint32(58)
	// The exact title branches explicitly for BREW 1.0, 1.2 and 2.1. Its KTF
	// handset path is the BREW 2.1 branch.
	aeeVersion            = uint32(0x02010000)
	heapBase              = uint32(0x03000000)
	heapSize              = uint32(0x00800000)
	stackBase             = uint32(0x04000000)
	stackSize             = uint32(0x00010000)
	stackCallerHeadroom   = uint32(0x00001000)
	stackEntrySP          = stackBase + stackSize - stackCallerHeadroom
	outputAddr            = stackBase + 0x100
	framebufferBase       = uint32(0x05000000)
	framebufferWidth      = uint32(120)
	framebufferHeight     = uint32(160)
	framebufferBytes      = framebufferWidth * framebufferHeight * 2
	framebufferMapSize    = uint32(0x0000a000)
	serviceBase           = helperBase + 0x1000
	fileMgrObject         = serviceBase + 0x100
	fileMgrVTable         = serviceBase + 0x200
	fileMgrTrapBase       = serviceBase + 0x400
	fileMgrMethodCount    = uint32(21)
	fileObject            = serviceBase + 0x500
	fileVTable            = serviceBase + 0x600
	fileTrapBase          = serviceBase + 0x700
	fileMethodCount       = uint32(12)
	bitmapVTable          = serviceBase + 0x800
	bitmapTrapBase        = serviceBase + 0x900
	bitmapMethodCount     = uint32(16)
	graphicsObject        = serviceBase + 0xa00
	graphicsVTable        = serviceBase + 0xa20
	graphicsTrapBase      = serviceBase + 0xb00
	graphicsMethodCount   = uint32(44)
	tapiObject            = serviceBase + 0xc00
	tapiVTable            = serviceBase + 0xc20
	tapiTrapBase          = serviceBase + 0xd00
	tapiMethodCount       = uint32(12)
	soundPlayerObject     = serviceBase + 0xe00
	soundPlayerVTable     = serviceBase + 0xe20
	soundPlayerTrapBase   = serviceBase + 0xf00
	soundPlayerMethods    = uint32(19)
	networkServiceBase    = serviceBase + 0x1000
	netObject             = networkServiceBase + 0x100
	netVTable             = networkServiceBase + 0x200
	netTrapBase           = networkServiceBase + 0x300
	netMethodCount        = uint32(12)
	socketVTable          = networkServiceBase + 0x700
	socketTrapBase        = networkServiceBase + 0x800
	socketMethodCount     = uint32(16)
	imageVTable           = networkServiceBase + 0x400
	imageTrapBase         = networkServiceBase + 0x500
	imageMethodCount      = uint32(11)
	controlServiceBase    = networkServiceBase + 0x1000
	textCtlObject         = controlServiceBase + 0x100
	textCtlVTable         = controlServiceBase + 0x200
	textCtlTrapBase       = controlServiceBase + 0x300
	textCtlMethodCount    = uint32(28)
	deviceBitmapObject    = controlServiceBase + 0x500
	menuCtlObject         = controlServiceBase + 0x600
	menuCtlVTable         = controlServiceBase + 0x700
	menuCtlTrapBase       = controlServiceBase + 0x800
	menuCtlMethodCount    = uint32(38)
	memAStreamVTable      = controlServiceBase + 0x900
	memAStreamTrapBase    = controlServiceBase + 0xa00
	memAStreamMethodCount = uint32(7)
	staticCtlVTable       = controlServiceBase + 0xb00
	staticCtlTrapBase     = controlServiceBase + 0xc00
	staticCtlMethodCount  = uint32(16)
	dbServiceBase         = controlServiceBase + 0x2000
	dbMgrObject           = dbServiceBase + 0x100
	dbMgrVTable           = dbServiceBase + 0x200
	dbMgrTrapBase         = dbServiceBase + 0x300
	dbMgrMethodCount      = uint32(5)
	databaseVTable        = dbServiceBase + 0x400
	databaseTrapBase      = dbServiceBase + 0x500
	databaseMethodCount   = uint32(7)
	dbRecordVTable        = dbServiceBase + 0x600
	dbRecordTrapBase      = dbServiceBase + 0x700
	dbRecordMethodCount   = uint32(11)
	maxPostedEvents       = 1024

	guestInstructionBudget     = uint64(16_000_000)
	bootstrapInstructionBudget = uint64(256_000_000)
	// A verified applet input returns after 184,323 host calls.
	hostCallBudget = 262_144
)

// Runtime executes structurally validated module and applet ARM code with the
// portable interpreter. It exposes only implemented service methods; every
// unknown class or vtable slot remains a typed boundary.
type Runtime struct {
	canvasProbe      *CanvasProbe
	cpu              cpu.Backend
	screenWidth      uint32
	screenHeight     uint32
	moduleObject     uint32
	appletObject     uint32
	activeApplet     uint32
	activeClassID    uint32
	heapNext         uint32
	heapAllocated    map[uint32]uint32
	interfaceRefs    map[uint32]uint32
	heapFree         []brewHeapBlock
	updates          uint64
	guestFrame       bool
	presented        []byte
	displayColors    [16]uint32
	displayColorSet  [16]bool
	eventCounts      map[uint32]uint64
	files            map[string][]byte
	directories      map[string]struct{}
	fileHandles      map[uint32]*brewFile
	fileMgrLastError uint32
	socketHandles    map[uint32]*brewSocket
	socketExchange   shared.SocketExchange
	ktfSocket        uint32
	netLastError     uint32
	netNotifyMask    uint32
	databases        map[string]*brewDatabase
	databaseHandles  map[uint32]*brewDatabaseHandle
	dbRecordHandles  map[uint32]*brewDBRecordHandle
	dbServicesMapped bool
	timers           []brewCallback
	callbackSerial   uint64
	cleanupCallbacks []brewCallback
	boundary         *ExecutionBoundaryError
	lastRunResult    cpu.Result
	lastHostCall     string
	lastHostArgs     [4]uint32
	classIDs         []uint32
	clock            time.Duration
	calendarStart    uint32 // host-chosen BREW seconds at clock zero; 0 keeps the default
	randomState      uint32
	graphics         graphicsState
	soundInfo        [5]byte
	soundVolume      uint16
	soundPlayer      brewSoundPlayer
	media            *shared.Media
	mediaEvents      *shared.EventBus
	preferences      map[brewPreferenceKey][]byte
	textControl      brewTextControl
	menuControl      brewMenuControl
	memAStreams      map[uint32]brewMemAStream
	staticControls   map[uint32]*brewStaticControl
	imageStreams     map[uint32]uint32
	imageDraws       map[uint32]brewImageDraw
	nativeImages     map[uint32]brewNativeImage
	borrowedBitmaps  map[uint32]brewBorrowedBitmap
	textRaster       *shared.Text
	displayFont      shared.ServiceID
	postedEvents     []brewPostedEvent
	closeRequested   bool
	guestContext     context.Context // innermost running guest call, for nested ISHELL_SendEvent
	sentEventDepth   int

	preferPackedAECHAR         bool
	asciiByteDrawText          bool
	preferPackedResourceAECHAR bool
	wideOEMText                bool
	coalesceIdenticalTimers    bool
	deliverCanceledDueTimers   bool
}

type brewPreferenceKey struct {
	classID uint32
	version uint16
}

type brewTextControl struct {
	active     bool
	rect       [8]byte
	properties uint32
	text       []byte
	textPtr    uint32
	maxSize    uint32
	cursor     uint32
	inputMode  uint32
}

type brewMenuItem struct {
	id    uint16
	data  uint32
	image uint32
}

type brewMenuControl struct {
	active     bool
	rect       [8]byte
	properties uint32
	selection  uint16
	items      []brewMenuItem
	enumIndex  int
}

type brewMemAStream struct {
	refs         uint32
	buffer       uint32
	size         uint32
	offset       uint32
	freeCallback uint32
	freeContext  uint32
}

type brewCallback struct {
	socket        uint32 // owns an asynchronous network callback, zero for shell timers
	readinessSlot uint32 // Readable or Writeable, zero for other callbacks
	serial        uint64
	function      uint32
	context       uint32
	remaining     time.Duration
	// resume is the guest AEECallback that ISHELL_Resume queued, zero for
	// other callbacks. Its pfnCancel removes the queued entry.
	resume uint32
}

type brewFile struct {
	path   string
	offset uint32
}

// IFILEMGR_GetLastError reports the cause of the last IFileMgr operation.
// AEEError.h numbers the file-system causes upward from FILE_ERROR_BASE
// (0x100); ENOMEMORY and EBADPARM are its generic codes.
const (
	brewENoMemory     = uint32(2)     // ENOMEMORY
	brewEBadParm      = uint32(14)    // EBADPARM
	brewEFileExists   = uint32(0x100) // EFILEEXISTS
	brewEFileNoExists = uint32(0x101) // EFILENOEXISTS
	brewEDirNotEmpty  = uint32(0x102) // EDIRNOTEMPTY
	brewEBadFileName  = uint32(0x103) // EBADFILENAME
	brewEFileOpen     = uint32(0x107) // EFILEOPEN
)

type brewPostedEvent struct {
	socket  *brewSocket
	classID uint32
	event   uint32
	wParam  uint32
	dwParam uint32
}

type brewHeapBlock struct {
	address uint32
	size    uint32
}

// ExecutionBoundaryError identifies the first unimplemented proprietary ABI
// request without pretending that a package splash is a guest-rendered frame.
type ExecutionBoundaryError struct {
	ClassID       uint32
	Interface     string
	MethodSlot    uint32
	GuestReturnPC uint32
	Arguments     [4]uint32
}

func (e *ExecutionBoundaryError) Error() string {
	if e.Interface != "" {
		return fmt.Sprintf(
			"BREW execution boundary: %s vtable slot %d is not implemented (guest return PC 0x%08x, args %08x/%08x/%08x/%08x)",
			e.Interface,
			e.MethodSlot,
			e.GuestReturnPC,
			e.Arguments[0], e.Arguments[1], e.Arguments[2], e.Arguments[3],
		)
	}
	return fmt.Sprintf(
		"BREW execution boundary: shell CreateInstance class 0x%08x is not implemented (guest return PC 0x%08x)",
		e.ClassID,
		e.GuestReturnPC,
	)
}

func New(pkg Package) (*Runtime, error) {
	return NewWithFallbackFont(pkg, "")
}

// NewWithFallbackFont selects the shared handset face for guest Hangul text.
func NewWithFallbackFont(pkg Package, fallbackFont string) (*Runtime, error) {
	if len(pkg.Module) == 0 {
		return nil, fmt.Errorf("BREW module is empty")
	}
	backend := interpreter.New()
	registry := shared.NewRegistry(0)
	graphics, err := shared.NewGraphics(registry, shared.GraphicsLimits{})
	if err != nil {
		_ = backend.Close()
		return nil, fmt.Errorf("create BREW text graphics service: %w", err)
	}
	displayText, err := shared.NewText(registry, graphics, shared.TextLimits{}, fallbackFont)
	if err != nil {
		_ = backend.Close()
		return nil, fmt.Errorf("create BREW text service: %w", err)
	}
	displayFont, err := displayText.CreateFont(1, shared.FontDescriptor{Size: 13})
	if err != nil {
		_ = backend.Close()
		return nil, fmt.Errorf("create BREW display font: %w", err)
	}
	media, err := shared.NewMedia(registry, shared.MediaLimits{})
	if err != nil {
		_ = backend.Close()
		return nil, fmt.Errorf("create BREW media service: %w", err)
	}
	classIDs := append([]uint32(nil), pkg.ClassIDs...)
	if len(classIDs) == 0 {
		classIDs = []uint32{ClassID}
	}
	files := make(map[string][]byte, len(pkg.Files))
	for name, contents := range pkg.Files {
		files[name] = bytes.Clone(contents)
	}
	r := &Runtime{
		cpu: backend, heapNext: heapBase, files: files,
		screenWidth:   uint32(pkg.DisplaySize().X),
		screenHeight:  uint32(pkg.DisplaySize().Y),
		heapAllocated: make(map[uint32]uint32),
		interfaceRefs: make(map[uint32]uint32),
		eventCounts:   make(map[uint32]uint64), classIDs: classIDs,
		directories:     make(map[string]struct{}),
		fileHandles:     make(map[uint32]*brewFile),
		socketHandles:   make(map[uint32]*brewSocket),
		databases:       make(map[string]*brewDatabase),
		databaseHandles: make(map[uint32]*brewDatabaseHandle),
		dbRecordHandles: make(map[uint32]*brewDBRecordHandle),
		randomState:     1,
		preferences:     make(map[brewPreferenceKey][]byte),
		memAStreams:     make(map[uint32]brewMemAStream),
		staticControls:  make(map[uint32]*brewStaticControl),
		imageStreams:    make(map[uint32]uint32),
		imageDraws:      make(map[uint32]brewImageDraw),
		nativeImages:    make(map[uint32]brewNativeImage),
		borrowedBitmaps: make(map[uint32]brewBorrowedBitmap),
		textRaster:      displayText,
		displayFont:     displayFont,
		soundVolume:     100,
		media:           media,
		mediaEvents:     shared.NewEventBus(0, 0),

		preferPackedAECHAR:         pkg.PreferPackedAECHAR,
		asciiByteDrawText:          pkg.ASCIIByteDrawText,
		preferPackedResourceAECHAR: pkg.PreferPackedResourceAECHAR,
		wideOEMText:                pkg.WideOEMText,
		coalesceIdenticalTimers:    coalesceDuplicateTimerModule(pkg.Module),
		deliverCanceledDueTimers:   deliverCanceledDueTimerModule(pkg.Module),
	}
	if err := r.mapImage(pkg.Module); err != nil {
		_ = backend.Close()
		return nil, err
	}
	return r, nil
}

func (r *Runtime) screenBytes() uint32 {
	return r.screenWidth * r.screenHeight * 2
}

func (r *Runtime) mapImage(module []byte) error {
	imageBase := moduleBase - 8
	// Original BREW handsets expose low physical memory without an MMU, so
	// neither a load nor a store through a null-derived pointer aborts there.
	// Some commercial modules make harmless reads through such a pointer and
	// expect zero-filled memory. Others make harmless stores: one title
	// registers its ISoundPlayer callback with a NULL user pointer, and the
	// callback clears the byte at pUser+12 each time a clip finishes. Keep the
	// range non-executable so a branch through a null pointer still fails at
	// the execution boundary.
	if err := r.cpu.Map(0, imageBase, cpu.PermissionRead|cpu.PermissionWrite); err != nil {
		return fmt.Errorf("map BREW low memory: %w", err)
	}
	imageData := make([]byte, len(module)+8+int(moduleBSSSlack))
	binary.LittleEndian.PutUint32(imageData[0:4], 0x00010000)
	binary.LittleEndian.PutUint32(imageData[4:8], helperTableBase)
	copy(imageData[8:], module)
	var err error
	imageData, err = patchBREWModule(module, imageData)
	if err != nil {
		return err
	}
	if err := r.cpu.Map(imageBase, uint32(len(imageData)), cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute); err != nil {
		return fmt.Errorf("map BREW module: %w", err)
	}
	if err := r.cpu.WriteMemory(imageBase, imageData); err != nil {
		return fmt.Errorf("write BREW module: %w", err)
	}
	if err := r.cpu.Map(helperBase, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute); err != nil {
		return fmt.Errorf("map BREW loader helper: %w", err)
	}
	if err := r.cpu.Map(helperTableBase, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute); err != nil {
		return fmt.Errorf("map BREW stdlib helper table: %w", err)
	}
	var helper [0x1000]byte
	var helperTable [0x1000]byte
	// The second loader-prefix word points at this SDK-sized helper table. Unknown
	// helpers remain distinct typed traps rather than corrupting adjacent objects.
	for slot := uint32(0); slot < helperMethodCount; slot++ {
		trap := helperMethodTrapBase + slot*2
		binary.LittleEndian.PutUint16(helperTable[trap-helperTableBase:], 0xbe08)
		binary.LittleEndian.PutUint32(helperTable[slot*4:], trap|1)
	}
	// AEEStdLib slots 26 and 27 are malloc and free. They use the dedicated
	// allocator traps because allocation participates in applet construction.
	binary.LittleEndian.PutUint32(helperTable[0x68:], allocTrap|1)
	binary.LittleEndian.PutUint32(helperTable[0x6c:], freeTrap|1)
	binary.LittleEndian.PutUint16(helper[0x800:], 0xbe00)
	binary.LittleEndian.PutUint16(helper[0x802:], 0xbe01)
	binary.LittleEndian.PutUint16(helper[0x804:], 0xbe02)
	binary.LittleEndian.PutUint16(helper[0x806:], 0xbe03)
	binary.LittleEndian.PutUint16(helper[0x808:], 0xbe04)
	binary.LittleEndian.PutUint16(helper[0x80a:], 0xbe05)
	binary.LittleEndian.PutUint16(helper[0x80c:], 0xbe06)
	// Exact-title IShell. Unknown methods terminate at a typed slot boundary;
	// AddRef, Release and CreateInstance are the only implemented prefix.
	binary.LittleEndian.PutUint32(helper[0x100:], shellVTable)
	for slot := uint32(0); slot < shellMethodCount; slot++ {
		trap := shellMethodTrapBase + slot*2
		binary.LittleEndian.PutUint16(helper[trap-helperBase:], 0xbe07)
		binary.LittleEndian.PutUint32(helper[0x200+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(helper[0x200:], addRefTrap|1)
	binary.LittleEndian.PutUint32(helper[0x204:], releaseTrap|1)
	binary.LittleEndian.PutUint32(helper[0x208:], shellTrap|1)
	// The BREW SDK IDisplay layout has 26 slots. Unknown methods terminate at a
	// typed slot boundary instead of returning fabricated success.
	binary.LittleEndian.PutUint32(helper[0x300:], displayVTable)
	for slot := uint32(0); slot < displayMethodCount; slot++ {
		trap := displayTrapBase + slot*2
		binary.LittleEndian.PutUint16(helper[trap-helperBase:], 0xbe06)
		binary.LittleEndian.PutUint32(helper[0x400+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(helper[0x400:], addRefTrap|1)
	binary.LittleEndian.PutUint32(helper[0x404:], releaseTrap|1)
	// SDK-derived IHeap layout: AddRef, Release, Malloc, Realloc, Free,
	// StrDup, CheckAvail, GetMemStats and GetModuleMemStats.
	binary.LittleEndian.PutUint32(helper[0x500:], heapVTable)
	for slot := uint32(0); slot < heapMethodCount; slot++ {
		trap := heapTrapBase + slot*2
		binary.LittleEndian.PutUint16(helper[trap-helperBase:], 0xbe09)
		binary.LittleEndian.PutUint32(helper[0x600+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(helper[0x600:], addRefTrap|1)
	binary.LittleEndian.PutUint32(helper[0x604:], releaseTrap|1)
	// The exact module's authenticated 25-entry handset table contains one KTF
	// model name: KTF-X2000. Its slot-2 device service writes that ten-byte name.
	binary.LittleEndian.PutUint32(helper[0x700:], deviceModelVTable)
	binary.LittleEndian.PutUint32(helper[0x720:], addRefTrap|1)
	binary.LittleEndian.PutUint32(helper[0x724:], releaseTrap|1)
	binary.LittleEndian.PutUint32(helper[0x728:], deviceModelTrap|1)
	binary.LittleEndian.PutUint16(helper[deviceModelTrap-helperBase:], 0xbe0a)
	// KTF handsets expose an OEM network service under class 0x018000fc. Its
	// setup calls receive INet/ISocket and a callback. A later slot sends a
	// packet to an IP address and port and posts a send-completion event.
	binary.LittleEndian.PutUint32(helper[ktfServiceObject-helperBase:], ktfServiceVTable)
	for slot := uint32(0); slot < ktfServiceMethodCount; slot++ {
		trap := ktfServiceTrapBase + slot*2
		binary.LittleEndian.PutUint16(helper[trap-helperBase:], 0xbe12)
		binary.LittleEndian.PutUint32(helper[ktfServiceVTable-helperBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(helper[ktfServiceVTable-helperBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(helper[ktfServiceVTable-helperBase+4:], releaseTrap|1)
	// SDK ISound has 15 slots. The exact title first registers its notification
	// callback through slot 2; every later method remains a typed boundary.
	binary.LittleEndian.PutUint32(helper[0x740:], soundVTable)
	for slot := uint32(0); slot < soundMethodCount; slot++ {
		trap := soundTrapBase + slot*2
		binary.LittleEndian.PutUint16(helper[trap-helperBase:], 0xbe0b)
		binary.LittleEndian.PutUint32(helper[0x760+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(helper[0x760:], addRefTrap|1)
	binary.LittleEndian.PutUint32(helper[0x764:], releaseTrap|1)
	// The KTF-X2000 metadata uses field 3 of the concrete display object as an
	// OEM anchor, then reads the native surface pointer sixteen bytes into it.
	// This is separate from IDisplay vtable slot 3 (MeasureTextEx).
	binary.LittleEndian.PutUint32(helper[0x300+3*4:], displayMeasureAnchor)
	// Native KTF display consumers read this stride in pixels and multiply it
	// by two for the RGB565 framebuffer. A zero stride aliases every scanline.
	binary.LittleEndian.PutUint32(helper[0x300+4*4:], r.screenWidth)
	binary.LittleEndian.PutUint32(helper[displayMeasureAnchor-helperBase+16:], framebufferBase)
	if err := r.cpu.WriteMemory(helperBase, helper[:]); err != nil {
		return fmt.Errorf("write BREW loader helper: %w", err)
	}
	if err := r.cpu.WriteMemory(helperTableBase, helperTable[:]); err != nil {
		return fmt.Errorf("write BREW stdlib helper table: %w", err)
	}
	mapSize := max(framebufferMapSize, (r.screenBytes()+0xfff)&^uint32(0xfff))
	if err := r.cpu.Map(framebufferBase, mapSize, cpu.PermissionRead|cpu.PermissionWrite); err != nil {
		return fmt.Errorf("map BREW guest framebuffer: %w", err)
	}
	if err := r.cpu.Map(serviceBase, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute); err != nil {
		return fmt.Errorf("map BREW exact-title services: %w", err)
	}
	var services [0x1000]byte
	binary.LittleEndian.PutUint32(services[fileMgrObject-serviceBase:], fileMgrVTable)
	for slot := uint32(0); slot < fileMgrMethodCount; slot++ {
		trap := fileMgrTrapBase + slot*2
		binary.LittleEndian.PutUint16(services[trap-serviceBase:], 0xbe0c)
		binary.LittleEndian.PutUint32(services[fileMgrVTable-serviceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(services[fileMgrVTable-serviceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(services[fileMgrVTable-serviceBase+4:], releaseTrap|1)
	binary.LittleEndian.PutUint32(services[fileObject-serviceBase:], fileVTable)
	for slot := uint32(0); slot < fileMethodCount; slot++ {
		trap := fileTrapBase + slot*2
		binary.LittleEndian.PutUint16(services[trap-serviceBase:], 0xbe0d)
		binary.LittleEndian.PutUint32(services[fileVTable-serviceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(services[fileVTable-serviceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(services[fileVTable-serviceBase+4:], releaseTrap|1)
	for slot := uint32(0); slot < bitmapMethodCount; slot++ {
		trap := bitmapTrapBase + slot*2
		binary.LittleEndian.PutUint16(services[trap-serviceBase:], 0xbe0e)
		binary.LittleEndian.PutUint32(services[bitmapVTable-serviceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(services[bitmapVTable-serviceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(services[bitmapVTable-serviceBase+4:], releaseTrap|1)
	binary.LittleEndian.PutUint32(services[graphicsObject-serviceBase:], graphicsVTable)
	for slot := uint32(0); slot < graphicsMethodCount; slot++ {
		trap := graphicsTrapBase + slot*2
		binary.LittleEndian.PutUint16(services[trap-serviceBase:], 0xbe0f)
		binary.LittleEndian.PutUint32(services[graphicsVTable-serviceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(services[graphicsVTable-serviceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(services[graphicsVTable-serviceBase+4:], releaseTrap|1)
	binary.LittleEndian.PutUint32(services[tapiObject-serviceBase:], tapiVTable)
	for slot := uint32(0); slot < tapiMethodCount; slot++ {
		trap := tapiTrapBase + slot*2
		binary.LittleEndian.PutUint16(services[trap-serviceBase:], 0xbe10)
		binary.LittleEndian.PutUint32(services[tapiVTable-serviceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(services[tapiVTable-serviceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(services[tapiVTable-serviceBase+4:], releaseTrap|1)
	binary.LittleEndian.PutUint32(services[soundPlayerObject-serviceBase:], soundPlayerVTable)
	for slot := uint32(0); slot < soundPlayerMethods; slot++ {
		trap := soundPlayerTrapBase + slot*2
		binary.LittleEndian.PutUint16(services[trap-serviceBase:], 0xbe11)
		binary.LittleEndian.PutUint32(services[soundPlayerVTable-serviceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(services[soundPlayerVTable-serviceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(services[soundPlayerVTable-serviceBase+4:], releaseTrap|1)
	if err := r.cpu.WriteMemory(serviceBase, services[:]); err != nil {
		return fmt.Errorf("write BREW exact-title services: %w", err)
	}
	if err := r.cpu.Map(networkServiceBase, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute); err != nil {
		return fmt.Errorf("map BREW network services: %w", err)
	}
	var network [0x1000]byte
	binary.LittleEndian.PutUint32(network[netObject-networkServiceBase:], netVTable)
	for slot := uint32(0); slot < netMethodCount; slot++ {
		trap := netTrapBase + slot*2
		binary.LittleEndian.PutUint16(network[trap-networkServiceBase:], 0xbe12)
		binary.LittleEndian.PutUint32(network[netVTable-networkServiceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(network[netVTable-networkServiceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(network[netVTable-networkServiceBase+4:], releaseTrap|1)
	for slot := uint32(0); slot < socketMethodCount; slot++ {
		trap := socketTrapBase + slot*2
		binary.LittleEndian.PutUint16(network[trap-networkServiceBase:], 0xbe14)
		binary.LittleEndian.PutUint32(network[socketVTable-networkServiceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(network[socketVTable-networkServiceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(network[socketVTable-networkServiceBase+4:], releaseTrap|1)
	for slot := uint32(0); slot < imageMethodCount; slot++ {
		trap := imageTrapBase + slot*2
		binary.LittleEndian.PutUint16(network[trap-networkServiceBase:], 0xbe13)
		binary.LittleEndian.PutUint32(network[imageVTable-networkServiceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(network[imageVTable-networkServiceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(network[imageVTable-networkServiceBase+4:], releaseTrap|1)
	if err := r.cpu.WriteMemory(networkServiceBase, network[:]); err != nil {
		return fmt.Errorf("write BREW network services: %w", err)
	}
	if err := r.cpu.Map(controlServiceBase, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute); err != nil {
		return fmt.Errorf("map BREW control services: %w", err)
	}
	var controls [0x1000]byte
	binary.LittleEndian.PutUint32(controls[textCtlObject-controlServiceBase:], textCtlVTable)
	for slot := uint32(0); slot < textCtlMethodCount; slot++ {
		trap := textCtlTrapBase + slot*2
		binary.LittleEndian.PutUint16(controls[trap-controlServiceBase:], 0xbe14)
		binary.LittleEndian.PutUint32(controls[textCtlVTable-controlServiceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(controls[textCtlVTable-controlServiceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(controls[textCtlVTable-controlServiceBase+4:], releaseTrap|1)
	binary.LittleEndian.PutUint32(controls[menuCtlObject-controlServiceBase:], menuCtlVTable)
	for slot := uint32(0); slot < menuCtlMethodCount; slot++ {
		trap := menuCtlTrapBase + slot*2
		binary.LittleEndian.PutUint16(controls[trap-controlServiceBase:], 0xbe15)
		binary.LittleEndian.PutUint32(controls[menuCtlVTable-controlServiceBase+slot*4:], trap|1)
	}
	binary.LittleEndian.PutUint32(controls[menuCtlVTable-controlServiceBase:], addRefTrap|1)
	binary.LittleEndian.PutUint32(controls[menuCtlVTable-controlServiceBase+4:], releaseTrap|1)
	for slot := uint32(0); slot < memAStreamMethodCount; slot++ {
		trap := memAStreamTrapBase + slot*2
		binary.LittleEndian.PutUint16(controls[trap-controlServiceBase:], 0xbe16)
		binary.LittleEndian.PutUint32(controls[memAStreamVTable-controlServiceBase+slot*4:], trap|1)
	}
	// IStatic instances carry their own reference count, so AddRef and
	// Release stay on the control's traps like IMemAStream's.
	for slot := uint32(0); slot < staticCtlMethodCount; slot++ {
		trap := staticCtlTrapBase + slot*2
		binary.LittleEndian.PutUint16(controls[trap-controlServiceBase:], 0xbe17)
		binary.LittleEndian.PutUint32(controls[staticCtlVTable-controlServiceBase+slot*4:], trap|1)
	}
	deviceBitmap := make([]byte, 36)
	binary.LittleEndian.PutUint32(deviceBitmap[0:], bitmapVTable)
	binary.LittleEndian.PutUint32(deviceBitmap[8:], framebufferBase)
	binary.LittleEndian.PutUint16(deviceBitmap[20:], uint16(r.screenWidth))
	binary.LittleEndian.PutUint16(deviceBitmap[22:], uint16(r.screenHeight))
	binary.LittleEndian.PutUint16(deviceBitmap[24:], uint16(r.screenWidth*2))
	deviceBitmap[28] = 16
	deviceBitmap[29] = idibColorScheme565
	copy(controls[deviceBitmapObject-controlServiceBase:], deviceBitmap)
	if err := r.cpu.WriteMemory(controlServiceBase, controls[:]); err != nil {
		return fmt.Errorf("write BREW control services: %w", err)
	}
	// The exact title installs ARM pixel routines into its BREW heap and calls
	// them through the surface callback at +0x3c. The authenticated bytes begin
	// `ldr/ldr/ldr` at 0x0300e3c8, so this handset heap must be executable.
	if err := r.cpu.Map(heapBase, heapSize, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute); err != nil {
		return fmt.Errorf("map BREW bootstrap heap: %w", err)
	}
	if err := r.cpu.Map(stackBase, stackSize, cpu.PermissionRead|cpu.PermissionWrite); err != nil {
		return fmt.Errorf("map BREW bootstrap stack: %w", err)
	}
	return nil
}

// ProbeAppletBoundary calls the authenticated module's real CreateInstance and
// completes the applet constructor through the researched service contracts.
func (r *Runtime) ProbeAppletBoundary(ctx context.Context) error {
	if r.boundary != nil {
		return r.boundary
	}
	if r.moduleObject == 0 {
		return fmt.Errorf("probe BREW applet before module bootstrap")
	}
	var encoded [4]byte
	if err := r.cpu.ReadMemory(r.moduleObject, encoded[:]); err != nil {
		return fmt.Errorf("read BREW module vtable: %w", err)
	}
	vtable := binary.LittleEndian.Uint32(encoded[:])
	if err := r.cpu.ReadMemory(vtable+8, encoded[:]); err != nil {
		return fmt.Errorf("read BREW module CreateInstance: %w", err)
	}
	createInstance := binary.LittleEndian.Uint32(encoded[:])
	if createInstance == 0 {
		return fmt.Errorf("BREW module CreateInstance is null")
	}
	for _, classID := range r.classIDs {
		for register, value := range map[uint32]uint32{
			cpu.RegisterR0: r.moduleObject,
			cpu.RegisterR1: shellObject,
			cpu.RegisterR2: classID,
			cpu.RegisterR3: outputAddr + 4,
			cpu.RegisterSP: stackEntrySP,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := r.cpu.WriteRegister(register, value); err != nil {
				return fmt.Errorf("initialize BREW applet register r%d: %w", register, err)
			}
		}
		var zero [4]byte
		if err := r.cpu.WriteMemory(outputAddr+4, zero[:]); err != nil {
			return fmt.Errorf("clear BREW applet output: %w", err)
		}
		pc, mode := branchTarget(createInstance)
		result, err := r.runAppletCode(ctx, pc, mode, fmt.Sprintf("constructor class 0x%08x", classID))
		if err != nil {
			return err
		}
		if err := r.cpu.ReadMemory(outputAddr+4, encoded[:]); err != nil {
			return fmt.Errorf("read BREW applet object: %w", err)
		}
		candidate := binary.LittleEndian.Uint32(encoded[:])
		if candidate < heapBase || candidate >= heapBase+heapSize {
			candidate = result
		}
		if candidate >= heapBase && candidate < heapBase+heapSize {
			r.appletObject = candidate
			r.activeApplet = candidate
			r.activeClassID = classID
			return nil
		}
	}
	return fmt.Errorf("BREW module rejected %d candidate application ClassIDs", len(r.classIDs))
}

// StopApplet delivers the shell's stop event before the host closes the applet.
// The stop parameter is a writable BREW boolean, as specified by AEEEvent.h.
func (r *Runtime) StopApplet(ctx context.Context) (bool, error) {
	var closeFlag [4]byte
	closeFlag[0] = 1
	if err := r.cpu.WriteMemory(outputAddr+8, closeFlag[:]); err != nil {
		return false, fmt.Errorf("initialize BREW stop parameter: %w", err)
	}
	_, err := r.DispatchEvent(ctx, 1, 0, outputAddr+8) // EVT_APP_STOP
	if err != nil {
		return false, err
	}
	if err := r.cpu.ReadMemory(outputAddr+8, closeFlag[:]); err != nil {
		return false, fmt.Errorf("read BREW stop parameter: %w", err)
	}
	return closeFlag[0] != 0, nil
}

// TakeCloseRequest reports an applet's IShell::CloseApplet request after the
// current guest event returns, so the shell can deliver EVT_APP_STOP.
func (r *Runtime) TakeCloseRequest() bool {
	requested := r.closeRequested
	r.closeRequested = false
	return requested
}

// DispatchEvent invokes the applet's real IApplet::HandleEvent.
// EVT_APP_START is 0; key press and release are 0x101 and 0x102 respectively.
func (r *Runtime) DispatchEvent(
	ctx context.Context,
	event uint32,
	wParam uint32,
	dwParam uint32,
) (bool, error) {
	updatesBefore := r.updates
	handled, err := r.handleEvent(ctx, event, wParam, dwParam, stackEntrySP)
	if err != nil {
		return false, err
	}
	if r.updates == updatesBefore {
		if err := r.commitImplicitFramebuffer(); err != nil {
			return false, err
		}
	}
	return handled, nil
}

// handleEvent calls IApplet::HandleEvent with its stack pointer at sp.
func (r *Runtime) handleEvent(ctx context.Context, event, wParam, dwParam, sp uint32) (bool, error) {
	if r.appletObject == 0 {
		return false, fmt.Errorf("dispatch BREW event before applet construction")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var encoded [4]byte
	if err := r.cpu.ReadMemory(r.appletObject, encoded[:]); err != nil {
		return false, fmt.Errorf("read BREW applet vtable: %w", err)
	}
	vtable := binary.LittleEndian.Uint32(encoded[:])
	if err := r.cpu.ReadMemory(vtable+8, encoded[:]); err != nil {
		return false, fmt.Errorf("read BREW HandleEvent slot: %w", err)
	}
	handleEvent := binary.LittleEndian.Uint32(encoded[:])
	if handleEvent == 0 {
		return false, fmt.Errorf("BREW HandleEvent is null")
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: r.appletObject,
		cpu.RegisterR1: event,
		cpu.RegisterR2: wParam,
		cpu.RegisterR3: dwParam,
		cpu.RegisterSP: sp,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := r.cpu.WriteRegister(register, value); err != nil {
			return false, fmt.Errorf("initialize BREW event register r%d: %w", register, err)
		}
	}
	pc, mode := branchTarget(handleEvent)
	result, err := r.runAppletCode(ctx, pc, mode, fmt.Sprintf("event 0x%03x", event))
	if err != nil {
		return false, err
	}
	r.eventCounts[event]++
	return result != 0, nil
}

func (r *Runtime) runAppletCode(
	ctx context.Context,
	pc uint32,
	mode cpu.Mode,
	operation string,
) (uint32, error) {
	lastHostCall := ""
	r.lastHostCall = ""
	outer := r.guestContext
	r.guestContext = ctx
	defer func() { r.guestContext = outer }()
	for traps := 0; traps < hostCallBudget; traps++ {
		result := r.cpu.Run(ctx, pc, mode, guestInstructionBudget)
		r.lastRunResult = result
		if result.Err != nil {
			if lastHostCall != "" {
				return 0, fmt.Errorf("execute BREW applet %s at PC 0x%08x after %s: %w", operation, result.PC, lastHostCall, result.Err)
			}
			return 0, fmt.Errorf("execute BREW applet %s at PC 0x%08x: %w", operation, result.PC, result.Err)
		}
		if result.Reason != cpu.StopBreakpoint {
			return 0, fmt.Errorf("execute BREW applet %s stopped at PC 0x%08x with reason %d", operation, result.PC, result.Reason)
		}
		lastHostCall = describeHostTrap(result.PC)
		var arguments [4]uint32
		for index := range arguments {
			arguments[index], _ = r.cpu.ReadRegister(cpu.RegisterR0 + uint32(index))
		}
		lastHostCall = fmt.Sprintf(
			"%s args %08x/%08x/%08x/%08x",
			lastHostCall,
			arguments[0], arguments[1], arguments[2], arguments[3],
		)
		r.lastHostCall = lastHostCall
		r.lastHostArgs = arguments
		switch result.PC {
		case allocTrap + 2:
			if err := r.returnAllocation(); err != nil {
				return 0, err
			}
			if r.activeApplet == 0 {
				candidate, err := r.cpu.ReadRegister(cpu.RegisterR0)
				if err != nil {
					return 0, fmt.Errorf("read BREW applet allocation: %w", err)
				}
				r.activeApplet = candidate
			}
		case freeTrap + 2:
			address, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return 0, fmt.Errorf("read BREW free address: %w", err)
			}
			r.releaseInterfaceObject(address)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return 0, fmt.Errorf("return BREW free status: %w", err)
			}
		case shellTrap + 2:
			if err := r.createShellInstance(); err != nil {
				return 0, err
			}
		case addRefTrap + 2:
			address, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return 0, fmt.Errorf("read BREW retained interface: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.retainInterfaceObject(address)); err != nil {
				return 0, fmt.Errorf("return BREW interface reference count: %w", err)
			}
		case releaseTrap + 2:
			address, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return 0, fmt.Errorf("read BREW released interface: %w", err)
			}
			remaining := r.releaseInterfaceObject(address)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, remaining); err != nil {
				return 0, fmt.Errorf("return BREW released interface reference count: %w", err)
			}
		case returnTrap + 2:
			value, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return 0, fmt.Errorf("read BREW applet %s result: %w", operation, err)
			}
			return value, nil
		default:
			handled, nextPC, nextMode, err := r.handleAppletMethodTrap(result.PC)
			if err != nil {
				return 0, fmt.Errorf("%s: %w", lastHostCall, err)
			}
			if !handled {
				return 0, fmt.Errorf("unexpected BREW applet breakpoint at PC 0x%08x", result.PC-2)
			}
			pc, mode = nextPC, nextMode
			continue
		}
		nextPC, nextMode, err := r.hostReturnTarget()
		if err != nil {
			return 0, err
		}
		pc, mode = nextPC, nextMode
	}
	return 0, fmt.Errorf("BREW applet %s exceeded host-call limit after %s", operation, lastHostCall)
}

func describeHostTrap(pc uint32) string {
	switch pc {
	case allocTrap + 2:
		return "AEEStdLib malloc"
	case freeTrap + 2:
		return "AEEStdLib free"
	case shellTrap + 2:
		return "IShell CreateInstance"
	case addRefTrap + 2:
		return "interface AddRef"
	case releaseTrap + 2:
		return "interface Release"
	case returnTrap + 2:
		return "guest return"
	}
	type trapRange struct {
		name  string
		base  uint32
		count uint32
	}
	for _, candidate := range []trapRange{
		{"AEEStdLib", helperMethodTrapBase, helperMethodCount},
		{"IShell", shellMethodTrapBase, shellMethodCount},
		{"IDisplay", displayTrapBase, displayMethodCount},
		{"IHeap", heapTrapBase, heapMethodCount},
		{"ISound", soundTrapBase, soundMethodCount},
		{"IFileMgr", fileMgrTrapBase, fileMgrMethodCount},
		{"IFile", fileTrapBase, fileMethodCount},
		{"IBitmap", bitmapTrapBase, bitmapMethodCount},
		{"IGraphics", graphicsTrapBase, graphicsMethodCount},
		{"ITAPI", tapiTrapBase, tapiMethodCount},
		{"ISoundPlayer", soundPlayerTrapBase, soundPlayerMethods},
		{"INetMgr", netTrapBase, netMethodCount},
		{"ISocket", socketTrapBase, socketMethodCount},
		{"IImage", imageTrapBase, imageMethodCount},
		{"ITextCtl", textCtlTrapBase, textCtlMethodCount},
		{"IMenuCtl", menuCtlTrapBase, menuCtlMethodCount},
		{"IMemAStream", memAStreamTrapBase, memAStreamMethodCount},
		{"IStatic", staticCtlTrapBase, staticCtlMethodCount},
		{"IDBMgr", dbMgrTrapBase, dbMgrMethodCount},
		{"IDatabase", databaseTrapBase, databaseMethodCount},
		{"IDBRecord", dbRecordTrapBase, dbRecordMethodCount},
		{"IKTFService", ktfServiceTrapBase, ktfServiceMethodCount},
	} {
		if pc >= candidate.base+2 && pc < candidate.base+candidate.count*2+2 {
			return fmt.Sprintf("%s slot %d", candidate.name, (pc-2-candidate.base)/2)
		}
	}
	return fmt.Sprintf("host trap 0x%08x", pc-2)
}

func (r *Runtime) handleAppletMethodTrap(
	breakpoint uint32,
) (bool, uint32, cpu.Mode, error) {
	resume := func() (bool, uint32, cpu.Mode, error) {
		pc, mode, err := r.hostReturnTarget()
		return true, pc, mode, err
	}
	boundary := func(iface string, slot uint32) (bool, uint32, cpu.Mode, error) {
		returnAddress, err := r.cpu.ReadRegister(cpu.RegisterLR)
		if err != nil {
			return true, 0, cpu.ModeARM, fmt.Errorf("read BREW %s return address: %w", iface, err)
		}
		var arguments [4]uint32
		for index := range arguments {
			arguments[index], _ = r.cpu.ReadRegister(cpu.RegisterR0 + uint32(index))
		}
		r.boundary = &ExecutionBoundaryError{
			Interface:     iface,
			MethodSlot:    slot,
			GuestReturnPC: returnAddress &^ 1,
			Arguments:     arguments,
		}
		return true, 0, cpu.ModeARM, r.boundary
	}
	if breakpoint == resumeCancelTrap+2 {
		// pfnCancel(AEECallback *) for a callback queued by ISHELL_Resume.
		callback, err := r.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return true, 0, cpu.ModeARM, err
		}
		r.cancelResume(callback)
		return resume()
	}
	if breakpoint == deviceModelTrap+2 {
		if err := r.returnDeviceModel(); err != nil {
			return true, 0, cpu.ModeARM, err
		}
		return resume()
	}
	if breakpoint >= ktfServiceTrapBase+2 && breakpoint < ktfServiceTrapBase+ktfServiceMethodCount*2+2 {
		slot := (breakpoint - 2 - ktfServiceTrapBase) / 2
		switch slot {
		case 2, 3, 5:
			if err := r.ktfSocketMethod(slot); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("IKTFService", slot)
		}
	}

	if breakpoint >= helperMethodTrapBase+2 && breakpoint < helperMethodTrapBase+helperMethodCount*2+2 {
		slot := (breakpoint - 2 - helperMethodTrapBase) / 2
		switch slot {
		case helperMemmoveSlot:
			if err := r.moveGuestMemory(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperMemsetSlot:
			if err := r.fillGuestMemory(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrcpySlot:
			if err := r.copyGuestCString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrcatSlot:
			if err := r.appendGuestCString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrcmpSlot:
			if err := r.compareGuestCStrings(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrlenSlot:
			if err := r.returnCStringLength(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrchrSlot:
			if err := r.findGuestCStringByte(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrrchrSlot:
			if err := r.findLastGuestCStringByte(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperSprintfSlot:
			if err := r.formatResourceName(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrcpySlot:
			if err := r.copyGuestWideString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrcatSlot:
			if err := r.appendGuestWideString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrcmpSlot:
			if err := r.compareGuestWideStrings(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrlenSlot:
			if err := r.returnGuestWideStringLength(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrchrSlot:
			if err := r.findGuestWideStringUnit(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWSprintfSlot:
			if err := r.formatGuestWideString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrToWStrSlot:
			if err := r.convertGuestStringToWide(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrToStrSlot:
			if err := r.convertGuestWideToString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperFloatToWStrSlot:
			if err := r.convertGuestFloatToWide(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperSetupImageSlot:
			if err := r.setupNativeImage(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrDupSlot:
			if err := r.duplicateGuestWideString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperReallocSlot:
			if err := r.reallocateGuest(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrSizeSlot:
			if err := r.returnGuestWideStringSize(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperWStrNCopyNSlot:
			if err := r.copyGuestWideStringN(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperOEMStrLenSlot:
			if err := r.returnOEMStringLength(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperOEMStrSizeSlot:
			if err := r.returnOEMStringSize(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperAtoiSlot:
			if err := r.parseGuestInteger(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperFloatOpSlot, helperFloatCmpSlot:
			if err := r.returnGuestFloatHelper(slot); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperGetRandSlot:
			if err := r.fillGuestRandom(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperGetAEEVersionSlot:
			if err := r.cpu.WriteRegister(cpu.RegisterR0, aeeVersion); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW AEE version: %w", err)
			}
			return resume()
		case helperDbgPrintfSlot:
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW helper slot %d result: %w", slot, err)
			}
			return resume()
		case helperWStrCompressSlot:
			if err := r.compressGuestWideString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperGetTimeMSSlot, helperGetUpTimeMSSlot:
			milliseconds := uint32(r.clock / time.Millisecond)
			// Guest code commonly polls uptime inside a callback. The cooperative
			// clock normally advances between callbacks, so leaving it frozen here
			// turns a valid delay loop into an infinite host-call loop. Charge one
			// deterministic millisecond per observation to model time spent executing
			// the guest while preserving reproducible runs.
			r.clock += time.Millisecond
			if err := r.cpu.WriteRegister(cpu.RegisterR0, milliseconds); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW uptime: %w", err)
			}
			return resume()
		case helperGetSecondsSlot:
			// BREW calendar seconds use the GPS epoch (1980-01-06). The base is
			// fixed unless the host chose a start date, and it advances with the
			// cooperative guest clock.
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.calendarBase()+uint32(r.clock/time.Second)); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW calendar seconds: %w", err)
			}
			return resume()
		case helperGetJulianDateSlot:
			seconds, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW Julian seconds: %w", err)
			}
			destination, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW Julian destination: %w", err)
			}
			// BREW seconds are measured from the GPS epoch. JulianType is seven
			// consecutive uint16 fields: year, month, day, hour, minute, second,
			// and weekday.
			date := time.Date(1980, time.January, 6, 0, 0, 0, 0, time.UTC).Add(time.Duration(seconds) * time.Second)
			var encoded [14]byte
			values := [...]uint16{uint16(date.Year()), uint16(date.Month()), uint16(date.Day()), uint16(date.Hour()), uint16(date.Minute()), uint16(date.Second()), uint16(date.Weekday())}
			for index, value := range values {
				binary.LittleEndian.PutUint16(encoded[index*2:], value)
			}
			if err := r.cpu.WriteMemory(destination, encoded[:]); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("write BREW Julian date: %w", err)
			}
			return resume()
		case helperSysFreeSlot:
			address, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW sysfree address: %w", err)
			}
			r.releaseInterfaceObject(address)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW sysfree status: %w", err)
			}
			return resume()
		case helperCurrentAppletSlot:
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.activeApplet); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW current applet: %w", err)
			}
			return resume()
		case helperStrtoulSlot:
			if err := r.parseGuestUnsignedInteger(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrncpySlot:
			if err := r.copyGuestStringN(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrncmpSlot:
			if err := r.compareGuestStringsN(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStricmpSlot:
			if err := r.compareGuestCStringsFoldASCII(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrstrSlot:
			if err := r.findGuestCString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperMemcmpSlot:
			if err := r.compareGuestMemory(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStrExpandSlot:
			if err := r.expandGuestOEMString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case helperStristrSlot:
			if err := r.findGuestCStringFoldASCII(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("loader helper", slot)
		}
	}
	if breakpoint >= displayTrapBase+2 && breakpoint < displayTrapBase+displayMethodCount*2+2 {
		slot := (breakpoint - 2 - displayTrapBase) / 2
		switch slot {
		case 2: // GetFontMetrics(IDisplay *, AEEFont, int *, int *)
			if err := r.returnFontMetrics(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 3: // MeasureTextEx(IDisplay *, AEEFont, AECHAR *, int, int, int *)
			if err := r.measureDisplayText(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // DrawText(...)
			if err := r.drawDisplayText(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW DrawText status: %w", err)
			}
			return resume()
		case 7: // Update(IDisplay *)
			if err := r.commitFramebufferUpdate(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW display-update status: %w", err)
			}
			return resume()
		case 10: // SetColor(IDisplay *, AEEClrItem, RGBVAL)
			item, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW color item: %w", err)
			}
			value, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW color value: %w", err)
			}
			previous := uint32(0)
			if item < uint32(len(r.displayColors)) {
				previous = r.displayColors[item]
				if value != ^uint32(0) { // RGB_NONE queries the current color without changing it.
					r.displayColors[item] = value
					r.displayColorSet[item] = true
				}
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, previous); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW previous color: %w", err)
			}
			return resume()
		case 5: // DrawRect(IDisplay *, AEERect *, RGBVAL, RGBVAL, flags)
			if err := r.drawDisplayRect(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6: // BitBlt(IDisplay *, xd, yd, w, h, IBitmap *, xs, ys, rop)
			if err := r.blitDisplayBitmap(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 12: // DrawFrame(IDisplay *, AEERect *, AEEFrameType, RGBVAL)
			if err := r.drawDisplayFrame(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 8, 9: // SetAnnunciators, Backlight
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 16: // GetDeviceBitmap(IDisplay *, IBitmap **)
			output, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if output == 0 {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 2); err != nil {
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			var encoded [4]byte
			binary.LittleEndian.PutUint32(encoded[:], deviceBitmapObject)
			if err := r.cpu.WriteMemory(output, encoded[:]); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("write BREW device bitmap: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("IDisplay", slot)
		}
	}
	if breakpoint >= bitmapTrapBase+2 && breakpoint < bitmapTrapBase+bitmapMethodCount*2+2 {
		slot := (breakpoint - 2 - bitmapTrapBase) / 2
		switch slot {
		case 2: // QueryInterface(IBitmap *, AEECLSID, void **)
			object, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			classID, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			output, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			const (
				bitmapInterfaceID = uint32(0x01001021)
				dib20InterfaceID  = uint32(0x0100102c)
				dibInterfaceID    = uint32(0x01001045)
			)
			if output == 0 || classID != bitmapInterfaceID && classID != dib20InterfaceID && classID != dibInterfaceID {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 1); err != nil {
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			var encoded [4]byte
			binary.LittleEndian.PutUint32(encoded[:], object)
			if err := r.cpu.WriteMemory(output, encoded[:]); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("write BREW bitmap interface: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 3: // RGBToNative(IBitmap *, RGBVAL)
			rgb, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			red := uint16(rgb & 0xff)
			green := uint16((rgb >> 8) & 0xff)
			blue := uint16((rgb >> 16) & 0xff)
			native := uint32((red>>3)<<11 | (green>>2)<<5 | blue>>3)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, native); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // NativeToRGB(IBitmap *, NativeColor)
			raw, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			value := uint16(raw)
			red := uint32((value >> 11) & 0x1f)
			green := uint32((value >> 5) & 0x3f)
			blue := uint32(value & 0x1f)
			rgb := (red<<3 | red>>2) | (green<<2|green>>4)<<8 | (blue<<3|blue>>2)<<16
			if err := r.cpu.WriteRegister(cpu.RegisterR0, rgb); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6: // GetPixel(IBitmap *, unsigned, unsigned, NativeColor *)
			if err := r.returnBitmapPixel(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 10: // BltIn(IBitmap *, xDst, yDst, dx, dy, IBitmap *, xSrc, ySrc, rop)
			if err := r.blitBitmapIn(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 12: // GetInfo(IBitmap *, AEEBitmapInfo *, int)
			object, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			output, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			size, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if output == 0 || size < 12 {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 2); err != nil {
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			var header [30]byte
			if err := r.cpu.ReadMemory(object, header[:]); err != nil || binary.LittleEndian.Uint32(header[:4]) != bitmapVTable {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 2); err != nil {
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			var info [12]byte
			binary.LittleEndian.PutUint32(info[0:4], uint32(binary.LittleEndian.Uint16(header[20:22])))
			binary.LittleEndian.PutUint32(info[4:8], uint32(binary.LittleEndian.Uint16(header[22:24])))
			binary.LittleEndian.PutUint32(info[8:12], uint32(header[28]))
			if err := r.cpu.WriteMemory(output, info[:]); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("write BREW bitmap info: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 13: // CreateCompatibleBitmap(IBitmap *, IBitmap **, uint16, uint16)
			output, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			width, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			height, err := r.cpu.ReadRegister(cpu.RegisterR3)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if output == 0 || width == 0 || height == 0 || uint64(width)*uint64(height) > maxNativeImagePixels {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 2); err != nil {
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			object, err := r.createNativeBitmap(image.NewRGBA(image.Rect(0, 0, int(width), int(height))))
			if err != nil {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 1); err != nil {
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			var encoded [4]byte
			binary.LittleEndian.PutUint32(encoded[:], object)
			if err := r.cpu.WriteMemory(output, encoded[:]); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("write compatible BREW bitmap: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("IBitmap", slot)
		}
	}
	if breakpoint >= graphicsTrapBase+2 && breakpoint < graphicsTrapBase+graphicsMethodCount*2+2 {
		slot := (breakpoint - 2 - graphicsTrapBase) / 2
		if handled, err := r.handleGraphicsMethod(slot); handled || err != nil {
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		}
		return boundary("IGraphics", slot)
	}
	if breakpoint >= tapiTrapBase+2 && breakpoint < tapiTrapBase+tapiMethodCount*2+2 {
		slot := (breakpoint - 2 - tapiTrapBase) / 2
		switch slot {
		case 2: // INotifier.SetMask(ITAPI *, uint32 *)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 3: // GetStatus(ITAPI *, TAPIStatus *)
			destination, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if destination == 0 {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 2); err != nil { // EBADPARM
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			// ARM BREW applications use the compiler-packed TAPIStatus ABI: the
			// 16-byte mobile ID and one-byte phone state are followed immediately
			// by the ten flag bits, then the structure is rounded to 20 bytes.
			// Writing the host compiler's 24-byte layout corrupts the caller's next
			// stack local in older games.
			var status [20]byte
			copy(status[:16], []byte("000000000000000\x00"))
			status[16] = 0                                   // AEET_STATE_NONE
			binary.LittleEndian.PutUint16(status[17:], 1<<6) // bRegistered
			if err := r.cpu.WriteMemory(destination, status[:]); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("write BREW telephony status: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("ITAPI", slot)
		}
	}
	if breakpoint >= soundPlayerTrapBase+2 && breakpoint < soundPlayerTrapBase+soundPlayerMethods*2+2 {
		slot := (breakpoint - 2 - soundPlayerTrapBase) / 2
		switch slot {
		case 2: // RegisterNotify(ISoundPlayer *, PFNSOUNDPLAYERSTATUS, void *)
			callback, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			context, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			r.registerSoundPlayerNotify(callback, context)
			return resume()
		case 3: // Set(ISoundPlayer *, AEESoundPlayerInput, void *)
			input, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			data, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if err := r.setSoundPlayerInput(input, data, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // Play
			if err := r.playSoundPlayer(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 5: // Stop
			if err := r.stopSoundPlayer(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6: // Rewind
			r.seekSoundPlayer(false)
			return resume()
		case 7: // FastForward
			r.seekSoundPlayer(true)
			return resume()
		case 8: // Pause
			r.pauseSoundPlayer()
			return resume()
		case 9: // Resume
			r.resumeSoundPlayer()
			return resume()
		case 10, 11, 14, 15, 16: // tempo/tune/query/device/stream controls
			return resume()
		case 12: // SetVolume
			volume, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			r.soundVolume = uint16(min(volume, 100))
			r.setSoundPlayerVolume()
			return resume()
		case 13: // GetVolume, delivered asynchronously on native BREW
			return resume()
		case 17: // BREW 1.1 SetInfo
			info, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			status := uint32(0)
			if err := r.setSoundPlayerInfo(info); err != nil {
				status = 2 // EBADPARM
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, status); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 18: // BREW 1.1 GetInfo
			if err := r.getSoundPlayerInfo(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("ISoundPlayer", slot)
		}
	}
	if breakpoint >= netTrapBase+2 && breakpoint < netTrapBase+netMethodCount*2+2 {
		slot := (breakpoint - 2 - netTrapBase) / 2
		switch slot {
		case 2: // INotifier.SetMask(INetMgr *, const uint32 *)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 3: // INetMgr::GetHostByName
			if err := r.lookupVirtualHost(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // GetLastError
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.netLastError); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 5: // OpenSocket creates ISocket before network connection.
			if err := r.openGuestSocket(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6: // NetStatus
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.netStatus()); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 7: // GetMyIPAddr
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 8, 9, 10, 11: // Linger/event/options: no offline state to mutate.
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 1); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("INetMgr", slot)
		}
	}
	if breakpoint >= socketTrapBase+2 && breakpoint < socketTrapBase+socketMethodCount*2+2 {
		slot := (breakpoint - 2 - socketTrapBase) / 2
		if err := r.handleGuestSocketMethod(slot); err != nil {
			return true, 0, cpu.ModeARM, err
		}
		return resume()
	}
	if breakpoint >= imageTrapBase+2 && breakpoint < imageTrapBase+imageMethodCount*2+2 {
		slot := (breakpoint - 2 - imageTrapBase) / 2
		switch slot {
		case 2: // Draw(IImage *, int x, int y)
			if err := r.drawImage(false); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 3: // DrawFrame(IImage *, int frame, int x, int y)
			if err := r.drawImage(true); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // GetInfo(IImage *, AEEImageInfo *)
			if err := r.returnImageInfo(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 5: // SetParm
			if err := r.setImageParameter(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6: // Start(IImage *, int x, int y)
			if err := r.drawImage(false); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 7, 10: // Stop, Notify
			return resume()
		case 8: // SetStream
			if err := r.setImageStream(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 9: // HandleEvent
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("IImage", slot)
		}
	}
	if breakpoint >= textCtlTrapBase+2 && breakpoint < textCtlTrapBase+textCtlMethodCount*2+2 {
		slot := (breakpoint - 2 - textCtlTrapBase) / 2
		if handled, err := r.handleTextControl(slot); handled || err != nil {
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		}
		return boundary("ITextCtl", slot)
	}
	if breakpoint >= menuCtlTrapBase+2 && breakpoint < menuCtlTrapBase+menuCtlMethodCount*2+2 {
		slot := (breakpoint - 2 - menuCtlTrapBase) / 2
		if handled, err := r.handleMenuControl(slot); handled || err != nil {
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		}
		return boundary("IMenuCtl", slot)
	}
	if breakpoint >= staticCtlTrapBase+2 && breakpoint < staticCtlTrapBase+staticCtlMethodCount*2+2 {
		slot := (breakpoint - 2 - staticCtlTrapBase) / 2
		if handled, err := r.handleStaticControl(slot); handled || err != nil {
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		}
		return boundary("IStatic", slot)
	}
	if breakpoint >= memAStreamTrapBase+2 && breakpoint < memAStreamTrapBase+memAStreamMethodCount*2+2 {
		slot := (breakpoint - 2 - memAStreamTrapBase) / 2
		if err := r.handleMemAStream(slot); err != nil {
			return true, 0, cpu.ModeARM, err
		}
		return resume()
	}
	if breakpoint >= shellMethodTrapBase+2 && breakpoint < shellMethodTrapBase+shellMethodCount*2+2 {
		slot := (breakpoint - 2 - shellMethodTrapBase) / 2
		switch slot {
		case 3: // QueryClass(IShell *, AEECLSID, AEEAppInfo *)
			classID, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW queried ClassID: %w", err)
			}
			output, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW queried app info output: %w", err)
			}
			supported := classID != 0 && classID == r.activeClassID
			if supported && output != 0 {
				// ARM AEEAppInfo is 20 bytes: cls, pszMIF, then six uint16 fields.
				// The current corpus only needs identity and top-visible game flags;
				// resource metadata remains unavailable without the original MIF path.
				var info [20]byte
				binary.LittleEndian.PutUint32(info[0:4], classID)
				binary.LittleEndian.PutUint16(info[18:20], 0x0010|0x0200) // GAME | RUNNING
				if err := r.cpu.WriteMemory(output, info[:]); err != nil {
					return true, 0, cpu.ModeARM, fmt.Errorf("write BREW queried app info: %w", err)
				}
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, boolWord(supported)); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW QueryClass result: %w", err)
			}
			return resume()
		case 4: // GetDeviceInfo(IShell *, AEEDeviceInfo *)
			if err := r.writeDeviceInfo(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 5: // StartApplet(IShell *, AEECLSID, ...)
			classID, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW start-applet ClassID: %w", err)
			}
			status := uint32(3) // AEE_ECLASSNOTSUPPORT
			if classID != 0 && classID == r.activeClassID {
				status = 0
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, status); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW start-applet status: %w", err)
			}
			return resume()
		case 6: // CloseApplet
			r.closeRequested = true
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 7: // CanStartApplet(IShell *, AEECLSID)
			classID, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW startable ClassID: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, boolWord(classID != 0 && classID == r.activeClassID)); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW startable result: %w", err)
			}
			return resume()
		case 8: // ActiveApplet(IShell *) returns the top-visible applet's ClassID.
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.activeClassID); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW active applet ClassID: %w", err)
			}
			return resume()
		case 11: // SetTimer(IShell *, uint32, PFNNOTIFY, void *)
			delayMS, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW timer delay: %w", err)
			}
			function, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW timer callback: %w", err)
			}
			user, err := r.cpu.ReadRegister(cpu.RegisterR3)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW timer context: %w", err)
			}
			if function&^1 == 0 {
				if err := r.cpu.WriteRegister(cpu.RegisterR0, 2); err != nil {
					return true, 0, cpu.ModeARM, err
				}
				return resume()
			}
			// Queue one-shot timers independently. A known module that repeatedly
			// queues the same deadline uses a narrow coalescing compatibility rule.
			r.queueCallback(brewCallback{
				function:  function,
				context:   user,
				remaining: time.Duration(delayMS) * time.Millisecond,
			})
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW timer status: %w", err)
			}
			return resume()
		case 12: // CancelTimer(IShell *, PFNNOTIFY, void *)
			function, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			context, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			kept := r.timers[:0]
			for _, timer := range r.timers {
				functionMatches := function == 0 || timer.function == function
				contextMatches := context == 0 || timer.context == context
				if timer.socket != 0 || !functionMatches || !contextMatches {
					kept = append(kept, timer)
				}
			}
			r.timers = kept
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 13: // GetTimerExpiration(IShell *, PFNNOTIFY, void *)
			function, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			context, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			// Guest code can poll an expiration from inside an event or callback.
			// The cooperative clock otherwise advances only between callbacks,
			// which would turn that valid wait into an infinite host-call loop.
			r.clock += time.Millisecond
			remaining := uint32(0)
			for index := range r.timers {
				timer := &r.timers[index]
				if timer.remaining > 0 {
					timer.remaining -= min(timer.remaining, time.Millisecond)
				}
				if timer.socket == 0 && timer.function == function && timer.context == context {
					if timer.remaining > 0 {
						remaining = uint32(timer.remaining / time.Millisecond)
					}
				}
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, remaining); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW timer expiration: %w", err)
			}
			return resume()
		case 17: // LoadResString(IShell *, const char *, int16, AECHAR *, int)
			if err := r.loadShellResourceString(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 18: // LoadResData(IShell *, const char *, uint16, ResType)
			if err := r.loadShellResourceData(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 19: // LoadResObject(IShell *, const char *, uint16, AEECLSID)
			if err := r.loadShellResourceObject(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 20: // FreeResData(IShell *, void *)
			address, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW resource release address: %w", err)
			}
			r.releaseGuest(address)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 21: // SendEvent(IShell *, flags, AEECLSID, AEEEvent, uint16, uint32)
			if err := r.shellEvent(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 22: // Beep: accept the request without host audio side effects.
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 1); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 23: // GetPrefs
			if err := r.getPreferences(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 24: // SetPrefs
			if err := r.setPreferences(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 28: // MessageBoxText: acknowledge the modal message in headless mode.
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 1); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW MessageBoxText result: %w", err)
			}
			return resume()
		case 32: // GetHandler
			if err := r.getShellHandler(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 34: // RegisterNotify(IShell *, clsNotify, clsType, dwMask)
			// Register the documented network state notifications. The
			// offline INetMgr never changes state, so it emits no events.
			// A zero mask withdraws the registration.
			recipient, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			notifier, err := r.cpu.ReadRegister(cpu.RegisterR2)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			mask, err := r.cpu.ReadRegister(cpu.RegisterR3)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if recipient != r.activeClassID || notifier != Net11ClassID || mask&^brewNetNotifyStates != 0 {
				return boundary("IShell", slot)
			}
			r.netNotifyMask = mask
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 36: // Resume(IShell *, AEECallback *)
			callback, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if callback != 0 {
				data := make([]byte, 24)
				if err := r.cpu.ReadMemory(callback, data); err != nil {
					return true, 0, cpu.ModeARM, fmt.Errorf("read BREW callback: %w", err)
				}
				function := binary.LittleEndian.Uint32(data[16:20])
				context := binary.LittleEndian.Uint32(data[20:24])
				// Resuming a pending callback requeues it once.
				r.cancelResume(callback)
				if function&^1 != 0 {
					// The shell owns a queued AEECallback: CALLBACK_Cancel calls
					// its pfnCancel with the callback, which dequeues it.
					var cancel [8]byte
					binary.LittleEndian.PutUint32(cancel[0:4], resumeCancelTrap|1)
					binary.LittleEndian.PutUint32(cancel[4:8], callback)
					if err := r.cpu.WriteMemory(callback+8, cancel[:]); err != nil {
						return true, 0, cpu.ModeARM, fmt.Errorf("register BREW callback cancel: %w", err)
					}
					r.queueCallback(brewCallback{function: function, context: context, resume: callback})
				}
			}
			return resume()
		case 41: // LoadResDataEx
			if err := r.loadShellResourceDataEx(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("IShell", slot)
		}
	}
	if breakpoint >= heapTrapBase+2 && breakpoint < heapTrapBase+heapMethodCount*2+2 {
		slot := (breakpoint - 2 - heapTrapBase) / 2
		switch slot {
		case 2: // Malloc(IHeap *, uint32)
			size, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW heap allocation size: %w", err)
			}
			address, err := r.allocateGuest(size)
			if err != nil {
				address = 0
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, address); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW heap allocation: %w", err)
			}
			return resume()
		case 4: // Free(IHeap *, void *)
			address, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW heap free address: %w", err)
			}
			r.releaseInterfaceObject(address)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW heap free status: %w", err)
			}
			return resume()
		case 6:
			size, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("read BREW heap availability size: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, boolWord(r.heapCanFit(size))); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW heap availability: %w", err)
			}
			return resume()
		case 7:
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.heapInUse()); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW heap usage: %w", err)
			}
			return resume()
		default:
			return boundary("IHeap", slot)
		}
	}
	if breakpoint >= soundTrapBase+2 && breakpoint < soundTrapBase+soundMethodCount*2+2 {
		slot := (breakpoint - 2 - soundTrapBase) / 2
		switch slot {
		case 2: // RegisterNotify(ISound *, PFNSOUNDSTATUS, void *)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW sound registration status: %w", err)
			}
			return resume()
		case 3: // Set(ISound *, const AEESoundInfo *)
			pointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if pointer != 0 {
				if err := r.cpu.ReadMemory(pointer, r.soundInfo[:]); err != nil {
					return true, 0, cpu.ModeARM, fmt.Errorf("read BREW sound info: %w", err)
				}
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // Get(ISound *, AEESoundInfo *)
			pointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if pointer != 0 {
				if err := r.cpu.WriteMemory(pointer, r.soundInfo[:]); err != nil {
					return true, 0, cpu.ModeARM, fmt.Errorf("write BREW sound info: %w", err)
				}
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 5, 9, 11: // SetDevice, StopTone, StopVibrate
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6, 7, 8, 10: // PlayTone, PlayToneList, PlayFreqTone, Vibrate
			// These official ISound calls are void and asynchronous. The emulator has
			// no tone/vibrator backend, but accepting them preserves the handset ABI
			// and lets games continue without inventing completion callbacks.
			return resume()
		case 12: // SetVolume
			volume, err := r.cpu.ReadRegister(cpu.RegisterR1)
			if err != nil {
				return true, 0, cpu.ModeARM, err
			}
			if volume > 100 {
				volume = 100
			}
			r.soundVolume = uint16(volume)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 13: // GetVolume, delivered through the registered sound callback.
			return resume()
		default:
			return boundary("ISound", slot)
		}
	}
	if breakpoint >= dbMgrTrapBase+2 && breakpoint < dbMgrTrapBase+dbMgrMethodCount*2+2 {
		slot := (breakpoint - 2 - dbMgrTrapBase) / 2
		switch slot {
		case 2: // OpenDatabase
			if err := r.openDatabase(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 3: // Remove
			if err := r.removeDatabase(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // SetCacheSize is a cache hint; this in-memory implementation needs no cache.
			return resume()
		default:
			return boundary("IDBMgr", slot)
		}
	}
	if breakpoint >= databaseTrapBase+2 && breakpoint < databaseTrapBase+databaseMethodCount*2+2 {
		slot := (breakpoint - 2 - databaseTrapBase) / 2
		if err := r.handleDatabase(slot); err != nil {
			return true, 0, cpu.ModeARM, err
		}
		return resume()
	}
	if breakpoint >= dbRecordTrapBase+2 && breakpoint < dbRecordTrapBase+dbRecordMethodCount*2+2 {
		slot := (breakpoint - 2 - dbRecordTrapBase) / 2
		if err := r.handleDBRecord(slot); err != nil {
			return true, 0, cpu.ModeARM, err
		}
		return resume()
	}
	if breakpoint >= fileMgrTrapBase+2 && breakpoint < fileMgrTrapBase+fileMgrMethodCount*2+2 {
		slot := (breakpoint - 2 - fileMgrTrapBase) / 2
		switch slot {
		case 2: // OpenFile(IFileMgr *, const char *, OpenFileMode)
			if err := r.openGuestFile(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 3: // GetInfo(IFileMgr *, const char *, FileInfo *)
			if err := r.returnNamedFileInfo(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // Remove(IFileMgr *, const char *)
			if err := r.removeGuestFile(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 5: // MkDir(IFileMgr *, const char *)
			if err := r.makeGuestDirectory(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6: // RmDir(IFileMgr *, const char *)
			if err := r.removeGuestDirectory(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 7: // Test(IFileMgr *, const char *)
			if err := r.testGuestFile(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 8: // GetFreeSpace(IFileMgr *, uint32 *total)
			if err := r.returnFileSpace(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 9: // GetLastError(IFileMgr *)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.fileMgrLastError); err != nil {
				return true, 0, cpu.ModeARM, fmt.Errorf("return BREW file manager last error: %w", err)
			}
			return resume()
		default:
			return boundary("IFileMgr", slot)
		}
	}
	if breakpoint >= fileTrapBase+2 && breakpoint < fileTrapBase+fileMethodCount*2+2 {
		slot := (breakpoint - 2 - fileTrapBase) / 2
		switch slot {
		case 3: // Read(IFile *, void *, uint32)
			if err := r.readGuestFile(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 4: // Cancel(IFile *)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 5: // Write(IFile *, const void *, uint32)
			if err := r.writeGuestFile(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 6: // GetInfo(IFile *, FileInfo *)
			if err := r.returnFileInfo(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 7: // Seek(IFile *, FileSeekType, int32)
			if err := r.seekGuestFile(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		case 8: // Truncate(IFile *, uint32)
			if err := r.truncateGuestFile(); err != nil {
				return true, 0, cpu.ModeARM, err
			}
			return resume()
		default:
			return boundary("IFile", slot)
		}
	}
	return false, 0, cpu.ModeARM, nil
}

// RunCallbacks advances the cooperative clock and executes non-cancelable
// ownership cleanups before ordinary shell timers. Callbacks rearmed by a
// callback remain queued for a later frame.
func (r *Runtime) RunCallbacks(ctx context.Context, elapsed time.Duration) error {
	if elapsed > 0 {
		if err := r.media.Advance(r.clock, r.clock+elapsed, r.mediaEvents); err != nil {
			return fmt.Errorf("advance BREW audio: %w", err)
		}
		r.clock += elapsed
	}
	r.pollKTFSocket()
	soundNotifications, err := r.collectSoundNotifications()
	if err != nil {
		return err
	}
	cleanup := append([]brewCallback(nil), r.cleanupCallbacks...)
	r.cleanupCallbacks = r.cleanupCallbacks[:0]
	var due []brewCallback
	for index := range r.timers {
		callback := &r.timers[index]
		if callback.serial == 0 {
			r.callbackSerial++
			callback.serial = r.callbackSerial
		}
		callback.remaining -= elapsed
		if callback.remaining <= 0 {
			due = append(due, *callback)
		}
	}
	for index, callback := range cleanup {
		if err := r.runCallback(ctx, callback); err != nil {
			return err
		}
		if r.closeRequested {
			r.cleanupCallbacks = append(append([]brewCallback(nil), cleanup[index+1:]...), r.cleanupCallbacks...)
			return nil
		}
	}
	for index, notification := range soundNotifications {
		if err := r.runSoundNotification(ctx, notification); err != nil {
			return err
		}
		if r.closeRequested {
			r.soundPlayer.notifications = append(soundNotifications[index+1:], r.soundPlayer.notifications...)
			return nil
		}
	}
	// Keep due timers in the live queue until they are invoked. Earlier
	// callbacks may cancel or replace them, including timers due in this frame.
	// Serial identities distinguish a replacement from the old queued callback.
	for _, expired := range due {
		found := false
		for index, callback := range r.timers {
			if callback.serial != expired.serial {
				continue
			}
			found = true
			r.timers = append(r.timers[:index], r.timers[index+1:]...)
			if err := r.runCallback(ctx, callback); err != nil {
				return err
			}
			if r.closeRequested {
				return nil
			}
			break
		}
		if !found && expired.socket == 0 && expired.resume == 0 && r.deliverCanceledDueTimers {
			// This applet treats already-expired callbacks as dispatched even
			// when a preceding callback cancels their timer in the same frame.
			if err := r.runCallback(ctx, expired); err != nil {
				return err
			}
			if r.closeRequested {
				return nil
			}
		}
	}
	posted := append([]brewPostedEvent(nil), r.postedEvents...)
	r.postedEvents = r.postedEvents[:0]
	for index, event := range posted {
		if event.socket != nil && event.socket.closed {
			continue
		}
		if event.classID != 0 && event.classID != r.activeClassID {
			continue
		}
		if _, err := r.DispatchEvent(ctx, event.event, event.wParam, event.dwParam); err != nil {
			return fmt.Errorf("dispatch BREW posted event 0x%03x: %w", event.event, err)
		}
		if event.event == ktfSendComplete && event.wParam == brewNetError && event.socket != nil {
			event.socket.failedSend = true
		}
		if r.closeRequested {
			r.postedEvents = append(append([]brewPostedEvent(nil), posted[index+1:]...), r.postedEvents...)
			return nil
		}
	}
	return nil
}

func (r *Runtime) queueCallback(callback brewCallback) {
	if r.coalesceIdenticalTimers && callback.socket == 0 {
		for _, existing := range r.timers {
			if existing.socket == 0 && existing.function == callback.function && existing.context == callback.context && existing.remaining == callback.remaining {
				return
			}
		}
	}
	r.callbackSerial++
	callback.serial = r.callbackSerial
	r.timers = append(r.timers, callback)
}

// cancelResume dequeues the callback that ISHELL_Resume queued for an
// AEECallback and clears the cancel registration the shell wrote into it.
func (r *Runtime) cancelResume(callback uint32) {
	pending := false
	r.timers = slices.DeleteFunc(r.timers, func(c brewCallback) bool {
		if c.resume == callback {
			pending = true
		}
		return c.resume == callback
	})
	if pending {
		r.clearResumeCancel(callback)
	}
}

// BREW clears pfnCancel when it dispatches or cancels a resumed callback. The
// registration is cleared only while it still names the shell, because the
// game may have reused or freed the AEECallback.
func (r *Runtime) clearResumeCancel(callback uint32) {
	var cancel [8]byte
	if r.cpu.ReadMemory(callback+8, cancel[:]) != nil ||
		binary.LittleEndian.Uint32(cancel[0:4]) != resumeCancelTrap|1 ||
		binary.LittleEndian.Uint32(cancel[4:8]) != callback {
		return
	}
	_ = r.cpu.WriteMemory(callback+8, make([]byte, 8))
}

func (r *Runtime) runCallback(ctx context.Context, callback brewCallback) error {
	if callback.resume != 0 {
		r.clearResumeCancel(callback.resume)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: callback.context,
		cpu.RegisterR1: 0,
		cpu.RegisterR2: 0,
		cpu.RegisterR3: 0,
		cpu.RegisterSP: stackEntrySP,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := r.cpu.WriteRegister(register, value); err != nil {
			return fmt.Errorf("initialize BREW callback register r%d: %w", register, err)
		}
	}
	pc, mode := branchTarget(callback.function)
	updatesBefore := r.updates
	if _, err := r.runAppletCode(ctx, pc, mode, "timer callback"); err != nil {
		return fmt.Errorf("run BREW callback 0x%08x with context 0x%08x: %w", callback.function, callback.context, err)
	}
	if r.updates == updatesBefore {
		if err := r.commitImplicitFramebuffer(); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) postShellEvent() error {
	classID, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW posted-event ClassID: %w", err)
	}
	event, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW posted-event code: %w", err)
	}
	stack, err := r.cpu.ReadRegister(cpu.RegisterSP)
	if err != nil {
		return fmt.Errorf("read BREW posted-event stack: %w", err)
	}
	var encoded [8]byte
	if err := r.cpu.ReadMemory(stack, encoded[:]); err != nil {
		return fmt.Errorf("read BREW posted-event parameters: %w", err)
	}
	if len(r.postedEvents) >= maxPostedEvents {
		return r.cpu.WriteRegister(cpu.RegisterR0, 1)
	}
	r.postedEvents = append(r.postedEvents, brewPostedEvent{
		classID: classID,
		event:   event,
		wParam:  binary.LittleEndian.Uint32(encoded[0:4]),
		dwParam: binary.LittleEndian.Uint32(encoded[4:8]),
	})
	return r.cpu.WriteRegister(cpu.RegisterR0, 0)
}

// Bootstrap executes the genuine module entry and module factory. A successful
// result proves executable ARM code was reached and produced its module object.
func (r *Runtime) Bootstrap(ctx context.Context) error {
	if r.moduleObject != 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for register, value := range map[uint32]uint32{
		// The offset-zero veneer reshuffles these into the generic module
		// constructor as shell and loader-helper arguments respectively.
		cpu.RegisterR0: shellObject,
		cpu.RegisterR1: helperBase,
		cpu.RegisterR2: outputAddr,
		cpu.RegisterSP: stackEntrySP,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := r.cpu.WriteRegister(register, value); err != nil {
			return fmt.Errorf("initialize BREW register r%d: %w", register, err)
		}
	}
	var zero [4]byte
	if err := r.cpu.WriteMemory(outputAddr, zero[:]); err != nil {
		return fmt.Errorf("clear BREW module output: %w", err)
	}

	pc, mode := moduleBase, cpu.ModeARM
	for traps := 0; traps < hostCallBudget; traps++ {
		result := r.cpu.Run(ctx, pc, mode, bootstrapInstructionBudget)
		r.lastRunResult = result
		if result.Err != nil {
			return fmt.Errorf("execute BREW module entry at PC 0x%08x: %w", result.PC, result.Err)
		}
		if result.Reason != cpu.StopBreakpoint {
			return fmt.Errorf("execute BREW module entry stopped at PC 0x%08x with reason %d", result.PC, result.Reason)
		}
		switch result.PC {
		case allocTrap + 2:
			if err := r.returnAllocation(); err != nil {
				return err
			}
			lr, err := r.cpu.ReadRegister(cpu.RegisterLR)
			if err != nil {
				return fmt.Errorf("read BREW allocator return address: %w", err)
			}
			pc, mode = branchTarget(lr)
		case freeTrap + 2:
			address, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return fmt.Errorf("read BREW bootstrap free address: %w", err)
			}
			r.releaseInterfaceObject(address)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
				return fmt.Errorf("return BREW bootstrap free status: %w", err)
			}
			nextPC, nextMode, err := r.hostReturnTarget()
			if err != nil {
				return err
			}
			pc, mode = nextPC, nextMode
		case shellTrap + 2:
			if err := r.createShellInstance(); err != nil {
				return err
			}
			nextPC, nextMode, err := r.hostReturnTarget()
			if err != nil {
				return err
			}
			pc, mode = nextPC, nextMode
		case addRefTrap + 2:
			address, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return fmt.Errorf("read BREW bootstrap retained interface: %w", err)
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, r.retainInterfaceObject(address)); err != nil {
				return fmt.Errorf("return BREW bootstrap interface reference count: %w", err)
			}
			nextPC, nextMode, err := r.hostReturnTarget()
			if err != nil {
				return err
			}
			pc, mode = nextPC, nextMode
		case releaseTrap + 2:
			address, err := r.cpu.ReadRegister(cpu.RegisterR0)
			if err != nil {
				return fmt.Errorf("read BREW bootstrap released interface: %w", err)
			}
			remaining := r.releaseInterfaceObject(address)
			if err := r.cpu.WriteRegister(cpu.RegisterR0, remaining); err != nil {
				return fmt.Errorf("return BREW bootstrap released interface reference count: %w", err)
			}
			nextPC, nextMode, err := r.hostReturnTarget()
			if err != nil {
				return err
			}
			pc, mode = nextPC, nextMode
		case returnTrap + 2:
			var encoded [4]byte
			if err := r.cpu.ReadMemory(outputAddr, encoded[:]); err != nil {
				return fmt.Errorf("read BREW module object: %w", err)
			}
			r.moduleObject = binary.LittleEndian.Uint32(encoded[:])
			if r.moduleObject < heapBase || r.moduleObject >= heapBase+heapSize {
				return fmt.Errorf("BREW module factory returned invalid object 0x%08x", r.moduleObject)
			}
			return nil
		default:
			handled, nextPC, nextMode, err := r.handleAppletMethodTrap(result.PC)
			if err != nil {
				return err
			}
			if !handled {
				return fmt.Errorf("unexpected BREW bootstrap breakpoint at PC 0x%08x", result.PC-2)
			}
			pc, mode = nextPC, nextMode
		}
	}
	return fmt.Errorf("BREW bootstrap exceeded host-call limit")
}

func boolWord(value bool) uint32 {
	if value {
		return 1
	}
	return 0
}

func (r *Runtime) writeDeviceInfo() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW device-info pointer: %w", err)
	}
	if address == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	// AEEDeviceInfo starts with eight stable uint16 fields followed by stable
	// scalar fields through dwLang. Bitfields and handset-specific extensions are
	// intentionally left zero rather than guessed.
	data := make([]byte, 44)
	for index, value := range []uint16{uint16(r.screenWidth), uint16(r.screenHeight), 0, 0, 8, 1, 0, 16} {
		binary.LittleEndian.PutUint16(data[index*2:], value)
	}
	binary.LittleEndian.PutUint32(data[24:], heapSize)
	if err := r.cpu.WriteMemory(address, data); err != nil {
		return fmt.Errorf("write BREW device info: %w", err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
		return fmt.Errorf("return BREW device-info status: %w", err)
	}
	return nil
}

func (r *Runtime) fillGuestMemory() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW memset destination: %w", err)
	}
	value, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW memset value: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW memset size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW memset size %d exceeds exact-title heap", size)
	}
	data := make([]byte, size)
	if byte(value) != 0 {
		for index := range data {
			data[index] = byte(value)
		}
	}
	if err := r.cpu.WriteMemory(address, data); err != nil {
		return fmt.Errorf("write BREW memset span at 0x%08x: %w", address, err)
	}
	return nil
}

func (r *Runtime) moveGuestMemory() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW memmove destination: %w", err)
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW memmove source: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW memmove size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW memmove size %d exceeds exact-title heap", size)
	}
	data := make([]byte, size)
	if err := r.cpu.ReadMemory(source, data); err != nil {
		return fmt.Errorf("read BREW memmove span source=0x%08x destination=0x%08x size=%d: %w", source, destination, size, err)
	}
	if err := r.cpu.WriteMemory(destination, data); err != nil {
		return fmt.Errorf("write BREW memmove span source=0x%08x destination=0x%08x size=%d: %w", source, destination, size, err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, destination); err != nil {
		return fmt.Errorf("return BREW memmove destination: %w", err)
	}
	return nil
}

func (r *Runtime) returnCStringLength() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strlen pointer: %w", err)
	}
	const maxCString = uint32(1 << 20)
	var one [1]byte
	for length := uint32(0); length < maxCString; length++ {
		if err := r.cpu.ReadMemory(address+length, one[:]); err != nil {
			return fmt.Errorf("read BREW strlen byte at 0x%08x: %w", address+length, err)
		}
		if one[0] == 0 {
			if err := r.cpu.WriteRegister(cpu.RegisterR0, length); err != nil {
				return fmt.Errorf("return BREW strlen result: %w", err)
			}
			return nil
		}
	}
	return fmt.Errorf("BREW strlen at 0x%08x exceeded %d bytes", address, maxCString)
}

func (r *Runtime) returnOEMStringSize() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW OEMSTRSIZE pointer: %w", err)
	}
	if address == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	const maxCString = uint32(1 << 20)
	var one [1]byte
	for length := uint32(0); length < maxCString; length++ {
		if length > ^uint32(0)-address {
			return fmt.Errorf("BREW OEMSTRSIZE address overflow at 0x%08x", address)
		}
		if err := r.cpu.ReadMemory(address+length, one[:]); err != nil {
			return fmt.Errorf("read BREW OEMSTRSIZE byte at 0x%08x: %w", address+length, err)
		}
		if one[0] == 0 {
			size := uint32(0)
			if length != 0 {
				size = length + 1
			}
			if err := r.cpu.WriteRegister(cpu.RegisterR0, size); err != nil {
				return fmt.Errorf("return BREW OEMSTRSIZE result: %w", err)
			}
			return nil
		}
	}
	return fmt.Errorf("BREW OEMSTRSIZE at 0x%08x exceeded %d bytes", address, maxCString)
}

func (r *Runtime) readCString(address uint32) (string, error) {
	const maxCString = uint32(4096)
	data := make([]byte, 0, 64)
	var one [1]byte
	for offset := uint32(0); offset < maxCString; offset++ {
		if err := r.cpu.ReadMemory(address+offset, one[:]); err != nil {
			return "", fmt.Errorf("read BREW string at 0x%08x: %w", address+offset, err)
		}
		if one[0] == 0 {
			return string(data), nil
		}
		data = append(data, one[0])
	}
	return "", fmt.Errorf("BREW string at 0x%08x exceeded %d bytes", address, maxCString)
}

func (r *Runtime) copyGuestCString() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strcpy destination: %w", err)
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strcpy source: %w", err)
	}
	text, err := r.readCString(source)
	if err != nil {
		return err
	}
	if err := r.cpu.WriteMemory(destination, append([]byte(text), 0)); err != nil {
		return fmt.Errorf("write BREW strcpy destination: %w", err)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, destination)
}

func (r *Runtime) appendGuestCString() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strcat destination: %w", err)
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strcat source: %w", err)
	}
	prefix, err := r.readCString(destination)
	if err != nil {
		return err
	}
	suffix, err := r.readCString(source)
	if err != nil {
		return err
	}
	if len(prefix)+len(suffix)+1 > int(heapSize) {
		return fmt.Errorf("BREW strcat result exceeds runtime limit")
	}
	if err := r.cpu.WriteMemory(destination, append([]byte(prefix+suffix), 0)); err != nil {
		return fmt.Errorf("write BREW strcat destination: %w", err)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, destination)
}

func (r *Runtime) copyGuestWideString() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrcpy destination: %w", err)
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wstrcpy source: %w", err)
	}
	const maxWideStringUnits = uint32(1 << 19)
	data := make([]byte, 0, 64)
	var encoded [2]byte
	for units := uint32(0); units < maxWideStringUnits; units++ {
		address := source + units*2
		if err := r.cpu.ReadMemory(address, encoded[:]); err != nil {
			return fmt.Errorf("read BREW wstrcpy unit at 0x%08x: %w", address, err)
		}
		data = append(data, encoded[:]...)
		if binary.LittleEndian.Uint16(encoded[:]) == 0 {
			if err := r.cpu.WriteMemory(destination, data); err != nil {
				return fmt.Errorf("write BREW wstrcpy destination: %w", err)
			}
			return r.cpu.WriteRegister(cpu.RegisterR0, destination)
		}
	}
	return fmt.Errorf("BREW wstrcpy source at 0x%08x exceeded %d UTF-16 units", source, maxWideStringUnits)
}

func (r *Runtime) appendGuestWideString() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrcat destination: %w", err)
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wstrcat source: %w", err)
	}
	prefix, err := r.readGuestWideString(destination)
	if err != nil {
		return err
	}
	suffix, err := r.readGuestWideString(source)
	if err != nil {
		return err
	}
	const maxWideStringUnits = 1 << 19
	if len(prefix)+len(suffix)+1 > maxWideStringUnits {
		return fmt.Errorf("BREW wstrcat result exceeds runtime limit")
	}
	data := encodeGuestWideString(suffix)
	if err := r.cpu.WriteMemory(destination+uint32(len(prefix))*2, data); err != nil {
		return fmt.Errorf("write BREW wstrcat destination: %w", err)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, destination)
}

func (r *Runtime) readGuestWideString(address uint32) ([]uint16, error) {
	const maxWideStringUnits = uint32(1 << 19)
	units := make([]uint16, 0, 32)
	var encoded [2]byte
	for index := uint32(0); index < maxWideStringUnits; index++ {
		unitAddress := address + index*2
		if err := r.cpu.ReadMemory(unitAddress, encoded[:]); err != nil {
			return nil, fmt.Errorf("read BREW wide-string unit at 0x%08x: %w", unitAddress, err)
		}
		unit := binary.LittleEndian.Uint16(encoded[:])
		if unit == 0 {
			return units, nil
		}
		units = append(units, unit)
	}
	return nil, fmt.Errorf("BREW wide string at 0x%08x exceeded %d UTF-16 units", address, maxWideStringUnits)
}

func encodeGuestWideString(units []uint16) []byte {
	encoded := make([]byte, (len(units)+1)*2)
	for index, unit := range units {
		binary.LittleEndian.PutUint16(encoded[index*2:], unit)
	}
	return encoded
}

func (r *Runtime) compareGuestWideStrings() error {
	leftPointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrcmp left pointer: %w", err)
	}
	rightPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wstrcmp right pointer: %w", err)
	}
	left, err := r.readGuestWideString(leftPointer)
	if err != nil {
		return err
	}
	right, err := r.readGuestWideString(rightPointer)
	if err != nil {
		return err
	}
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	result := int32(0)
	for index := 0; index < limit; index++ {
		if left[index] != right[index] {
			result = int32(left[index]) - int32(right[index])
			break
		}
	}
	if result == 0 && len(left) != len(right) {
		if len(left) < len(right) {
			result = -int32(right[len(left)])
		} else {
			result = int32(left[len(right)])
		}
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, uint32(result))
}

// returnOEMStringLength is AEEStdLib OEMSTRLEN: the number of characters in
// a handset-charset (EUC-KR) string, which is the number of AECHARs
// STRTOWSTR produces from it. 컴온베이비2 sizes its conversion buffer as
// (OEMSTRLEN + 1) * 2 bytes, so the two must count the same way.
func (r *Runtime) returnOEMStringLength() error {
	source, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW OEMSTRLEN pointer: %w", err)
	}
	if source == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	text, err := r.readCString(source)
	if err != nil {
		return err
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, uint32(len(handsetStringUnits(text))))
}

// handsetStringUnits decodes a handset-charset string into the AECHARs
// STRTOWSTR writes for it.
func handsetStringUnits(text string) []uint16 {
	decoded, _, err := transform.Bytes(korean.EUCKR.NewDecoder(), []byte(text))
	if err != nil {
		decoded = bytes.ToValidUTF8([]byte(text), []byte("�"))
	}
	return utf16.Encode([]rune(string(decoded)))
}

func (r *Runtime) convertGuestStringToWide() error {
	source, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strtowstr source: %w", err)
	}
	destination, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strtowstr destination: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW strtowstr destination size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW strtowstr destination size %d exceeds runtime limit", size)
	}
	if size >= 2 {
		text, readErr := r.readCString(source)
		if readErr != nil {
			return readErr
		}
		units := handsetStringUnits(text)
		capacity := int(size/2) - 1
		if len(units) > capacity {
			units = units[:capacity]
		}
		if err := r.cpu.WriteMemory(destination, encodeGuestWideString(units)); err != nil {
			return fmt.Errorf("write BREW strtowstr destination: %w", err)
		}
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, destination)
}

func (r *Runtime) convertGuestWideToString() error {
	source, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrtostr source: %w", err)
	}
	destination, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wstrtostr destination: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW wstrtostr destination size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW wstrtostr destination size %d exceeds runtime limit", size)
	}
	if size != 0 {
		units, readErr := r.readGuestWideString(source)
		if readErr != nil {
			return readErr
		}
		encoded, _, encodeErr := transform.Bytes(korean.EUCKR.NewEncoder(), []byte(string(utf16.Decode(units))))
		if encodeErr != nil {
			encoded = []byte(string(utf16.Decode(units)))
		}
		capacity := int(size) - 1
		if len(encoded) > capacity {
			encoded = encoded[:capacity]
		}
		if err := r.cpu.WriteMemory(destination, append(encoded, 0)); err != nil {
			return fmt.Errorf("write BREW wstrtostr destination: %w", err)
		}
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, destination)
}

func (r *Runtime) returnGuestWideStringSize() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrsize pointer: %w", err)
	}
	units, err := r.readGuestWideString(address)
	if err != nil {
		return err
	}
	size := uint32(0)
	if len(units) != 0 {
		size = uint32((len(units) + 1) * 2)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, size)
}

func (r *Runtime) copyGuestWideStringN() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrncopyn destination: %w", err)
	}
	destinationBytes, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wstrncopyn destination size: %w", err)
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW wstrncopyn source: %w", err)
	}
	rawSourceLength, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW wstrncopyn source length: %w", err)
	}
	if destinationBytes > heapSize {
		return fmt.Errorf("BREW wstrncopyn destination size %d exceeds runtime limit", destinationBytes)
	}
	units, err := r.readGuestWideString(source)
	if err != nil {
		return err
	}
	if sourceLength := int32(rawSourceLength); sourceLength >= 0 && int(sourceLength) < len(units) {
		units = units[:sourceLength]
	}
	capacity := int(destinationBytes / 2)
	if capacity == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	if len(units) >= capacity {
		units = units[:capacity-1]
	}
	if err := r.cpu.WriteMemory(destination, encodeGuestWideString(units)); err != nil {
		return fmt.Errorf("write BREW wstrncopyn destination: %w", err)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, uint32(len(units)))
}

func (r *Runtime) formatGuestWideString() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wsprintf destination: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wsprintf destination size: %w", err)
	}
	formatPointer, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW wsprintf format: %w", err)
	}
	formatUnits, err := r.readGuestWideString(formatPointer)
	if err != nil {
		return err
	}
	format := string(utf16.Decode(formatUnits))
	arg := func(index uint32) (uint32, error) {
		if index == 0 {
			return r.cpu.ReadRegister(cpu.RegisterR3)
		}
		sp, readErr := r.cpu.ReadRegister(cpu.RegisterSP)
		if readErr != nil {
			return 0, readErr
		}
		var encoded [4]byte
		if readErr := r.cpu.ReadMemory(sp+(index-1)*4, encoded[:]); readErr != nil {
			return 0, readErr
		}
		return binary.LittleEndian.Uint32(encoded[:]), nil
	}
	values := make([]any, 0, 8)
	goFormat := make([]byte, 0, len(format))
	cursor := 0
	argumentIndex := uint32(0)
	for index := 0; index < len(format); index++ {
		if format[index] != '%' {
			continue
		}
		if index+1 < len(format) && format[index+1] == '%' {
			index++
			continue
		}
		end := index + 1
		for end < len(format) && strings.ContainsRune("-+ #0.123456789", rune(format[end])) {
			end++
		}
		verbStart := end
		if end < len(format) && format[end] == 'l' {
			// BREW's 32-bit ARM long occupies one argument word. Go's fmt
			// has no length modifier, so omit it from the normalized format.
			end++
			if end >= len(format) || !strings.ContainsRune("diuXx", rune(format[end])) {
				return fmt.Errorf("BREW execution boundary: unsupported wsprintf format %q", format)
			}
		}
		if end >= len(format) || !strings.ContainsRune("cdisuXx", rune(format[end])) {
			return fmt.Errorf("BREW execution boundary: unsupported wsprintf format %q", format)
		}
		goFormat = append(goFormat, format[cursor:verbStart]...)
		goVerb := format[end]
		if goVerb == 'i' || goVerb == 'u' {
			goVerb = 'd'
		}
		goFormat = append(goFormat, goVerb)
		cursor = end + 1
		value, readErr := arg(argumentIndex)
		if readErr != nil {
			return fmt.Errorf("read BREW wsprintf argument %d: %w", argumentIndex, readErr)
		}
		switch format[end] {
		case 'c':
			values = append(values, rune(uint16(value)))
		case 's':
			units, stringErr := r.readGuestWideString(value)
			if stringErr != nil {
				return stringErr
			}
			values = append(values, string(utf16.Decode(units)))
		case 'd', 'i':
			values = append(values, int32(value))
		case 'u':
			values = append(values, value)
		case 'x', 'X':
			values = append(values, value)
		}
		argumentIndex++
		index = end
	}
	goFormat = append(goFormat, format[cursor:]...)
	if size > heapSize {
		return fmt.Errorf("BREW wsprintf destination size %d exceeds runtime limit", size)
	}
	if size < 2 {
		return nil
	}
	units := utf16.Encode([]rune(fmt.Sprintf(string(goFormat), values...)))
	capacity := int(size/2) - 1
	if len(units) > capacity {
		units = units[:capacity]
	}
	if err := r.cpu.WriteMemory(destination, encodeGuestWideString(units)); err != nil {
		return fmt.Errorf("write BREW wsprintf result: %w", err)
	}
	return nil
}

func (r *Runtime) expandGuestOEMString() error {
	source, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strexpand source: %w", err)
	}
	count, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strexpand source length: %w", err)
	}
	destination, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW strexpand destination: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW strexpand destination size: %w", err)
	}
	if count > heapSize || size > heapSize {
		return fmt.Errorf("BREW strexpand span exceeds runtime limit")
	}
	if destination == 0 || size < 2 {
		return nil
	}
	raw := make([]byte, count)
	if count != 0 {
		if err := r.cpu.ReadMemory(source, raw); err != nil {
			return fmt.Errorf("read BREW strexpand source at 0x%08x: %w", source, err)
		}
	}
	if end := bytes.IndexByte(raw, 0); end >= 0 {
		raw = raw[:end]
	}
	decoded, _, decodeErr := transform.Bytes(korean.EUCKR.NewDecoder(), raw)
	if decodeErr != nil {
		decoded = bytes.ToValidUTF8(raw, []byte("\ufffd"))
	}
	units := utf16.Encode([]rune(string(decoded)))
	capacity := int(size/2) - 1
	if len(units) > capacity {
		units = units[:capacity]
	}
	encoded := make([]byte, (len(units)+1)*2)
	for index, unit := range units {
		binary.LittleEndian.PutUint16(encoded[index*2:], unit)
	}
	if err := r.cpu.WriteMemory(destination, encoded); err != nil {
		return fmt.Errorf("write BREW strexpand destination at 0x%08x: %w", destination, err)
	}
	return nil
}

func (r *Runtime) compressGuestWideString() error {
	source, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrcompress source: %w", err)
	}
	rawCount, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wstrcompress source length: %w", err)
	}
	destination, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW wstrcompress destination: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW wstrcompress destination size: %w", err)
	}
	if destination == 0 || size == 0 {
		return nil
	}
	if size > heapSize {
		return fmt.Errorf("BREW wstrcompress destination size %d exceeds runtime limit", size)
	}
	units, err := r.readGuestWideString(source)
	if err != nil {
		return err
	}
	if int32(rawCount) >= 0 && uint32(len(units)) > rawCount {
		units = units[:rawCount]
	}
	encoded, _, encodeErr := transform.Bytes(korean.EUCKR.NewEncoder(), []byte(string(utf16.Decode(units))))
	if encodeErr != nil {
		encoded = []byte(strings.Map(func(value rune) rune {
			if value <= 0x7f {
				return value
			}
			return '?'
		}, string(utf16.Decode(units))))
	}
	if uint32(len(encoded)) >= size {
		encoded = encoded[:size-1]
	}
	encoded = append(encoded, 0)
	if err := r.cpu.WriteMemory(destination, encoded); err != nil {
		return fmt.Errorf("write BREW wstrcompress destination at 0x%08x: %w", destination, err)
	}
	return nil
}

func (r *Runtime) returnGuestWideStringLength() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrlen pointer: %w", err)
	}
	const maxWideStringUnits = uint32(1 << 19)
	var encoded [2]byte
	for units := uint32(0); units < maxWideStringUnits; units++ {
		unitAddress := address + units*2
		if err := r.cpu.ReadMemory(unitAddress, encoded[:]); err != nil {
			return fmt.Errorf("read BREW wstrlen unit at 0x%08x: %w", unitAddress, err)
		}
		if binary.LittleEndian.Uint16(encoded[:]) == 0 {
			return r.cpu.WriteRegister(cpu.RegisterR0, units)
		}
	}
	return fmt.Errorf("BREW wstrlen at 0x%08x exceeded %d UTF-16 units", address, maxWideStringUnits)
}

func (r *Runtime) findGuestWideStringUnit() error {
	pointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW wstrchr string pointer: %w", err)
	}
	rawValue, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW wstrchr value: %w", err)
	}
	units, err := r.readGuestWideString(pointer)
	if err != nil {
		return err
	}
	value := uint16(rawValue)
	for index, unit := range units {
		if unit == value {
			return r.cpu.WriteRegister(cpu.RegisterR0, pointer+uint32(index*2))
		}
	}
	if value == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, pointer+uint32(len(units)*2))
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, 0)
}

func (r *Runtime) compareGuestCStrings() error {
	leftPointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strcmp left pointer: %w", err)
	}
	rightPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strcmp right pointer: %w", err)
	}
	left, err := r.readCString(leftPointer)
	if err != nil {
		return err
	}
	right, err := r.readCString(rightPointer)
	if err != nil {
		return err
	}
	result := int32(strings.Compare(left, right))
	return r.cpu.WriteRegister(cpu.RegisterR0, uint32(result))
}

func (r *Runtime) compareGuestCStringsFoldASCII() error {
	leftPointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW stricmp left pointer: %w", err)
	}
	rightPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW stricmp right pointer: %w", err)
	}
	left, err := r.readCString(leftPointer)
	if err != nil {
		return err
	}
	right, err := r.readCString(rightPointer)
	if err != nil {
		return err
	}
	fold := func(value byte) byte {
		if value >= 'A' && value <= 'Z' {
			return value + ('a' - 'A')
		}
		return value
	}
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	result := int32(0)
	for index := 0; index < limit; index++ {
		leftByte, rightByte := fold(left[index]), fold(right[index])
		if leftByte != rightByte {
			result = int32(leftByte) - int32(rightByte)
			break
		}
	}
	if result == 0 && len(left) != len(right) {
		if len(left) < len(right) {
			result = -int32(fold(right[len(left)]))
		} else {
			result = int32(fold(left[len(right)]))
		}
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, uint32(result))
}

func (r *Runtime) findGuestCString() error {
	haystackPointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strstr haystack pointer: %w", err)
	}
	needlePointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strstr needle pointer: %w", err)
	}
	haystack, err := r.readCString(haystackPointer)
	if err != nil {
		return err
	}
	needle, err := r.readCString(needlePointer)
	if err != nil {
		return err
	}
	result := uint32(0)
	if index := strings.Index(haystack, needle); index >= 0 {
		result = haystackPointer + uint32(index)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, result)
}

func (r *Runtime) findGuestCStringByte() error {
	pointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strchr string pointer: %w", err)
	}
	rawValue, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strchr value: %w", err)
	}
	text, err := r.readCString(pointer)
	if err != nil {
		return err
	}
	result := uint32(0)
	value := byte(rawValue)
	if value == 0 {
		result = pointer + uint32(len(text))
	} else if index := strings.IndexByte(text, value); index >= 0 {
		result = pointer + uint32(index)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, result)
}

func (r *Runtime) findLastGuestCStringByte() error {
	pointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strrchr string pointer: %w", err)
	}
	rawValue, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strrchr value: %w", err)
	}
	text, err := r.readCString(pointer)
	if err != nil {
		return err
	}
	result := uint32(0)
	value := byte(rawValue)
	if value == 0 {
		result = pointer + uint32(len(text))
	} else if index := strings.LastIndexByte(text, value); index >= 0 {
		result = pointer + uint32(index)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, result)
}

func (r *Runtime) findGuestCStringFoldASCII() error {
	haystackPointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW stristr haystack pointer: %w", err)
	}
	needlePointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW stristr needle pointer: %w", err)
	}
	haystack, err := r.readCString(haystackPointer)
	if err != nil {
		return err
	}
	needle, err := r.readCString(needlePointer)
	if err != nil {
		return err
	}
	foldASCII := func(text string) string {
		folded := []byte(text)
		for index, value := range folded {
			if value >= 'A' && value <= 'Z' {
				folded[index] = value + ('a' - 'A')
			}
		}
		return string(folded)
	}
	result := uint32(0)
	if index := strings.Index(foldASCII(haystack), foldASCII(needle)); index >= 0 {
		result = haystackPointer + uint32(index)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, result)
}

func (r *Runtime) parseGuestInteger() error {
	pointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW atoi pointer: %w", err)
	}
	text, err := r.readCString(pointer)
	if err != nil {
		return err
	}
	index := 0
	for index < len(text) {
		switch text[index] {
		case ' ', '\t', '\n', '\r', '\v', '\f':
			index++
		default:
			goto sign
		}
	}
sign:
	negative := false
	if index < len(text) && (text[index] == '+' || text[index] == '-') {
		negative = text[index] == '-'
		index++
	}
	var value uint32
	for index < len(text) && text[index] >= '0' && text[index] <= '9' {
		value = value*10 + uint32(text[index]-'0')
		index++
	}
	if negative {
		value = uint32(-int32(value))
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, value)
}

func (r *Runtime) parseGuestUnsignedInteger() error {
	pointer, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strtoul string pointer: %w", err)
	}
	endPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strtoul end pointer: %w", err)
	}
	baseWord, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW strtoul base: %w", err)
	}
	text, err := r.readCString(pointer)
	if err != nil {
		return err
	}
	index := 0
	for index < len(text) && strings.ContainsRune(" \t\n\r\v\f", rune(text[index])) {
		index++
	}
	negative := false
	if index < len(text) && (text[index] == '+' || text[index] == '-') {
		negative = text[index] == '-'
		index++
	}
	base := baseWord
	if base == 0 {
		base = 10
		if index < len(text) && text[index] == '0' {
			base = 8
		}
	}
	digit := func(character byte) uint32 {
		switch {
		case character >= '0' && character <= '9':
			return uint32(character - '0')
		case character >= 'a' && character <= 'z':
			return uint32(character-'a') + 10
		case character >= 'A' && character <= 'Z':
			return uint32(character-'A') + 10
		default:
			return 36
		}
	}
	if (baseWord == 0 || baseWord == 16) && index+2 < len(text) && text[index] == '0' && (text[index+1] == 'x' || text[index+1] == 'X') && digit(text[index+2]) < 16 {
		base = 16
		index += 2
	}
	end := pointer
	var value uint64
	overflow := false
	if base >= 2 && base <= 36 {
		const maxUint32 = uint64(^uint32(0))
		for index < len(text) {
			next := digit(text[index])
			if next >= base {
				break
			}
			if value > (maxUint32-uint64(next))/uint64(base) {
				overflow = true
				value = maxUint32
			} else if !overflow {
				value = value*uint64(base) + uint64(next)
			}
			index++
			end = pointer + uint32(index)
		}
	}
	if end == pointer {
		value = 0
	} else if negative && !overflow {
		value = uint64(-uint32(value))
	}
	if endPointer != 0 {
		var encoded [4]byte
		binary.LittleEndian.PutUint32(encoded[:], end)
		if err := r.cpu.WriteMemory(endPointer, encoded[:]); err != nil {
			return fmt.Errorf("write BREW strtoul end pointer: %w", err)
		}
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, uint32(value))
}

func (r *Runtime) fillGuestRandom() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW random destination: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW random size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW random size %d exceeds runtime limit", size)
	}
	data := make([]byte, size)
	for index := range data {
		r.randomState = r.randomState*1_103_515_245 + 12_345
		data[index] = byte(r.randomState >> 16)
	}
	if err := r.cpu.WriteMemory(destination, data); err != nil {
		return fmt.Errorf("write BREW random bytes: %w", err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
		return fmt.Errorf("return BREW random status: %w", err)
	}
	return nil
}

func (r *Runtime) copyGuestStringN() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strncpy destination: %w", err)
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strncpy source: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW strncpy size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW strncpy size %d exceeds runtime limit", size)
	}
	data := make([]byte, size)
	var one [1]byte
	terminated := false
	for index := uint32(0); index < size && !terminated; index++ {
		if err := r.cpu.ReadMemory(source+index, one[:]); err != nil {
			return fmt.Errorf("read BREW strncpy source byte: %w", err)
		}
		data[index] = one[0]
		terminated = one[0] == 0
	}
	if err := r.cpu.WriteMemory(destination, data); err != nil {
		return fmt.Errorf("write BREW strncpy destination: %w", err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, destination); err != nil {
		return fmt.Errorf("return BREW strncpy destination: %w", err)
	}
	return nil
}

func (r *Runtime) compareGuestStringsN() error {
	left, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW strncmp left pointer: %w", err)
	}
	right, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW strncmp right pointer: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW strncmp size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW strncmp size %d exceeds runtime limit", size)
	}
	var leftByte, rightByte [1]byte
	result := int32(0)
	for index := uint32(0); index < size; index++ {
		if err := r.cpu.ReadMemory(left+index, leftByte[:]); err != nil {
			return fmt.Errorf("read BREW strncmp left byte: %w", err)
		}
		if err := r.cpu.ReadMemory(right+index, rightByte[:]); err != nil {
			return fmt.Errorf("read BREW strncmp right byte: %w", err)
		}
		if leftByte[0] != rightByte[0] {
			result = int32(leftByte[0]) - int32(rightByte[0])
			break
		}
		if leftByte[0] == 0 {
			break
		}
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, uint32(result)); err != nil {
		return fmt.Errorf("return BREW strncmp result: %w", err)
	}
	return nil
}

func (r *Runtime) compareGuestMemory() error {
	left, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW memcmp left pointer: %w", err)
	}
	right, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW memcmp right pointer: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW memcmp size: %w", err)
	}
	if size > heapSize {
		return fmt.Errorf("BREW memcmp size %d exceeds runtime limit", size)
	}
	leftData, rightData := make([]byte, size), make([]byte, size)
	if err := r.cpu.ReadMemory(left, leftData); err != nil {
		return fmt.Errorf("read BREW memcmp left span: %w", err)
	}
	if err := r.cpu.ReadMemory(right, rightData); err != nil {
		return fmt.Errorf("read BREW memcmp right span: %w", err)
	}
	result := int32(0)
	for index := range leftData {
		if leftData[index] != rightData[index] {
			result = int32(leftData[index]) - int32(rightData[index])
			break
		}
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, uint32(result))
}

func (r *Runtime) writeGuestFile() error {
	file, contents, err := r.openFileHandle()
	if err != nil {
		return err
	}
	source, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW file write source: %w", err)
	}
	count, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW file write count: %w", err)
	}
	if count > heapSize {
		return fmt.Errorf("BREW file write count %d exceeds runtime limit", count)
	}
	data := make([]byte, count)
	if err := r.cpu.ReadMemory(source, data); err != nil {
		return fmt.Errorf("read BREW file write data: %w", err)
	}
	end := file.offset + count
	if end < file.offset || end > heapSize {
		return fmt.Errorf("BREW file write extent %d exceeds runtime limit", end)
	}
	if uint32(len(contents)) < end {
		grown := make([]byte, end)
		copy(grown, contents)
		contents = grown
	}
	copy(contents[file.offset:end], data)
	file.offset = end
	r.files[file.path] = contents
	return r.cpu.WriteRegister(cpu.RegisterR0, count)
}

func (r *Runtime) openGuestFile() error {
	mode, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW file open mode: %w", err)
	}
	pathPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW file path pointer: %w", err)
	}
	path, err := r.readCString(pathPointer)
	if err != nil {
		return err
	}
	normalized := normalizeGuestPath(path)
	_, resolved, ok := r.lookupGuestFile(normalized)
	const openFileCreate = uint32(4)
	create := !ok && mode&openFileCreate != 0 && normalized != ""
	if create {
		resolved = normalized
		ok = true
	}
	result := uint32(0)
	r.fileMgrLastError = brewEFileNoExists
	if ok {
		result, err = r.allocateGuest(4)
		if err != nil {
			r.fileMgrLastError = brewENoMemory
			return r.cpu.WriteRegister(cpu.RegisterR0, 0)
		}
		var encoded [4]byte
		binary.LittleEndian.PutUint32(encoded[:], fileVTable)
		if err := r.cpu.WriteMemory(result, encoded[:]); err != nil {
			r.releaseGuest(result)
			return fmt.Errorf("initialize BREW file object: %w", err)
		}
		if create {
			r.files[resolved] = nil
		}
		r.fileHandles[result] = &brewFile{path: resolved}
		r.fileMgrLastError = 0
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, result); err != nil {
		return fmt.Errorf("return BREW file object: %w", err)
	}
	return nil
}

func (r *Runtime) makeGuestDirectory() error {
	pathPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW directory path pointer: %w", err)
	}
	path, err := r.readCString(pathPointer)
	if err != nil {
		return err
	}
	normalized := strings.TrimSuffix(normalizeGuestPath(path), "/")
	status := uint32(1)
	r.fileMgrLastError = brewEBadFileName
	if normalized != "" {
		_, _, fileExists := r.lookupGuestFile(normalized)
		_, directoryExists := r.directories[normalized]
		r.fileMgrLastError = brewEFileExists
		if !fileExists && !directoryExists {
			r.directories[normalized] = struct{}{}
			status, r.fileMgrLastError = 0, 0
		}
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, status); err != nil {
		return fmt.Errorf("return BREW directory creation status: %w", err)
	}
	return nil
}

// removeGuestDirectory removes only a directory the title created with MkDir.
// The SDK requires every file and directory beneath it to be removed first.
func (r *Runtime) removeGuestDirectory() error {
	pathPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW removed directory path pointer: %w", err)
	}
	path, err := r.readCString(pathPointer)
	if err != nil {
		return err
	}
	normalized := strings.TrimSuffix(normalizeGuestPath(path), "/")
	status := uint32(1)
	if _, exists := r.directories[normalized]; normalized == "" {
		r.fileMgrLastError = brewEBadFileName
	} else if !exists {
		r.fileMgrLastError = brewEFileNoExists
	} else if r.guestDirectoryHasChildren(normalized) {
		r.fileMgrLastError = brewEDirNotEmpty
	} else {
		delete(r.directories, normalized)
		status, r.fileMgrLastError = 0, 0
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, status); err != nil {
		return fmt.Errorf("return BREW directory removal status: %w", err)
	}
	return nil
}

func (r *Runtime) guestDirectoryHasChildren(directory string) bool {
	prefix := strings.ToLower(directory + "/")
	for name := range r.files {
		if strings.HasPrefix(strings.ToLower(name), prefix) {
			return true
		}
	}
	for name := range r.directories {
		if strings.HasPrefix(strings.ToLower(name), prefix) {
			return true
		}
	}
	return false
}

func (r *Runtime) testGuestFile() error {
	pathPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW tested path pointer: %w", err)
	}
	path, err := r.readCString(pathPointer)
	if err != nil {
		return err
	}
	normalized := strings.TrimSuffix(normalizeGuestPath(path), "/")
	_, _, ok := r.lookupGuestFile(normalized)
	if !ok {
		_, ok = r.directories[normalized]
	}
	status := uint32(1)
	r.fileMgrLastError = brewEFileNoExists
	if ok {
		status, r.fileMgrLastError = 0, 0
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, status); err != nil {
		return fmt.Errorf("return BREW file test status: %w", err)
	}
	return nil
}

func (r *Runtime) removeGuestFile() error {
	pathPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW removed path pointer: %w", err)
	}
	path, err := r.readCString(pathPointer)
	if err != nil {
		return err
	}
	normalized := normalizeGuestPath(path)
	_, resolved, found := r.lookupGuestFile(normalized)
	status := uint32(1)
	r.fileMgrLastError = brewEFileNoExists
	if found {
		inUse := false
		for _, file := range r.fileHandles {
			if file.path == resolved {
				inUse = true
				break
			}
		}
		r.fileMgrLastError = brewEFileOpen
		if !inUse {
			delete(r.files, resolved)
			status, r.fileMgrLastError = 0, 0
		}
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, status)
}

func normalizeGuestPath(path string) string {
	return strings.TrimPrefix(strings.ReplaceAll(path, "\\", "/"), "fs:/~/")
}

func (r *Runtime) lookupGuestFile(normalized string) ([]byte, string, bool) {
	if contents, ok := r.files[normalized]; ok {
		return contents, normalized, true
	}
	suffix := "/" + normalized
	var match string
	for name := range r.files {
		if strings.EqualFold(name, normalized) ||
			len(name) >= len(suffix) && strings.EqualFold(name[len(name)-len(suffix):], suffix) {
			if match != "" {
				return nil, "", false
			}
			match = name
		}
	}
	if match == "" {
		return nil, "", false
	}
	return r.files[match], match, true
}

func (r *Runtime) returnNamedFileInfo() error {
	pathPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW file-info path pointer: %w", err)
	}
	out, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW file-info output pointer: %w", err)
	}
	path, err := r.readCString(pathPointer)
	if err != nil {
		return err
	}
	contents, _, ok := r.lookupGuestFile(normalizeGuestPath(path))
	if !ok || out == 0 {
		r.fileMgrLastError = brewEFileNoExists
		if ok {
			r.fileMgrLastError = brewEBadParm
		}
		return r.cpu.WriteRegister(cpu.RegisterR0, 1)
	}
	data := make([]byte, 12)
	binary.LittleEndian.PutUint32(data[8:12], uint32(len(contents)))
	if err := r.cpu.WriteMemory(out, data); err != nil {
		return fmt.Errorf("write BREW named file info: %w", err)
	}
	r.fileMgrLastError = 0
	return r.cpu.WriteRegister(cpu.RegisterR0, 0)
}

func (r *Runtime) returnFileSpace() error {
	totalOut, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW file-space output: %w", err)
	}
	const total = uint32(512 * 1024 * 1024)
	const free = uint32(256 * 1024 * 1024)
	if totalOut != 0 {
		var encoded [4]byte
		binary.LittleEndian.PutUint32(encoded[:], total)
		if err := r.cpu.WriteMemory(totalOut, encoded[:]); err != nil {
			return fmt.Errorf("write BREW total file space: %w", err)
		}
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, free); err != nil {
		return fmt.Errorf("return BREW free file space: %w", err)
	}
	r.fileMgrLastError = 0
	return nil
}

// BREW sprintf writes narrow characters as single bytes, including values above
// ASCII. Go's %c would encode those values as UTF-8 and overwrite guest buffers.
type brewNarrowChar byte

func (char brewNarrowChar) Format(state fmt.State, _ rune) {
	width, _ := state.Width()
	padding := bytes.Repeat([]byte{' '}, max(width-1, 0))
	if !state.Flag('-') {
		_, _ = state.Write(padding)
	}
	_, _ = state.Write([]byte{byte(char)})
	if state.Flag('-') {
		_, _ = state.Write(padding)
	}
}

func (r *Runtime) formatResourceName() error {
	destination, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW sprintf destination: %w", err)
	}
	formatPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW sprintf format: %w", err)
	}
	format, err := r.readCString(formatPointer)
	if err != nil {
		return err
	}
	arg := func(index uint32) (int32, error) {
		if index < 2 {
			value, readErr := r.cpu.ReadRegister(cpu.RegisterR2 + index)
			return int32(value), readErr
		}
		sp, readErr := r.cpu.ReadRegister(cpu.RegisterSP)
		if readErr != nil {
			return 0, readErr
		}
		var encoded [4]byte
		if readErr := r.cpu.ReadMemory(sp+(index-2)*4, encoded[:]); readErr != nil {
			return 0, readErr
		}
		return int32(binary.LittleEndian.Uint32(encoded[:])), nil
	}
	values := make([]any, 0, 8)
	goFormat := make([]byte, 0, len(format))
	cursor := 0
	argumentIndex := uint32(0)
	for index := 0; index < len(format); index++ {
		if format[index] != '%' {
			continue
		}
		if index+1 < len(format) && format[index+1] == '%' {
			index++
			continue
		}
		end := index + 1
		for end < len(format) && strings.ContainsRune("-+ #0.123456789", rune(format[end])) {
			end++
		}
		verbStart := end
		if end < len(format) && format[end] == 'l' {
			// A BREW ARM long is 32 bits, not a second variadic word.
			end++
			if end >= len(format) || !strings.ContainsRune("diuXx", rune(format[end])) {
				return fmt.Errorf("BREW execution boundary: unsupported sprintf format %q", format)
			}
		}
		if end >= len(format) || !strings.ContainsRune("cdisuXx", rune(format[end])) {
			return fmt.Errorf("BREW execution boundary: unsupported sprintf format %q", format)
		}
		goFormat = append(goFormat, format[cursor:verbStart]...)
		goVerb := format[end]
		if goVerb == 'i' || goVerb == 'u' {
			goVerb = 'd'
		}
		goFormat = append(goFormat, goVerb)
		cursor = end + 1
		value, readErr := arg(argumentIndex)
		if readErr != nil {
			return fmt.Errorf("read BREW sprintf argument %d: %w", argumentIndex, readErr)
		}
		switch format[end] {
		case 'c':
			values = append(values, brewNarrowChar(uint8(value)))
		case 's':
			text, readErr := r.readCString(uint32(value))
			if readErr != nil {
				return readErr
			}
			values = append(values, text)
		case 'd', 'i':
			values = append(values, value)
		case 'u':
			values = append(values, uint32(value))
		case 'x', 'X':
			values = append(values, uint32(value))
		}
		argumentIndex++
		index = end
	}
	goFormat = append(goFormat, format[cursor:]...)
	text := fmt.Sprintf(string(goFormat), values...)
	data := append([]byte(text), 0)
	if err := r.cpu.WriteMemory(destination, data); err != nil {
		return fmt.Errorf("write BREW sprintf result: %w", err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, uint32(len(text))); err != nil {
		return fmt.Errorf("return BREW sprintf length: %w", err)
	}
	return nil
}

func (r *Runtime) returnFileInfo() error {
	_, contents, err := r.openFileHandle()
	if err != nil {
		return err
	}
	address, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW file-info output: %w", err)
	}
	if address == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, 1)
	}
	// This title allocates a 0x4c-byte FileInfo but only authenticates the stable
	// prefix and reads size at +8. Do not guess the remaining packed layout.
	data := make([]byte, 12)
	binary.LittleEndian.PutUint32(data[0:4], 0) // FA_NORMAL
	binary.LittleEndian.PutUint32(data[4:8], 0) // no fabricated timestamp
	binary.LittleEndian.PutUint32(data[8:12], uint32(len(contents)))
	if err := r.cpu.WriteMemory(address, data); err != nil {
		return fmt.Errorf("write BREW file info: %w", err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
		return fmt.Errorf("return BREW file-info status: %w", err)
	}
	return nil
}

func (r *Runtime) seekGuestFile() error {
	file, contents, err := r.openFileHandle()
	if err != nil {
		return err
	}
	origin, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW seek origin: %w", err)
	}
	rawOffset, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW seek offset: %w", err)
	}
	var base int64
	switch origin {
	case 0:
		base = 0
	case 1:
		base = int64(len(contents))
	case 2:
		base = int64(file.offset)
	default:
		return r.cpu.WriteRegister(cpu.RegisterR0, 1)
	}
	next := base + int64(int32(rawOffset))
	if next < 0 || next > int64(len(contents)) {
		return r.cpu.WriteRegister(cpu.RegisterR0, 1)
	}
	file.offset = uint32(next)
	result := uint32(0)
	if origin == 2 && rawOffset == 0 {
		result = file.offset
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, result); err != nil {
		return fmt.Errorf("return BREW seek position: %w", err)
	}
	return nil
}

func (r *Runtime) truncateGuestFile() error {
	file, contents, err := r.openFileHandle()
	if err != nil {
		return err
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW file truncate size: %w", err)
	}
	if size > heapSize {
		return r.cpu.WriteRegister(cpu.RegisterR0, 1)
	}
	if size <= uint32(len(contents)) {
		contents = contents[:size:size]
	} else {
		grown := make([]byte, size)
		copy(grown, contents)
		contents = grown
	}
	r.files[file.path] = contents
	return r.cpu.WriteRegister(cpu.RegisterR0, 0)
}

func (r *Runtime) readGuestFile() error {
	file, contents, err := r.openFileHandle()
	if err != nil {
		return err
	}
	destination, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW file destination: %w", err)
	}
	requested, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW file byte count: %w", err)
	}
	remaining := uint32(len(contents)) - min(file.offset, uint32(len(contents)))
	count := min(requested, remaining)
	// IFILE_Read reports bytes transferred. A null destination for a non-empty
	// read is an invalid guest request, not a host execution failure. Return zero
	// and leave the stream position intact so legacy callers can take their
	// ordinary short-read/error path instead of faulting the emulator.
	if count != 0 && destination == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	if count != 0 {
		data := contents[file.offset : file.offset+count]
		if err := r.cpu.WriteMemory(destination, data); err != nil {
			return fmt.Errorf("write BREW file read buffer: %w", err)
		}
		file.offset += count
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, count); err != nil {
		return fmt.Errorf("return BREW file read count: %w", err)
	}
	return nil
}

func (r *Runtime) openFileHandle() (*brewFile, []byte, error) {
	object, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return nil, nil, fmt.Errorf("read BREW file object: %w", err)
	}
	file := r.fileHandles[object]
	if file == nil {
		return nil, nil, fmt.Errorf("BREW file object 0x%08x is not open", object)
	}
	contents, ok := r.files[file.path]
	if !ok {
		return nil, nil, fmt.Errorf("BREW file object 0x%08x has no backing file", object)
	}
	return file, contents, nil
}

func (r *Runtime) createShellInstance() error {
	classID, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW shell class ID: %w", err)
	}
	var object uint32
	status := uint32(0)
	switch classID {
	case ShellClassID:
		object = shellObject
	case DisplayClassID:
		object = displayObject
	case HeapClassID:
		object = heapObject
	case FileMgrClassID:
		object = fileMgrObject
	case DBMgrClassID:
		if err = r.mapDatabaseServices(); err != nil {
			status = 1 // AEE_ENOMEM
		} else {
			object = dbMgrObject
		}
	case OptionalDeviceClassID:
		object = deviceModelObject
	case KTFServiceClassID:
		object = ktfServiceObject
	case Sound10ClassID:
		object = soundObject
	case MemAStreamClassID:
		object, err = r.createMemAStream()
		if err != nil {
			status = 1 // AEE_ENOMEM
		}
	case StaticClassID:
		object, err = r.createStaticControl()
		if err != nil {
			status = 1 // AEE_ENOMEM
		}
	case SoundPlayerClassID:
		object = soundPlayerObject
	case GraphicsClassID:
		object = graphicsObject
	case TAPIClassID:
		object = tapiObject
	case Net11ClassID:
		object = netObject
	case TextCtl10ClassID:
		object = textCtlObject
	case SoftKeyCtl10ClassID, IconViewCtl10ClassID, MenuCtl10ClassID, DateCtl10ClassID, ClockCtl10ClassID:
		// MenuCtl, DateCtl and ClockCtl share the stable IControl prefix used by
		// these legacy titles. The headless menu implementation supplies that
		// stateful prefix and safely rejects control-specific extensions.
		object = menuCtlObject
	case WinBMPClassID:
		object, err = r.createWinBMPImage()
		if err != nil {
			status = 1 // AEE_ENOMEM
		}
	default:
		// ISHELL_CreateInstance reports unsupported optional handset services to
		// the guest. Treating feature discovery as a fatal execution boundary
		// prevents applications from taking their documented fallback path.
		status = 3 // AEE_ECLASSNOTSUPPORT
	}
	out, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW shell output pointer: %w", err)
	}
	var encoded [4]byte
	binary.LittleEndian.PutUint32(encoded[:], object)
	if err := r.cpu.WriteMemory(out, encoded[:]); err != nil {
		return fmt.Errorf("write BREW shell object: %w", err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, status); err != nil {
		return fmt.Errorf("return BREW shell creation status: %w", err)
	}
	return nil
}

func (r *Runtime) getShellHandler() error {
	handlerType, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW handler type: %w", err)
	}
	namePointer, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW handler name pointer: %w", err)
	}
	name, err := r.readCString(namePointer)
	if err != nil {
		return fmt.Errorf("read BREW handler name: %w", err)
	}
	classID := uint32(0)
	// HTYPE_VIEWER is zero. WinBMP is the decoder implemented by this runtime,
	// and legacy titles discover it through the standard MIME handler registry
	// before attaching an IMemAStream containing BMP bytes.
	if handlerType == 0 && strings.EqualFold(strings.TrimSpace(name), "image/bmp") {
		classID = WinBMPClassID
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, classID); err != nil {
		return fmt.Errorf("return BREW handler class: %w", err)
	}
	return nil
}

func (r *Runtime) returnDeviceModel() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW device-model buffer: %w", err)
	}
	if address == 0 {
		return fmt.Errorf("BREW device-model buffer is null")
	}
	if err := r.cpu.WriteMemory(address, []byte("KTF-X2000\x00")); err != nil {
		return fmt.Errorf("write BREW device model: %w", err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, 1); err != nil {
		return fmt.Errorf("return BREW device-model success: %w", err)
	}
	return nil
}

func (r *Runtime) framebufferMutated() (bool, error) {
	pixels := make([]byte, r.screenBytes())
	if err := r.cpu.ReadMemory(framebufferBase, pixels); err != nil {
		return false, fmt.Errorf("read BREW guest framebuffer: %w", err)
	}
	for _, value := range pixels {
		if value != 0 {
			return true, nil
		}
	}
	return false, nil
}

// commitFramebufferUpdate records every guest Update call, but only publishes
// a frame after the native RGB565 surface differs from the last committed
// surface. An untouched zero-filled framebuffer is not rendering evidence.
func (r *Runtime) commitFramebufferUpdate() error {
	pixels := make([]byte, r.screenBytes())
	if err := r.cpu.ReadMemory(framebufferBase, pixels); err != nil {
		return fmt.Errorf("snapshot BREW guest framebuffer: %w", err)
	}
	r.updates++
	changed := false
	if len(r.presented) == len(pixels) {
		changed = !bytes.Equal(r.presented, pixels)
	} else {
		for _, value := range pixels {
			if value != 0 {
				changed = true
				break
			}
		}
	}
	if changed {
		r.presented = pixels
		r.guestFrame = true
	}
	return nil
}

// commitImplicitFramebuffer supports early BREW titles that draw directly to
// the primary RGB565 surface without calling IDisplay::Update. A completed
// event or callback is an atomic guest boundary, so publish a detached snapshot
// there rather than exposing live surface mutations while guest code is running.
func (r *Runtime) commitImplicitFramebuffer() error {
	pixels := make([]byte, r.screenBytes())
	if err := r.cpu.ReadMemory(framebufferBase, pixels); err != nil {
		return fmt.Errorf("snapshot BREW direct framebuffer: %w", err)
	}
	if len(r.presented) == len(pixels) && bytes.Equal(r.presented, pixels) {
		return nil
	}
	if len(r.presented) == 0 {
		mutated := false
		for _, value := range pixels {
			if value != 0 {
				mutated = true
				break
			}
		}
		if !mutated {
			return nil
		}
	}
	r.updates++
	r.presented = pixels
	r.guestFrame = true
	return nil
}

func (r *Runtime) drawDisplayRect() error {
	rectPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW display rectangle: %w", err)
	}
	fill, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW display fill color: %w", err)
	}
	sp, err := r.cpu.ReadRegister(cpu.RegisterSP)
	if err != nil {
		return fmt.Errorf("read BREW display stack: %w", err)
	}
	var encoded [8]byte
	if err := r.cpu.ReadMemory(sp, encoded[:4]); err != nil {
		return fmt.Errorf("read BREW DrawRect flags: %w", err)
	}
	flags := binary.LittleEndian.Uint32(encoded[:4])
	x, y, width, height, err := r.displayRectangleBounds(rectPointer)
	if err != nil {
		return err
	}
	if flags == 0 || flags&2 != 0 { // IDF_RECT_FILL
		if err := r.fillDisplayBounds(x, y, width, height, fill); err != nil {
			return err
		}
	}
	if flags&1 != 0 { // IDF_RECT_FRAME
		frame, err := r.cpu.ReadRegister(cpu.RegisterR2)
		if err != nil {
			return fmt.Errorf("read BREW display frame color: %w", err)
		}
		for _, edge := range [][4]int32{
			{x, y, width, 1},
			{x, y + height - 1, width, 1},
			{x, y + 1, 1, height - 2},
			{x + width - 1, y + 1, 1, height - 2},
		} {
			if err := r.fillDisplayBounds(edge[0], edge[1], edge[2], edge[3], frame); err != nil {
				return err
			}
		}
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
		return fmt.Errorf("return BREW DrawRect status: %w", err)
	}
	return nil
}

func (r *Runtime) drawDisplayFrame() error {
	rectPointer, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW frame rectangle: %w", err)
	}
	fill, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW frame fill color: %w", err)
	}
	if err := r.fillDisplayRectangle(rectPointer, fill); err != nil {
		return err
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
		return fmt.Errorf("return BREW DrawFrame status: %w", err)
	}
	return nil
}

func (r *Runtime) fillDisplayRectangle(rectPointer, fill uint32) error {
	x, y, width, height, err := r.displayRectangleBounds(rectPointer)
	if err != nil {
		return err
	}
	return r.fillDisplayBounds(x, y, width, height, fill)
}

func (r *Runtime) displayRectangleBounds(rectPointer uint32) (int32, int32, int32, int32, error) {
	var encoded [8]byte
	x, y, width, height := int32(0), int32(0), int32(r.screenWidth), int32(r.screenHeight)
	if rectPointer != 0 {
		if err := r.cpu.ReadMemory(rectPointer, encoded[:]); err != nil {
			return 0, 0, 0, 0, fmt.Errorf("read BREW DrawRect bounds: %w", err)
		}
		x = int32(int16(binary.LittleEndian.Uint16(encoded[0:2])))
		y = int32(int16(binary.LittleEndian.Uint16(encoded[2:4])))
		width = int32(int16(binary.LittleEndian.Uint16(encoded[4:6])))
		height = int32(int16(binary.LittleEndian.Uint16(encoded[6:8])))
	}
	return x, y, width, height, nil
}

func (r *Runtime) fillDisplayBounds(x, y, width, height int32, fill uint32) error {
	if width <= 0 || height <= 0 {
		return nil
	}
	red := uint16((fill >> 8) & 0xff)
	green := uint16((fill >> 16) & 0xff)
	blue := uint16((fill >> 24) & 0xff)
	native := (red>>3)<<11 | (green>>2)<<5 | blue>>3
	row := make([]byte, r.screenWidth*2)
	for index := uint32(0); index < r.screenWidth; index++ {
		binary.LittleEndian.PutUint16(row[index*2:], native)
	}
	left := max(x, 0)
	top := max(y, 0)
	right := min(x+width, int32(r.screenWidth))
	bottom := min(y+height, int32(r.screenHeight))
	if right > left {
		row = row[:uint32(right-left)*2]
		for py := top; py < bottom; py++ {
			address := framebufferBase + uint32(py)*r.screenWidth*2 + uint32(left)*2
			if err := r.cpu.WriteMemory(address, row); err != nil {
				return fmt.Errorf("write BREW DrawRect row: %w", err)
			}
		}
	}
	return nil
}

func (r *Runtime) returnFontMetrics() error {
	ascentOut, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW font ascent output: %w", err)
	}
	descentOut, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW font descent output: %w", err)
	}
	var encoded [4]byte
	for address, value := range map[uint32]uint32{ascentOut: 12, descentOut: 4} {
		if address == 0 {
			continue
		}
		binary.LittleEndian.PutUint32(encoded[:], value)
		if err := r.cpu.WriteMemory(address, encoded[:]); err != nil {
			return fmt.Errorf("write BREW font metric: %w", err)
		}
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, 16); err != nil {
		return fmt.Errorf("return BREW font height: %w", err)
	}
	return nil
}

func (r *Runtime) measureDisplayText() error {
	textAt, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW measured text: %w", err)
	}
	rawCount, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return fmt.Errorf("read BREW measured character count: %w", err)
	}
	text, err := r.displayText(textAt, rawCount, false)
	if err != nil {
		return err
	}
	sp, err := r.cpu.ReadRegister(cpu.RegisterSP)
	if err != nil {
		return fmt.Errorf("read BREW MeasureTextEx stack: %w", err)
	}
	var encoded [4]byte
	if err := r.cpu.ReadMemory(sp, encoded[:]); err != nil {
		return fmt.Errorf("read BREW maximum text width: %w", err)
	}
	maxWidth := int32(binary.LittleEndian.Uint32(encoded[:]))
	var width int64
	var fits uint32
	for _, character := range text {
		advance, err := r.displayCharacterWidth(character)
		if err != nil {
			return err
		}
		if maxWidth >= 0 && width+advance > int64(maxWidth) {
			break
		}
		width += advance
		fits++
		// pnFits counts AECHAR units, including both halves of a UTF-16 pair.
		if character > 0xffff {
			fits++
		}
	}
	if err := r.cpu.ReadMemory(sp+4, encoded[:]); err != nil {
		return fmt.Errorf("read BREW text-fit output: %w", err)
	}
	fitOut := binary.LittleEndian.Uint32(encoded[:])
	if fitOut != 0 {
		binary.LittleEndian.PutUint32(encoded[:], fits)
		if err := r.cpu.WriteMemory(fitOut, encoded[:]); err != nil {
			return fmt.Errorf("write BREW text-fit count: %w", err)
		}
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, uint32(width)); err != nil {
		return fmt.Errorf("return BREW measured text width: %w", err)
	}
	return nil
}

// Framebuffer returns a detached RGBA conversion of the title's RGB565 native
// surface. presented is true only after guest code mutates and updates it.
func (r *Runtime) Framebuffer() (frame *image.RGBA, presented bool, err error) {
	pixels := r.presented
	frame = image.NewRGBA(image.Rect(0, 0, int(r.screenWidth), int(r.screenHeight)))
	if len(pixels) != int(r.screenBytes()) {
		return frame, false, nil
	}
	for offset := uint32(0); offset < r.screenBytes(); offset += 2 {
		value := binary.LittleEndian.Uint16(pixels[offset:])
		red := uint8((value >> 11) & 0x1f)
		green := uint8((value >> 5) & 0x3f)
		blue := uint8(value & 0x1f)
		index := offset / 2
		frame.SetRGBA(int(index%r.screenWidth), int(index/r.screenWidth), color.RGBA{
			R: red<<3 | red>>2,
			G: green<<2 | green>>4,
			B: blue<<3 | blue>>2,
			A: 0xff,
		})
	}
	return frame, r.guestFrame, nil
}

func (r *Runtime) hostReturnTarget() (uint32, cpu.Mode, error) {
	lr, err := r.cpu.ReadRegister(cpu.RegisterLR)
	if err != nil {
		return 0, cpu.ModeARM, fmt.Errorf("read BREW host-call return address: %w", err)
	}
	pc, mode := branchTarget(lr)
	return pc, mode, nil
}

func (r *Runtime) returnAllocation() error {
	size, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW allocation size: %w", err)
	}
	address, err := r.allocateGuest(size)
	if err != nil {
		// BREW malloc reports allocation failure with NULL. Guest-controlled zero
		// sizes and bounded-arena exhaustion are not host runtime faults.
		address = 0
	}
	if err := r.cpu.WriteRegister(cpu.RegisterR0, address); err != nil {
		return fmt.Errorf("return BREW allocation: %w", err)
	}
	return nil
}

// duplicateGuestWideString is AEEStdLib WSTRDUP, the slot between FREE and
// REALLOC: a copy of an AECHAR string on the applet heap, so the applet's own
// FREE releases it. 모바일 IQ테스트 keeps such a copy as a text item's label
// and later hands it to IDisplay::DrawText. A null source or an exhausted heap
// answers NULL, as MALLOC does.
func (r *Runtime) duplicateGuestWideString() error {
	source, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW WSTRDUP source: %w", err)
	}
	if source == 0 {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	units, err := r.readGuestWideString(source)
	if err != nil {
		return err
	}
	encoded := encodeGuestWideString(units)
	copied, err := r.allocateGuest(uint32(len(encoded)))
	if err != nil {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	if err := r.cpu.WriteMemory(copied, encoded); err != nil {
		r.releaseGuest(copied)
		return fmt.Errorf("write BREW WSTRDUP copy: %w", err)
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, copied)
}

func (r *Runtime) reallocateGuest() error {
	address, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW realloc address: %w", err)
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW realloc size: %w", err)
	}
	if size == 0 {
		r.releaseGuest(address)
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	if address == 0 {
		allocated, allocErr := r.allocateGuest(size)
		if allocErr != nil {
			allocated = 0
		}
		return r.cpu.WriteRegister(cpu.RegisterR0, allocated)
	}
	oldSize, ok := r.heapAllocated[address]
	if !ok {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	allocated, allocErr := r.allocateGuest(size)
	if allocErr != nil {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	copySize := min(oldSize, size)
	contents := make([]byte, copySize)
	if err := r.cpu.ReadMemory(address, contents); err != nil {
		r.releaseGuest(allocated)
		return fmt.Errorf("read BREW realloc source: %w", err)
	}
	if err := r.cpu.WriteMemory(allocated, contents); err != nil {
		r.releaseGuest(allocated)
		return fmt.Errorf("write BREW realloc destination: %w", err)
	}
	r.releaseGuest(address)
	return r.cpu.WriteRegister(cpu.RegisterR0, allocated)
}

func branchTarget(address uint32) (uint32, cpu.Mode) {
	if address&1 != 0 {
		return address &^ 1, cpu.ModeThumb
	}
	return address &^ 3, cpu.ModeARM
}

func (r *Runtime) ModuleObject() uint32 { return r.moduleObject }

// FrameStats reports detached guest framebuffer snapshots committed by explicit
// display updates or completed legacy dispatch boundaries.
func (r *Runtime) FrameStats() (presentCount uint64, frameValid bool) {
	return r.updates, r.guestFrame
}

// EventCount reports successfully completed HandleEvent dispatches by AEEEvent.
func (r *Runtime) EventCount(event uint32) uint64 { return r.eventCounts[event] }

func (r *Runtime) Close() error {
	if r == nil || r.cpu == nil {
		return nil
	}
	return r.cpu.Close()
}

const (
	// defaultCalendarBase is 2000-01-01 in BREW seconds, the fixed start that
	// keeps headless runs reproducible.
	defaultCalendarBase = uint32(630_720_000)
	// gpsEpochUnixSeconds is 1980-01-06T00:00:00Z, where BREW seconds start.
	gpsEpochUnixSeconds = int64(315_964_800)
	// handsetZoneSeconds is the handset's fixed Korean zone. BREW seconds are
	// local time: GETJULIANDATE breaks them down without a zone.
	handsetZoneSeconds = int64(9 * 60 * 60)
)

func (r *Runtime) calendarBase() uint32 {
	if r.calendarStart != 0 {
		return r.calendarStart
	}
	return defaultCalendarBase
}

// SetWallEpoch starts the BREW calendar at a host-chosen Unix time in
// milliseconds. Zero, or a time BREW seconds cannot express, keeps the fixed
// default.
func (r *Runtime) SetWallEpoch(epochMillis int64) {
	seconds := epochMillis/1000 + handsetZoneSeconds - gpsEpochUnixSeconds
	if epochMillis == 0 || seconds <= 0 || seconds > int64(^uint32(0)>>1) {
		r.calendarStart = 0
		return
	}
	r.calendarStart = uint32(seconds)
}
