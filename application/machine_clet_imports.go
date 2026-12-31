package application

import (
	"encoding/binary"
	"fmt"

	"github.com/mirusu400/aram-core/application/internal/guest"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/wipi"
)

const (
	// cletImportRoot is the table of WIPI-C package tables the image's import
	// pointer names. It sits in the unused upper half of the WIPI system page.
	cletImportRoot      = wipi.SystemBase + 0x8000
	cletImportTableBase = wipi.SystemBase + 0x9000
	cletImportPackages  = 24
	cletImportSlots     = 64

	cletKernelPackage   = 0
	cletGraphicsPackage = 1
	cletMiscPackage     = 4
	// cletMediaPackage is the root index of MC_MDA. Its table is not the
	// recovered public one: slots are inserted after MC_mdaClipGetType and
	// after MC_mdaClipPutData, so every later selector sits further down.
	cletMediaPackage = 7

	// SKT passes the 64-bit MC_knlSetTimer timeout in r1:r2 instead of r2:r3.
	cletSetTimerSlot = 0x68

	// The input method's mode table and state live behind the import tables.
	// Keeping the state in guest memory, as a handset does, puts it in every
	// saved state along with the rest of the system page.
	cletInputMethodTable = cletImportTableBase + cletImportPackages*cletImportSlots*4
	cletInputMethodState = cletInputMethodTable + 0x40
)

// SKT's graphics table carries the input method's five functions after
// MC_grpPostEvent, where the recovered public table has the two polygon
// calls. A title's text field shows which is which: it keeps the results of
// +0xa4, +0xa0 and +0x9c, compares the strings of the first, counted by the
// second, with "KO", and passes the index that matched to +0x98. Each key
// press then goes to +0x94 with the key, the event type and two buffers, each
// with a length word, for the completed and the composing text.
const (
	cletInputHandle    = uint32(0x94)
	cletInputSetMode   = uint32(0x98)
	cletInputGetMode   = uint32(0x9c)
	cletInputModeCount = uint32(0xa0)
	cletInputModes     = uint32(0xa4)
)

// cletFontNotFound is what the named-font lookup answers for a face the
// handset does not have; a title compares the result with exactly this.
const cletFontNotFound = int32(-16)

// cletFontSizeSmall is the small size of MC_grpGetFont.
const cletFontSizeSmall = uint32(8)

// cletMediaSlots binds the media slots whose selector is established: the
// ones a title was observed calling with that selector's arguments
// (ClipCreate, ClipPutData, ClipSetVolume, Play, Vibrator), Stop and
// ClipClearData from the stop-then-clear sequence that precedes each new clip,
// and the selectors the recovered order places between two of those.
var cletMediaSlots = map[uint32]string{
	0x00: "MC_mdaClipCreate",
	0x04: "MC_mdaClipFree",
	0x08: "MC_mdaClipGetType",
	0x10: "MC_mdaClipPutData",
	0x28: "MC_mdaClipClearData",
	0x2c: "MC_mdaClipSetPosition",
	0x30: "MC_mdaClipGetVolume",
	0x34: "MC_mdaClipSetVolume",
	0x38: "MC_mdaPlay",
	0x3c: "MC_mdaPause",
	0x40: "MC_mdaResume",
	0x44: "MC_mdaStop",
	0x48: "MC_mdaRecord",
	0x4c: "MC_mdaGetVolume",
	0x50: "MC_mdaSetVolume",
	0x54: "MC_mdaVibrator",
	// SKT's table places the system-source mute setter after three more
	// provider slots. White Day calls it as (source=3, muted=true).
	0x60: "MC_mdaSetMuteState",
	// The matching getter follows. A title keeps its result for source 3 just
	// before muting that source and hands it back to the setter on its way out.
	0x64: "MC_mdaGetMuteState",
}

// cletImportFamilies maps a root index to the public WIPI-C package served
// there. The indices are the recovered import-root fields, MC_MISC is where a
// title was observed calling MC_miscBackLight, and MC_MDA is bound slot by
// slot instead.
func cletImportFamilies() map[int]string {
	families := map[int]string{cletMiscPackage: "MC_MISC"}
	for family, field := range wipi.RootFields() {
		if family != "MC_MDA" {
			families[int(field/4)] = family
		}
	}
	return families
}

func cletFirstUnboundStub() uint32 {
	return wipi.TrampolineBase + uint32(len(wipi.APIs()))*4
}

