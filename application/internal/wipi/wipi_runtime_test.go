package wipi

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	shared "github.com/mirusu400/aram-core/runtime"
	wipicatalog "github.com/mirusu400/aram-core/wipi"
)

func newPublicRuntime(t *testing.T) *Runtime {
	t.Helper()
	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	check(t, MapRuntimeMemory(backend))
	runtime, err := NewRuntime(backend, image.NewRGBA(image.Rect(0, 0, 16, 12)))
	check(t, err)
	check(t, backend.Map(guest.DefaultStackBase, guest.DefaultStackSize, cpu.PermissionRead|cpu.PermissionWrite))
	check(t, backend.WriteRegister(cpu.RegisterSP, guest.DefaultStackBase+guest.DefaultStackSize-0x100))
	return runtime
}

func TestScreenPixelGuardPreservesVisibleGeometry(t *testing.T) {
	runtime := newPublicRuntime(t)
	runtime.Frame = image.NewRGBA(image.Rect(0, 0, 16, 32))
	runtime.ScreenPixelGuardRows = 24
	handle, err := runtime.EnsureScreenFramebuffer()
	check(t, err)
	screen := runtime.Framebuffers[handle]
	bytesPerPixel := uint32(screen.BitsPerPixel / 8)
	// The guard rows sit on both sides of the pixels: a title that clips
	// against its own idea of the screen may write above the first row as
	// well as below the last one.
	guardBytes := uint32(16*24) * bytesPerPixel
	wantBytes := uint32(16*32)*bytesPerPixel + 2*guardBytes
	allocation := screen.Pixels - guardBytes
	if got := runtime.Heap.Allocations[allocation]; got != wantBytes {
		t.Fatalf("screen allocation = %d bytes, want %d", got, wantBytes)
	}
	if handle != allocation+wantBytes {
		t.Fatalf("screen descriptor = 0x%08x, want after guarded pixels", handle)
	}
	if screen.Width != 16 || screen.Height != 32 {
		t.Fatalf("visible screen geometry = %dx%d, want 16x32", screen.Width, screen.Height)
	}
	if got, err := runtime.ReadU32(handle + 8); err != nil || got != 32 {
		t.Fatalf("guest descriptor height = %d, err = %v; want 32", got, err)
	}
	offscreen, err := runtime.newFramebuffer(16, 32, true)
	check(t, err)
	pixels := runtime.Framebuffers[offscreen].Pixels
	if got, want := runtime.Heap.Allocations[pixels], uint32(16*32)*bytesPerPixel; got != want {
		t.Fatalf("offscreen allocation = %d bytes, want %d", got, want)
	}
}

func TestUtilityHtonsSwapsPortBytes(t *testing.T) {
	runtime := newPublicRuntime(t)
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR0, 0x2d0c))
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR1, 0))
	result, handled, err := runtime.dispatchUtility("MC_utilHtons")
	if err != nil || !handled {
		t.Fatalf("MC_utilHtons handled=%v err=%v", handled, err)
	}
	if result.Low != 0x0c2d {
		t.Fatalf("MC_utilHtons(0x2d0c) = 0x%08x, want 0x00000c2d", result.Low)
	}
}

func wipiTestWave(samples []int16) []byte {
	data := make([]byte, 44+len(samples)*2)
	copy(data[0:4], "RIFF")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)-8))
	copy(data[8:12], "WAVE")
	copy(data[12:16], "fmt ")
	binary.LittleEndian.PutUint32(data[16:20], 16)
	binary.LittleEndian.PutUint16(data[20:22], 1)
	binary.LittleEndian.PutUint16(data[22:24], 1)
	binary.LittleEndian.PutUint32(data[24:28], 8_000)
	binary.LittleEndian.PutUint32(data[28:32], 16_000)
	binary.LittleEndian.PutUint16(data[32:34], 2)
	binary.LittleEndian.PutUint16(data[34:36], 16)
	copy(data[36:40], "data")
	binary.LittleEndian.PutUint32(data[40:44], uint32(len(samples)*2))
	for index, sample := range samples {
		binary.LittleEndian.PutUint16(data[44+index*2:], uint16(sample))
	}
	return data
}

func dispatchPublicAPI(t *testing.T, runtime *Runtime, name string, args ...uint32) guest.WIPIReturn {
	t.Helper()
	stub := preparePublicAPICall(t, runtime, name, args...)
	handled, err := runtime.dispatchTrap(context.Background(), stub&^1)
	check(t, err)
	if !handled {
		t.Fatalf("%s trap was not handled", name)
	}
	return readPublicAPIReturn(t, runtime)
}

// dispatchPublicAPIContext dispatches like dispatchPublicAPI but under the
// caller's context and hands back the dispatch error instead of failing.
func dispatchPublicAPIContext(
	t *testing.T,
	ctx context.Context,
	runtime *Runtime,
	name string,
	args ...uint32,
) error {
	t.Helper()
	stub := preparePublicAPICall(t, runtime, name, args...)
	handled, err := runtime.dispatchTrap(ctx, stub&^1)
	if err == nil && !handled {
		t.Fatalf("%s trap was not handled", name)
	}
	return err
}

// preparePublicAPICall loads the registers and stack words for one public API
// call and returns its trampoline stub.
func preparePublicAPICall(t *testing.T, runtime *Runtime, name string, args ...uint32) uint32 {
	t.Helper()
	for index := 0; index < 4; index++ {
		value := uint32(0)
		if index < len(args) {
			value = args[index]
		}
		check(t, runtime.CPU.WriteRegister(uint32(index), value))
	}
	sp := guest.DefaultStackBase + guest.DefaultStackSize - 0x100
	check(t, runtime.CPU.WriteRegister(cpu.RegisterSP, sp))
	for index := 4; index < len(args); index++ {
		var encoded [4]byte
		binary.LittleEndian.PutUint32(encoded[:], args[index])
		check(t, runtime.CPU.WriteMemory(sp+uint32(index-4)*4, encoded[:]))
	}
	const link = uint32(0x02000001)
	check(t, runtime.CPU.WriteRegister(cpu.RegisterLR, link))
	stub, ok := runtime.Layout.StubByName[name]
	if !ok {
		t.Fatalf("%s has no stub", name)
	}
	return stub
}

// readPublicAPIReturn reads the r0/r1 return pair after a dispatched call and
// checks that the call returned to its link address.
func readPublicAPIReturn(t *testing.T, runtime *Runtime) guest.WIPIReturn {
	t.Helper()
	const link = uint32(0x02000001)
	low, err := runtime.CPU.ReadRegister(cpu.RegisterR0)
	check(t, err)
	high, err := runtime.CPU.ReadRegister(cpu.RegisterR1)
	check(t, err)
	if pc, _ := runtime.CPU.ReadRegister(cpu.RegisterPC); pc != link&^1 {
		t.Fatalf("returned to PC 0x%08x", pc)
	}
	return guest.WIPIReturn{Low: low, High: high}
}

func TestWIPIRuntimeInstallsAllPublicImports(t *testing.T) {
	runtime := newPublicRuntime(t)
	var encoded [4]byte
	check(t, runtime.CPU.ReadMemory(wipicatalog.ImportPointerAddress, encoded[:]))
	if got := binary.LittleEndian.Uint32(encoded[:]); got != wipicatalog.ProcessHolderAddress {
		t.Fatalf("import pointer = 0x%08x", got)
	}
	if len(runtime.Layout.APIByStub) != 239 {
		t.Fatalf("installed API stubs = %d", len(runtime.Layout.APIByStub))
	}
	coverage := runtime.Coverage()
	if coverage.Cataloged != 239 || coverage.DispatchWired != 239 ||
		coverage.SemanticallyModeled != 239 {
		t.Fatalf("coverage = %+v", coverage)
	}
}

func TestWIPIRuntimeObservedNamesAreSorted(t *testing.T) {
	runtime := newPublicRuntime(t)
	dispatchPublicAPI(t, runtime, "MC_knlGetFreeMemory")
	dispatchPublicAPI(t, runtime, "strlen", 0)

	if got := runtime.ObservedNames(); !slices.Equal(got, []string{
		"MC_knlGetFreeMemory",
		"strlen",
	}) {
		t.Fatalf("observed names = %v", got)
	}
}

func TestWIPIDispatchArgumentCountsMatchCatalogPrototypes(t *testing.T) {
	for _, api := range wipicatalog.APIs() {
		expected, variadic, ok := prototypeABIWordCount(api.Prototype)
		if !ok {
			t.Fatalf("%s has an unparsable prototype %q", api.Name, api.Prototype)
		}
		if variadic {
			continue
		}
		var (
			actual  int
			modeled bool
		)
		switch api.Family {
		case "MC_FS":
			actual = filesystemArgumentCount(api.Name)
			modeled = true
		case "MC_DB":
			actual = databaseArgumentCount(api.Name)
			modeled = true
		case "MC_GRP":
			actual, modeled = graphicsArgumentCount(api.Name)
		case "MC_UIC":
			actual, modeled = uicArgumentCount(api.Name)
		case "MC_MDA":
			actual = mediaArgumentCount(api.Name)
			modeled = true
		case "MC_NET":
			actual, modeled = networkArgumentCount(api.Name)
		case "MC_HTTP":
			actual, modeled = httpArgumentCount(api.Name)
		default:
			continue
		}
		if !modeled {
			t.Errorf("%s has no argument-count dispatch entry", api.Name)
		} else if actual != expected {
			t.Errorf("%s ABI word count = %d, prototype requires %d", api.Name, actual, expected)
		}
	}
}

func prototypeABIWordCount(prototype string) (count int, variadic bool, ok bool) {
	open := strings.IndexByte(prototype, '(')
	close := strings.LastIndexByte(prototype, ')')
	if open < 0 || close <= open {
		return 0, false, false
	}
	parameters := strings.TrimSpace(prototype[open+1 : close])
	if parameters == "" || parameters == "void" {
		return 0, false, true
	}
	var fields []string
	depth := 0
	start := 0
	for index, character := range parameters {
		switch character {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return 0, false, false
			}
			depth--
		case ',':
			if depth == 0 {
				fields = append(fields, strings.TrimSpace(parameters[start:index]))
				start = index + 1
			}
		}
	}
	if depth != 0 {
		return 0, false, false
	}
	fields = append(fields, strings.TrimSpace(parameters[start:]))
	for _, field := range fields {
		if field == "..." {
			variadic = true
			continue
		}
		isPointer := strings.Contains(field, "*")
		isWide := !isPointer &&
			(strings.Contains(field, "M_Int64") ||
				strings.Contains(field, "M_Uint64") ||
				strings.Contains(field, "time_t") ||
				strings.Contains(field, "double"))
		if isWide {
			if count&1 != 0 {
				count++
			}
			count += 2
		} else {
			count++
		}
	}
	return count, variadic, true
}

func TestWIPIRuntimeCStdlibAndKernelPrimitives(t *testing.T) {
	runtime := newPublicRuntime(t)
	const source = guest.HeapBase + 0x100
	check(t, runtime.CPU.WriteMemory(source, []byte("wipi\x00")))
	if result := dispatchPublicAPI(t, runtime, "strlen", source); result.Low != 4 {
		t.Fatalf("strlen = %d", result.Low)
	}
	allocation := dispatchPublicAPI(t, runtime, "MC_knlCalloc", 64).Low
	if allocation == 0 {
		t.Fatal("MC_knlCalloc returned null")
	}
	memory := make([]byte, 64)
	check(t, runtime.CPU.ReadMemory(allocation, memory))
	for index, value := range memory {
		if value != 0 {
			t.Fatalf("calloc byte %d = 0x%02x", index, value)
		}
	}
	dispatchPublicAPI(t, runtime, "MC_knlFree", allocation)
	if runtime.Stats.ImplementedCalls != 3 || runtime.Stats.UnimplementedCalls != 0 {
		t.Fatalf("stats = %+v", runtime.Stats)
	}
}

func TestWIPIRuntimeCurrentTimeUsesUnixEpochMilliseconds(t *testing.T) {
	runtime := newPublicRuntime(t)
	check(t, runtime.Services.Clock.Advance(1500*time.Millisecond))

	result := dispatchPublicAPI(t, runtime, "MC_knlCurrentTime")
	got := uint64(result.Low) | uint64(result.High)<<32
	want := uint64(shared.DefaultWallEpochMillis + 1500)
	if got != want {
		t.Fatalf("MC_knlCurrentTime = %d, want %d", got, want)
	}
}

func TestWIPIRuntimeReadsCStringEndingAtMappingBoundary(t *testing.T) {
	runtime := newPublicRuntime(t)
	const address = uint32(0x04000000)
	check(t, runtime.CPU.Map(
		address,
		4,
		cpu.PermissionRead|cpu.PermissionWrite,
	))
	check(t, runtime.CPU.WriteMemory(address, []byte{'A', 'R', 'M', 0}))
	value, err := runtime.ReadCString(address)
	if err != nil || string(value) != "ARM" {
		t.Fatalf("boundary C string = %q, %v", value, err)
	}
}

type readCountingBackend struct {
	cpu.Backend
	reads int
}

func (b *readCountingBackend) ReadMemory(address uint32, destination []byte) error {
	b.reads++
	return b.Backend.ReadMemory(address, destination)
}

type writeCountingBackend struct {
	cpu.Backend
	writes int
	bytes  int
}

func (b *writeCountingBackend) WriteMemory(address uint32, source []byte) error {
	b.writes++
	b.bytes += len(source)
	return b.Backend.WriteMemory(address, source)
}

