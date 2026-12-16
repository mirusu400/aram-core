package raptor

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"sort"
	"sync/atomic"

	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	"github.com/mirusu400/aram-core/netauth"

	"github.com/mirusu400/aram-core/application/internal/guest"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	raptorloader "github.com/mirusu400/aram-core/loader/raptor"
	"github.com/mirusu400/aram-core/wipi"
)

var observedPublicAliases = map[string]string{
	"RAPTOR.knlDefTimer":   "MC_knlDefTimer",
	"RAPTOR.knlSetTimer":   "MC_knlSetTimer",
	"RAPTOR.knlUnsetTimer": "MC_knlUnsetTimer",
	"RAPTOR.sndCreate":     "MC_mdaClipCreate",
	"RAPTOR.sndFree":       "MC_mdaClipFree",
	"RAPTOR.sndPlay":       "MC_mdaPlay",
	"RAPTOR.sndPutData":    "MC_mdaClipPutData",
	"RAPTOR.sndSetVolume":  "MC_mdaClipSetVolume",
	"RAPTOR.sndStop":       "MC_mdaStop",
}

// libwipiARAMImportBase starts an ARAM-only synthetic import range used by
// the SDK lab. The public catalog ordinal is added to this base. This is not
// an LGT, Wie, handset, or WIPI-wide ABI claim.
const libwipiARAMImportBase uint32 = 0x7000