// installImports writes the import root and one table per package. A slot
// whose selector is known resolves to the shared runtime's trampoline for
// that API; any other slot gets a trampoline of its own, so a call through it
// is answered and reported by package and slot instead of branching through a
// null pointer.
func (c *cletRuntime) installImports(backend cpu.Backend, runtime *wipirt.Runtime) error {
	firstUnbound := cletFirstUnboundStub()
	families := cletImportFamilies()
	colour, err := installColourRoutines(backend, runtime)
	if err != nil {
		return err
	}
	root := make([]byte, cletImportPackages*4)
	tables := make([]byte, cletImportPackages*cletImportSlots*4)
	for pkg := range cletImportPackages {
		table := cletImportTableBase + uint32(pkg*cletImportSlots*4)
		binary.LittleEndian.PutUint32(root[pkg*4:], table)
		for slot := range cletImportSlots {
			index := pkg*cletImportSlots + slot
			stub := (firstUnbound + uint32(index)*4) | 1
			name := ""
			if api, ok := wipi.Resolve(families[pkg], uint32(slot*4)); ok {
				name = api.Name
			}
			switch {
			case pkg == cletKernelPackage && slot*4 == cletSetTimerSlot:
				name = ""
			case pkg == cletMediaPackage:
				name = cletMediaSlots[uint32(slot*4)]
			case pkg == cletGraphicsPackage && uint32(slot*4) >= cletInputHandle &&
				uint32(slot*4) <= cletInputModes:
				name = ""
			}
			if bound, ok := runtime.Layout.StubByName[name]; ok {
				stub = bound
			}
			if routine, ok := colour[name]; ok {
				stub = routine
			}
			binary.LittleEndian.PutUint32(tables[index*4:], stub)
		}
	}
	if err := backend.WriteMemory(cletImportRoot, root); err != nil {
		return fmt.Errorf("install Clet import root: %w", err)
	}
	if err := backend.WriteMemory(cletImportTableBase, tables); err != nil {
		return fmt.Errorf("install Clet import tables: %w", err)
	}
	if err := backend.WriteMemory(cletInputMethodTable,
		wipirt.InputMethodModeTable(cletInputMethodTable)); err != nil {
		return fmt.Errorf("install Clet input modes: %w", err)
	}
	return nil
}

// inputMethod reads the input method back from guest memory. A state nothing
// has written, or one the title has overwritten, starts afresh.
func (c *cletRuntime) inputMethod(backend cpu.Backend) (wipirt.InputMethod, error) {
	var encoded [(1 + wipirt.InputMethodStateWords) * 4]byte
	if err := backend.ReadMemory(cletInputMethodState, encoded[:]); err != nil {
		return wipirt.InputMethod{}, err
	}
	var words [wipirt.InputMethodStateWords]uint32
	for index := range words {
		words[index] = binary.LittleEndian.Uint32(encoded[(1+index)*4:])
	}
	if binary.LittleEndian.Uint32(encoded[:]) == 1 {
		if method, ok := wipirt.InputMethodFromWords(words); ok {
			return method, nil
		}
	}
	return wipirt.NewInputMethod(), nil
}

func (c *cletRuntime) storeInputMethod(backend cpu.Backend, method wipirt.InputMethod) error {
	var encoded [(1 + wipirt.InputMethodStateWords) * 4]byte
	binary.LittleEndian.PutUint32(encoded[:], 1)
	for index, word := range method.Words() {
		binary.LittleEndian.PutUint32(encoded[(1+index)*4:], word)
	}
	return backend.WriteMemory(cletInputMethodState, encoded[:])
}

// dispatchInputMethod answers the five input-method slots.
func (c *cletRuntime) dispatchInputMethod(
	runtime *wipirt.Runtime, slot uint32, args [4]uint32,
) (guest.WIPIReturn, error) {
	switch slot {
	case cletInputModeCount:
		return guest.WIPIReturn{Low: wipirt.InputMethodModeCount}, nil
	case cletInputModes:
		return guest.WIPIReturn{Low: cletInputMethodTable}, nil
	}
	method, err := c.inputMethod(runtime.CPU)
	if err != nil {
		return guest.WIPIReturn{}, err
	}
	var result guest.WIPIReturn
	switch slot {
	case cletInputGetMode:
		return guest.WIPIReturn{Low: method.Mode()}, nil
	case cletInputSetMode:
		if !method.SetMode(args[0]) {
			return guest.WIPIReturn{}, nil
		}
		result.Low = 1
	case cletInputHandle:
		// Only the digits compose text. The title switches modes itself and
		// gives '*' and '#' meanings of its own once they come back unhandled.
		digit := args[0] >= '0' && args[0] <= '9'
		if args[1] != cletKeyPressEvent || !digit && !wipirt.IsInputMethodFlush(args[0]) {
			return guest.WIPIReturn{}, nil
		}
		sp, err := runtime.CPU.ReadRegister(cpu.RegisterSP)
		if err != nil {
			return guest.WIPIReturn{}, err
		}
		call := [6]uint32{args[0], args[1], args[2], args[3]}
		for index := range 2 {
			if call[4+index], err = runtime.ReadU32(sp + uint32(index)*4); err != nil {
				return guest.WIPIReturn{}, err
			}
		}
		if result, err = runtime.HandleInputMethod(&method, call); err != nil || result.Low == 0 {
			return result, err
		}
	}
	return result, c.storeInputMethod(runtime.CPU, method)
}