func TestWIPIRuntimeReadsLongCStringInBlocks(t *testing.T) {
	runtime := newPublicRuntime(t)
	const length = 8192
	address, err := runtime.Heap.Allocate(length+1, true)
	check(t, err)
	want := bytes.Repeat([]byte{'A'}, length)
	check(t, runtime.CPU.WriteMemory(address, append(append([]byte(nil), want...), 0)))
	counting := &readCountingBackend{Backend: runtime.CPU}
	runtime.CPU = counting

	got, err := runtime.ReadCString(address)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("long C string length = %d, err=%v; want %d", len(got), err, len(want))
	}
	if counting.reads > length/256+2 {
		t.Fatalf("long C string used %d memory reads, want at most %d", counting.reads, length/256+2)
	}
}

func TestWIPICStdlibStrcatWritesOnlyTheAppendedSuffix(t *testing.T) {
	runtime := newPublicRuntime(t)
	const prefixLength = 8192
	destination, err := runtime.Heap.Allocate(prefixLength+16, true)
	check(t, err)
	prefix := bytes.Repeat([]byte{'A'}, prefixLength)
	check(t, runtime.CPU.WriteMemory(destination, append(prefix, 0)))
	source, err := runtime.Heap.Allocate(8, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(source, []byte("ARAM\x00")))
	counting := &writeCountingBackend{Backend: runtime.CPU}
	runtime.CPU = counting

	result := dispatchPublicAPI(t, runtime, "strcat", destination, source)
	if result.Low != destination {
		t.Fatalf("strcat returned 0x%08x, want 0x%08x", result.Low, destination)
	}
	if counting.writes != 1 || counting.bytes != len("ARAM")+1 {
		t.Fatalf("strcat writes = %d/%d bytes, want one %d-byte suffix", counting.writes, counting.bytes, len("ARAM")+1)
	}
	value, err := runtime.ReadCString(destination)
	check(t, err)
	if len(value) != prefixLength+len("ARAM") || string(value[prefixLength:]) != "ARAM" {
		t.Fatalf("strcat result length/suffix = %d/%q", len(value), value[prefixLength:])
	}
}

func TestWIPIRuntimeKernelPrintfFormatsGuestVarargs(t *testing.T) {
	runtime := newPublicRuntime(t)
	allocateString := func(value string) uint32 {
		t.Helper()
		address, err := runtime.Heap.Allocate(uint32(len(value)+1), true)
		check(t, err)
		if _, err := runtime.writeCString(address, []byte(value), -1); err != nil {
			t.Fatal(err)
		}
		return address
	}

	name := allocateString("wipi-app")
	printkFormat := allocateString("name=%s score=%+05d hex=%#x big=%lld pct=%%")
	big := uint64(0x0000000200000001)
	printk := dispatchPublicAPI(
		t,
		runtime,
		"MC_knlPrintk",
		printkFormat,
		name,
		^uint32(41),
		42,
		uint32(big),
		uint32(big>>32),
	)
	expectedLog := "name=wipi-app score=-0042 hex=0x2a big=8589934593 pct=%"
	if int(printk.Low) != len(expectedLog) ||
		len(runtime.Logs) != 1 ||
		runtime.Logs[0] != expectedLog {
		t.Fatalf("MC_knlPrintk = %d/%q", printk.Low, runtime.Logs)
	}

	output, err := runtime.Heap.Allocate(128, true)
	check(t, err)
	sprintkFormat := allocateString("%*.*s %.2f")
	floatBits := math.Float64bits(3.5)
	sprintk := dispatchPublicAPI(
		t,
		runtime,
		"MC_knlSprintk",
		output,
		sprintkFormat,
		8,
		4,
		name,
		0, // AAPCS padding before the aligned double.
		uint32(floatBits),
		uint32(floatBits>>32),
	)
	expectedOutput := "    wipi 3.50"
	formatted, err := runtime.ReadCString(output)
	check(t, err)
	if int(sprintk.Low) != len(expectedOutput) || string(formatted) != expectedOutput {
		t.Fatalf("MC_knlSprintk = %d/%q", printk.Low, formatted)
	}
}

func TestWIPIRuntimeKernelResources(t *testing.T) {
	runtime := newPublicRuntime(t)
	payload := []byte{0x89, 'P', 'N', 'G'}
	resourceID := runtime.RegisterResource("images/title.png", payload)
	if resourceID < 1 {
		t.Fatalf("registered resource ID = %d", resourceID)
	}
	name, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(name, []byte("images/title.png"), -1); err != nil {
		t.Fatal(err)
	}
	size, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlGetResourceID",
		name,
		size,
	).Low); got != resourceID {
		t.Fatalf("MC_knlGetResourceID = %d", got)
	}
	resourceSize, err := runtime.ReadU32(size)
	if err != nil || resourceSize != uint32(len(payload)) {
		t.Fatalf("resource size = %d, %v", resourceSize, err)
	}
	output, err := runtime.Heap.Allocate(resourceSize, true)
	check(t, err)
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlGetResource",
		uint32(resourceID),
		output,
		resourceSize-1,
	).Low); got != guest.WIPIShortBuffer {
		t.Fatalf("short MC_knlGetResource = %d", got)
	}
	if got := dispatchPublicAPI(
		t,
		runtime,
		"MC_knlGetResource",
		uint32(resourceID),
		output,
		resourceSize,
	).Low; got != 0 {
		t.Fatalf("MC_knlGetResource = %d", int32(got))
	}
	restored := make([]byte, resourceSize)
	check(t, runtime.CPU.ReadMemory(output, restored))
	if !bytes.Equal(restored, payload) {
		t.Fatalf("resource payload = %x", restored)
	}
}

func TestWIPIRuntimeBatchResourceIDsAreStable(t *testing.T) {
	for attempt := 0; attempt < 12; attempt++ {
		runtime := newPublicRuntime(t)
		if id := runtime.RegisterResource("existing.dat", []byte{9}); id != 1 {
			t.Fatalf("existing resource ID = %d", id)
		}
		if result := runtime.RegisterResources(map[string][]byte{
			"zeta.dat":  {3},
			"alpha.dat": {1},
			"beta.dat":  {2},
		}); result != 0 {
			t.Fatalf("batch registration = %d", result)
		}
		for name, want := range map[string]int32{
			"existing.dat": 1,
			"alpha.dat":    2,
			"beta.dat":     3,
			"zeta.dat":     4,
		} {
			if got := runtime.Resources[name].Id; got != want || runtime.ResourceIDs[want] != name {
				t.Fatalf("attempt %d: %s ID = %d, want %d", attempt, name, got, want)
			}
		}
	}
}

func TestWIPIRuntimeKernelProgramLifecycle(t *testing.T) {
	runtime := newPublicRuntime(t)
	execName, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(execName, []byte("wipi-app"), -1); err != nil {
		t.Fatal(err)
	}
	output, err := runtime.Heap.Allocate(64, true)
	check(t, err)
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlGetExecNames",
		0,
		0,
		0,
		output,
		64,
	).Low); got != 1 {
		t.Fatalf("MC_knlGetExecNames = %d", got)
	}
	list, err := runtime.ReadCString(output)
	if err != nil || string(list) != "wipi-app" {
		t.Fatalf("executable list = %q, %v", list, err)
	}
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlGetExecNames",
		0,
		0,
		0,
		output,
		4,
	).Low); got != guest.WIPIShortBuffer {
		t.Fatalf("short MC_knlGetExecNames = %d", got)
	}
	var shortList [4]byte
	check(t, runtime.CPU.ReadMemory(output, shortList[:]))
	if shortList[3] != 0 {
		t.Fatalf("short executable list is not terminated: %q", shortList)
	}

	firstArgument, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	secondArgument, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	if _, err := runtime.writeCString(firstArgument, []byte("--level"), -1); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.writeCString(secondArgument, []byte("3"), -1); err != nil {
		t.Fatal(err)
	}
	childID := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlExecute",
		execName,
		2,
		firstArgument,
		secondArgument,
	).Low)
	if childID != 2 || runtime.LastExecuted != childID ||
		runtime.LastExecuteName != "wipi-app" ||
		len(runtime.LastExecuteArgs) != 2 ||
		runtime.LastExecuteArgs[0] != "--level" ||
		runtime.LastExecuteArgs[1] != "3" {
		t.Fatalf(
			"executed child = %d, last %d/%q/%v",
			childID,
			runtime.LastExecuted,
			runtime.LastExecuteName,
			runtime.LastExecuteArgs,
		)
	}
	child := runtime.Programs[childID]
	if child == nil || !child.Running || child.ParentID != 1 {
		t.Fatalf("child program = %+v", child)
	}

	info, err := runtime.Heap.Allocate(12, true)
	check(t, err)
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlGetProgramInfo",
		info,
		12,
	).Low); got != 2 {
		t.Fatalf("MC_knlGetProgramInfo = %d", got)
	}
	if firstType, _ := runtime.ReadU32(info + 4); int32(firstType) != ProgramTypeCApp {
		t.Fatalf("current program type = %d", firstType)
	}
	if childType, _ := runtime.ReadU32(info + 8); int32(childType) != ProgramTypeCApp {
		t.Fatalf("child program type = %d", childType)
	}
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlProgramStop",
		uint32(childID),
	).Low); got != 0 {
		t.Fatalf("MC_knlProgramStop = %d", got)
	}
	if child.Running {
		t.Fatal("child program is still running")
	}
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_knlProgramStop",
		1,
	).Low); got != wipiAccessDenied {
		t.Fatalf("stopping current program = %d", got)
	}
	if runtime.Stats.UnimplementedCalls != 0 {
		t.Fatalf("program API stats = %+v", runtime.Stats)
	}
}

func TestWIPIRuntimeGraphicsEventQueueIsBounded(t *testing.T) {
	runtime := newPublicRuntime(t)
	for index := 0; index < wipiMaxGraphicsEvents; index++ {
		result := dispatchPublicAPI(
			t,
			runtime,
			"MC_grpPostEvent",
			uint32(index),
			uint32(index+1),
			uint32(index+2),
			uint32(index+3),
		)
		if result.Low != 0 {
			t.Fatalf("MC_grpPostEvent %d = %d", index, int32(result.Low))
		}
	}
	if got := runtime.GraphicsEvents[7]; got != (GraphicsEvent{
		ID: 7, Kind: 8, Param1: 9, Param2: 10,
	}) {
		t.Fatalf("queued event = %+v", got)
	}
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_grpPostEvent",
		100,
		101,
		102,
		103,
	).Low); got != guest.WIPINoMemory {
		t.Fatalf("full MC_grpPostEvent = %d", got)
	}
}

func TestWIPIRuntimeGraphicsPresentsGuestFramebuffer(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	if screen == 0 {
		t.Fatal("screen framebuffer is null")
	}
	context, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", context)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 1, 0x00123456)
	dispatchPublicAPI(t, runtime, "MC_grpFillRect", screen, 2, 3, 4, 5, context)
	dispatchPublicAPI(t, runtime, "MC_grpFlushLcd", 0, screen, 0, 0, 16, 12)

	if got := runtime.Frame.RGBAAt(3, 4); got != (color.RGBA{R: 0x12, G: 0x34, B: 0x56, A: 0xff}) {
		t.Fatalf("presented pixel = %#v", got)
	}
	if runtime.Stats.PresentCount != 1 {
		t.Fatalf("present count = %d", runtime.Stats.PresentCount)
	}
}

// Some titles (e.g. 데몬헌터) draw into an offscreen back buffer and call
// MC_grpFlushLcd on that buffer directly. The presentation service only lets the
// screen surface present, so the flush must be redirected onto the screen rather
// than failing the single-owner check.
func TestWIPIRuntimeFlushLcdRedirectsOffscreenBuffer(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	if screen == 0 {
		t.Fatal("screen framebuffer is null")
	}
	// Keep the back buffer shorter than the screen to model a phone-reserved
	// bottom area that the title does not redraw.
	offscreen := dispatchPublicAPI(
		t, runtime, "MC_grpCreateOffScreenFrameBuffer", 16, 10).Low
	if offscreen == 0 || offscreen == screen {
		t.Fatalf("offscreen framebuffer = 0x%08x (screen 0x%08x)", offscreen, screen)
	}
	context, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", context)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 1, 0x00abcdef)
	dispatchPublicAPI(t, runtime, "MC_grpFillRect", offscreen, 0, 0, 16, 10, context)
	// Flush the offscreen buffer, not the screen handle.
	dispatchPublicAPI(t, runtime, "MC_grpFlushLcd", 0, offscreen, 0, 0, 16, 10)
	if got := runtime.Frame.RGBAAt(5, 5); got != (color.RGBA{R: 0xab, G: 0xcd, B: 0xef, A: 0xff}) {
		t.Fatalf("presented pixel = %#v, want the offscreen fill colour", got)
	}
	if got := runtime.Frame.RGBAAt(5, 11); got != (color.RGBA{A: 0xff}) {
		t.Fatalf("reserved bottom row = %#v, want untouched black", got)
	}
	if runtime.Stats.PresentCount != 1 {
		t.Fatalf("present count = %d", runtime.Stats.PresentCount)
	}
}

// A context colour is already a device pixel: a Clet converts once with
// MC_grpGetPixelFromRGB and hands that value to MC_grpSetContext. 영웅서기3
// spells white as MC_grpGetPixelFromRGB(255, 255, 255) and 블레이드마스터4 sets
// each palette entry the same way, so converting again on the way to the
// framebuffer would re-encode an already-encoded pixel.
func TestWIPIRuntimeContextColourIsADevicePixel(t *testing.T) {
	runtime := newPublicRuntime(t)
	runtime.framebufferBits = 16
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	framebuffer := runtime.Framebuffers[screen]
	context, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	colour := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpGetPixelFromRGB",
		0x4b,
		0xa8,
		0x1c,
	).Low
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", context)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 1, colour)
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 1, 1, context)

	var raw [2]byte
	check(t, runtime.CPU.ReadMemory(
		framebuffer.Pixels+uint32(1*framebuffer.Width+1)*2,
		raw[:],
	))
	got := binary.LittleEndian.Uint16(raw[:])
	if want := uint16(0x4d43); got != want {
		t.Fatalf("stored pixel = 0x%04x, want 0x%04x", got, want)
	}
	dispatchPublicAPI(t, runtime, "MC_grpFlushLcd", 0, screen, 0, 0, 16, 12)
	if presented := runtime.Frame.RGBAAt(1, 1); presented != (color.RGBA{
		R: 0x4a,
		G: 0xaa,
		B: 0x18,
		A: 0xff,
	}) {
		t.Fatalf("presented pixel = %#v, want the requested colour", presented)
	}
}