// ObservedPublicAPIs projects Raptor provider calls back onto the public
// WIPI-C API selected by the ABI adapter. Provider-private helpers remain out
// of SDK coverage even though they still appear in raw runtime traces.
func (r *Runtime) ObservedPublicAPIs() []string {
	if r == nil || r.Public == nil {
		return nil
	}
	observed := make(map[string]struct{})
	for name := range r.Public.Observed {
		if alias := observedPublicAliases[name]; alias != "" {
			name = alias
		}
		if _, ok := wipi.Lookup(name); ok {
			observed[name] = struct{}{}
		}
	}
	result := make([]string, 0, len(observed))
	for name := range observed {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

const (
	ProfileID = "wipi-1.2.1/lgt/raptor"

	KernelBase = uint32(0x01008000)
	DletBase   = uint32(0x01008400)
	WIPICBase  = uint32(0x01008800)

	raptorImportStubBase  = uint32(0x0110a000)
	raptorImportStubSize  = uint32(0x00004000)
	raptorDletModuleStub  = uint32(0x0110e000)
	raptorDletResolveStub = uint32(0x0110e004)
	raptorDletWaitStub    = uint32(0x0110e008)
	// raptorFramebufferPixelsStub is guest Thumb code rather than a host
	// breakpoint. Keep it beyond the three dlet traps and before the shared
	// return sentinel at 0x0110f000.
	raptorFramebufferPixelsStub = uint32(0x0110e00c)
	raptorStrcmpStub            = uint32(0x0110e050)

	raptorCletHeaderSize = uint32(0x30)
	DependencyDataSlot   = uint32(0x214)

	// The LGT Raptor lifecycle ABI translates HAL key events to these
	// CletHandleEvent type values. The reference Clet compares them directly
	// before dispatching its press and release handlers.
	raptorKeyPressEvent   = uint32(502)
	raptorKeyReleaseEvent = uint32(503)

	// A Clet owns the whole screen: grpGetFrameBufferHeight answers the height
	// MC_grpGetDisplayInfo reports and the pixel pointer names the first row.
	// Titles compare the two heights and shift or shorten their own layout by
	// any difference, so the two must agree (issue #587).
	//
	// Clets clip their own raw-pixel blits, and some write up to this many
	// rows above the first row or below the last one, so the screen's pixels
	// sit between guard rows of this height.
	raptorScreenGuardRows = 24
	// Save states written before Raptor schema 6 ran with the primary surface
	// starting below a 24-row handset strip, unless the exact package was
	// listed as a full-surface title. The Clet has cached that geometry, so
	// such a state keeps it after it is loaded.
	raptorLegacyScreenOriginY = 24

	StartupFrameLimit = 64
)

type Clet struct {
	Table       uint32
	Name        string
	Initialize  uint32
	Start       uint32
	Destroy     uint32
	Pause       uint32
	Resume      uint32
	Paint       uint32
	HandleEvent uint32
}

type CallbackTask struct {
	Callback wipirt.GuestCallback
	// Stack optionally gives a callback which starts while another callback is
	// suspended its own stack. Ordinary FIFO callbacks leave this zero and
	// inherit the Clet's main stack as before.
	Stack uint32
	// Context is the portable CPU state to resume from, kept current by
	// SaveContext; execution is the backend's reusable form of the same
	// state, which RestoreContext prefers (see raptor_task_context.go).
	Context   []byte
	execution taskExecutionContext
}

// CallbackPreemptionStack is the otherwise-unused 128 KiB at the bottom of
// the shared guest stack mapping. Java task stacks begin immediately above it
// and the Clet main stack grows down from the top, so an input callback can run
// here without overwriting the suspended callback's live frames.
const CallbackPreemptionStack = guest.DefaultStackBase + 0x20000

type Runtime struct {
	// The guest initializes Java lazily during an unlocked CPU quantum.
	// Publish its message ingress only after construction has completed.
	SMSHost atomic.Pointer[ktfrt.Runtime]
	CPU     cpu.Backend
	Public  *wipirt.Runtime
	Pkg     raptorloader.Package
	// screenOriginRows is nonzero only after loading a save state written
	// under the handset-strip geometry: the screen's pixel pointer and height
	// then exclude that many top rows. Offscreen framebuffers are unaffected.
	screenOriginRows int
	// screenStripRows moves only the raw pixel pointer the other way, for a
	// Clet that adds the handset's status strip to that pointer itself. The
	// lines it names lie in the guard rows above the screen.
	screenStripRows int
	// legacyScreenOriginRows is the origin a pre-schema-6 state of this
	// package was saved with.
	legacyScreenOriginRows    int
	resourceBytesHelper       uint32
	imagePatches              []ImagePatch
	systemProperties          map[string]string
	preserveStoppedLoops      bool
	nullParseIntZero          bool
	negativeVectorElementNull bool
	// unimplementedNames interns the label for an import ARAM does not
	// implement. See unimplementedImportName.
	unimplementedNames map[raptorImportKey]string
	// javaYieldRequested ends the CPU slice after a Java thread parks itself or
	// a resumable callback reaches a cooperative Java safepoint.
	javaYieldRequested bool
	// callbackTaskActive is true only while the machine is running one of the
	// resumable callback tasks from CallbackTasks. Java safepoints may preempt
	// those tasks, but must not abort synchronous constructor/host callbacks.
	callbackTaskActive bool
	clockPoll          clockPollState
	// javaSafepoint* tracks a hot module-100 ordinal 85 backedge inside the
	// current guest slice. See raptor_java_safepoint.go.
	javaSafepointLR      uint32
	javaSafepointHits    uint32
	javaSafepointYielded bool
	Clet                 Clet
	Java                 *JavaRuntime

	CallbackTasks []*CallbackTask

	// Net services the LGT carrier network/DRM ordinals (106/238). Nil keeps
	// the runtime's default behavior; aram-emu injects an aram-networkd backend.
	Net netauth.Backend

	ModuleInitialized bool
	Started           bool
	// pendingCompletion is a carrier DRM/server response a netauth backend has
	// asked the runtime to deliver to the clet; completionDelay counts the
	// frames left before it is posted, and authRespBuf is the reused guest
	// buffer the response bytes live in. See ServiceAuthCompletion.
	pendingCompletion *netauth.Completion
	completionDelay   int
	authRespBuf       uint32
	resolvedImports   map[raptorImportKey]uint64
	importSlots       []raptorImportKey
	importSlotByKey   map[raptorImportKey]uint32
	ImportTrace       []raptorImportCall
	// Audio history is diagnostic only. Graphics imports must not erase the
	// last playback request before the user can collect a debug bundle.
	AudioImportTrace []guest.DebugRaptorAudioCall
	AudioImportCalls uint64
	// LastJavaThrow names the most recent Java exception the guest raised that
	// ARAM could not deliver to a handler. It is diagnostic only, so it is not
	// part of the deterministic machine state.
	LastJavaThrow string
	// pendingJavaThrow is the same description scoped to one guest slice; see
	// BeginGuestSlice and TakeUndeliveredJavaThrow.
	pendingJavaThrow string
	// uncaughtJavaExceptions counts the Java exceptions that escaped a card
	// key callback and were absorbed; lastUncaughtJavaException keeps the
	// fault text the last one would have ended the session with. See
	// AbsorbUncaughtJavaException. Like LastJavaThrow, they are diagnostic
	// only and not part of the deterministic machine state.
	uncaughtJavaExceptions    uint64
	lastUncaughtJavaException string
	hostCallFrames            [16]cpu.HostCallFrame
	ime                       *inputMethod
	hostCallDepth             int
}

// Options contains immutable Raptor compatibility behavior selected while a
// verified package is loaded.
type Options struct {
	// SystemProperties overrides device identity for an exact package whose
	// bundled compatibility table excludes the generic runtime model.
	SystemProperties map[string]string
	// LegacyFullSurface marks an exact package that already ran on the whole
	// primary surface before that became the behavior of every Clet. It only
	// selects how a save state from before then is interpreted.
	LegacyFullSurface bool
	// ScreenStripRows is how many lines above the drawing origin an exact
	// title expects the screen's raw pixel pointer to start. It must not
	// exceed the screen's guard rows.
	ScreenStripRows int
	// ResourceBytesHelper is an exact-title static Thumb function which takes
	// a Java String in r0 and returns the named packaged resource as byte[].
	ResourceBytesHelper uint32
	// AllowUnterminatedResourceNames recovers packed resource names in an exact
	// title whose Clet omits a terminating NUL before adjacent binary data.
	AllowUnterminatedResourceNames bool
	// ImagePatches are exact-package compatibility repairs. Every write first
	// verifies the word supplied by the package.
	ImagePatches []ImagePatch
	// PreserveStoppedLoops keeps a stopped infinite loop audible while an exact
	// title reuses its sole registered clip for effects.
	PreserveStoppedLoops bool
	// NullParseIntZero and NegativeVectorElementNull are exact-package
	// fallbacks for Java exceptions the Raptor AOT bridge cannot unwind.
	NullParseIntZero          bool
	NegativeVectorElementNull bool
}

// ImagePatch describes one verified replacement in a mapped Raptor image.
type ImagePatch struct {
	Address     uint32
	Expected    uint32
	Replacement uint32
}

type raptorImportKey struct {
	Module  uint32
	Ordinal uint32
}

type raptorImportCall struct {
	Module  uint32
	Ordinal uint32
	Args    [4]uint32
	LR      uint32
}

func InputCallback(
	procedure uint32,
	event machinecore.InputEvent,
) (wipirt.GuestCallback, bool) {
	key, ok := guest.InputKeyCode(event.Control)
	if !ok || procedure == 0 {
		return wipirt.GuestCallback{}, false
	}
	eventType := raptorKeyReleaseEvent
	if event.Pressed {
		eventType = raptorKeyPressEvent
	}
	return wipirt.GuestCallback{
		Procedure: procedure,
		Args: [4]uint32{
			eventType,
			uint32(int32(key)),
			0,
		},
	}, true
}

// IsInputCallback reports whether callback is an event sent through a Clet's
// registered HandleEvent entry.
func IsInputCallback(callback wipirt.GuestCallback, procedure uint32) bool {
	if procedure == 0 || callback.Procedure != procedure {
		return false
	}
	switch callback.Args[0] {
	case raptorKeyPressEvent, raptorKeyReleaseEvent:
		return true
	default:
		return false
	}
}

func NewRuntime(
	backend cpu.Backend,
	public *wipirt.Runtime,
	pkg raptorloader.Package,
) (*Runtime, error) {
	return NewRuntimeWithOptions(backend, public, pkg, Options{})
}

// NewRuntimeWithOptions initializes a Raptor runtime with load-time immutable
// compatibility settings. Saved state carries guest state only: options are
// re-derived from the source package before state restoration.
func NewRuntimeWithOptions(
	backend cpu.Backend,
	public *wipirt.Runtime,
	pkg raptorloader.Package,
	options Options,
) (*Runtime, error) {
	clet, err := inspectRaptorClet(pkg.Image)
	if err != nil {
		return nil, err
	}
	runtime := &Runtime{
		CPU:                       backend,
		Public:                    public,
		Pkg:                       pkg,
		Clet:                      clet,
		legacyScreenOriginRows:    raptorLegacyScreenOriginY,
		screenStripRows:           min(max(options.ScreenStripRows, 0), raptorScreenGuardRows),
		resourceBytesHelper:       options.ResourceBytesHelper,
		imagePatches:              append([]ImagePatch(nil), options.ImagePatches...),
		systemProperties:          make(map[string]string, len(options.SystemProperties)),
		preserveStoppedLoops:      options.PreserveStoppedLoops,
		nullParseIntZero:          options.NullParseIntZero,
		negativeVectorElementNull: options.NegativeVectorElementNull,
		resolvedImports:           make(map[raptorImportKey]uint64),
		importSlotByKey:           make(map[raptorImportKey]uint32),
	}
	for name, value := range options.SystemProperties {
		runtime.systemProperties[name] = value
	}
	// A Raptor Clet reads its own MC_GrpContext, and LGT's runtime spells the
	// struct without the SDK's clip_enabled word.
	public.CompactGraphicsContext = true
	if options.LegacyFullSurface {
		runtime.legacyScreenOriginRows = 0
	}
	public.ScreenPixelGuardRows = raptorScreenGuardRows
	// LGT's MC_grpGetDisplayInfo answers the display count, not M_E_SUCCESS.
	public.DisplayInfoReturnsCount = true
	public.AllowUnterminatedResourceNames = options.AllowUnterminatedResourceNames
	if err := runtime.applyImagePatches(); err != nil {
		return nil, err
	}
	if err := runtime.InstallInterfaces(); err != nil {
		return nil, err
	}
	return runtime, nil
}

func (r *Runtime) applyImagePatches() error {
	var encoded [4]byte
	for _, patch := range r.imagePatches {
		if err := r.CPU.ReadMemory(patch.Address, encoded[:]); err != nil {
			return fmt.Errorf("read Raptor image patch at 0x%08x: %w", patch.Address, err)
		}
		actual := binary.LittleEndian.Uint32(encoded[:])
		if actual != patch.Expected {
			return fmt.Errorf(
				"Raptor image patch at 0x%08x expected 0x%08x, got 0x%08x",
				patch.Address,
				patch.Expected,
				actual,
			)
		}
		binary.LittleEndian.PutUint32(encoded[:], patch.Replacement)
		if err := r.CPU.WriteMemory(patch.Address, encoded[:]); err != nil {
			return fmt.Errorf("write Raptor image patch at 0x%08x: %w", patch.Address, err)
		}
	}
	return nil
}

func inspectRaptorClet(image raptorloader.Image) (Clet, error) {
	data, ok := image.DataSection()
	if !ok || len(data.Data) < int(raptorCletHeaderSize) {
		return Clet{}, fmt.Errorf(
			"initialize Raptor Clet: read-write lifecycle header is missing",
		)
	}
	text, ok := image.CodeSection()
	if !ok {
		return Clet{}, fmt.Errorf("initialize Raptor Clet: code section is missing")
	}
	// Most modules put the lifecycle header at the start of the read-write
	// region, but some place it further in, so find it by its shape rather
	// than by a fixed offset: version 3, the code base, a readable name, and
	// six ARM or Thumb entry points. The base may carry the interworking bit, the
	// same way entry offsets do.
	limit := len(data.Data) - int(raptorCletHeaderSize)
	var module Clet
	for offset := 0; offset <= limit; offset += 4 {
		if clet, ok := raptorCletAt(image, data, text, offset); ok {
			if clet.Start != 0 {
				return clet, nil
			}
			if module.Table == 0 {
				module = clet
			}
		}
	}
	if module.Table != 0 {
		return module, nil
	}
	return Clet{}, fmt.Errorf(
		"initialize Raptor Clet: %s holds no version 3 lifecycle header",
		data.Name,
	)
}

func raptorCletAt(
	image raptorloader.Image,
	data raptorloader.Section,
	text raptorloader.Section,
	offset int,
) (Clet, bool) {
	header := data.Data[offset:]
	initialize := binary.LittleEndian.Uint32(header[4:8])
	if binary.LittleEndian.Uint32(header[0:4]) != 3 ||
		!raptorExecutableAddress(image, initialize&^1) ||
		binary.LittleEndian.Uint32(header[0x0c:0x10]) != 0 ||
		binary.LittleEndian.Uint32(header[0x10:0x14]) != 0 ||
		binary.LittleEndian.Uint32(header[0x14:0x18]) != 0 {
		return Clet{}, false
	}
	name, ok := raptorImageCString(
		image,
		binary.LittleEndian.Uint32(header[8:12]),
		255,
	)
	if !ok || name == "" {
		return Clet{}, false
	}
	clet := Clet{
		Table:       data.Address + uint32(offset),
		Name:        name,
		Initialize:  initialize,
		Start:       binary.LittleEndian.Uint32(header[0x18:0x1c]),
		Destroy:     binary.LittleEndian.Uint32(header[0x1c:0x20]),
		Pause:       binary.LittleEndian.Uint32(header[0x20:0x24]),
		Resume:      binary.LittleEndian.Uint32(header[0x24:0x28]),
		Paint:       binary.LittleEndian.Uint32(header[0x28:0x2c]),
		HandleEvent: binary.LittleEndian.Uint32(header[0x2c:0x30]),
	}
	for _, address := range []uint32{
		clet.Start,
		clet.Destroy,
		clet.Pause,
		clet.Resume,
		clet.Paint,
		clet.HandleEvent,
	} {
		// Bit zero selects Thumb, not validity. ARM callbacks are word-aligned
		// even addresses, as in mixed-toolchain Clets. Keep their mode bit intact
		// for the ordinary callback dispatcher instead of dropping the lifecycle.
		if (address&1 == 0 && address&3 != 0) || !raptorExecutableAddress(image, address&^1) {
			clet.Start = 0
			clet.Destroy = 0
			clet.Pause = 0
			clet.Resume = 0
			clet.Paint = 0
			clet.HandleEvent = 0
			return clet, true
		}
	}
	return clet, true
}

func raptorImageCString(
	image raptorloader.Image,
	address uint32,
	limit int,
) (string, bool) {
	for _, section := range image.Sections {
		if section.ZeroFill() || address < section.Address {
			continue
		}
		offset := uint64(address) - uint64(section.Address)
		if offset >= uint64(len(section.Data)) {
			continue
		}
		available := section.Data[offset:]
		if len(available) > limit+1 {
			available = available[:limit+1]
		}
		end := 0
		for end < len(available) && available[end] != 0 {
			end++
		}
		if end == len(available) {
			return "", false
		}
		return string(available[:end]), true
	}
	return "", false
}

func raptorExecutableAddress(image raptorloader.Image, address uint32) bool {
	for _, section := range image.Sections {
		if !section.Allocated() || !section.Executable() {
			continue
		}
		if address >= section.Address &&
			uint64(address) < uint64(section.Address)+uint64(section.Size) {
			return true
		}
	}
	return false
}

func raptorSectionExecutable(section raptorloader.Section) bool {
	if section.Executable() {
		return true
	}
	// ARM RVCT Raptor modules place their statically linked import veneers in
	// ER_RW without setting SHF_EXECINSTR. Each 16-byte veneer starts by saving
	// LR and branching to the common import dispatcher. The handset executes
	// these records directly, so grant execute permission to the containing
	// section when that unmistakable prologue is present.
	return len(section.Data) >= 8 &&
		binary.LittleEndian.Uint32(section.Data[0:4]) == 0xe52de004 &&
		binary.LittleEndian.Uint32(section.Data[4:8])&0xff000000 == 0xeb000000
}

// raptorMapGranule is the unit a section mapping is padded to. A handset MMU
// maps whole 1 KiB subpages (ARM926), and the native JIT's software TLB
// caches the same 1 KiB pages and only installs a page that lies wholly
// inside its region. An ELF section ends wherever its last symbol does -
// Maple 시그너스's .bss ends at 0x0167d594 - so the globals in the last
// partial page could never be cached: every native access to them bailed,
// the bail heuristic retired those loads to the interpreter for the session,
// and one runtime counter read cost 94,000 detours per 600 frames. Padding
// the mapping to the granule gives the page a full region behind it; the
// padding reads as zero, which is what the handset's zero-filled page held.
const raptorMapGranule = 1024

// mappedSectionSize is the section's size padded to raptorMapGranule, clamped
// so the mapping never reaches the next allocated section.
func mappedSectionSize(image raptorloader.Image, section raptorloader.Section) uint32 {
	start := uint64(section.Address)
	end := start + uint64(section.Size)
	padded := (end + raptorMapGranule - 1) &^ (raptorMapGranule - 1)
	for _, other := range image.AllocatedSections() {
		otherStart := uint64(other.Address)
		if otherStart > start && otherStart < padded {
			padded = otherStart
		}
	}
	if padded > 1<<32 {
		padded = 1 << 32
	}
	return uint32(padded - start)
}

func MapRaptorImage(backend cpu.Backend, image raptorloader.Image) error {
	for _, section := range image.AllocatedSections() {
		permissions := cpu.PermissionRead | cpu.PermissionWrite
		if raptorSectionExecutable(section) {
			permissions |= cpu.PermissionExecute
		}
		if err := backend.Map(section.Address, mappedSectionSize(image, section), permissions); err != nil {
			return fmt.Errorf(
				"map Raptor section %q at 0x%08x: %w",
				section.Name,
				section.Address,
				err,
			)
		}
		if len(section.Data) != 0 {
			if err := backend.WriteMemory(section.Address, section.Data); err != nil {
				return fmt.Errorf(
					"copy Raptor section %q at 0x%08x: %w",
					section.Name,
					section.Address,
					err,
				)
			}
		}
	}
	return nil
}

func (r *Runtime) InstallInterfaces() error {
	r.Public.Services.Media.SetStoppedLoopPreservation(r.preserveStoppedLoops)
	for name, value := range r.systemProperties {
		r.Public.SetSystemProperty(name, value)
	}
	dlet := make([]byte, 12)
	binary.LittleEndian.PutUint32(dlet[0:4], raptorDletModuleStub|1)
	binary.LittleEndian.PutUint32(dlet[4:8], raptorDletResolveStub|1)
	binary.LittleEndian.PutUint32(dlet[8:12], raptorDletWaitStub|1)
	if err := r.CPU.WriteMemory(DletBase, dlet); err != nil {
		return fmt.Errorf("install Raptor dlet interface: %w", err)
	}
	if err := r.installInputMethodModes(); err != nil {
		return err
	}
	return r.installResourceBytesHelper()
}

// screenPointerRows is where the screen's raw pixel pointer starts, in lines
// from the first stored row: below it for a legacy strip state, above it for a
// Clet that adds the strip itself.
func (r *Runtime) screenPointerRows() int {
	return r.screenOriginRows - r.screenStripRows
}

// setScreenOrigin keeps the public drawing calls in the coordinates of the
// pixel pointer and height the Clet reads through its private imports.
func (r *Runtime) setScreenOrigin(rows int) {
	r.screenOriginRows = rows
	if r.Public != nil {
		r.Public.ScreenDrawingOriginY = rows
	}
}

func (r *Runtime) RestoreImage() error {
	r.ime = nil
	if err := r.DestroyRaptorJava(); err != nil {
		return fmt.Errorf("destroy Raptor Java adapter: %w", err)
	}
	for _, section := range r.Pkg.Image.AllocatedSections() {
		if err := guest.ZeroMemory(
			r.CPU,
			section.Address,
			mappedSectionSize(r.Pkg.Image, section),
		); err != nil {
			return fmt.Errorf("clear Raptor section %q: %w", section.Name, err)
		}
		if len(section.Data) != 0 {
			if err := r.CPU.WriteMemory(section.Address, section.Data); err != nil {
				return fmt.Errorf("restore Raptor section %q: %w", section.Name, err)
			}
		}
	}
	if err := r.applyImagePatches(); err != nil {
		return err
	}
	r.ModuleInitialized = false
	r.Started = false
	// A restarted Clet reads the screen geometry again.
	r.setScreenOrigin(0)
	r.resolvedImports = make(map[raptorImportKey]uint64)
	r.importSlots = nil
	r.importSlotByKey = make(map[raptorImportKey]uint32)
	r.ImportTrace = nil
	r.clearAudioImportTrace()
	r.LastJavaThrow = ""
	r.pendingJavaThrow = ""
	r.javaYieldRequested = false
	r.callbackTaskActive = false
	r.resetJavaSafepointSlice()
	r.CallbackTasks = nil
	return nil
}

func (r *Runtime) DispatchTrap(
	ctx context.Context,
	trap uint32,
) (bool, error) {
	switch trap {
	case raptorDletModuleStub:
		module, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return true, err
		}
		if module == 0 {
			module = 1
		}
		return true, r.Public.ReturnFromTrap(guest.WIPIReturn{Low: module})

	case raptorDletResolveStub:
		module, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return true, err
		}
		ordinal, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return true, err
		}
		key := raptorImportKey{Module: module, Ordinal: ordinal}
		stub, err := r.resolvedImportStub(key)
		if err != nil {
			return true, err
		}
		r.resolvedImports[key]++
		return true, r.Public.ReturnFromTrap(guest.WIPIReturn{Low: stub | 1})

	case raptorDletWaitStub:
		return true, r.Public.ReturnFromTrap(guest.WIPIReturn{})
	}
	if trap < raptorImportStubBase ||
		trap >= raptorImportStubBase+raptorImportStubSize ||
		(trap-raptorImportStubBase)%4 != 0 {
		return false, nil
	}
	slot := (trap - raptorImportStubBase) / 4
	if slot >= uint32(len(r.importSlots)) {
		return true, fmt.Errorf("Raptor import trampoline slot %d is unresolved", slot)
	}
	return true, r.dispatchImport(ctx, r.importSlots[slot])
}