// dispatchUnboundTrap answers a call through a slot the public catalog has no
// selector for.
func (c *cletRuntime) dispatchUnboundTrap(runtime *wipirt.Runtime, trap uint32) (bool, error) {
	firstUnbound := cletFirstUnboundStub()
	if trap < firstUnbound || (trap-firstUnbound)/4 >= cletImportPackages*cletImportSlots {
		return false, nil
	}
	index := int(trap-firstUnbound) / 4
	pkg, slot := index/cletImportSlots, uint32(index%cletImportSlots)*4
	var args [4]uint32
	for register := range args {
		value, err := runtime.CPU.ReadRegister(uint32(register))
		if err != nil {
			return true, err
		}
		args[register] = value
	}
	name := fmt.Sprintf("SKT.package%d+0x%02x", pkg, slot)
	if pkg == cletKernelPackage && slot == cletSetTimerSlot {
		name = "MC_knlSetTimer"
	}
	runtime.Stats.APICalls++
	runtime.Stats.LastAPI = name
	runtime.Observed[name]++
	result := guest.WIPIReturn{}
	switch {
	case pkg == cletKernelPackage && (slot == cletSetTimerSlot || slot == 0xb4):
		// Both timer slots take the timeout in r1:r2 and the parameter in r3.
		armed, err := runtime.SetTimer(args[0], uint64(args[1])|uint64(args[2])<<32, args[3], true)
		if err != nil {
			return true, fmt.Errorf("%s: %w", name, err)
		}
		runtime.Stats.ImplementedCalls++
		return true, runtime.ReturnFromTrap(armed)
	case pkg == cletGraphicsPackage && slot >= cletInputHandle && slot <= cletInputModes:
		answer, err := c.dispatchInputMethod(runtime, slot, args)
		if err != nil {
			return true, fmt.Errorf("%s: %w", name, err)
		}
		runtime.Stats.ImplementedCalls++
		return true, runtime.ReturnFromTrap(answer)
	case pkg == cletGraphicsPackage && slot == 0xb4:
		// Reads a named property of the indicator strip on display r0 as
		// decimal text into the buffer r2 of r3 bytes, zero on success. Titles
		// ask for "HEIGHT", and lay their screen out below that many rows. A
		// Clet has the whole screen here, with no strip drawn over it, so the
		// height is zero. Any other property is refused and reported.
		result.Low = guest.WIPIReturnCode(guest.WIPIInvalid)
		property, err := runtime.ReadCString(args[1])
		if err != nil {
			return true, fmt.Errorf("%s: %w", name, err)
		}
		if string(property) != "HEIGHT" {
			break
		}
		if args[2] != 0 && int32(args[3]) >= 2 {
			if err := runtime.CPU.WriteMemory(args[2], []byte("0\x00")); err != nil {
				return true, fmt.Errorf("%s: %w", name, err)
			}
			result.Low = 0
		}
		runtime.Stats.ImplementedCalls++
		return true, runtime.ReturnFromTrap(result)
	case pkg == cletGraphicsPackage && slot == 0xd4:
		// Looks a font up by face name, with MC_grpGetFont's style and sizes
		// (0, 8 and 16). A title asks for one face, then another when the
		// answer is cletFontNotFound, and gives the result to
		// MC_grpSetContext as the font. Every name is served by the one face
		// there is. Size 16 gets its regular size: the title that asks for it
		// wraps its story into a panel of four lines, which that size fills
		// and the large one runs out of.
		result.Low = guest.WIPIReturnCode(cletFontNotFound)
		if args[0] != 0 {
			size := uint32(0)
			if args[1] == cletFontSizeSmall {
				size = cletFontSizeSmall
			}
			result.Low = guest.Font(0, size, args[2])
		}
		runtime.Stats.ImplementedCalls++
		return true, runtime.ReturnFromTrap(result)
	case pkg == cletGraphicsPackage && slot == 0xd0:
		// SKT's extended graphics table exposes the screen framebuffer through
		// an output parameter rather than the public function's return value.
		// White Day immediately follows this handle through the descriptor to
		// cache its pixel pointer, so leaving the output untouched becomes a
		// null dereference during startClet.
		handle, err := runtime.EnsureScreenFramebuffer()
		if err != nil {
			return true, fmt.Errorf("%s: %w", name, err)
		}
		if args[1] == 0 {
			result.Low = guest.WIPIReturnCode(guest.WIPIInvalid)
			break
		}
		if err := runtime.WriteU32(args[1], handle); err != nil {
			return true, fmt.Errorf("%s: %w", name, err)
		}
		runtime.Stats.ImplementedCalls++
		return true, runtime.ReturnFromTrap(result)
	}
	runtime.Unimplemented[name]++
	runtime.Stats.UnimplementedCalls++
	runtime.Stats.LastUnimplemented = name
	return true, runtime.ReturnFromTrap(result)
}