func TestWIPIRuntimeDrawStringRasterizesGlyphShape(t *testing.T) {
	runtime := newPublicRuntime(t)
	framebuffer := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpCreateOffScreenFrameBuffer",
		16,
		16,
	).Low
	context, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", context)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 1, 0x00ffffff)
	font := dispatchPublicAPI(t, runtime, "MC_grpGetFont", 0, 12, 0).Low
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 7, font)

	text, err := runtime.Heap.Allocate(2, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(text, []byte{'A', 0}))
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDrawString",
		framebuffer,
		0,
		11,
		text,
		^uint32(0),
		context,
	)

	pixels := runtime.Framebuffers[framebuffer].Pixels
	painted := 0
	for y := 0; y < 14; y++ {
		for x := 0; x < 6; x++ {
			pixel, err := runtime.ReadU32(pixels + uint32(y*16+x)*4)
			check(t, err)
			if pixel == 0x00ffffff {
				painted++
			}
		}
	}
	if painted == 0 || painted == 6*14 {
		t.Fatalf("painted glyph pixels = %d, want a non-empty glyph with holes", painted)
	}
}

func TestWIPIRuntimeGraphicsSupportsRGB565Framebuffer(t *testing.T) {
	runtime := newPublicRuntime(t)
	runtime.framebufferBits = 16
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	framebuffer := runtime.Framebuffers[screen]
	if framebuffer.BitsPerPixel != 16 {
		t.Fatalf("framebuffer bits = %d", framebuffer.BitsPerPixel)
	}
	var descriptor [24]byte
	check(t, runtime.CPU.ReadMemory(screen, descriptor[:]))
	if stride := binary.LittleEndian.Uint32(descriptor[12:16]); stride != 32 {
		t.Fatalf("framebuffer stride = %d", stride)
	}
	if bits := binary.LittleEndian.Uint32(descriptor[16:20]); bits != 16 {
		t.Fatalf("framebuffer descriptor bits = %d", bits)
	}

	// Colours reach a context through MC_grpGetPixelFromRGB, which spells them
	// the way this screen stores them.
	red := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpGetPixelFromRGB",
		255,
		0,
		0,
	).Low
	if red != 0xf800 {
		t.Fatalf("device red = 0x%06x", red)
	}
	context, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", context)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 1, red)
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 2, 3, context)

	var raw [2]byte
	check(t, runtime.CPU.ReadMemory(
		framebuffer.Pixels+uint32(3*framebuffer.Width+2)*2,
		raw[:],
	))
	if got := binary.LittleEndian.Uint16(raw[:]); got != 0xf800 {
		t.Fatalf("raw RGB565 pixel = 0x%04x", got)
	}
	dispatchPublicAPI(t, runtime, "MC_grpFlushLcd", 0, screen, 0, 0, 16, 12)
	if got := runtime.Frame.RGBAAt(2, 3); got != (color.RGBA{
		R: 0xff,
		A: 0xff,
	}) {
		t.Fatalf("presented RGB565 pixel = %#v", got)
	}

	displayInfo, err := runtime.Heap.Allocate(36, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpGetDisplayInfo", 0, displayInfo)
	var encoded [36]byte
	check(t, runtime.CPU.ReadMemory(displayInfo, encoded[:]))
	values := make([]uint32, 9)
	for index := range values {
		values[index] = binary.LittleEndian.Uint32(encoded[index*4:])
	}
	if values[0] != 16 || values[1] != 16 || values[4] != 32 ||
		values[6] != 0xf800 || values[7] != 0x001f || values[8] != 0x07e0 {
		t.Fatalf("RGB565 display info = %#v", values)
	}
}

func TestWIPIRuntimeGraphicsContextAcceptsImmediateScalarValues(t *testing.T) {
	runtime := newPublicRuntime(t)
	contextAddress, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", contextAddress)

	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 1, 0x00ffff00)
	context, err := runtime.context(contextAddress)
	check(t, err)
	if context.foreground != 0x00ffff00 {
		t.Fatalf("immediate foreground = 0x%08x", context.foreground)
	}

	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 1, 0)
	context, err = runtime.context(contextAddress)
	check(t, err)
	if context.foreground != 0 {
		t.Fatalf("zero immediate foreground = 0x%08x", context.foreground)
	}
}

func TestWIPIRuntimeGraphicsPixelOperationUsesCallbackResult(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	contextAddress, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", contextAddress)

	setContextValue := func(index uint32, value uint32) {
		t.Helper()
		dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, index, value)
	}
	setContextValue(1, 0x00123456)
	setContextValue(5, 0x02000001)
	setContextValue(6, ^uint32(6))

	var callback GuestCallback
	runtime.InvokeSync = func(_ context.Context, current GuestCallback) (uint32, error) {
		callback = current
		return 0x00abcdef, nil
	}
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 2, 3, contextAddress)

	if callback.Procedure != 0x02000001 ||
		callback.Args[0] != 0x00123456 ||
		callback.Args[1] != 0 ||
		int32(callback.Args[2]) != -7 {
		t.Fatalf("pixel callback = %+v", callback)
	}
	framebuffer := runtime.Framebuffers[screen]
	pixel, err := runtime.ReadU32(framebuffer.Pixels + uint32(3*framebuffer.Width+2)*4)
	check(t, err)
	if pixel != 0x00abcdef {
		t.Fatalf("pixel callback result = 0x%08x", pixel)
	}
}

// TestWIPIRuntimeRaptorPixelOperationSwapsArguments pins the LGT Raptor pixel
// operation ABI. The public Samsung model calls op(srcPixel, dstPixel, param)
// (see the sibling test), but Raptor Clets - 판타지포에버3's color-keyed sprite
// blit - expect the destination pixel first. CompactGraphicsContext, which the
// Raptor runtime also sets for the divergent context struct, selects the order.
func TestWIPIRuntimeRaptorPixelOperationSwapsArguments(t *testing.T) {
	runtime := newPublicRuntime(t)
	runtime.CompactGraphicsContext = true
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	contextAddress, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", contextAddress)
	setContextValue := func(index uint32, value uint32) {
		t.Helper()
		dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, index, value)
	}
	setContextValue(1, 0x00123456) // foreground (source) pixel
	setContextValue(5, 0x02000001) // pixel operation callback
	setContextValue(6, ^uint32(6)) // pixel parameter (-7)

	var callback GuestCallback
	runtime.InvokeSync = func(_ context.Context, current GuestCallback) (uint32, error) {
		callback = current
		return 0x00abcdef, nil
	}
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 2, 3, contextAddress)

	// Raptor order: destination first (0, the cleared screen), then the source.
	if callback.Procedure != 0x02000001 ||
		callback.Args[0] != 0 ||
		callback.Args[1] != 0x00123456 ||
		int32(callback.Args[2]) != -7 {
		t.Fatalf("pixel callback = %+v", callback)
	}
	framebuffer := runtime.Framebuffers[screen]
	pixel, err := runtime.ReadU32(framebuffer.Pixels + uint32(3*framebuffer.Width+2)*4)
	check(t, err)
	if pixel != 0x00abcdef {
		t.Fatalf("pixel callback result = 0x%08x", pixel)
	}
}

// installPixelOperationContext allocates a graphics context whose foreground
// is 0x00123456 and whose pixel operation is procedure 0x02000001 with
// parameter 7, and returns the screen handle and context address.
func installPixelOperationContext(t *testing.T, runtime *Runtime) (uint32, uint32) {
	t.Helper()
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	contextAddress, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", contextAddress)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 1, 0x00123456)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 5, 0x02000001)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 6, 7)
	return screen, contextAddress
}

func readScreenPixel(t *testing.T, runtime *Runtime, screen uint32, x, y int) uint32 {
	t.Helper()
	framebuffer := runtime.Framebuffers[screen]
	pixel, err := runtime.ReadU32(framebuffer.Pixels + uint32(y*framebuffer.Width+x)*4)
	check(t, err)
	return pixel
}

// A pixel operation is a pure function of (procedure, parameter, source,
// destination), so a filled rectangle over a uniform background costs one
// guest call, not one per pixel; a new destination, or a new parameter, is a
// new question.
func TestWIPIRuntimeGraphicsPixelOperationIsMemoized(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen, contextAddress := installPixelOperationContext(t, runtime)

	calls := 0
	runtime.InvokeSync = func(_ context.Context, current GuestCallback) (uint32, error) {
		calls++
		return current.Args[0] ^ current.Args[1] ^ current.Args[2] ^ 0x00ff0000, nil
	}
	dispatchPublicAPI(t, runtime, "MC_grpFillRect", screen, 1, 1, 4, 3, contextAddress)
	if calls != 1 {
		t.Fatalf("a 4x3 fill over a cleared screen ran the operation %d times, want 1", calls)
	}
	want := uint32(0x00123456 ^ 7 ^ 0x00ff0000)
	for _, point := range [][2]int{{1, 1}, {4, 3}} {
		if pixel := readScreenPixel(t, runtime, screen, point[0], point[1]); pixel != want {
			t.Fatalf("pixel %v = 0x%08x, want 0x%08x", point, pixel, want)
		}
	}
	// Painting over the previous result presents a new destination pixel.
	dispatchPublicAPI(t, runtime, "MC_grpFillRect", screen, 1, 1, 4, 3, contextAddress)
	if calls != 2 {
		t.Fatalf("a repaint over the result ran the operation %d times in total, want 2", calls)
	}
	// A new parameter is a new key even for a pixel pair already answered.
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 6, 8)
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 0, 0, contextAddress)
	if calls != 3 {
		t.Fatalf("a new parameter ran the operation %d times in total, want 3", calls)
	}
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 0, 1, contextAddress)
	if calls != 3 {
		t.Fatalf("a memoized pair ran the operation %d times in total, want 3", calls)
	}
	if pixel := readScreenPixel(t, runtime, screen, 0, 1); pixel != 0x00123456^8^0x00ff0000 {
		t.Fatalf("memoized pixel = 0x%08x", pixel)
	}
}

// Retiring a procedure must also forget what the front cache remembered of
// it: a pair answered before the fault composites as the plain foreground
// afterwards, the same as a pair never seen.
func TestWIPIRuntimeGraphicsPixelOperationRetirementClearsFrontCache(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen, contextAddress := installPixelOperationContext(t, runtime)

	fault := false
	runtime.InvokeSync = func(_ context.Context, current GuestCallback) (uint32, error) {
		if fault {
			return 0, errors.New("guest fault")
		}
		return current.Args[0] ^ current.Args[1] ^ current.Args[2] ^ 0x00ff0000, nil
	}
	// (foreground, cleared background) is answered and cached.
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 0, 0, contextAddress)
	memoized := uint32(0x00123456 ^ 7 ^ 0x00ff0000)
	if pixel := readScreenPixel(t, runtime, screen, 0, 0); pixel != memoized {
		t.Fatalf("first answer = 0x%08x, want 0x%08x", pixel, memoized)
	}
	// A new pair faults and retires the procedure.
	fault = true
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 0, 0, contextAddress)
	if !runtime.brokenPixelOps[0x02000001] {
		t.Fatal("the faulting procedure should have been retired")
	}
	// The pair cached before the fault must not answer for a retired procedure.
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 1, 1, contextAddress)
	if pixel := readScreenPixel(t, runtime, screen, 1, 1); pixel != 0x00123456 {
		t.Fatalf("retired procedure painted 0x%08x from the cache, want the plain foreground", pixel)
	}
}

// A procedure that faults is retired once; the rest of the session composites
// as if the context had no operation instead of failing every draw.
func TestWIPIRuntimeGraphicsPixelOperationRetiresAfterAFault(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen, contextAddress := installPixelOperationContext(t, runtime)

	calls := 0
	runtime.InvokeSync = func(context.Context, GuestCallback) (uint32, error) {
		calls++
		return 0, errors.New("guest fault")
	}
	dispatchPublicAPI(t, runtime, "MC_grpFillRect", screen, 1, 1, 4, 3, contextAddress)
	if calls != 1 {
		t.Fatalf("a faulting operation ran %d times, want 1", calls)
	}
	if !runtime.brokenPixelOps[0x02000001] {
		t.Fatal("a faulting procedure should have been retired")
	}
	if pixel := readScreenPixel(t, runtime, screen, 4, 3); pixel != 0x00123456 {
		t.Fatalf("retired operation painted 0x%08x, want the plain foreground", pixel)
	}
	dispatchPublicAPI(t, runtime, "MC_grpPutPixel", screen, 0, 0, contextAddress)
	if calls != 1 {
		t.Fatalf("a retired procedure ran again (%d calls)", calls)
	}
}

// A frame cancelled mid-callback is not a broken procedure: the error still
// surfaces and the procedure stays installed for the next frame.
func TestWIPIRuntimeGraphicsPixelOperationCancelledFrameIsNotRetired(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen, contextAddress := installPixelOperationContext(t, runtime)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runtime.InvokeSync = func(callbackContext context.Context, _ GuestCallback) (uint32, error) {
		return 0, callbackContext.Err()
	}
	err := dispatchPublicAPIContext(t, ctx, runtime, "MC_grpPutPixel", screen, 0, 0, contextAddress)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled pixel operation returned %v, want context.Canceled", err)
	}
	if runtime.brokenPixelOps[0x02000001] {
		t.Fatal("a cancelled frame must not retire the procedure")
	}
	if len(runtime.pixelOpResults) != 0 {
		t.Fatalf("a cancelled frame memoized %d results", len(runtime.pixelOpResults))
	}
}