func (r *Runtime) dispatchImport(
	ctx context.Context,
	key raptorImportKey,
) (dispatchErr error) {
	frame, err := r.pushHostCallFrame()
	if err != nil {
		return err
	}
	defer r.popHostCallFrame(frame)
	call := raptorImportCall{Module: key.Module, Ordinal: key.Ordinal}
	for register := cpu.RegisterR0; register <= cpu.RegisterR3; register++ {
		call.Args[register] = frame.Registers[register]
	}
	call.LR = frame.Registers[cpu.RegisterLR]
	if (key.Module == 1 || key.Module == 507) && key.Ordinal >= 1200 && key.Ordinal <= 1234 {
		guestNS := int64(r.Public.Services.Clock.Monotonic())
		defer func() { r.recordAudioImport(call, guestNS, dispatchErr) }()
	}
	return r.dispatchImportBody(ctx, key, call)
}

// The frame and audio defers belong to the boundary above. Keeping the many
// dispatch exits here allows that boundary's cleanup to use open-coded defers
// without changing the active frame, recording order or named error result.
func (r *Runtime) dispatchImportBody(
	ctx context.Context,
	key raptorImportKey,
	call raptorImportCall,
) error {
	if len(r.ImportTrace) < wipirt.MaxSavedEntries {
		r.ImportTrace = append(r.ImportTrace, call)
	} else {
		keep := len(r.ImportTrace) / 2
		copy(r.ImportTrace, r.ImportTrace[len(r.ImportTrace)-keep:])
		r.ImportTrace = append(r.ImportTrace[:keep], call)
	}
	if key.Module == 100 {
		if key.Ordinal == 85 {
			r.observeJavaSafepoint(call.LR)
			const name = "RAPTOR.Java.safepoint"
			r.Public.Stats.APICalls++
			r.Public.Stats.ImplementedCalls++
			r.Public.Stats.LastAPI = name
			r.Public.Observed[name]++
			return r.Public.ReturnFromTrap(guest.WIPIReturn{})
		}
		if class, raises := raptorJavaThrowClasses[key.Ordinal]; raises {
			r.recordRaptorJavaThrow(class, call.LR)
			return r.Public.ReturnFromTrap(guest.WIPIReturn{})
		}
	}
	if result, name, handled, javaErr := r.dispatchJavaImport(ctx, key); handled {
		if javaErr != nil {
			return fmt.Errorf("%s: %w", name, javaErr)
		}
		r.Public.Stats.APICalls++
		r.Public.Stats.ImplementedCalls++
		r.Public.Stats.LastAPI = name
		r.Public.Observed[name]++
		return r.Public.ReturnFromTrap(result)
	}
	if key.Module == 507 || (key.Module == 1 && key.Ordinal == 1063) {
		if result, name, handled, privateErr := r.DispatchPrivateImport(key.Ordinal); handled {
			if privateErr != nil {
				return fmt.Errorf("%s: %w", name, privateErr)
			}
			r.Public.Stats.APICalls++
			r.Public.Stats.ImplementedCalls++
			r.Public.Stats.LastAPI = name
			r.Public.Observed[name]++
			return r.Public.ReturnFromTrap(result)
		}
	}
	if publicName, ok := raptorWIPIImportName(key.Ordinal); ok &&
		(key.Module == 1 || key.Module == 507) {
		if key.Ordinal == 125 {
			r.observeClockPoll(call.LR)
		}
		api, found := wipi.Lookup(publicName)
		if !found {
			return fmt.Errorf(
				"Raptor import %d names unknown public WIPI API %q",
				key.Ordinal,
				publicName,
			)
		}
		return r.Public.DispatchAPI(ctx, api)
	}
	name := r.unimplementedImportName(key)
	r.Public.Stats.APICalls++
	r.Public.Stats.UnimplementedCalls++
	r.Public.Stats.LastAPI = name
	r.Public.Stats.LastUnimplemented = name
	r.Public.Observed[name]++
	r.Public.Unimplemented[name]++
	return r.Public.ReturnFromTrap(guest.WIPIReturn{})
}