// writeGraphicsContext lays out a Samsung-spelled MC_GrpContext in guest
// memory: clip rectangle, clip flag, foreground, background, alpha, and the
// translation pair, with everything else zero.
func writeGraphicsContext(
	t *testing.T,
	runtime *Runtime,
	left, top, right, bottom int32,
	clip bool,
	foreground uint32,
	offsetX, offsetY int32,
) uint32 {
	t.Helper()
	address, err := runtime.Heap.Allocate(60, true)
	if err != nil {
		t.Fatal(err)
	}
	var encoded [60]byte
	put := func(offset int, value uint32) {
		binary.LittleEndian.PutUint32(encoded[offset:], value)
	}
	put(0, uint32(left))
	put(4, uint32(top))
	put(8, uint32(right))
	put(12, uint32(bottom))
	if clip {
		put(16, 1)
	}
	put(20, foreground)
	put(24, runtime.deviceWhite())
	put(28, 255)
	put(52, uint32(offsetX))
	put(56, uint32(offsetY))
	if err := runtime.CPU.WriteMemory(address, encoded[:]); err != nil {
		t.Fatal(err)
	}
	return address
}

// A filled rectangle is composited a row at a time; the row path has to
// apply the context translation and clip exactly as the pixel path did.
func TestWIPIRuntimeFillRectHonoursClipAndOffset(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	contextAddress := writeGraphicsContext(t, runtime, 3, 2, 8, 6, true, 0x00abcdef, 1, 1)
	// Device rectangle before clipping: x in [2,12), y in [1,9).
	dispatchPublicAPI(t, runtime, "MC_grpFillRect", screen, 1, 0, 10, 8, contextAddress)
	framebuffer := runtime.Framebuffers[screen]
	for y := 0; y < framebuffer.Height; y++ {
		for x := 0; x < framebuffer.Width; x++ {
			want := uint32(0)
			if x >= 3 && x < 8 && y >= 2 && y < 6 {
				want = 0x00abcdef
			}
			if pixel := readScreenPixel(t, runtime, screen, x, y); pixel != want {
				t.Fatalf("pixel (%d,%d) = 0x%08x, want 0x%08x", x, y, pixel, want)
			}
		}
	}
	// With the clip disabled the whole translated rectangle lands, bounded
	// only by the framebuffer.
	contextAddress = writeGraphicsContext(t, runtime, 0, 0, 0, 0, false, 0x00123456, -1, 2)
	dispatchPublicAPI(t, runtime, "MC_grpFillRect", screen, 0, 6, 4, 10, contextAddress)
	for y := 0; y < framebuffer.Height; y++ {
		for x := 0; x < framebuffer.Width; x++ {
			pixel := readScreenPixel(t, runtime, screen, x, y)
			inSecond := x < 3 && y >= 8
			if inSecond && pixel != 0x00123456 {
				t.Fatalf("pixel (%d,%d) = 0x%08x, want the second fill", x, y, pixel)
			}
			if !inSecond && pixel == 0x00123456 {
				t.Fatalf("pixel (%d,%d) was painted outside the second fill", x, y)
			}
		}
	}
}

// MC_grpCopyArea scrolls a framebuffer over itself, so the source has to be
// read in full before any row is written; a row copied after its neighbour
// was overwritten would smear one row down the whole rectangle.
func TestWIPIRuntimeCopyAreaScrollsAnOverlappingRectangle(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	framebuffer := runtime.Framebuffers[screen]
	pixelAt := func(x, y int) uint32 { return uint32((y+1)<<4 | x) }
	for y := 0; y < 6; y++ {
		for x := 0; x < 4; x++ {
			var encoded [4]byte
			binary.LittleEndian.PutUint32(encoded[:], pixelAt(x, y))
			if err := runtime.CPU.WriteMemory(
				framebuffer.Pixels+uint32(y*framebuffer.Width+x)*4,
				encoded[:],
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Move rows 1..5 up onto rows 0..4.
	dispatchPublicAPI(t, runtime, "MC_grpCopyArea", screen, 0, 0, 4, 5, 0, 1, 0)
	for y := 0; y < 6; y++ {
		for x := 0; x < 4; x++ {
			want := pixelAt(x, y)
			if y < 5 {
				want = pixelAt(x, y+1)
			}
			if pixel := readScreenPixel(t, runtime, screen, x, y); pixel != want {
				t.Fatalf("pixel (%d,%d) = 0x%08x, want 0x%08x", x, y, pixel, want)
			}
		}
	}
}

func TestWIPIRuntimeOpaqueFramebufferCopyHonoursClipOffsetAndPadding(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	source := dispatchPublicAPI(t, runtime, "MC_grpCreateOffScreenFrameBuffer", 4, 3).Low
	framebuffer := runtime.Framebuffers[source]
	for y := 0; y < framebuffer.Height; y++ {
		for x := 0; x < framebuffer.Width; x++ {
			check(t, runtime.WriteU32(
				framebuffer.Pixels+uint32(y*framebuffer.Width+x)*4,
				0xff000000|uint32((y+1)<<8|x+1),
			))
		}
	}
	contextAddress := writeGraphicsContext(t, runtime, 2, 2, 5, 4, true, 0, 1, 1)
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpCopyFrameBuffer",
		screen,
		0,
		0,
		4,
		3,
		source,
		0,
		0,
		contextAddress,
	)
	for y := 0; y < runtime.Framebuffers[screen].Height; y++ {
		for x := 0; x < runtime.Framebuffers[screen].Width; x++ {
			want := uint32(0)
			if x >= 2 && x < 5 && y >= 2 && y < 4 {
				want = uint32(y<<8 | x)
			}
			if got := readScreenPixel(t, runtime, screen, x, y); got != want {
				t.Fatalf("pixel (%d,%d) = 0x%08x, want 0x%08x", x, y, got, want)
			}
		}
	}
}

func TestWIPIRuntimeTreatsMalformedModeledCallsAsImplemented(t *testing.T) {
	runtime := newPublicRuntime(t)
	result := dispatchPublicAPI(t, runtime, "MC_grpCreateImage")
	if int32(result.Low) != guest.WIPIInvalid {
		t.Fatalf("malformed graphics return = %d", int32(result.Low))
	}
	if runtime.Stats.ImplementedCalls != 1 || runtime.Stats.UnimplementedCalls != 0 {
		t.Fatalf("stats = %+v", runtime.Stats)
	}
	if names := runtime.UnimplementedNames(); len(names) != 0 {
		t.Fatalf("unimplemented names = %v", names)
	}
}

func TestWIPIRuntimeImageDecodeDrawEncodeAndDestroy(t *testing.T) {
	runtime := newPublicRuntime(t)
	source := image.NewRGBA(image.Rect(0, 0, 2, 2))
	source.SetRGBA(0, 0, color.RGBA{R: 0x12, G: 0x34, B: 0x56, A: 0xff})
	source.SetRGBA(1, 0, color.RGBA{R: 0x78, G: 0x9a, B: 0xbc, A: 0xff})
	var payload bytes.Buffer
	check(t, png.Encode(&payload, source))
	buffer, err := runtime.Heap.Allocate(uint32(payload.Len()), false)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(buffer, payload.Bytes()))
	output, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	if result := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpCreateImage",
		output,
		buffer,
		0,
		uint32(payload.Len()),
	); result.Low != uint32(guest.WIPIImageDone) {
		t.Fatalf("MC_grpCreateImage = %d", int32(result.Low))
	}
	handle, err := runtime.ReadU32(output)
	if err != nil || handle == 0 {
		t.Fatalf("image handle = 0x%08x, %v", handle, err)
	}
	if _, exists := runtime.Heap.Allocations[buffer]; exists {
		t.Fatal("static image source buffer was not released")
	}
	for property, expected := range map[uint32]uint32{1: 0, 4: 2, 5: 2, 6: 32} {
		if got := dispatchPublicAPI(
			t,
			runtime,
			"MC_grpGetImageProperty",
			handle,
			property,
		).Low; got != expected {
			t.Fatalf("image property %d = %d", property, got)
		}
	}
	imageFramebuffer := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpGetImageFrameBuffer",
		handle,
	).Low
	// LGT Raptor reads the first MC_GrpImage word directly and treats it as the
	// framebuffer descriptor. Soul Saver then writes its magenta transparency
	// key at descriptor offset 0x24; exposing the private WIMG marker here made
	// that write target WIMG+0x24 and faulted (issue #551).
	guestFramebuffer, err := runtime.ReadU32(handle)
	if err != nil || guestFramebuffer != imageFramebuffer {
		t.Fatalf(
			"guest image framebuffer = 0x%08x, want 0x%08x: %v",
			guestFramebuffer,
			imageFramebuffer,
			err,
		)
	}
	if size := runtime.Heap.Allocations[imageFramebuffer]; size < wipiFramebufferDescriptorSize {
		t.Fatalf("framebuffer descriptor size = %d, want at least %d", size, wipiFramebufferDescriptorSize)
	}
	check(t, runtime.WriteU32(imageFramebuffer+0x24, 0x00ff00ff))
	if _, ok, err := runtime.readImage(handle); err != nil || !ok {
		t.Fatalf("image descriptor invalid after guest transparency write: %v, %v", ok, err)
	}
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDrawImage",
		screen,
		3,
		4,
		2,
		2,
		handle,
		0,
		0,
		0,
	)
	dispatchPublicAPI(t, runtime, "MC_grpFlushLcd", 0, screen, 0, 0, 16, 12)
	if got := runtime.Frame.RGBAAt(3, 4); got != (color.RGBA{
		R: 0x12,
		G: 0x34,
		B: 0x56,
		A: 0xff,
	}) {
		t.Fatalf("drawn image pixel = %#v", got)
	}

	length, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	encoded := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpEncodeImage",
		imageFramebuffer,
		0,
		0,
		2,
		2,
		length,
	).Low
	encodedLength, err := runtime.ReadU32(length)
	if err != nil || encoded == 0 || encodedLength < 54 {
		t.Fatalf("encoded BMP = 0x%08x/%d, %v", encoded, encodedLength, err)
	}
	bmp := make([]byte, encodedLength)
	check(t, runtime.CPU.ReadMemory(encoded, bmp))
	decodedBMP, err := decodeWIPIBMP(bmp)
	check(t, err)
	if got := decodedBMP.RGBAAt(0, 0); got != (color.RGBA{
		R: 0x12,
		G: 0x34,
		B: 0x56,
		A: 0xff,
	}) {
		t.Fatalf("encoded BMP pixel = %#v", got)
	}

	descriptor, ok, err := runtime.readImage(handle)
	if err != nil || !ok {
		t.Fatalf("image descriptor missing before destroy: %v, %v", ok, err)
	}
	dispatchPublicAPI(t, runtime, "MC_grpDestroyImage", handle)
	if _, exists := runtime.Heap.Allocations[handle]; exists {
		t.Fatal("image descriptor was not released")
	}
	if _, exists := runtime.Framebuffers[descriptor.framebuffer]; exists {
		t.Fatal("image framebuffer was not released")
	}
}

func TestWIPIRuntimeAnimatedGIFAdvancesFrames(t *testing.T) {
	runtime := newPublicRuntime(t)
	palette := color.Palette{color.Black, color.RGBA{R: 0xff, A: 0xff}, color.RGBA{G: 0xff, A: 0xff}}
	first := image.NewPaletted(image.Rect(0, 0, 2, 1), palette)
	second := image.NewPaletted(image.Rect(0, 0, 2, 1), palette)
	first.Pix[0], first.Pix[1] = 1, 1
	second.Pix[0], second.Pix[1] = 2, 2
	var payload bytes.Buffer
	if err := gif.EncodeAll(&payload, &gif.GIF{
		Image:     []*image.Paletted{first, second},
		Delay:     []int{7, 9},
		LoopCount: 2,
		Config: image.Config{
			ColorModel: palette,
			Width:      2,
			Height:     1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	buffer, err := runtime.Heap.Allocate(uint32(payload.Len()), false)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(buffer, payload.Bytes()))
	output, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	if result := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpCreateImage",
		output,
		buffer,
		0,
		uint32(payload.Len()),
	); result.Low != uint32(guest.WIPIImageDone) {
		t.Fatalf("animated MC_grpCreateImage = %d", int32(result.Low))
	}
	handle, _ := runtime.ReadU32(output)
	for property, expected := range map[uint32]uint32{1: 1, 2: 70, 3: 2} {
		if got := dispatchPublicAPI(
			t,
			runtime,
			"MC_grpGetImageProperty",
			handle,
			property,
		).Low; got != expected {
			t.Fatalf("animated image property %d = %d", property, got)
		}
	}
	if result := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDecodeNextImage",
		handle,
	); result.Low != uint32(guest.WIPIImageDone) {
		t.Fatalf("MC_grpDecodeNextImage = %d", int32(result.Low))
	}
	if delay := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpGetImageProperty",
		handle,
		2,
	).Low; delay != 90 {
		t.Fatalf("second-frame delay = %d", delay)
	}
	framebuffer := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpGetImageFrameBuffer",
		handle,
	).Low
	pixel, err := runtime.ReadU32(runtime.Framebuffers[framebuffer].Pixels)
	if err != nil || pixel != 0x0000ff00 {
		t.Fatalf("second-frame pixel = 0x%08x, %v", pixel, err)
	}
	dispatchPublicAPI(t, runtime, "MC_grpDestroyImage", handle)
	if _, exists := runtime.Heap.Allocations[buffer]; exists {
		t.Fatal("animated image source buffer was not released on destroy")
	}
}

func TestWIPIRuntimeAdvancedGraphicsPrimitives(t *testing.T) {
	runtime := newPublicRuntime(t)
	framebuffer := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpCreateOffScreenFrameBuffer",
		16,
		12,
	).Low
	context, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", context)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 1, 0x00a1b2c3)

	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDrawArc",
		framebuffer,
		2,
		2,
		8,
		8,
		0,
		360,
		context,
	)
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpFillArc",
		framebuffer,
		2,
		2,
		8,
		8,
		0,
		360,
		context,
	)

	text, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(text, []byte("A \x00")))
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDrawString",
		framebuffer,
		0,
		10,
		text,
		^uint32(0),
		context,
	)

	xCoordinates, err := runtime.Heap.Allocate(12, true)
	check(t, err)
	yCoordinates, err := runtime.Heap.Allocate(12, true)
	check(t, err)
	for index, value := range []uint32{8, 14, 8} {
		check(t, runtime.WriteU32(xCoordinates+uint32(index*4), value))
	}
	for index, value := range []uint32{1, 6, 10} {
		check(t, runtime.WriteU32(yCoordinates+uint32(index*4), value))
	}
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDrawPolygon",
		framebuffer,
		xCoordinates,
		yCoordinates,
		3,
		context,
	)
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDrawFillPolygon",
		framebuffer,
		xCoordinates,
		yCoordinates,
		3,
		context,
	)

	pixels := runtime.Framebuffers[framebuffer].Pixels
	for _, coordinate := range [][2]int{{2, 6}, {6, 6}, {9, 6}} {
		pixel, err := runtime.ReadU32(
			pixels + uint32(coordinate[1]*16+coordinate[0])*4,
		)
		if err != nil || pixel != 0x00a1b2c3 {
			t.Fatalf("pixel %v = 0x%08x, %v", coordinate, pixel, err)
		}
	}
}

func TestWIPIRuntimeFilesystemRoundTripAndListing(t *testing.T) {
	runtime := newPublicRuntime(t)
	pathAddress, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(pathAddress, []byte("save/game.dat"), -1); err != nil {
		t.Fatal(err)
	}
	fd := int32(dispatchPublicAPI(t, runtime, "MC_fsOpen", pathAddress, 8, 0).Low)
	if fd < 3 {
		t.Fatalf("MC_fsOpen descriptor = %d", fd)
	}
	dataAddress, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(dataAddress, []byte("ARAM")))
	if got := dispatchPublicAPI(t, runtime, "MC_fsWrite", uint32(fd), dataAddress, 4).Low; got != 4 {
		t.Fatalf("MC_fsWrite = %d", got)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_fsSeek", uint32(fd), 0, 0).Low; got != 0 {
		t.Fatalf("MC_fsSeek = %d", got)
	}
	outputAddress, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if got := dispatchPublicAPI(t, runtime, "MC_fsRead", uint32(fd), outputAddress, 4).Low; got != 4 {
		t.Fatalf("MC_fsRead = %d", got)
	}
	var output [4]byte
	check(t, runtime.CPU.ReadMemory(outputAddress, output[:]))
	if string(output[:]) != "ARAM" {
		t.Fatalf("read data = %q", output)
	}

	directoryAddress, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	if _, err := runtime.writeCString(directoryAddress, []byte("save"), -1); err != nil {
		t.Fatal(err)
	}
	listAddress, err := runtime.Heap.Allocate(64, true)
	check(t, err)
	if got := dispatchPublicAPI(t, runtime, "MC_fsList", directoryAddress, listAddress, 64, 0).Low; got != 0 {
		t.Fatalf("MC_fsList = 0x%08x", got)
	}
	listing := make([]byte, len("game.dat")+2)
	check(t, runtime.CPU.ReadMemory(listAddress, listing))
	if !bytes.Equal(listing, []byte("game.dat\x00\x00")) {
		t.Fatalf("directory listing = %q", listing)
	}
}

func TestWIPIRuntimeDatabaseRecords(t *testing.T) {
	runtime := newPublicRuntime(t)
	nameAddress, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(nameAddress, []byte("scores"), -1); err != nil {
		t.Fatal(err)
	}
	database := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_dbOpenDataBase",
		nameAddress,
		8,
		1,
		0,
	).Low)
	if database < 1 {
		t.Fatalf("database handle = %d", database)
	}
	recordAddress, err := runtime.Heap.Allocate(8, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(recordAddress, []byte("score-1")))
	recordID := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_dbInsertRecord",
		uint32(database),
		recordAddress,
		7,
	).Low)
	if recordID != 1 {
		t.Fatalf("record ID = %d", recordID)
	}
	output, err := runtime.Heap.Allocate(8, true)
	check(t, err)
	if got := dispatchPublicAPI(
		t,
		runtime,
		"MC_dbSelectRecord",
		uint32(database),
		uint32(recordID),
		output,
		8,
	).Low; got != 0 {
		t.Fatalf("MC_dbSelectRecord = 0x%08x", got)
	}
	var restored [8]byte
	check(t, runtime.CPU.ReadMemory(output, restored[:]))
	if !bytes.Equal(restored[:7], []byte("score-1")) || restored[7] != 0 {
		t.Fatalf("selected record = %q", restored)
	}
}

func TestWIPIRuntimeDatabaseSortUsesGuestCompareAndFilter(t *testing.T) {
	runtime := newPublicRuntime(t)
	nameAddress, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	if _, err := runtime.writeCString(nameAddress, []byte("sorted"), -1); err != nil {
		t.Fatal(err)
	}
	database := dispatchPublicAPI(
		t,
		runtime,
		"MC_dbOpenDataBase",
		nameAddress,
		4,
		1,
		0,
	).Low
	recordAddress, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	for index, value := range []byte{'a', 'b', 'c'} {
		check(t, runtime.CPU.WriteMemory(recordAddress, []byte{value, 0, 0, 0}))
		recordID := dispatchPublicAPI(
			t,
			runtime,
			"MC_dbInsertRecord",
			database,
			recordAddress,
			1,
		).Low
		if recordID != uint32(index+1) {
			t.Fatalf("record %q ID = %d", value, recordID)
		}
	}

	const (
		compare = uint32(0x02000101)
		filter  = uint32(0x02000201)
	)
	runtime.InvokeSync = func(_ context.Context, callback GuestCallback) (uint32, error) {
		readByte := func(address uint32) byte {
			var value [1]byte
			check(t, runtime.CPU.ReadMemory(address, value[:]))
			return value[0]
		}
		switch callback.Procedure {
		case filter:
			if readByte(callback.Args[0]) == 'b' {
				return 0, nil
			}
			return 1, nil
		case compare:
			left := readByte(callback.Args[0])
			right := readByte(callback.Args[1])
			return uint32(int32(right) - int32(left)), nil
		default:
			t.Fatalf("unexpected database callback 0x%08x", callback.Procedure)
			return 0, nil
		}
	}
	output, err := runtime.Heap.Allocate(12, true)
	check(t, err)
	if got := dispatchPublicAPI(
		t,
		runtime,
		"MC_dbSortRecords",
		database,
		output,
		12,
		compare,
		filter,
	).Low; got != 2 {
		t.Fatalf("MC_dbSortRecords = %d", int32(got))
	}
	var encoded [8]byte
	check(t, runtime.CPU.ReadMemory(output, encoded[:]))
	if first, second := binary.LittleEndian.Uint32(encoded[0:4]),
		binary.LittleEndian.Uint32(encoded[4:8]); first != 3 || second != 1 {
		t.Fatalf("sorted record IDs = [%d %d]", first, second)
	}
	if got := int32(dispatchPublicAPI(
		t,
		runtime,
		"MC_dbListRecords",
		database,
		output,
		4,
	).Low); got != wipiDBShortBuffer {
		t.Fatalf("short MC_dbListRecords = %d", got)
	}
}

func TestWIPIRuntimeUICComponentState(t *testing.T) {
	runtime := newPublicRuntime(t)
	context := dispatchPublicAPI(t, runtime, "MC_uicCreateApplicationContext").Low
	if context == 0 {
		t.Fatal("application context is null")
	}
	className, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(className, []byte("Label"), -1); err != nil {
		t.Fatal(err)
	}
	class := dispatchPublicAPI(t, runtime, "MC_uicGetClass", className).Low
	component := dispatchPublicAPI(t, runtime, "MC_uicCreate", context, class).Low
	if class == 0 || component == 0 {
		t.Fatalf("class = 0x%08x, component = 0x%08x", class, component)
	}
	label, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(label, []byte("Hello"), -1); err != nil {
		t.Fatal(err)
	}
	dispatchPublicAPI(t, runtime, "MC_uicSetLabel", component, label)
	labelResult := dispatchPublicAPI(t, runtime, "MC_uicGetLabel", component).Low
	got, err := runtime.ReadCString(labelResult)
	check(t, err)
	if string(got) != "Hello" {
		t.Fatalf("component label = %q", got)
	}

	text, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(text, []byte("ARAM")))
	if got := dispatchPublicAPI(t, runtime, "MC_uicInsertText", component, 0, text, 4).Low; got != 4 {
		t.Fatalf("MC_uicInsertText = %d", got)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_uicGetTextSize", component).Low; got != 4 {
		t.Fatalf("MC_uicGetTextSize = %d", got)
	}
}

func TestWIPIRuntimeUICTextComposesCheonjiinFromKeyEvents(t *testing.T) {
	runtime := newPublicRuntime(t)
	context := dispatchPublicAPI(t, runtime, "MC_uicCreateApplicationContext").Low
	className, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	_, err = runtime.writeCString(className, []byte("TextField"), -1)
	check(t, err)
	class := dispatchPublicAPI(t, runtime, "MC_uicGetClass", className).Low
	component := dispatchPublicAPI(t, runtime, "MC_uicCreate", context, class).Low

	// 닉: ㄴ(5) + ㅣ(1), ㄱ(4) as the trailing consonant.
	for _, key := range []uint32{'5', '1', '4'} {
		if got := dispatchPublicAPI(
			t, runtime, "MC_uicHandleEvent", component, wipiKeyPressEvent, key, 0,
		).Low; got != 1 {
			t.Fatalf("key %q accepted = %d", key, got)
		}
	}
	value, err := runtime.Services.Text.Decode(
		runtime.UicComponents[component].text,
		shared.EncodingEUCKR,
	)
	check(t, err)
	if value != "닉" {
		t.Fatalf("composed text = %q, want %q", value, "닉")
	}
	if size := dispatchPublicAPI(t, runtime, "MC_uicGetTextSize", component).Low; size != 2 {
		t.Fatalf("EUC-KR text size = %d, want 2", size)
	}

	dispatchPublicAPI(t, runtime, "MC_uicHandleEvent", component, wipiKeyPressEvent, ^uint32(15), 0)
	if size := dispatchPublicAPI(t, runtime, "MC_uicGetTextSize", component).Low; size != 0 {
		t.Fatalf("text size after clear = %d, want 0", size)
	}
}

func TestWIPIUICTextEditCommitsComposition(t *testing.T) {
	r := newPublicRuntime(t)
	call := func(name string, args ...uint32) uint32 {
		t.Helper()
		return dispatchPublicAPI(t, r, name, args...).Low
	}
	ctx := call("MC_uicCreateApplicationContext")
	data := call("MC_knlCalloc", 16)
	check(t, r.CPU.WriteMemory(data, []byte("TextField\x00")))
	class := call("MC_uicGetClass", data)
	check(t, r.CPU.WriteMemory(data, []byte("X")))
	for _, test := range []struct{ edit, want string }{
		{"insert", "XㄴXㅣ"},
		{"delete", "Xㅣ"},
		{"truncate", "Xㅣ"},
		{"no change", "X니"},
	} {
		c := call("MC_uicCreate", ctx, class)
		call("MC_uicInsertText", c, 0, data, 1)
		call("MC_uicHandleEvent", c, wipiKeyPressEvent, '5', 0)
		switch test.edit {
		case "insert":
			call("MC_uicInsertText", c, call("MC_uicGetTextSize", c), data, 1)
		case "delete":
			call("MC_uicDeleteText", c, 1, 2)
		case "truncate":
			call("MC_uicSetMaxTextSize", c, 1)
			call("MC_uicSetMaxTextSize", c, 16)
		case "no change":
			call("MC_uicInsertText", c, 0, data, 0)
			call("MC_uicDeleteText", c, 0, 0)
		}
		call("MC_uicHandleEvent", c, wipiKeyPressEvent, '1', 0)
		value, err := r.Services.Text.Decode(r.UicComponents[c].text, shared.EncodingEUCKR)
		check(t, err)
		if value != test.want {
			t.Errorf("%s followed by next key = %q, want %q", test.edit, value, test.want)
		}
	}
}

func TestWIPIRuntimeUICHandleEventUsesSynchronousCallbacks(t *testing.T) {
	runtime := newPublicRuntime(t)
	applicationContext := dispatchPublicAPI(
		t,
		runtime,
		"MC_uicCreateApplicationContext",
	).Low
	className, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	if _, err := runtime.writeCString(className, []byte("Text"), -1); err != nil {
		t.Fatal(err)
	}
	class := dispatchPublicAPI(t, runtime, "MC_uicGetClass", className).Low
	component := dispatchPublicAPI(
		t,
		runtime,
		"MC_uicCreate",
		applicationContext,
		class,
	).Low

	const (
		handler   = uint32(0x02000301)
		key       = uint32(0x02000401)
		client    = uint32(0x55667788)
		eventType = uint32(17)
	)
	dispatchPublicAPI(t, runtime, "MC_uicSetEventHandler", component, handler)
	dispatchPublicAPI(t, runtime, "MC_uicSetCallback", component, 5, key, client)
	var calls []uint32
	runtime.InvokeSync = func(_ context.Context, callback GuestCallback) (uint32, error) {
		calls = append(calls, callback.Procedure)
		switch callback.Procedure {
		case handler:
			if callback.Args != [4]uint32{component, eventType, 23, 42} {
				t.Fatalf("event handler args = %#v", callback.Args)
			}
			return 1, nil
		case key:
			if callback.Args[0] != component || callback.Args[2] != client {
				t.Fatalf("key callback args = %#v", callback.Args)
			}
			value, err := runtime.ReadU32(callback.Args[1])
			check(t, err)
			if value != eventType {
				t.Fatalf("key callback event type = %d", value)
			}
			return 0, nil
		default:
			t.Fatalf("unexpected UIC callback 0x%08x", callback.Procedure)
			return 0, nil
		}
	}
	if got := dispatchPublicAPI(
		t,
		runtime,
		"MC_uicHandleEvent",
		component,
		eventType,
		23,
		42,
	).Low; got != 1 {
		t.Fatalf("accepted MC_uicHandleEvent = %d", got)
	}
	if !slices.Equal(calls, []uint32{handler, key}) {
		t.Fatalf("UIC callback order = %#v", calls)
	}

	calls = nil
	runtime.InvokeSync = func(_ context.Context, callback GuestCallback) (uint32, error) {
		calls = append(calls, callback.Procedure)
		return 0, nil
	}
	if got := dispatchPublicAPI(
		t,
		runtime,
		"MC_uicHandleEvent",
		component,
		eventType,
		23,
		42,
	).Low; got != 0 {
		t.Fatalf("rejected MC_uicHandleEvent = %d", got)
	}
	if !slices.Equal(calls, []uint32{handler}) {
		t.Fatalf("rejected UIC callbacks = %#v", calls)
	}
}