// maxRaptorUnimplementedNames bounds the intern table. A title's import table
// is far smaller than this; the cap only stops a runaway from growing the map
// without limit, and formatting past it still works, it just allocates.
const maxRaptorUnimplementedNames = 4096

// unimplementedImportName is the label the statistics and the observed-call
// tables record an unimplemented import under.
//
// It used to be formatted on every call. 붕어빵타이쿤3 issues around a hundred
// and fifty imports a frame and almost all of them land here, so naming calls
// ARAM does nothing with was a tenth of the frame - more than the interpreter
// spent on the title's own drawing (issue #75). The label depends only on the
// module and the ordinal, so it is built once per pair.
func (r *Runtime) unimplementedImportName(key raptorImportKey) string {
	if name, ok := r.unimplementedNames[key]; ok {
		return name
	}
	name := fmt.Sprintf("RAPTOR.module%d#%d", key.Module, key.Ordinal)
	if len(r.unimplementedNames) >= maxRaptorUnimplementedNames {
		return name
	}
	if r.unimplementedNames == nil {
		r.unimplementedNames = make(map[raptorImportKey]string)
	}
	r.unimplementedNames[key] = name
	return name
}

// armAuthCompletion records a carrier response a netauth backend wants
// delivered to the clet. A later ordinal in the same handshake burst simply
// overwrites it, so one request delivers one completion.
func (r *Runtime) armAuthCompletion(completion *netauth.Completion) {
	r.pendingCompletion = completion
	r.completionDelay = completion.DelayFrames
	if r.completionDelay < 1 {
		r.completionDelay = 1
	}
}