func TestWIPIRuntimeUICRepaintRecordsDamageAndSchedulesPaint(t *testing.T) {
	runtime := newPublicRuntime(t)
	context := dispatchPublicAPI(t, runtime, "MC_uicCreateApplicationContext").Low
	className, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(className, []byte("Canvas"), -1); err != nil {
		t.Fatal(err)
	}
	class := dispatchPublicAPI(t, runtime, "MC_uicGetClass", className).Low
	component := dispatchPublicAPI(t, runtime, "MC_uicCreate", context, class).Low
	dispatchPublicAPI(t, runtime, "MC_uicConfigure", component, 3, 4, 100, 50, 3)
	dispatchPublicAPI(
		t,
		runtime,
		"MC_uicSetCallback",
		component,
		2,
		0x02000001,
		0x1234,
	)
	dispatchPublicAPI(
		t,
		runtime,
		"MC_uicRepaint",
		component,
		10,
		5,
		^uint32(0),
		^uint32(0),
	)
	if len(runtime.UicRepaints) != 1 ||
		runtime.UicRepaints[0] != (UICRepaint{
			Component: component,
			X:         10,
			Y:         5,
			Width:     90,
			Height:    45,
		}) {
		t.Fatalf("repaint trace = %+v", runtime.UicRepaints)
	}
	if len(runtime.PendingCallbacks) != 1 ||
		runtime.PendingCallbacks[0].Procedure != 0x02000001 ||
		runtime.PendingCallbacks[0].Args != [4]uint32{component, 0, 0x1234, 0} {
		t.Fatalf("paint callback = %+v", runtime.PendingCallbacks)
	}
}

func TestWIPIRuntimeMediaAndSerialModels(t *testing.T) {
	runtime := newPublicRuntime(t)
	mediaType, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(mediaType, []byte("audio/midi"), -1); err != nil {
		t.Fatal(err)
	}
	clip := dispatchPublicAPI(t, runtime, "MC_mdaClipCreate", mediaType, 64, 0).Low
	if clip == 0 {
		t.Fatal("media clip is null")
	}
	wave := wipiTestWave([]int16{1, 2})
	data, err := runtime.Heap.Allocate(uint32(len(wave)), true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(data, wave))
	if got := dispatchPublicAPI(t, runtime, "MC_mdaClipPutData", clip, data, uint32(len(wave))).Low; got != uint32(len(wave)) {
		t.Fatalf("MC_mdaClipPutData = %d", got)
	}
	dispatchPublicAPI(t, runtime, "MC_mdaPlay", clip, 1)
	if runtime.MediaClips[clip].State != 1 || !runtime.MediaClips[clip].Repeat {
		t.Fatalf("media clip state = %+v", runtime.MediaClips[clip])
	}
	check(t, runtime.CPU.WriteMemory(data, []byte{1, 2, 3, 4}))

	serial := int32(dispatchPublicAPI(t, runtime, "MC_srlOpen", 0, 0).Low)
	if serial < 1 {
		t.Fatalf("serial descriptor = %d", serial)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_srlWrite", uint32(serial), data, 4).Low; got != 4 {
		t.Fatalf("MC_srlWrite = %d", got)
	}
	output, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	if got := dispatchPublicAPI(t, runtime, "MC_srlRead", uint32(serial), output, 4).Low; got != 4 {
		t.Fatalf("MC_srlRead = %d", got)
	}
	var loopback [4]byte
	check(t, runtime.CPU.ReadMemory(output, loopback[:]))
	if loopback != [4]byte{1, 2, 3, 4} {
		t.Fatalf("serial loopback = %v", loopback)
	}
}

func TestWIPIMediaCallbacksUseDocumentedEventCodes(t *testing.T) {
	runtime := newPublicRuntime(t)
	mediaType, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	_, err = runtime.writeCString(mediaType, []byte("audio/wav"), -1)
	check(t, err)
	const callback = uint32(0x02000001)
	clip := dispatchPublicAPI(t, runtime, "MC_mdaClipCreate", mediaType, 256, callback).Low
	wave := wipiTestWave(make([]int16, 32))
	data, err := runtime.Heap.Allocate(uint32(len(wave)), true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(data, wave))
	if got := dispatchPublicAPI(t, runtime, "MC_mdaClipPutData", clip, data, uint32(len(wave))).Low; got != uint32(len(wave)) {
		t.Fatalf("put data = %d", got)
	}

	operations := []struct {
		name string
		code int32
	}{
		{name: "MC_mdaPlay", code: guest.WIPIMediaStart},
		{name: "MC_mdaPause", code: guest.WIPIMediaPause},
		{name: "MC_mdaResume", code: guest.WIPIMediaResume},
		{name: "MC_mdaStop", code: guest.WIPIMediaStop},
	}
	for _, operation := range operations {
		args := []uint32{clip}
		if operation.name == "MC_mdaPlay" {
			args = append(args, 0)
		}
		if result := dispatchPublicAPI(t, runtime, operation.name, args...).Low; result != 0 {
			t.Fatalf("%s result = 0x%08x", operation.name, result)
		}
		pending := runtime.PendingCallbacks[len(runtime.PendingCallbacks)-1]
		if pending.Procedure != callback || pending.Args[0] != clip ||
			pending.Args[1] != uint32(operation.code) {
			t.Fatalf("%s callback = %+v, want event %d", operation.name, pending, operation.code)
		}
	}

	before := len(runtime.PendingCallbacks)
	if result := dispatchPublicAPI(t, runtime, "MC_mdaStop", clip).Low; result != ^uint32(0) {
		t.Fatalf("duplicate Stop result = 0x%08x", result)
	}
	if len(runtime.PendingCallbacks) != before {
		t.Fatal("invalid Stop emitted a callback")
	}
}

func TestWIPIRuntimeOfflineNetworkAndHTTPModels(t *testing.T) {
	runtime := newPublicRuntime(t)
	dispatchPublicAPI(t, runtime, "MC_netConnect", 0, 0)
	socket := int32(dispatchPublicAPI(t, runtime, "MC_netSocket", 2, 1).Low)
	if socket < 1 {
		t.Fatalf("socket descriptor = %d", socket)
	}
	if got := dispatchPublicAPI(
		t,
		runtime,
		"MC_netSocketConnect",
		uint32(socket),
		0x7f000001,
		8080,
		0,
		0,
	).Low; got != 0 {
		t.Fatalf("MC_netSocketConnect = 0x%08x", got)
	}
	if !runtime.sockets[socket].connected {
		t.Fatal("socket did not enter connected state")
	}

	url, err := runtime.Heap.Allocate(64, true)
	check(t, err)
	if _, err := runtime.writeCString(url, []byte("https://example.invalid/"), -1); err != nil {
		t.Fatal(err)
	}
	request := int32(dispatchPublicAPI(t, runtime, "MC_netHttpOpen", url).Low)
	if request < 1 {
		t.Fatalf("HTTP descriptor = %d", request)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_netHttpConnect", uint32(request), 0, 0).Low; got != 0 {
		t.Fatalf("MC_netHttpConnect = 0x%08x", got)
	}
	if code := dispatchPublicAPI(t, runtime, "MC_netHttpGetResponseCode", uint32(request)).Low; code != 204 {
		t.Fatalf("HTTP response code = %d", code)
	}
}

// A Raptor title hands its clip a completion callback and waits to be told the
// clip finished before it frees the handle and builds the next one, so a stop
// has to report completion the way the handset does. 제노니아1 played its intro
// jingle and then stayed silent for the rest of the session without this
// (issue #49).
func TestRaptorStopClipReportsCompletionAndFrees(t *testing.T) {
	runtime := newPublicRuntime(t)
	handle, err := runtime.RaptorCreateClip("Yamaha_MA3", 64, 0x02000001)
	if err != nil || handle == 0 {
		t.Fatalf("RaptorCreateClip = 0x%08x, err=%v", handle, err)
	}
	wave := wipiTestWave([]int16{1, 2})
	data, err := runtime.Heap.Allocate(uint32(len(wave)), true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(data, wave))
	if !runtime.RaptorPutClipData(handle, data, int32(len(wave))) {
		t.Fatal("RaptorPutClipData rejected the clip source")
	}
	if !runtime.RaptorPlayClip(handle, true) {
		t.Fatal("RaptorPlayClip refused to start the clip")
	}
	runtime.PendingCallbacks = nil

	runtime.RaptorStopClip(handle, false)
	clip := runtime.MediaClips[handle]
	if clip == nil || clip.State != 0 || clip.Repeat {
		t.Fatalf("stopped clip = %+v", clip)
	}
	if len(runtime.PendingCallbacks) != 1 ||
		runtime.PendingCallbacks[0].Procedure != 0x02000001 ||
		runtime.PendingCallbacks[0].Args !=
			[4]uint32{handle, RaptorClipStoppedCode, 0, 0} {
		t.Fatalf("completion callback = %+v", runtime.PendingCallbacks)
	}

	// A clip that already stopped stays stopped and reports once, so a title
	// that stops the same handle on every scene change is not flooded.
	runtime.PendingCallbacks = nil
	runtime.RaptorStopClip(handle, false)
	if len(runtime.PendingCallbacks) != 0 {
		t.Fatalf("second stop callback = %+v", runtime.PendingCallbacks)
	}

	runtime.RaptorStopClip(handle, true)
	if _, live := runtime.MediaClips[handle]; live {
		t.Fatal("freed clip is still registered")
	}
	if _, live := runtime.MediaServices[handle]; live {
		t.Fatal("freed clip still owns a media service")
	}
}

// A Raptor title owns one clip for the whole session and reuses it for every
// track: stop, clear, rewind, put the next track's bytes, play. Clearing has to
// empty the source, or each put appends to the last track, the decoder keeps
// replaying the first sound the title ever loaded, and once the pile passes the
// capacity declared at create time every later put fails and the title falls
// silent (issue #65, 블레이드마스터4).
func TestRaptorClearClipDataEmptiesTheSourceBuffer(t *testing.T) {
	runtime := newPublicRuntime(t)
	handle, err := runtime.RaptorCreateClip("Yamaha_MA3", 8, 0x02000001)
	if err != nil || handle == 0 {
		t.Fatalf("RaptorCreateClip = 0x%08x, err=%v", handle, err)
	}
	source, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	put := func(bytes []byte) bool {
		t.Helper()
		check(t, runtime.CPU.WriteMemory(source, bytes))
		return runtime.RaptorPutClipData(handle, source, int32(len(bytes)))
	}
	if !put([]byte{1, 2, 3, 4}) {
		t.Fatal("first RaptorPutClipData was rejected")
	}
	if !runtime.RaptorClearClipData(handle) {
		t.Fatal("RaptorClearClipData refused a live clip")
	}
	clip := runtime.MediaClips[handle]
	if clip == nil || len(clip.Data) != 0 || clip.position != 0 {
		t.Fatalf("cleared clip = %+v", clip)
	}
	if serviceID := runtime.MediaServices[handle]; serviceID != 0 {
		remaining, err := runtime.Services.Media.Source(runtime.ServiceOwner, serviceID)
		if err != nil || len(remaining) != 0 {
			t.Fatalf("cleared media service source = %v, err=%v", remaining, err)
		}
	}

	// The next track starts from nothing, so it both fits the 8-byte capacity
	// and is the only thing the decoder is given.
	if !put([]byte{5, 6, 7, 8, 9, 10, 11, 12}) {
		t.Fatal("RaptorPutClipData was rejected after the clear")
	}
	if got := runtime.MediaClips[handle].Data; string(got) !=
		string([]byte{5, 6, 7, 8, 9, 10, 11, 12}) {
		t.Fatalf("clip source after the clear = %v", got)
	}

	// Without the clear the same put would have overflowed the clip.
	if put([]byte{13}) {
		t.Fatal("RaptorPutClipData accepted bytes past the clip capacity")
	}
	// A rejected put must leave the adapter mirror unchanged. State saving
	// rebuilds the shared media clip from that mirror and fails if it grew
	// beyond the capacity while the service rejected the bytes.
	var saved bytes.Buffer
	if err := WriteState(runtime, runtime.CPU, guest.NewStateWriter(&saved)); err != nil {
		t.Fatalf("save after rejected clip data: %v", err)
	}
	if !runtime.RaptorClearClipData(handle) {
		t.Fatal("RaptorClearClipData refused the reused clip")
	}
	if runtime.RaptorClearClipData(handle + 0x1000) {
		t.Fatal("RaptorClearClipData accepted an unknown handle")
	}
}

// MC_grpGetPixelFromRGB converts an RGB triple into the screen's own pixel
// spelling, which is what makes it useful: a Clet that walks the raw
// framebuffer through MC_grpGetFrameBufferPixels stores the result directly.
// 블레이드마스터4 draws its title splash that way, keeping only the low half of
// the returned word (lsls #16 / lsrs #16) because its screen is 16bpp. Handing
// it 24-bit RGB left it storing the green and blue bytes as an RGB565 pixel,
// so the splash kept its shapes but lost every colour.
func TestWIPIRuntimeGetPixelFromRGBReturnsDevicePixel(t *testing.T) {
	runtime := newPublicRuntime(t)
	runtime.framebufferBits = 16
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	framebuffer := runtime.Framebuffers[screen]

	pixel := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpGetPixelFromRGB",
		0xb7,
		0x31,
		0x09,
	).Low
	if want := uint32(0xb181); pixel != want {
		t.Fatalf("device pixel = 0x%08x, want 0x%04x", pixel, want)
	}

	// Store the low half the way the Clet does, then present the buffer.
	var raw [2]byte
	binary.LittleEndian.PutUint16(raw[:], uint16(pixel))
	offset := framebuffer.Pixels + uint32(4*framebuffer.Width+6)*2
	check(t, runtime.CPU.WriteMemory(offset, raw[:]))
	dispatchPublicAPI(t, runtime, "MC_grpFlushLcd", 0, screen, 0, 0, 16, 12)
	if got := runtime.Frame.RGBAAt(6, 4); got != (color.RGBA{
		R: 0xb5,
		G: 0x30,
		B: 0x08,
		A: 0xff,
	}) {
		t.Fatalf("presented pixel = %#v, want the requested colour", got)
	}

	// MC_grpGetRGBFromPixel is the same conversion in reverse, so it has to
	// read the device spelling back rather than a 24-bit word.
	components, err := runtime.Heap.Allocate(12, true)
	check(t, err)
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpGetRGBFromPixel",
		pixel,
		components,
		components+4,
		components+8,
	)
	var encoded [12]byte
	check(t, runtime.CPU.ReadMemory(components, encoded[:]))
	red := binary.LittleEndian.Uint32(encoded[0:4])
	green := binary.LittleEndian.Uint32(encoded[4:8])
	blue := binary.LittleEndian.Uint32(encoded[8:12])
	if red != 0xb5 || green != 0x30 || blue != 0x08 {
		t.Fatalf("decoded RGB = (%d, %d, %d)", red, green, blue)
	}
}

// TestWIPIRuntimeCompactGraphicsContextPlacesScalarsWithoutClipFlag pins LGT
// Raptor's MC_GrpContext spelling. A Raptor Clet reads the struct itself:
// 블레이드마스터4 fills its text strip with the colour it loads back from
// offset 0x10 and keys that colour out when it blits the strip, so writing the
// colour where the SDK struct keeps it (0x14, past a clip_enabled word LGT does
// not have) filled the strip with the clip flag instead and put every string on
// a black plate.
func TestWIPIRuntimeCompactGraphicsContextPlacesScalarsWithoutClipFlag(t *testing.T) {
	runtime := newPublicRuntime(t)
	runtime.CompactGraphicsContext = true
	contextAddress, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", contextAddress)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 1, 0x0000f81f)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", contextAddress, 2, 0x00001234)

	foreground, err := runtime.ReadU32(contextAddress + 0x10)
	check(t, err)
	if foreground != 0x0000f81f {
		t.Fatalf("compact foreground word = 0x%08x, want 0x0000f81f", foreground)
	}
	background, err := runtime.ReadU32(contextAddress + 0x14)
	check(t, err)
	if background != 0x00001234 {
		t.Fatalf("compact background word = 0x%08x, want 0x00001234", background)
	}
	alpha, err := runtime.ReadU32(contextAddress + 0x18)
	check(t, err)
	if alpha != 255 {
		t.Fatalf("compact alpha word = %d, want 255", alpha)
	}

	context, err := runtime.context(contextAddress)
	check(t, err)
	if context.foreground != 0x0000f81f || context.background != 0x00001234 ||
		context.alpha != 255 {
		t.Fatalf("compact context = %+v", context)
	}

	// MC_grpGetContext must read the same members back.
	output, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpGetContext", contextAddress, 1, output)
	readBack, err := runtime.ReadU32(output)
	check(t, err)
	if readBack != 0x0000f81f {
		t.Fatalf("compact MC_grpGetContext foreground = 0x%08x", readBack)
	}

	// An untouched context clips nothing: without a clip_enabled word an empty
	// rectangle must not blank the screen.
	blank, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	empty, err := runtime.context(blank)
	check(t, err)
	if empty.clipEnabled {
		t.Fatal("zeroed compact context reports an enabled clip rectangle")
	}
}

// Presenting a non-screen framebuffer is only refused once a screen surface
// exists, so a title can flush an offscreen buffer of its own size first. A
// buffer larger than the host frame must still deliver the overlap rather than
// failing the flush.
func TestPresentOversizedFramebufferCopiesTheOverlap(t *testing.T) {
	runtime := newPublicRuntime(t)
	handle, err := runtime.newFramebuffer(
		runtime.Frame.Bounds().Dx()*2,
		runtime.Frame.Bounds().Dy()*2,
		true,
	)
	check(t, err)
	framebuffer := runtime.Framebuffers[handle]
	pixels := make([]byte,
		int(framebuffer.Width)*int(framebuffer.Height)*
			int(framebuffer.bytesPerPixel()))
	for index := range pixels {
		pixels[index] = 0xff
	}
	check(t, runtime.CPU.WriteMemory(framebuffer.Pixels, pixels))
	if err := runtime.present(handle); err != nil {
		t.Fatalf("flushing an oversized offscreen buffer failed: %v", err)
	}
	if runtime.Frame.Pix[0] == 0 && runtime.Frame.Pix[1] == 0 &&
		runtime.Frame.Pix[2] == 0 {
		t.Fatal("the host frame kept no pixels from the oversized flush")
	}
}

// Issue #76, 무한신맞고2009: its sprite sheets reserve magenta as the
// transparent palette entry. MC_grpDrawImage composites an image's
// transparency, but the framebuffer copy it is built on does not, so every
// sprite blitted as a solid rectangle and the whole dialog came out magenta.
func TestWIPIRuntimeDrawImageKeepsTransparentPixelsOut(t *testing.T) {
	runtime := newPublicRuntime(t)
	source := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	source.SetNRGBA(0, 0, color.NRGBA{R: 0x20, G: 0x40, B: 0x60, A: 0xff})
	source.SetNRGBA(1, 0, color.NRGBA{R: 0xff, B: 0xff})
	var payload bytes.Buffer
	check(t, png.Encode(&payload, source))
	buffer, err := runtime.Heap.Allocate(uint32(payload.Len()), false)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(buffer, payload.Bytes()))
	output, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	if result := dispatchPublicAPI(
		t,
		runtime,
		"MC_grpCreateImage",
		output,
		buffer,
		0,
		uint32(payload.Len()),
	); result.Low != uint32(guest.WIPIImageDone) {
		t.Fatalf("MC_grpCreateImage = %d", int32(result.Low))
	}
	handle, err := runtime.ReadU32(output)
	if err != nil || handle == 0 {
		t.Fatalf("image handle = 0x%08x, %v", handle, err)
	}
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	background := color.RGBA{G: 0xff, A: 0xff}
	for x := 0; x < 2; x++ {
		runtime.Frame.SetRGBA(x, 0, background)
	}
	check(t, runtime.writeFramebufferPixel(
		runtime.Framebuffers[screen],
		1,
		0,
		runtime.devicePixelFromRGB(0, 0xff, 0),
	))
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpDrawImage",
		screen,
		0,
		0,
		2,
		1,
		handle,
		0,
		0,
		0,
	)
	dispatchPublicAPI(t, runtime, "MC_grpFlushLcd", 0, screen, 0, 0, 16, 12)
	if got := runtime.Frame.RGBAAt(0, 0); got != (color.RGBA{
		R: 0x20,
		G: 0x40,
		B: 0x60,
		A: 0xff,
	}) {
		t.Fatalf("opaque image pixel = %#v", got)
	}
	if got := runtime.Frame.RGBAAt(1, 0); got != background {
		t.Fatalf(
			"transparent image pixel = %#v, want the background %#v",
			got,
			background,
		)
	}
	dispatchPublicAPI(t, runtime, "MC_grpDestroyImage", handle)
	if _, cached := runtime.imageAlpha[handle]; cached {
		t.Fatal("destroyed image kept its cached transparency")
	}
}

// Issue #77, 무한신맞고2009: a handset carries M_Char text in its own EUC-KR
// encoding, so a Korean syllable is two bytes. Mapping each byte to a
// character drew every Korean menu and dialogue line as mojibake and
// missing-glyph boxes.
func TestWIPIRuntimeDrawStringDecodesEUCKR(t *testing.T) {
	runtime := newPublicRuntime(t)
	// "가나" in EUC-KR, followed by ASCII to prove the mixed-width path.
	encoded := []byte{0xb0, 0xa1, 0xb3, 0xaa, 'A', 0}
	buffer, err := runtime.Heap.Allocate(uint32(len(encoded)), false)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(buffer, encoded))
	characters := decodeWIPICharRun(runtime, encoded)
	runes := make([]rune, 0, len(characters))
	for _, character := range characters {
		runes = append(runes, rune(character))
	}
	if got := string(runes); got != "가나A" {
		t.Fatalf("decoded M_Char run = %q, want %q", got, "가나A")
	}
	// A run that is not valid EUC-KR keeps its bytes rather than losing text.
	if got := decodeWIPICharRun(runtime, []byte{0xff, 'B', 0}); len(got) == 0 {
		t.Fatal("invalid EUC-KR run decoded to nothing")
	}
}

// Issue #78, 무한신맞고2009: the title decodes an image per sprite as it plays
// and every MC_grpCreateImage used to allocate a shared graphics surface
// alongside the guest framebuffer it decoded into. About eighty seconds in it
// crossed the 1024-surface service limit and faulted with "MC_grpCreateImage:
// surface count reached 1024". Nothing ever read those mirrors: WIPI-C drawing
// runs on the guest pixel memory, and only a present or an encode needs one.
func TestWIPIRuntimeImagesDoNotConsumeServiceSurfaces(t *testing.T) {
	runtime := newPublicRuntime(t)
	screen := dispatchPublicAPI(t, runtime, "MC_grpGetScreenFrameBuffer", 0).Low
	if _, mirrored := runtime.surfaceServices[screen]; !mirrored {
		t.Fatal("the screen needs its surface up front for SetScreen")
	}
	source := image.NewRGBA(image.Rect(0, 0, 2, 2))
	source.SetRGBA(0, 0, color.RGBA{R: 0xff, A: 0xff})
	var payload bytes.Buffer
	check(t, png.Encode(&payload, source))
	before := len(runtime.surfaceServices)
	handles := make([]uint32, 0, 8)
	for index := 0; index < 8; index++ {
		buffer, err := runtime.Heap.Allocate(uint32(payload.Len()), false)
		check(t, err)
		check(t, runtime.CPU.WriteMemory(buffer, payload.Bytes()))
		output, err := runtime.Heap.Allocate(4, true)
		check(t, err)
		if result := dispatchPublicAPI(
			t,
			runtime,
			"MC_grpCreateImage",
			output,
			buffer,
			0,
			uint32(payload.Len()),
		); result.Low != uint32(guest.WIPIImageDone) {
			t.Fatalf("MC_grpCreateImage = %d", int32(result.Low))
		}
		handle, err := runtime.ReadU32(output)
		if err != nil || handle == 0 {
			t.Fatalf("image handle = 0x%08x, %v", handle, err)
		}
		handles = append(handles, handle)
	}
	if got := len(runtime.surfaceServices); got != before {
		t.Fatalf("surfaces after eight images = %d, want %d", got, before)
	}
	// An encode is one of the few places a framebuffer leaves the guest, so
	// the mirror has to appear then.
	descriptor, ok, err := runtime.readImage(handles[0])
	if err != nil || !ok {
		t.Fatalf("image descriptor: %v", err)
	}
	dispatchPublicAPI(
		t,
		runtime,
		"MC_grpEncodeImage",
		descriptor.framebuffer,
		0,
		0,
		2,
		2,
		0,
	)
	if _, mirrored := runtime.surfaceServices[descriptor.framebuffer]; !mirrored {
		t.Fatal("encoding a framebuffer did not materialize its surface")
	}
}

// smfTestScore builds the smallest standard MIDI file the media service will
// decode: one track that holds a single note long enough to sound.
func smfTestScore() []byte {
	track := []byte{
		0x00, 0x90, 0x40, 0x64, // note on, middle E, velocity 100
		0x83, 0x00, 0x80, 0x40, 0x00, // note off half a second later
		0x00, 0xff, 0x2f, 0x00, // end of track
	}
	score := []byte{
		'M', 'T', 'h', 'd', 0x00, 0x00, 0x00, 0x06,
		0x00, 0x00, // format 0
		0x00, 0x01, // one track
		0x01, 0xe0, // 480 ticks per quarter note
		'M', 'T', 'r', 'k',
	}
	score = binary.BigEndian.AppendUint32(score, uint32(len(track)))
	return append(score, track...)
}

// mediaOutputIsAudible advances the media timeline and reports whether the mix
// carried anything but silence.
func mediaOutputIsAudible(t *testing.T, runtime *Runtime) bool {
	t.Helper()
	for range 8 {
		check(t, runtime.Services.AdvanceFrame(runtime.ServiceOwner))
	}
	for _, sample := range runtime.Services.Media.Drain().PCM16 {
		if sample > 64 || sample < -64 {
			return true
		}
	}
	return false
}