// ServiceAuthCompletion posts a pending carrier DRM/server response to the
// clet a few frames after the title requested the handshake, so titles that
// block on "접속중"/"서버 접속중" proceed. A real handset receives the
// carrier's response as a clet event; the backend decides the event, status
// and payload. It is a no-op unless a backend armed one, so titles run
// unchanged when no auth backend is installed.
func (r *Runtime) ServiceAuthCompletion() error {
	if r.pendingCompletion == nil || r.Clet.HandleEvent == 0 {
		return nil
	}
	if r.completionDelay > 0 {
		r.completionDelay--
		if r.completionDelay > 0 {
			return nil
		}
	}
	completion := r.pendingCompletion
	r.pendingCompletion = nil
	// The clet reads the response through a data pointer (arg2). Keep one
	// reused buffer sized to the largest response seen.
	need := uint32(len(completion.Response))
	if need < 4 {
		need = 4
	}
	// A longer response than the buffer was sized for must not run past it
	// into the next allocation. The clet may still hold the old pointer, so
	// the old block is left in place.
	if r.authRespBuf != 0 && r.Public.Heap.Root().Allocations[r.authRespBuf] < need {
		r.authRespBuf = 0
		need *= 2
	}
	if r.authRespBuf == 0 {
		buf, err := r.Public.Heap.Allocate(need, true)
		if err != nil || buf == 0 {
			return nil
		}
		r.authRespBuf = buf
	}
	if len(completion.Response) != 0 {
		if err := r.CPU.WriteMemory(r.authRespBuf, completion.Response); err != nil {
			return err
		}
	}
	r.Public.EnqueueCallback(r.Clet.HandleEvent, completion.Event, completion.Arg1, r.authRespBuf)
	return nil
}

func (r *Runtime) pushHostCallFrame() (*cpu.HostCallFrame, error) {
	if r.hostCallDepth >= len(r.hostCallFrames) {
		return nil, fmt.Errorf("Raptor host-call nesting limit reached")
	}
	frame := &r.hostCallFrames[r.hostCallDepth]
	if err := guest.CaptureHostCallFrame(
		r.CPU,
		frame,
		cpu.HostCallFrameRequest{},
	); err != nil {
		return nil, err
	}
	r.hostCallDepth++
	return frame, nil
}

func (r *Runtime) popHostCallFrame(frame *cpu.HostCallFrame) {
	if r.hostCallDepth == 0 || frame != &r.hostCallFrames[r.hostCallDepth-1] {
		panic("Raptor host-call frame stack is corrupt")
	}
	r.hostCallDepth--
}