// MC_mdaSetMuteState names one of the handset's own sound sources - the key
// tone and the rest of the system beeps - not the application's clips. LGT
// titles mute a source for the length of their run and restore it on the way
// out: 제노니아1 saves MC_mdaGetMuteState(6) before muting source 6, and
// 테일즈위버 막시민편 mutes source 0 once during init and never unmutes it.
// Folding those into the mixer's master mute silenced the title's own music
// for the whole session (aram-core #119).
func TestMediaMuteStateDoesNotSilenceTheTitlesOwnClips(t *testing.T) {
	runtime := newPublicRuntime(t)
	score := smfTestScore()
	mediaType, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(mediaType, []byte("audio/midi"), -1); err != nil {
		t.Fatal(err)
	}
	source, err := runtime.Heap.Allocate(uint32(len(score))+16, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(source, score))

	clip := dispatchPublicAPI(
		t,
		runtime,
		"MC_mdaClipCreate",
		mediaType,
		uint32(len(score)),
		0,
	).Low
	if clip == 0 {
		t.Fatal("media clip is null")
	}
	if got := dispatchPublicAPI(
		t,
		runtime,
		"MC_mdaClipPutData",
		clip,
		source,
		uint32(len(score)),
	).Low; got != uint32(len(score)) {
		t.Fatalf("MC_mdaClipPutData = %d, want %d", got, len(score))
	}

	dispatchPublicAPI(t, runtime, "MC_mdaSetMuteState", 0, 1)
	dispatchPublicAPI(t, runtime, "MC_mdaSetMuteState", 6, 1)
	dispatchPublicAPI(t, runtime, "MC_mdaPlay", clip, 1)
	if !mediaOutputIsAudible(t, runtime) {
		t.Fatal("a muted handset sound source silenced the title's own clip")
	}

	// The save-and-restore pattern depends on the flags reading back.
	for _, muted := range []uint32{0, 6} {
		if got := dispatchPublicAPI(t, runtime, "MC_mdaGetMuteState", muted).Low; got != 1 {
			t.Fatalf("MC_mdaGetMuteState(%d) = %d, want 1", muted, got)
		}
	}
	if got := dispatchPublicAPI(t, runtime, "MC_mdaGetMuteState", 3).Low; got != 0 {
		t.Fatalf("MC_mdaGetMuteState(3) = %d, want 0", got)
	}
	dispatchPublicAPI(t, runtime, "MC_mdaSetMuteState", 6, 0)
	if got := dispatchPublicAPI(t, runtime, "MC_mdaGetMuteState", 6).Low; got != 0 {
		t.Fatalf("MC_mdaGetMuteState(6) after restore = %d, want 0", got)
	}
}

// MC_mdaSetVolume is the master volume an option screen drives, so it still
// has to be able to silence playback outright.
func TestMediaSetVolumeStillGatesPlayback(t *testing.T) {
	runtime := newPublicRuntime(t)
	score := smfTestScore()
	mediaType, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(mediaType, []byte("audio/midi"), -1); err != nil {
		t.Fatal(err)
	}
	source, err := runtime.Heap.Allocate(uint32(len(score))+16, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(source, score))
	clip := dispatchPublicAPI(
		t,
		runtime,
		"MC_mdaClipCreate",
		mediaType,
		uint32(len(score)),
		0,
	).Low
	if clip == 0 {
		t.Fatal("media clip is null")
	}
	dispatchPublicAPI(t, runtime, "MC_mdaClipPutData", clip, source, uint32(len(score)))
	dispatchPublicAPI(t, runtime, "MC_mdaSetVolume", 0)
	dispatchPublicAPI(t, runtime, "MC_mdaPlay", clip, 1)
	if mediaOutputIsAudible(t, runtime) {
		t.Fatal("MC_mdaSetVolume(0) left the clip sounding")
	}
	if got := dispatchPublicAPI(t, runtime, "MC_mdaGetVolume").Low; got != 0 {
		t.Fatalf("MC_mdaGetVolume = %d, want 0", got)
	}
	dispatchPublicAPI(t, runtime, "MC_mdaSetVolume", 100)
	if !mediaOutputIsAudible(t, runtime) {
		t.Fatal("restoring the master volume left the clip silent")
	}
}

// TestWIPIRuntimeDisplayInfoReturnValueFollowsTheVendor pins both spellings of
// MC_grpGetDisplayInfo's result. The Samsung WIPI-C runtime answers
// M_E_SUCCESS after filling the structure, while LGT answers the display
// count. 나는마왕이다2 tests the result for truth and, on zero, skips its whole
// graphics setup - it never fetches the screen framebuffer, so it flushed an
// empty LCD forever and sat on a black screen (issue #126).
func TestWIPIRuntimeDisplayInfoReturnValueFollowsTheVendor(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		count bool
		want  uint32
	}{
		{name: "samsung", count: false, want: 0},
		{name: "lgt", count: true, want: 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			runtime := newPublicRuntime(t)
			runtime.DisplayInfoReturnsCount = testCase.count
			displayInfo, err := runtime.Heap.Allocate(36, true)
			check(t, err)
			result := dispatchPublicAPI(t, runtime, "MC_grpGetDisplayInfo", 0, displayInfo)
			if result.Low != testCase.want {
				t.Fatalf("MC_grpGetDisplayInfo = %d, want %d", result.Low, testCase.want)
			}
			var encoded [36]byte
			check(t, runtime.CPU.ReadMemory(displayInfo, encoded[:]))
			if binary.LittleEndian.Uint32(encoded[8:]) == 0 {
				t.Fatal("MC_grpGetDisplayInfo left the width unset")
			}
		})
	}
	// A null structure pointer is still rejected, whatever the vendor.
	runtime := newPublicRuntime(t)
	runtime.DisplayInfoReturnsCount = true
	if result := dispatchPublicAPI(t, runtime, "MC_grpGetDisplayInfo", 0, 0); result.Low != ^uint32(7) {
		t.Fatalf("MC_grpGetDisplayInfo(0, NULL) = 0x%08x", result.Low)
	}
}

// TestWIPIRuntimeIsExistUsesTheResultConvention pins MC_fsIsExist to the
// authorized reference: it answers M_SUCCESS for an entry that is there and
// M_E_NOENT for one that is not, the same convention every other MC_fs entry
// point uses. The runtime used to answer a 1/0 boolean, which reads as exactly
// the opposite - 하이브리드2 probes for its "main.dat" download, takes the zero a
// missing file returned as success, and then copies out of a stream buffer it
// never filled, faulting the machine on a null source (issue #124).
func TestWIPIRuntimeIsExistUsesTheResultConvention(t *testing.T) {
	runtime := newPublicRuntime(t)
	pathAddress, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(pathAddress, []byte("save/present.dat"), -1); err != nil {
		t.Fatal(err)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_fsIsExist", pathAddress, 0).Low; got != fsNoEntry {
		t.Fatalf("MC_fsIsExist before creation = 0x%08x, want 0x%08x", got, uint32(fsNoEntry))
	}
	fd := int32(dispatchPublicAPI(t, runtime, "MC_fsOpen", pathAddress, 8, 0).Low)
	if fd < 3 {
		t.Fatalf("MC_fsOpen descriptor = %d", fd)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_fsClose", uint32(fd)).Low; got != 0 {
		t.Fatalf("MC_fsClose = %d", got)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_fsIsExist", pathAddress, 0).Low; got != 0 {
		t.Fatalf("MC_fsIsExist after creation = 0x%08x, want 0", got)
	}
	// A missing file's open reports the same code, so a guest that compares
	// the two results against one constant stays consistent.
	missingAddress, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(missingAddress, []byte("save/absent.dat"), -1); err != nil {
		t.Fatal(err)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_fsOpen", missingAddress, 1, 0).Low; got != fsNoEntry {
		t.Fatalf("MC_fsOpen of a missing file = 0x%08x, want 0x%08x", got, uint32(fsNoEntry))
	}
}

// TestWIPIRuntimeSavesWithMediaClips pins that the save reconciler owns the
// shared clip it rebuilds. It clears and re-drives every mirrored clip, so
// routing it through the guest-facing Clear/Stop preconditions made saving
// impossible for a stopped clip and for a title with audio playing.
func TestWIPIRuntimeSavesWithMediaClips(t *testing.T) {
	newClip := func(t *testing.T, runtime *Runtime) uint32 {
		t.Helper()
		mediaType, err := runtime.Heap.Allocate(32, true)
		check(t, err)
		if _, err := runtime.writeCString(mediaType, []byte("audio/wav"), -1); err != nil {
			t.Fatal(err)
		}
		handle := dispatchPublicAPI(t, runtime, "MC_mdaClipCreate", mediaType, 4096, 0).Low
		if handle == 0 {
			t.Fatal("media clip is null")
		}
		wave := wipiTestWave([]int16{1, 2, 3, 4})
		data, err := runtime.Heap.Allocate(uint32(len(wave)), true)
		check(t, err)
		check(t, runtime.CPU.WriteMemory(data, wave))
		if got := dispatchPublicAPI(t, runtime, "MC_mdaClipPutData", handle, data, uint32(len(wave))).Low; got != uint32(len(wave)) {
			t.Fatalf("MC_mdaClipPutData = %d", got)
		}
		return handle
	}

	t.Run("stopped", func(t *testing.T) {
		runtime := newPublicRuntime(t)
		newClip(t, runtime)
		if _, err := runtime.prepareServicesForSave(); err != nil {
			t.Fatalf("save with a stopped media clip: %v", err)
		}
	})
	t.Run("playing", func(t *testing.T) {
		runtime := newPublicRuntime(t)
		handle := newClip(t, runtime)
		dispatchPublicAPI(t, runtime, "MC_mdaPlay", handle, 0)
		if runtime.MediaClips[handle].State != 1 {
			t.Fatalf("clip state = %d, want playing", runtime.MediaClips[handle].State)
		}
		if _, err := runtime.prepareServicesForSave(); err != nil {
			t.Fatalf("save with a playing media clip: %v", err)
		}
	})
}

// TestWIPIRuntimeRecordIsASuccessfulNoOp pins MC_mdaRecord against the C API.
// ARAM has no capture provider, and the spec makes recording through a clip
// whose type does not support it a no-op, not a failure: the only documented
// errors are M_E_INUSE and M_E_ERROR for a clip already recording. Returning
// an error left the clip unusable for the very next call, because the
// media-suite conformance example frees it immediately afterwards.
func TestWIPIRuntimeRecordIsASuccessfulNoOp(t *testing.T) {
	runtime := newPublicRuntime(t)
	mediaType, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(mediaType, []byte("audio/wav"), -1); err != nil {
		t.Fatal(err)
	}
	handle := dispatchPublicAPI(t, runtime, "MC_mdaClipCreate", mediaType, 96, 0).Low
	if handle == 0 {
		t.Fatal("media clip is null")
	}
	if got := dispatchPublicAPI(t, runtime, "MC_mdaRecord", handle).Low; got != 0 {
		t.Fatalf("MC_mdaRecord = %d, want 0", int32(got))
	}
	if state := runtime.MediaClips[handle].State; state != 0 {
		t.Fatalf("MC_mdaRecord moved the clip to state %d, want stopped", state)
	}
	if got := dispatchPublicAPI(t, runtime, "MC_mdaClipFree", handle).Low; got != 0 {
		t.Fatalf("MC_mdaClipFree after record = %d, want 0", int32(got))
	}
}

// TestWIPIRuntimeDrawStringAnchorsAtTheCellTop pins the WIPI-C string origin.
// 메탈슬러그 서바이벌 aligns every 환경설정 label with the gauge artwork beside it by
// handing both the same y, so anchoring the run at the baseline lifted the
// text a font ascent clear of its own frame (issue #241). A top-left origin
// makes the run translate with y instead of being clipped away above it.
func TestWIPIRuntimeDrawStringAnchorsAtTheCellTop(t *testing.T) {
	runtime := newPublicRuntime(t)
	context, err := runtime.Heap.Allocate(60, true)
	check(t, err)
	dispatchPublicAPI(t, runtime, "MC_grpInitContext", context)
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 1, 0x00ffffff)
	font := dispatchPublicAPI(t, runtime, "MC_grpGetFont", 0, 12, 0).Low
	dispatchPublicAPI(t, runtime, "MC_grpSetContext", context, 7, font)
	text, err := runtime.Heap.Allocate(2, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(text, []byte{'A', 0}))

	const side = 32
	paintedRows := func(top uint32) []int {
		framebuffer := dispatchPublicAPI(
			t,
			runtime,
			"MC_grpCreateOffScreenFrameBuffer",
			side,
			side,
		).Low
		dispatchPublicAPI(
			t,
			runtime,
			"MC_grpDrawString",
			framebuffer,
			0,
			top,
			text,
			^uint32(0),
			context,
		)
		pixels := runtime.Framebuffers[framebuffer].Pixels
		rows := make([]int, 0, side)
		for y := 0; y < side; y++ {
			for x := 0; x < side; x++ {
				pixel, readErr := runtime.ReadU32(pixels + uint32(y*side+x)*4)
				check(t, readErr)
				if pixel == 0x00ffffff {
					rows = append(rows, y)
					break
				}
			}
		}
		return rows
	}

	atTop := paintedRows(0)
	if len(atTop) == 0 {
		t.Fatal("drawing at y=0 painted nothing; the run was anchored above it")
	}
	ascent := dispatchPublicAPI(t, runtime, "MC_grpGetFontAscent", font).Low
	if uint32(atTop[0]) >= ascent {
		t.Fatalf("topmost painted row = %d, want it inside the first cell", atTop[0])
	}
	const offset = 5
	shifted := paintedRows(offset)
	if len(shifted) != len(atTop) {
		t.Fatalf(
			"painted rows at y=%d = %v, want the y=0 rows %v shifted",
			offset,
			shifted,
			atTop,
		)
	}
	for index, row := range shifted {
		if row != atTop[index]+offset {
			t.Fatalf(
				"painted rows at y=%d = %v, want %v shifted by %d",
				offset,
				shifted,
				atTop,
				offset,
			)
		}
	}
}