func (r *Runtime) DispatchPrivateImport(
	ordinal uint32,
) (guest.WIPIReturn, string, bool, error) {
	switch ordinal {
	case 1063:
		// The Raptor C++ runtime's realloc wrapper takes (pointer, size). Keep
		// the original allocation alive on failure, as ISO C requires, and
		// copy only the bytes owned by both the old and replacement blocks.
		address, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		size, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		heap := r.Public.Heap.Root()
		if address == 0 {
			replacement, allocErr := heap.AllocateC(size, false)
			return guest.WIPIReturn{Low: replacement}, "RAPTOR.realloc", true, allocErr
		}
		if size == 0 {
			heap.Release(address)
			return guest.WIPIReturn{}, "RAPTOR.realloc", true, nil
		}
		oldSize, allocated := heap.Allocations[address]
		if !allocated {
			return guest.WIPIReturn{}, "RAPTOR.realloc", true, nil
		}
		// Keep the block only while it still has AllocateC's spare byte
		// after the requested size.
		if size < oldSize {
			heap.SetCRequestSize(address, size)
			return guest.WIPIReturn{Low: address}, "RAPTOR.realloc", true, nil
		}
		replacement, err := heap.AllocateC(size, false)
		if err != nil || replacement == 0 {
			return guest.WIPIReturn{Low: replacement}, "RAPTOR.realloc", true, err
		}
		buffer := make([]byte, min(uint32(64<<10), oldSize))
		for offset := uint32(0); offset < oldSize; {
			count := min(uint32(len(buffer)), oldSize-offset)
			if err := r.CPU.ReadMemory(address+offset, buffer[:count]); err != nil {
				heap.Release(replacement)
				return guest.WIPIReturn{}, "RAPTOR.realloc", true, err
			}
			if err := r.CPU.WriteMemory(replacement+offset, buffer[:count]); err != nil {
				heap.Release(replacement)
				return guest.WIPIReturn{}, "RAPTOR.realloc", true, err
			}
			offset += count
		}
		heap.Release(address)
		return guest.WIPIReturn{Low: replacement}, "RAPTOR.realloc", true, nil
	case 1200:
		// MC_sndCreate(typeName, capacity, completionCallback) → handle.
		// 제노니아1 creates one clip per sound and shares a single handle
		// stored in its sound object; the completion callback (arg 2) lets it
		// reload a track after an effect finishes.
		typeAddr, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		capacity, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		callback, err := r.CPU.ReadRegister(cpu.RegisterR2)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		mediaType := ""
		if typeAddr != 0 {
			raw, readErr := r.Public.ReadCString(typeAddr)
			if readErr != nil {
				return guest.WIPIReturn{}, "", true, readErr
			}
			mediaType = string(raw)
		}
		handle, createErr := r.Public.RaptorCreateClip(mediaType, int32(capacity), callback)
		if createErr != nil {
			return guest.WIPIReturn{}, "", true, createErr
		}
		return guest.WIPIReturn{Low: handle}, "RAPTOR.sndCreate", true, nil
	case 1203:
		// MC_sndPutData(handle, source, length) → positive on success.
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		source, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		length, err := r.CPU.ReadRegister(cpu.RegisterR2)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		if r.Public.RaptorPutClipData(handle, source, int32(length)) {
			return guest.WIPIReturn{Low: length}, "RAPTOR.sndPutData", true, nil
		}
		return guest.WIPIReturn{}, "RAPTOR.sndPutData", true, nil
	case 1206:
		// MC_mdaClipClearData(handle) empties the clip's source buffer. LGT
		// titles own one clip for the whole session and reuse it: stop, clear,
		// rewind, put the next track's bytes, play. Leaving the clear
		// unimplemented made every MC_mdaClipPutData append to the previous
		// track, so the decoder kept replaying the first sound the title ever
		// loaded and, once the pile passed the capacity declared at create
		// time, every later put failed and the title went silent (issue #65).
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		if !r.Public.RaptorClearClipData(handle) {
			return guest.WIPIReturn{Low: ^uint32(0)}, "RAPTOR.sndClearData", true, nil
		}
		return guest.WIPIReturn{}, "RAPTOR.sndClearData", true, nil
	case 1201:
		// MC_sndFree(handle) releases a clip. 제노니아1's teardown ends with
		// this call and then drops the handle from its sound object, so the
		// clip and its guest allocation have to go with it or the title leaks
		// one per track it plays.
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		r.Public.RaptorStopClip(handle, true)
		return guest.WIPIReturn{}, "RAPTOR.sndFree", true, nil
	case 1213:
		// MC_sndStop(handle) silences a clip. Titles call it to drop the
		// sound a scene owns before asking for the next one, and the handset
		// answers by reporting completion, which is what lets the caller free
		// the handle it is still holding.
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		r.Public.RaptorStopClip(handle, false)
		return guest.WIPIReturn{}, "RAPTOR.sndStop", true, nil
	case 1221:
		// MC_sndRewind(handle, 0) → 0 on success.
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		r.Public.RaptorRewindClip(handle)
		return guest.WIPIReturn{}, "RAPTOR.sndRewind", true, nil
	case 1209:
		// MC_sndSetVolume(handle, volume).
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		volume, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		r.Public.RaptorSetClipVolume(handle, int32(volume))
		return guest.WIPIReturn{}, "RAPTOR.sndSetVolume", true, nil
	case 1210:
		// MC_sndPlay(handle, loopFlag) → 0 on success.
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		loop, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		if !r.Public.RaptorPlayClip(handle, loop&1 != 0) {
			return guest.WIPIReturn{Low: ^uint32(0)}, "RAPTOR.sndPlay", true, nil
		}
		return guest.WIPIReturn{}, "RAPTOR.sndPlay", true, nil
	case 50, 51, 52, 53, 54:
		handle, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		if handle == 0 {
			handle, err = r.Public.EnsureScreenFramebuffer()
			if err != nil {
				return guest.WIPIReturn{}, "", true, err
			}
		}
		framebuffer := r.Public.Framebuffers[handle]
		if framebuffer.Handle == 0 {
			// Lowest handle wins rather than whichever the map produced
			// first: two framebuffers can name the same pixel buffer, and a
			// reverse lookup that answers a different one from run to run is
			// the replay-breaking nondeterminism raptorJavaLinkOrder
			// documents, reached through a different table.
			for _, candidate := range r.Public.Framebuffers {
				if candidate.Pixels != handle {
					continue
				}
				if framebuffer.Handle == 0 || candidate.Handle < framebuffer.Handle {
					framebuffer = candidate
				}
			}
		}
		// LGT's BPL/BPP veneers leave the preceding helper's return value in
		// R0, so those two device-wide properties cannot rely on a descriptor.
		if framebuffer.Handle == 0 && ordinal >= 53 {
			framebuffer = r.Public.Framebuffers[r.Public.ScreenHandle]
		}
		if framebuffer.Handle == 0 {
			return guest.WIPIReturn{}, "", true, fmt.Errorf(
				"unknown framebuffer handle 0x%08x",
				handle,
			)
		}
		switch ordinal {
		case 50:
			pixels := framebuffer.Pixels
			// Raw-pixel callers use the same coordinates as the reported
			// height. Clipped sprites may still write a few rows before the
			// first one, as 놈ZERO did in issue #284; the screen's guard rows
			// take those writes.
			if framebuffer.Handle == r.Public.ScreenHandle &&
				framebuffer.Height > r.screenOriginRows {
				bytesPerPixel := framebuffer.BitsPerPixel / 8
				pixels += uint32(r.screenPointerRows() * framebuffer.Width * bytesPerPixel)
			}
			return guest.WIPIReturn{Low: pixels},
				"RAPTOR.grpGetFrameBufferPixels", true, nil
		case 51:
			return guest.WIPIReturn{Low: uint32(framebuffer.Width)},
				"RAPTOR.grpGetFrameBufferWidth", true, nil
		case 52:
			height := framebuffer.Height
			if framebuffer.Handle == r.Public.ScreenHandle && height > r.screenOriginRows {
				height -= r.screenOriginRows
			}
			return guest.WIPIReturn{Low: uint32(height)},
				"RAPTOR.grpGetFrameBufferHeight", true, nil
		case 53:
			bytesPerPixel := framebuffer.BitsPerPixel / 8
			return guest.WIPIReturn{Low: uint32(framebuffer.Width * bytesPerPixel)},
				"RAPTOR.grpGetFrameBufferBytesPerLine", true, nil
		default:
			return guest.WIPIReturn{Low: uint32(framebuffer.BitsPerPixel)},
				"RAPTOR.grpGetFrameBufferBitsPerPixel", true, nil
		}
	case 300, 301, 302, 303, 304:
		return r.dispatchInputMethod(ordinal)
	case 122:
		timer, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		callback, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		// LGT defines MCTimer as one callback word. The generic public runtime
		// also supports a larger guest-visible timer layout for other ABIs.
		if timer != 0 {
			err = r.Public.WriteU32(timer, callback)
		}
		return guest.WIPIReturn{}, "RAPTOR.knlDefTimer", true, err
	case 123:
		timer, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		timeout, err := r.CPU.ReadRegister(cpu.RegisterR1)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		parameter, err := r.CPU.ReadRegister(cpu.RegisterR3)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		result, err := r.Public.SetTimer(timer, uint64(timeout), parameter, false)
		return result, "RAPTOR.knlSetTimer", true, err
	case 124:
		timer, err := r.CPU.ReadRegister(cpu.RegisterR0)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		err = r.Public.UnsetTimer(timer, false)
		return guest.WIPIReturn{}, "RAPTOR.knlUnsetTimer", true, err
	case 1233:
		// The confirmed install contract identifies this ordinal as the public
		// mute setter. Let the catalog dispatcher apply its normal semantics.
		return guest.WIPIReturn{}, "", false, nil
	case 1400:
		// The observed (0, 2, 0, 0) startup call matches the public request to
		// keep the primary backlight on. Route it through the catalog.
		return guest.WIPIReturn{}, "", false, nil
	case 106, 238:
		// The LGT carrier network/DRM API. When a NetBackend (aram-networkd) is
		// installed it services the auth handshake; otherwise fall through to
		// the default so behavior is unchanged.
		result, handled, err := r.dispatchNet(ordinal)
		if err != nil {
			return guest.WIPIReturn{}, "", true, err
		}
		if handled {
			return guest.WIPIReturn{Low: result}, "RAPTOR.net", true, nil
		}
		return guest.WIPIReturn{}, "", false, nil
	case 151:
		// LGT's Raptor runtime exposes the installed program identifier as a
		// stable C string. 검은방3 obtains a program handle immediately before
		// this call and formats the returned pointer with "%s"; the result is
		// compared with its compiled AID before carrier authentication. Return
		// the package AID only when the module actually carries that exact C
		// string, rather than inventing guest storage or conflating it with the
		// independently-versioned .raptor metadata identifier.
		address := raptorImageStringAddress(r.Pkg.Image, r.Pkg.Descriptor.AID)
		return guest.WIPIReturn{Low: address}, "RAPTOR.getProgramIdentifier", true, nil
	default:
		return guest.WIPIReturn{}, "", false, nil
	}
}

func raptorImageStringAddress(image raptorloader.Image, value string) uint32 {
	if value == "" {
		return 0
	}
	needle := append([]byte(value), 0)
	for _, section := range image.Sections {
		if !section.Allocated() || section.ZeroFill() || len(section.Data) < len(needle) {
			continue
		}
		if offset := bytes.Index(section.Data, needle); offset >= 0 {
			return section.Address + uint32(offset)
		}
	}
	return 0
}

func raptorWIPIImportName(ordinal uint32) (string, bool) {
	if ordinal > libwipiARAMImportBase {
		api, ok := wipi.LookupOrdinal(int(ordinal - libwipiARAMImportBase))
		if ok && (api.Family == "MC_FS" || api.Family == "MC_DB" ||
			api.Family == "MC_MDA") {
			return api.Name, true
		}
	}
	switch ordinal {
	case 100:
		return "MC_knlPrintk", true
	case 101:
		return "MC_knlSprintk", true
	case 107:
		return "MC_knlExit", true
	case 111:
		return "MC_knlGetProgramName", true
	case 120:
		return "MC_knlGetTotalMemory", true
	case 121:
		return "MC_knlGetFreeMemory", true
	case 125:
		return "MC_knlCurrentTime", true
	case 126:
		return "MC_knlGetSystemProperty", true
	case 127:
		return "MC_knlSetSystemProperty", true
	case 200:
		return "MC_grpGetImageProperty", true
	case 201:
		return "MC_grpGetImageFrameBuffer", true
	case 202:
		return "MC_grpGetScreenFrameBuffer", true
	case 203:
		return "MC_grpDestroyOffScreenFrameBuffer", true
	case 204:
		return "MC_grpCreateOffScreenFrameBuffer", true
	case 205:
		return "MC_grpInitContext", true
	case 206:
		return "MC_grpSetContext", true
	case 207:
		return "MC_grpGetContext", true
	case 208:
		return "MC_grpPutPixel", true
	case 209:
		return "MC_grpDrawLine", true
	// Bracketed by DrawLine and FillRect, so this is the vtable slot between
	// them. The title only reaches it once the save file loads.
	case 210:
		return "MC_grpDrawRect", true
	case 211:
		return "MC_grpFillRect", true
	// The low MC_grp vtable indices align with the WIPI catalog byte offsets
	// (ordinal = 200 + slot/4): CopyFrameBuffer 0x30, DrawImage 0x34, CopyArea
	// 0x38, DrawArc 0x3c, FillArc 0x40, DrawString 0x44. 라그나로크 바이올렛
	// renders every sprite through DrawImage (213); without it the draws were
	// silently dropped and the screen stayed black.
	case 212:
		return "MC_grpCopyFrameBuffer", true
	case 213:
		return "MC_grpDrawImage", true
	case 214:
		return "MC_grpCopyArea", true
	case 215:
		return "MC_grpDrawArc", true
	case 216:
		return "MC_grpFillArc", true
	case 218:
		return "MC_grpDrawString", true
	case 219:
		return "MC_grpDrawUnicodeString", true
	case 220:
		return "MC_grpGetRGBPixels", true
	case 221:
		return "MC_grpSetRGBPixels", true
	case 222:
		return "MC_grpFlushLcd", true
	case 223:
		return "MC_grpGetPixelFromRGB", true
	case 224:
		return "MC_grpGetRGBFromPixel", true
	case 225:
		return "MC_grpGetDisplayInfo", true
	case 226:
		return "MC_grpRepaint", true
	// 영웅서기3 asks for a font handle here with (face, size, style) and feeds
	// the result straight into MC_grpSetContext index 7, the context's font
	// field, so an unresolved import leaves the Clet drawing with font 0.
	case 227:
		return "MC_grpGetFont", true
	case 228:
		return "MC_grpGetFontHeight", true
	case 229:
		return "MC_grpGetFontAscent", true
	case 230:
		return "MC_grpGetFontDescent", true
	case 231:
		return "MC_grpGetStringWidth", true
	case 233:
		return "MC_grpCreateImage", true
	// 234/235 continue the MC_grp image family past CreateImage. The LGT raptor
	// veneer keeps the WIPIC_graphicInterface order (CreateImage +0x80,
	// DestroyImage +0x84, DecodeNextImage +0x88), so the two ordinals after 233
	// are DestroyImage and DecodeNextImage. 판타지포에버3 builds its menu artwork
	// as images and pumps MC_grpDecodeNextImage once per frame; while the
	// ordinal fell through to the unimplemented stub it returned 0
	// (MC_GRP_FRAME_DONE, "another frame is pending"), so the title treated
	// every finished still as an unfinished animation and left the body black
	// behind the softkey bar. Leaving DestroyImage unmapped alongside it would
	// also leak a graphics surface per image until the service's surface limit
	// faulted, so both are routed to their existing public implementations.
	case 234:
		return "MC_grpDestroyImage", true
	case 235:
		return "MC_grpDecodeNextImage", true
	// The 400 block is MC_FS in vtable order. 영웅서기3 pins every entry from
	// its own call sites: open takes a name and a mode, write is reached
	// through a helper that prints "===> FileWrite Error", close is called on
	// both the success and failure paths, seek is used with SEEK_END to size a
	// file, read takes (fd, buffer, length), and the attribute call takes the
	// name with a stack buffer whose word at +8 is then used as the length.
	case 400:
		return "MC_fsOpen", true
	case 401:
		return "MC_fsRead", true
	case 402:
		return "MC_fsWrite", true
	case 403:
		return "MC_fsClose", true
	case 404:
		return "MC_fsSeek", true
	case 405:
		return "MC_fsFileAttribute", true
	// The FS block continues in the public vtable order used by the KTF
	// bridge: slot 6 is remove and slot 16 is the existence probe. 제노니아1
	// pins 416 from its call sites — it asks for data/*.zt1 package files
	// (name, access mode 1, attribute buffer) before deciding whether to
	// download them from the carrier server.
	case 406:
		return "MC_fsRemove", true
	// Slot 12 of the MC_fs vtable is the free-space query. 블레이드마스터4 guards its
	// initial save creation with it: it calls (neededBytes) and refuses to create
	// save0.dat/save2.dat unless the returned free space is >= the requested size,
	// showing "용량 부족 / 데이터 생성 실패" otherwise. Left unmapped it returned 0, so the
	// title always reported insufficient space and never reached its title screen.
	case 412:
		return "MC_fsAvailable", true
	case 416:
		return "MC_fsIsExist", true
	case 117:
		return "MC_knlAlloc", true
	case 118:
		return "MC_knlCalloc", true
	case 119:
		return "MC_knlFree", true
	case 122:
		return "MC_knlDefTimer", true
	case 123:
		return "MC_knlSetTimer", true
	case 128:
		return "MC_knlGetResourceID", true
	case 129:
		return "MC_knlGetResource", true
	// LGT carrier BSD-socket family. The raptor ordinal is 600 + slot/4 of the
	// firmware MC_NET table, so the whole family (create/connect/read/write/
	// callbacks) must be routed, not just connect/close: a title that opens a
	// socket (테일즈위버's 게임시작 login) otherwise no-ops MC_netSocket, hands the
	// game a nil descriptor, and hangs forever on "접속중" because its own connect
	// timeout is never armed. With the family routed the game connects, sends,
	// and — with no carrier server answering — falls to its offline connect
	// timeout ("서버 접속 실패") the way a handset out of coverage does.
	case 600:
		return "MC_netConnect", true
	case 601:
		return "MC_netClose", true
	// 2000 is 테일즈위버's non-standard MC_netSocket ordinal (it still uses the
	// standard 603/604/605/613 for the rest of the socket family).
	case 602, 2000:
		return "MC_netSocket", true
	case 603:
		return "MC_netSocketConnect", true
	case 604:
		return "MC_netSocketWrite", true
	case 605:
		return "MC_netSocketRead", true
	case 606:
		return "MC_netSocketClose", true
	case 607:
		return "MC_netSocketBind", true
	case 608:
		return "MC_netGetMaxPacketLength", true
	case 609:
		return "MC_netSocketSendTo", true
	case 610:
		return "MC_netSocketRcvFrom", true
	case 611:
		return "MC_netGetHostAddr", true
	case 612:
		return "MC_netSocketAccept", true
	case 613:
		return "MC_netSetReadCB", true
	case 614:
		return "MC_netSetWriteCB", true
	// The LGT UIC import block starts at 800. 바이오크로니클 creates only
	// the application context, then stores its returned handle before drawing
	// through MC_GRP directly.
	case 800:
		return "MC_uicCreateApplicationContext", true
	// The 900 block is MC_UTIL in firmware-vtable order. 검은방3 calls 901
	// on its 16-bit server port immediately before MC_netSocketConnect; this
	// is the Htons slot (0x04), turning the stored port 0x2d0c into the
	// network-order value 0x0c2d that MC_netSocketConnect expects.
	case 900:
		return "MC_utilHtonl", true
	case 901:
		return "MC_utilHtons", true
	case 902:
		return "MC_utilNtohl", true
	case 903:
		return "MC_utilNtohs", true
	case 904:
		return "MC_utilInetAddrInt", true
	case 905:
		return "MC_utilInetAddrStr", true
	// Module-1 ordinal 1015 is sprintf. 테일즈위버 루시안칼츠편 formats its
	// login's device-information body with it: (buffer, format, then five %s
	// arguments in r2, r3 and on the stack), and it frames the request with
	// the returned length. MC_knlSprintk has the same contract: it writes the
	// formatted text with its NUL and returns the length without it. Left
	// unresolved, the import returned 0 and the body went out empty (#568).
	case 1015:
		return "MC_knlSprintk", true
	// Issue 525's level-data reader passes its NUL-terminated decimal token
	// to module-1 ordinal 1019 and uses the result to name the next resource.
	case 1019:
		return "atoi", true
	case 1029:
		return "strcpy", true
	// The C string family is contiguous from strcpy, so the ordinal between
	// strcpy and strcat is strncpy.
	case 1030:
		return "strncpy", true
	case 1031:
		return "strcat", true
	// The block keeps following string.h declaration order: strncat sits at
	// 1032, then the comparison pair. 냐옹타이쿤2's name entry appends each
	// committed syllable and the IME's preedit with 1032(dst, src, count);
	// left unresolved, every name stayed empty (aram-emu#19). 제노니아1 pins
	// 1033/1034 from its call sites — it compares the handset model property
	// against "SPH-V6900", "SCH-B590", and the "PT-S" prefix during startup.
	case 1032:
		return "strncat", true
	case 1033:
		return "strcmp", true
	case 1034:
		return "strncmp", true
	case 1040:
		return "strstr", true
	case 1041:
		return "strlen", true
	case 1044:
		return "memcpy", true
	// The mem family is contiguous in <string.h> declaration order between the
	// confirmed anchors memcpy (1044) and memset (1048): memcpy, memmove, memcmp,
	// memchr, memset. 데몬헌터 calls 1045 with overlapping heap pointers 8 bytes
	// apart (memmove), and all four route to existing overlap-safe handlers in
	// dispatchCStdlib.
	case 1045:
		return "memmove", true
	case 1046:
		return "memcmp", true
	case 1047:
		return "memchr", true
	case 1048:
		return "memset", true
	// localtime(const time_t*) -> struct tm*: 4 titles (레이카르나, 블레이드마스터3,
	// 뮤직팩토리, 2010밴쿠버올림픽) call 1056 with a pointer and immediately deref the
	// returned struct at tm field offsets (sec/min/hour 0/4/8, mday 12), which
	// faulted while unimplemented (returned 0).
	case 1056:
		return "localtime", true
	// Module-1 ordinal 1061 is the Raptor C++ runtime's fatal abort path. The
	// title calls it from impossible switch cases and from std::terminate after
	// an allocation failure, and every call site treats it as noreturn. Letting
	// the unresolved-import stub return made execution fall through into the
	// unwinder's next unrelated basic block. MC_knlExit supplies the same
	// non-returning machine boundary without exposing host-process abort.
	case 1061:
		return "MC_knlExit", true
	// This title's LGT ARM C++ allocation wrapper routes its malloc-like call
	// through module-1 ordinal 1062. Its callers pass the requested byte count
	// in r0, test the returned pointer for nil, and enter the C++
	// allocation-failure path when it is nil.
	// Leaving the import unresolved therefore made every allocation fail; in
	// Real Soccer Manager 2009 that reached the unwinder and eventually read a
	// bogus 0xa0001338 address during Clet startup. Use the same guest heap as
	// the public WIPI allocation API so the returned pointer is guest-visible.
	case 1062:
		return "MC_knlAlloc", true
	// Ordinal 1063 is realloc and needs two arguments plus copy-on-success
	// behavior, so dispatchImportBody routes it through DispatchPrivateImport.
	// Module-1 ordinal 1064 is the matching free wrapper. Its call sites pass
	// one allocation pointer and discard the return value; Real Soccer Manager
	// reaches it while releasing its startup resource-parser buffers.
	case 1064:
		return "MC_knlFree", true
	// The LGT mda block runs MC_mdaClipCreate(1200), ClipFree, ClipGetType,
	// ClipPutData(1203), ClipGetData, ClipAvailableDataSize,
	// ClipClearData(1206), ClipSetPosition, and then the two libwipi anchors
	// ClipGetVolume(1208) and MC_mdaVibrator(1217): the whole run lines up
	// once MC_mdaClipPutDataByFile, which LGT does not export, is dropped from
	// the standard order. 32 of the 53 LGT titles that use sound call 1206,
	// always right after MC_mdaStop and always ignoring the result, which is
	// how a clip is emptied before its next track is put in.
	case 1206:
		return "MC_mdaClipClearData", true
	case 1208:
		return "MC_mdaClipGetVolume", true
	// MC_mdaSetVolume is the master volume an LGT option screen drives, one
	// step below the MC_mdaVibrator(1217) anchor that pins the block. Titles
	// call it with a single argument holding a percentage they compute from
	// their own step index: 테일즈위버 막시민편 and 그랜드체이스 both multiply
	// the selected step by 25 for the five-step 볼륨 row, and the baseball
	// titles pass a literal 0 for their off setting (aram-core #119). Leaving
	// it unmapped meant the whole in-game volume row did nothing.
	case 1216:
		return "MC_mdaSetVolume", true
	case 1233:
		return "MC_mdaSetMuteState", true
	case 1234:
		return "MC_mdaGetMuteState", true
	// MC_mdaVibrator drives the handset vibration motor. libwipi's lgt-raptor
	// veneer imports it at module 0x1fb ordinal 0x4c1; without this mapping the
	// call fell through to the unimplemented stub, so no vibration ever reached
	// the device service and hosts saw a permanently idle motor.
	case 0x4c1:
		return "MC_mdaVibrator", true
	case 1400:
		return "MC_miscBackLight", true
	default:
		return "", false
	}
}

func MergeResources(
	pkg map[string][]byte,
	overrides map[string][]byte,
) map[string][]byte {
	result := guest.CloneSliceMap(pkg)
	for name, data := range overrides {
		result[name] = append([]byte(nil), data...)
	}
	return result
}

func PrimarySections(image raptorloader.Image) (
	text raptorloader.Section,
	bss raptorloader.Section,
	err error,
) {
	var ok bool
	text, ok = image.CodeSection()
	if !ok {
		return raptorloader.Section{}, raptorloader.Section{}, fmt.Errorf("Raptor code section is missing")
	}
	bss, ok = image.ZeroSection()
	if !ok {
		return raptorloader.Section{}, raptorloader.Section{}, fmt.Errorf("Raptor zero-fill section is missing")
	}
	return text, bss, nil
}

func RequiredMemory(image raptorloader.Image) uint64 {
	total := uint64(guest.DefaultStackSize) +
		uint64(wipi.SystemSize) +
		uint64(wipi.TrampolineSize) +
		uint64(guest.HeapSize)
	for _, section := range image.AllocatedSections() {
		total += uint64(mappedSectionSize(image, section))
	}
	return total
}
