package brewrt

import (
	"archive/zip"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"bytes"
	"golang.org/x/image/bmp"

	"github.com/mirusu400/aram-core/cpu"
	loaderbrew "github.com/mirusu400/aram-core/loader/brew"
)

func newSyntheticRuntime(t *testing.T) *Runtime {
	return newSyntheticRuntimeWithFiles(t, nil)
}

func newSyntheticRuntimeWithFiles(t *testing.T, files map[string][]byte) *Runtime {
	t.Helper()
	module := make([]byte, 20)
	for offset, instruction := range []uint32{0xe59f0008, 0xe5820000, 0xe3a00000, 0xe12fff1e, heapBase} {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	runtime, err := New(Package{Module: module, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	return runtime
}

func TestFileMgrRemovePackagedFileInGuestFilesystem(t *testing.T) {
	packaged := map[string][]byte{"23030/ds2.opt": []byte("default")}
	runtime := newSyntheticRuntimeWithFiles(t, packaged)
	path := heapBase + 0x100
	if err := runtime.cpu.WriteMemory(path, []byte("fs:/~/ds2.opt\x00")); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, path); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	remove := func(want uint32) {
		t.Helper()
		handled, _, _, err := runtime.handleAppletMethodTrap(fileMgrTrapBase + 4*2 + 2)
		if err != nil || !handled {
			t.Fatalf("Remove handled=%v err=%v", handled, err)
		}
		if status, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || status != want {
			t.Fatalf("Remove status=%d err=%v, want %d", status, err, want)
		}
	}
	runtime.fileHandles[heapBase+0x200] = &brewFile{path: "23030/ds2.opt"}
	remove(1) // An open handle keeps its backing file available.
	delete(runtime.fileHandles, heapBase+0x200)
	remove(0)
	if _, _, ok := runtime.lookupGuestFile("ds2.opt"); ok {
		t.Fatal("removed package file remains visible to the guest")
	}
	if got := string(packaged["23030/ds2.opt"]); got != "default" {
		t.Fatalf("source package contents changed to %q", got)
	}
	remove(1) // Missing file remains a failure.
	runtime.files["ds2.opt"] = []byte("save")
	remove(0)
	if _, ok := runtime.files["ds2.opt"]; ok {
		t.Fatal("guest-created file remains after Remove")
	}
}

func TestNewCopiesPackageFileBytes(t *testing.T) {
	packaged := map[string][]byte{"data.bin": []byte("original")}
	runtime := newSyntheticRuntimeWithFiles(t, packaged)
	runtime.files["data.bin"][0] = 'X'
	runtime.files["added.bin"] = []byte("new")
	if got := string(packaged["data.bin"]); got != "original" {
		t.Fatalf("source package bytes changed to %q", got)
	}
	if _, ok := packaged["added.bin"]; ok {
		t.Fatal("runtime file escaped into source package")
	}
}

func TestRuntimeBootstrapsSyntheticARMModule(t *testing.T) {
	// ldr r0,[pc,#8]; str r0,[r2]; mov r0,#0; bx lr; .word heapBase
	module := make([]byte, 20)
	for offset, instruction := range []uint32{0xe59f0008, 0xe5820000, 0xe3a00000, 0xe12fff1e, heapBase} {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := runtime.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap synthetic ARM module: %v", err)
	}
	if got := runtime.ModuleObject(); got != heapBase {
		t.Fatalf("module object = 0x%08x, want 0x%08x", got, heapBase)
	}
}

func TestRuntimeMapsModuleAtBREWLinkTimeDataAddresses(t *testing.T) {
	// The code is position independent, but its writable image uses absolute
	// low addresses. Load a module object through such a data reference.
	const dataOffset = 0x10010
	module := make([]byte, dataOffset+4)
	for offset, instruction := range []uint32{
		0xe59f3010, // ldr r3, [pc, #16]
		0xe5930000, // ldr r0, [r3]
		0xe5820000, // str r0, [r2]
		0xe3a00000, // mov r0, #0
		0xe12fff1e, // bx lr
		0xe1a00000, // nop
		moduleBase + dataOffset,
	} {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	binary.LittleEndian.PutUint32(module[dataOffset:], heapBase)
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := runtime.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap module with absolute data reference: %v", err)
	}
	if got := runtime.ModuleObject(); got != heapBase {
		t.Fatalf("module object = 0x%08x, want 0x%08x", got, heapBase)
	}
}

func TestRuntimeMapsLowMemoryWithoutExecute(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	var low [16]byte
	if err := runtime.cpu.ReadMemory(0, low[:]); err != nil {
		t.Fatalf("read low BREW memory: %v", err)
	}
	if low != [16]byte{} {
		t.Fatalf("low BREW memory = %x, want zeroes", low)
	}
	if err := runtime.cpu.WriteMemory(12, []byte{0}); err != nil {
		t.Fatalf("store through a null-derived pointer: %v", err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterSP: stackEntrySP, cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runtime.runAppletCode(context.Background(), 0, cpu.ModeARM, "null branch"); !errors.Is(err, cpu.ErrPermissionDenied) {
		t.Fatalf("branch through a null pointer err=%v, want %v", err, cpu.ErrPermissionDenied)
	}
}

func TestRuntimeBootstrapDispatchesShellServicesBeforeModuleReturn(t *testing.T) {
	// The module entry requests IFileMgr through IShell::CreateInstance, then
	// allocates and returns its module object. Older loader loops rejected the
	// CreateInstance trap even though the ordinary applet loop implements it.
	instructions := []uint32{
		0xe92d4070, 0xe1a04000, 0xe1a06002, 0xe24dd004,
		0xe5943000, 0xe5933008, 0xe59f101c, 0xe1a0200d,
		0xe12fff33, 0xe3a00008, 0xe59f3010, 0xe12fff33,
		0xe5860000, 0xe28dd004, 0xe8bd8070,
		FileMgrClassID, allocTrap | 1,
	}
	module := make([]byte, len(instructions)*4)
	for offset, instruction := range instructions {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := runtime.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap module using shell service: %v", err)
	}
	if got := runtime.ModuleObject(); got != heapBase {
		t.Fatalf("module object = 0x%08x, want 0x%08x", got, heapBase)
	}
}

func TestRuntimeBootstrapAllowsBoundedLoaderWorkBeyondAppletSlice(t *testing.T) {
	// Companion-loading veneers can spend more than one ordinary applet slice
	// decoding their payload before the module object is available. This loop
	// executes just over 18 million instructions and then returns a valid object.
	instructions := []uint32{
		0xe59f3010, // ldr r3, =9000000
		0xe2533001, // loop: subs r3, r3, #1
		0x1afffffd, // bne loop
		0xe59f0008, // ldr r0, =heapBase
		0xe5820000, // str r0, [r2]
		0xe12fff1e, // bx lr
		9_000_000,
		heapBase,
	}
	module := make([]byte, len(instructions)*4)
	for offset, instruction := range instructions {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := runtime.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap decoding module: %v", err)
	}
	if got := runtime.ModuleObject(); got != heapBase {
		t.Fatalf("module object = 0x%08x, want 0x%08x", got, heapBase)
	}
}

func TestStdlibHelperTableDoesNotAliasRuntimeObjects(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	var word [4]byte
	if err := runtime.cpu.ReadMemory(moduleBase-4, word[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(word[:]); got != helperTableBase {
		t.Fatalf("stdlib table pointer = 0x%08x, want 0x%08x", got, helperTableBase)
	}
	if err := runtime.cpu.ReadMemory(helperTableBase+64*4, word[:]); err != nil {
		t.Fatal(err)
	}
	if got, want := binary.LittleEndian.Uint32(word[:]), helperMethodTrapBase+64*2|1; got != want {
		t.Fatalf("stdlib slot 64 = 0x%08x, want 0x%08x", got, want)
	}
	if err := runtime.cpu.ReadMemory(shellObject, word[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(word[:]); got != shellVTable {
		t.Fatalf("shell object vtable = 0x%08x, want 0x%08x", got, shellVTable)
	}
}

func TestWStrCompressEncodesKoreanTextAsEUCKR(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	source := heapBase + 0x100
	destination := heapBase + 0x120
	wide := make([]byte, 6)
	binary.LittleEndian.PutUint16(wide[0:2], 0xac00)
	binary.LittleEndian.PutUint16(wide[2:4], 'A')
	if err := runtime.cpu.WriteMemory(source, wide); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: source,
		cpu.RegisterR1: 2,
		cpu.RegisterR2: destination,
		cpu.RegisterR3: 8,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(helperMethodTrapBase + helperWStrCompressSlot*2 + 2)
	if err != nil || !handled {
		t.Fatalf("WSTRCOMPRESS handled=%v err=%v", handled, err)
	}
	var compressed [4]byte
	if err := runtime.cpu.ReadMemory(destination, compressed[:]); err != nil {
		t.Fatal(err)
	}
	if want := [4]byte{0xb0, 0xa1, 'A', 0}; compressed != want {
		t.Fatalf("WSTRCOMPRESS result = % x, want % x", compressed, want)
	}
}

func TestReallocPreservesGuestAllocationContents(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	oldAddress, err := runtime.allocateGuest(8)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteMemory(oldAddress, []byte("aramBREW")); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: oldAddress,
		cpu.RegisterR1: 16,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(helperMethodTrapBase + helperReallocSlot*2 + 2)
	if err != nil || !handled {
		t.Fatalf("realloc handled=%v err=%v", handled, err)
	}
	newAddress, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil || newAddress == 0 || newAddress == oldAddress {
		t.Fatalf("realloc address = 0x%08x err=%v", newAddress, err)
	}
	var contents [8]byte
	if err := runtime.cpu.ReadMemory(newAddress, contents[:]); err != nil {
		t.Fatal(err)
	}
	if string(contents[:]) != "aramBREW" {
		t.Fatalf("realloc contents = %q", contents)
	}
	if _, allocated := runtime.heapAllocated[oldAddress]; allocated {
		t.Fatal("old realloc block remains allocated")
	}
}

func TestGuestAllocationClearsReusedMemory(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	address, err := runtime.allocateGuest(16)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteMemory(address, []byte("stale guest data")); err != nil {
		t.Fatal(err)
	}
	runtime.releaseGuest(address)

	reused, err := runtime.allocateGuest(16)
	if err != nil {
		t.Fatal(err)
	}
	if reused != address {
		t.Fatalf("reused address = 0x%08x, want 0x%08x", reused, address)
	}
	contents := make([]byte, 16)
	if err := runtime.cpu.ReadMemory(reused, contents); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(contents, make([]byte, len(contents))) {
		t.Fatalf("reused allocation was not zero-filled: %x", contents)
	}
}

func TestRunAppletCodeAllowsLongGuestInitialization(t *testing.T) {
	// ldr r0,[pc,#8]; subs r0,r0,#1; bne loop; bx lr; .word 1100000
	// This executes just over 2.2 million instructions, matching real BREW
	// constructors that legitimately exceeded the former two-million limit.
	module := make([]byte, 20)
	for offset, instruction := range []uint32{
		0xe59f0008, 0xe2500001, 0x1afffffd, 0xe12fff1e, 1_100_000,
	} {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	for register, value := range map[uint32]uint32{
		cpu.RegisterSP: stackBase + stackSize - 16,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runtime.runAppletCode(context.Background(), moduleBase, cpu.ModeARM, "long initialization"); err != nil {
		t.Fatalf("run long guest initialization: %v", err)
	}
}

func TestGuestEntryStackReservesCallerFrameHeadroom(t *testing.T) {
	runtime := newSyntheticRuntime(t)

	if got := stackBase + stackSize - stackEntrySP; got != stackCallerHeadroom || got < 0x1000 {
		t.Fatalf("guest caller-frame headroom = 0x%x, want at least 0x1000", got)
	}
	// Real BREW applets copy fixed-size local buffers whose source begins below
	// the host-provided SP but extends into their caller's frame above it. Keep
	// that caller-frame area mapped instead of placing SP at the mapping's edge.
	const localOffset = uint32(0xd8)
	const copySize = uint32(1024)
	start := stackEntrySP - localOffset
	if end := start + copySize; end > stackBase+stackSize {
		t.Fatalf("guest entry stack copy ends at 0x%08x beyond stack 0x%08x", end, stackBase+stackSize)
	}
	data := make([]byte, copySize)
	if err := runtime.cpu.WriteMemory(start, data); err != nil {
		t.Fatalf("write guest entry caller-frame span: %v", err)
	}
}

func TestHostGuestEntriesUseReservedStack(t *testing.T) {
	readWord := func(t *testing.T, runtime *Runtime, address uint32) uint32 {
		t.Helper()
		var encoded [4]byte
		if err := runtime.cpu.ReadMemory(address, encoded[:]); err != nil {
			t.Fatal(err)
		}
		return binary.LittleEndian.Uint32(encoded[:])
	}
	writeWords := func(t *testing.T, runtime *Runtime, address uint32, words ...uint32) {
		t.Helper()
		encoded := make([]byte, len(words)*4)
		for index, word := range words {
			binary.LittleEndian.PutUint32(encoded[index*4:], word)
		}
		if err := runtime.cpu.WriteMemory(address, encoded); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("bootstrap", func(t *testing.T) {
		// str sp,[r2,#4]; ldr r0,[pc,#4]; str r0,[r2]; bx lr; moduleObject
		module := make([]byte, 20)
		for index, word := range []uint32{0xe582d004, 0xe59f0004, 0xe5820000, 0xe12fff1e, heapBase} {
			binary.LittleEndian.PutUint32(module[index*4:], word)
		}
		runtime, err := New(Package{Module: module})
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		if err := runtime.Bootstrap(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := readWord(t, runtime, outputAddr+4); got != stackEntrySP {
			t.Fatalf("bootstrap SP = 0x%08x, want 0x%08x", got, stackEntrySP)
		}
	})

	t.Run("constructor", func(t *testing.T) {
		// str sp,[r3,#4]; ldr r0,[pc,#4]; str r0,[r3]; bx lr; appletObject
		module := make([]byte, 20)
		appletObject := heapBase + 0x40
		for index, word := range []uint32{0xe583d004, 0xe59f0004, 0xe5830000, 0xe12fff1e, appletObject} {
			binary.LittleEndian.PutUint32(module[index*4:], word)
		}
		runtime, err := New(Package{Module: module})
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		runtime.moduleObject = heapBase
		writeWords(t, runtime, heapBase, heapBase+0x20)
		writeWords(t, runtime, heapBase+0x20, 0, 0, moduleBase)
		if err := runtime.ProbeAppletBoundary(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := readWord(t, runtime, outputAddr+8); got != stackEntrySP {
			t.Fatalf("constructor SP = 0x%08x, want 0x%08x", got, stackEntrySP)
		}
	})

	t.Run("event", func(t *testing.T) {
		// ldr r0,[pc,#12]; str sp,[r0]; mov r0,#1; bx lr; nop; output
		module := make([]byte, 24)
		for index, word := range []uint32{0xe59f000c, 0xe580d000, 0xe3a00001, 0xe12fff1e, 0xe1a00000, outputAddr} {
			binary.LittleEndian.PutUint32(module[index*4:], word)
		}
		runtime, err := New(Package{Module: module})
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		runtime.appletObject = heapBase
		writeWords(t, runtime, heapBase, heapBase+0x20)
		writeWords(t, runtime, heapBase+0x20, 0, 0, moduleBase)
		if _, err := runtime.DispatchEvent(context.Background(), 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		if got := readWord(t, runtime, outputAddr); got != stackEntrySP {
			t.Fatalf("event SP = 0x%08x, want 0x%08x", got, stackEntrySP)
		}
	})

	t.Run("timer and cleanup callbacks", func(t *testing.T) {
		// str sp,[r0]; bx lr
		module := make([]byte, 8)
		binary.LittleEndian.PutUint32(module[0:], 0xe580d000)
		binary.LittleEndian.PutUint32(module[4:], 0xe12fff1e)
		runtime, err := New(Package{Module: module})
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		runtime.cleanupCallbacks = []brewCallback{{function: moduleBase, context: outputAddr}}
		runtime.timers = []brewCallback{{function: moduleBase, context: outputAddr + 4}}
		if err := runtime.RunCallbacks(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		for _, address := range []uint32{outputAddr, outputAddr + 4} {
			if got := readWord(t, runtime, address); got != stackEntrySP {
				t.Fatalf("callback SP at 0x%08x = 0x%08x, want 0x%08x", address, got, stackEntrySP)
			}
		}
	})
}

func TestRunAppletCodeAllowsManyBoundedHostCalls(t *testing.T) {
	// Preserve lr, load a 5000-call counter and the AEE_GetUpTimeMS trap, then
	// repeatedly BLX into the host before returning through the saved lr.
	module := make([]byte, 44)
	for offset, instruction := range []uint32{
		0xe1a0600e, 0xe59f4018, 0xe59f5018, 0xe12fff35, 0xe2544001,
		0x1afffffc, 0xe3a00000, 0xe1a0e006, 0xe12fff1e, 5_000,
		helperMethodTrapBase + helperGetUpTimeMSSlot*2 | 1,
	} {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	for register, value := range map[uint32]uint32{
		cpu.RegisterSP: stackBase + stackSize - 16,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runtime.runAppletCode(context.Background(), moduleBase, cpu.ModeARM, "host-call loop"); err != nil {
		t.Fatalf("run bounded host-call loop: %v", err)
	}
	if got, want := runtime.clock, 5_000*time.Millisecond; got != want {
		t.Fatalf("clock after uptime calls = %v, want %v", got, want)
	}
}

func TestShellPostEventExQueuesCurrentAppletEvent(t *testing.T) {
	module := make([]byte, 28)
	for index, word := range []uint32{
		0xe59f4010, 0xe5841000, 0xe5842004, 0xe5843008,
		0xe3a00001, 0xe12fff1e, outputAddr,
	} {
		binary.LittleEndian.PutUint32(module[index*4:], word)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtime.appletObject = heapBase
	runtime.activeClassID = 0x0101ed8f
	var encoded [12]byte
	binary.LittleEndian.PutUint32(encoded[0:4], heapBase+0x20)
	if err := runtime.cpu.WriteMemory(heapBase, encoded[0:4]); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(encoded[8:12], moduleBase)
	if err := runtime.cpu.WriteMemory(heapBase+0x20, encoded[:]); err != nil {
		t.Fatal(err)
	}
	stack := stackBase + 0x400
	binary.LittleEndian.PutUint32(encoded[0:4], 0x1234)
	binary.LittleEndian.PutUint32(encoded[4:8], 0x89abcdef)
	if err := runtime.cpu.WriteMemory(stack, encoded[0:8]); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: brewEventAsync,
		cpu.RegisterR2: runtime.activeClassID,
		cpu.RegisterR3: 0x7001,
		cpu.RegisterSP: stack,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 21*2 + 2)
	if err != nil || !handled {
		t.Fatalf("PostEventEx handled=%v err=%v", handled, err)
	}
	if len(runtime.postedEvents) != 1 {
		t.Fatalf("posted event count=%d, want 1", len(runtime.postedEvents))
	}
	if err := runtime.RunCallbacks(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	result := make([]byte, 12)
	if err := runtime.cpu.ReadMemory(outputAddr, result); err != nil {
		t.Fatal(err)
	}
	if event := binary.LittleEndian.Uint32(result[0:4]); event != 0x7001 {
		t.Fatalf("posted event=0x%08x, want 0x00007001", event)
	}
	if wParam := binary.LittleEndian.Uint32(result[4:8]); wParam != 0x1234 {
		t.Fatalf("posted wParam=0x%08x, want 0x00001234", wParam)
	}
	if dwParam := binary.LittleEndian.Uint32(result[8:12]); dwParam != 0x89abcdef {
		t.Fatalf("posted dwParam=0x%08x, want 0x89abcdef", dwParam)
	}
}

func TestDisplayUpdateRequiresChangedFramebufferAndCommitsDetachedSnapshot(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	black := make([]byte, framebufferBytes)
	if err := runtime.cpu.WriteMemory(framebufferBase, black); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(displayTrapBase + 7*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IDisplay Update handled=%v err=%v", handled, err)
	}
	if count, valid := runtime.FrameStats(); count != 1 || valid {
		t.Fatalf("untouched frame stats count=%d valid=%v, want 1/false", count, valid)
	}

	changed := append([]byte(nil), black...)
	changed[0], changed[1] = 0xff, 0xff
	if err := runtime.cpu.WriteMemory(framebufferBase, changed); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runtime.handleAppletMethodTrap(displayTrapBase + 7*2 + 2); err != nil {
		t.Fatal(err)
	}
	frame, presented, err := runtime.Framebuffer()
	if err != nil || !presented {
		t.Fatalf("committed framebuffer presented=%v err=%v", presented, err)
	}
	if got := color.RGBAModel.Convert(frame.At(0, 0)).(color.RGBA); got != (color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}) {
		t.Fatalf("committed guest write missing from frame: pixel=%#v", got)
	}
	if count, valid := runtime.FrameStats(); count != 2 || !valid {
		t.Fatalf("changed frame stats count=%d valid=%v, want 2/true", count, valid)
	}
	if err := runtime.cpu.WriteMemory(framebufferBase, black); err != nil {
		t.Fatal(err)
	}
	frame, _, err = runtime.Framebuffer()
	if err != nil {
		t.Fatal(err)
	}
	if got := color.RGBAModel.Convert(frame.At(0, 0)).(color.RGBA); got != (color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}) {
		t.Fatalf("uncommitted guest write leaked into frame: pixel=%#v", got)
	}
}

func TestCompletedEventCommitsChangedPrimarySurfaceSnapshot(t *testing.T) {
	// ldr r0,[pc,#8]; mov r1,#1; strh r1,[r0]; bx lr; framebufferBase
	module := make([]byte, 20)
	for index, word := range []uint32{0xe59f0008, 0xe3a01001, 0xe1c010b0, 0xe12fff1e, framebufferBase} {
		binary.LittleEndian.PutUint32(module[index*4:], word)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()

	runtime.appletObject = heapBase
	var encoded [12]byte
	binary.LittleEndian.PutUint32(encoded[0:], heapBase+0x20)
	if err := runtime.cpu.WriteMemory(heapBase, encoded[:4]); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(encoded[8:], moduleBase)
	if err := runtime.cpu.WriteMemory(heapBase+0x20, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.DispatchEvent(context.Background(), 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if count, valid := runtime.FrameStats(); count != 1 || !valid {
		t.Fatalf("implicit frame stats count=%d valid=%v, want 1/true", count, valid)
	}
	frame, presented, err := runtime.Framebuffer()
	if err != nil || !presented {
		t.Fatalf("implicit framebuffer presented=%v err=%v", presented, err)
	}
	committed := frame.RGBAAt(0, 0)
	if committed.B == 0 {
		t.Fatalf("implicit framebuffer first pixel = %#v, want changed blue channel", committed)
	}
	if _, err := runtime.DispatchEvent(context.Background(), 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if count, valid := runtime.FrameStats(); count != 1 || !valid {
		t.Fatalf("unchanged implicit frame stats count=%d valid=%v, want 1/true", count, valid)
	}

	if err := runtime.cpu.WriteMemory(framebufferBase, []byte{0, 0}); err != nil {
		t.Fatal(err)
	}
	frame, presented, err = runtime.Framebuffer()
	if err != nil || !presented || frame.RGBAAt(0, 0) != committed {
		t.Fatalf("detached implicit frame changed with live surface: pixel=%#v presented=%v err=%v", frame.RGBAAt(0, 0), presented, err)
	}
}

func TestCompletedCallbackCommitsChangedPrimarySurfaceSnapshot(t *testing.T) {
	// ldr r0,[pc,#8]; mov r1,#1; strh r1,[r0]; bx lr; framebufferBase
	module := make([]byte, 20)
	for index, word := range []uint32{0xe59f0008, 0xe3a01001, 0xe1c010b0, 0xe12fff1e, framebufferBase} {
		binary.LittleEndian.PutUint32(module[index*4:], word)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtime.timers = []brewCallback{{function: moduleBase}}

	if err := runtime.RunCallbacks(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if count, valid := runtime.FrameStats(); count != 1 || !valid {
		t.Fatalf("implicit callback frame stats count=%d valid=%v, want 1/true", count, valid)
	}
}

func TestDeviceBitmapGetInfoReportsGuestFramebufferGeometry(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	interfaceAt := heapBase + 0x80
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: deviceBitmapObject,
		cpu.RegisterR1: 0x01001045,
		cpu.RegisterR2: interfaceAt,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := runtime.handleAppletMethodTrap(bitmapTrapBase + 2*2 + 2); err != nil {
		t.Fatal(err)
	}
	var interfaceValue [4]byte
	if err := runtime.cpu.ReadMemory(interfaceAt, interfaceValue[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(interfaceValue[:]); got != deviceBitmapObject {
		t.Fatalf("IDIB interface = 0x%08x, want device bitmap", got)
	}
	infoAt := heapBase + 0x100
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: deviceBitmapObject,
		cpu.RegisterR1: infoAt,
		cpu.RegisterR2: 12,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(bitmapTrapBase + 12*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IBitmap GetInfo handled=%v err=%v", handled, err)
	}
	var info [12]byte
	if err := runtime.cpu.ReadMemory(infoAt, info[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(info[0:4]); got != framebufferWidth {
		t.Fatalf("bitmap width = %d, want %d", got, framebufferWidth)
	}
	if got := binary.LittleEndian.Uint32(info[4:8]); got != framebufferHeight {
		t.Fatalf("bitmap height = %d, want %d", got, framebufferHeight)
	}
	if got := binary.LittleEndian.Uint32(info[8:12]); got != 16 {
		t.Fatalf("bitmap depth = %d, want 16", got)
	}
}

func TestCreateCompatibleBitmapReturnsBoundedSoftwareBitmap(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	objectOut := heapBase + 0x100
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: deviceBitmapObject,
		cpu.RegisterR1: objectOut,
		cpu.RegisterR2: 7,
		cpu.RegisterR3: 5,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(bitmapTrapBase + 13*2 + 2)
	if err != nil || !handled {
		t.Fatalf("CreateCompatibleBitmap handled=%v err=%v", handled, err)
	}
	var encoded [4]byte
	if err := runtime.cpu.ReadMemory(objectOut, encoded[:]); err != nil {
		t.Fatal(err)
	}
	object := binary.LittleEndian.Uint32(encoded[:])
	if object == 0 {
		t.Fatal("CreateCompatibleBitmap returned null")
	}
	infoAt := heapBase + 0x110
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: object,
		cpu.RegisterR1: infoAt,
		cpu.RegisterR2: 12,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := runtime.handleAppletMethodTrap(bitmapTrapBase + 12*2 + 2); err != nil {
		t.Fatal(err)
	}
	var info [12]byte
	if err := runtime.cpu.ReadMemory(infoAt, info[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(info[0:4]); got != 7 {
		t.Fatalf("compatible bitmap width = %d, want 7", got)
	}
	if got := binary.LittleEndian.Uint32(info[4:8]); got != 5 {
		t.Fatalf("compatible bitmap height = %d, want 5", got)
	}
}

func TestRunCallbacksHonorsRequestedDelay(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	runtime.timers = []brewCallback{{function: returnTrap | 1, context: 7, remaining: 100 * time.Millisecond}}
	if err := runtime.RunCallbacks(context.Background(), 16*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if len(runtime.timers) != 1 || runtime.timers[0].remaining != 84*time.Millisecond {
		t.Fatalf("timers after 16ms = %#v, want one timer with 84ms remaining", runtime.timers)
	}
}

func TestCommonHelperContracts(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	call := func(slot uint32, r0, r1, r2 uint32) uint32 {
		t.Helper()
		for register, value := range map[uint32]uint32{
			cpu.RegisterR0: r0, cpu.RegisterR1: r1, cpu.RegisterR2: r2,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(helperMethodTrapBase + slot*2 + 2)
		if err != nil || !handled {
			t.Fatalf("helper slot %d handled=%v err=%v", slot, handled, err)
		}
		value, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	source, destination := heapBase+0x100, heapBase+0x200
	if err := runtime.cpu.WriteMemory(source, []byte("ab\x00tail")); err != nil {
		t.Fatal(err)
	}
	if got := call(helperStrncpySlot, destination, source, 6); got != destination {
		t.Fatalf("strncpy return = 0x%08x, want destination", got)
	}
	copied := make([]byte, 6)
	if err := runtime.cpu.ReadMemory(destination, copied); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copied, []byte{'a', 'b', 0, 0, 0, 0}) {
		t.Fatalf("strncpy bytes = %v", copied)
	}
	if err := runtime.cpu.WriteMemory(destination, []byte("ac\x00")); err != nil {
		t.Fatal(err)
	}
	if got := int32(call(helperStrncmpSlot, source, destination, 3)); got != -1 {
		t.Fatalf("strncmp result = %d, want -1", got)
	}
	if err := runtime.cpu.WriteMemory(source, []byte("Prefix/Needle/Suffix\x00")); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteMemory(destination, []byte("needle\x00")); err != nil {
		t.Fatal(err)
	}
	if got := int32(call(helperStricmpSlot, destination, heapBase+0x400, 0)); got == 0 {
		t.Fatal("stricmp treated different strings as equal")
	}
	if err := runtime.cpu.WriteMemory(heapBase+0x400, []byte("NEEDLE\x00")); err != nil {
		t.Fatal(err)
	}
	if got := int32(call(helperStricmpSlot, destination, heapBase+0x400, 0)); got != 0 {
		t.Fatalf("stricmp result = %d, want equal", got)
	}
	if err := runtime.cpu.WriteMemory(destination, []byte("Needle\x00")); err != nil {
		t.Fatal(err)
	}
	if got := call(helperStrstrSlot, source, destination, 0); got != source+7 {
		t.Fatalf("strstr result = 0x%08x, want 0x%08x", got, source+7)
	}
	if got := call(helperStrchrSlot, source, '/', 0); got != source+6 {
		t.Fatalf("strchr result = 0x%08x, want 0x%08x", got, source+6)
	}
	if got := call(helperStristrSlot, source, destination, 0); got != source+7 {
		t.Fatalf("stristr result = 0x%08x, want 0x%08x", got, source+7)
	}
	if err := runtime.cpu.WriteMemory(source, []byte{0xb0, 0xa1, 'A'}); err != nil {
		t.Fatal(err)
	}
	wideExpanded := heapBase + 0x680
	if err := runtime.cpu.WriteRegister(cpu.RegisterR3, 8); err != nil {
		t.Fatal(err)
	}
	call(helperStrExpandSlot, source, 3, wideExpanded)
	expanded := make([]byte, 6)
	if err := runtime.cpu.ReadMemory(wideExpanded, expanded); err != nil {
		t.Fatal(err)
	}
	gotExpanded := []uint16{
		binary.LittleEndian.Uint16(expanded[0:2]),
		binary.LittleEndian.Uint16(expanded[2:4]),
		binary.LittleEndian.Uint16(expanded[4:6]),
	}
	wantExpanded := []uint16{'가', 'A', 0}
	for index := range wantExpanded {
		if gotExpanded[index] != wantExpanded[index] {
			t.Fatalf("strexpand unit %d = 0x%04x, want 0x%04x", index, gotExpanded[index], wantExpanded[index])
		}
	}
	if err := runtime.cpu.WriteMemory(destination, []byte("prefix-\x00")); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteMemory(heapBase+0x480, []byte("suffix\x00")); err != nil {
		t.Fatal(err)
	}
	if got := call(helperStrcatSlot, destination, heapBase+0x480, 0); got != destination {
		t.Fatalf("strcat return = 0x%08x, want destination", got)
	}
	if got, err := runtime.readCString(destination); err != nil || got != "prefix-suffix" {
		t.Fatalf("strcat result = %q err=%v", got, err)
	}

	wideSource, wideDestination := heapBase+0x700, heapBase+0x740
	wide := []byte{'K', 0, 'T', 0, 'F', 0, 0, 0}
	if err := runtime.cpu.WriteMemory(wideSource, wide); err != nil {
		t.Fatal(err)
	}
	if got := call(helperWStrcpySlot, wideDestination, wideSource, 0); got != wideDestination {
		t.Fatalf("wstrcpy return = 0x%08x, want destination", got)
	}
	copiedWide := make([]byte, len(wide))
	if err := runtime.cpu.ReadMemory(wideDestination, copiedWide); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copiedWide, wide) {
		t.Fatalf("wstrcpy bytes = %v, want %v", copiedWide, wide)
	}
	wideSuffix := heapBase + 0x780
	if err := runtime.cpu.WriteMemory(wideSuffix, []byte{'-', 0, 'X', 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if got := call(helperWStrcatSlot, wideDestination, wideSuffix, 0); got != wideDestination {
		t.Fatalf("wstrcat return = 0x%08x, want destination", got)
	}
	joinedWide := []byte{'K', 0, 'T', 0, 'F', 0, '-', 0, 'X', 0, 0, 0}
	joined := make([]byte, len(joinedWide))
	if err := runtime.cpu.ReadMemory(wideDestination, joined); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(joined, joinedWide) {
		t.Fatalf("wstrcat bytes = %v, want %v", joined, joinedWide)
	}
	if err := runtime.cpu.WriteMemory(wideDestination, wide); err != nil {
		t.Fatal(err)
	}
	if got := call(helperWStrlenSlot, wideDestination, 0, 0); got != 3 {
		t.Fatalf("wstrlen = %d, want 3", got)
	}
	if got := call(helperWStrcmpSlot, wideSource, wideDestination, 0); got != 0 {
		t.Fatalf("wstrcmp = %d, want equal", int32(got))
	}
	if got := call(helperWStrchrSlot, wideDestination, 'T', 0); got != wideDestination+2 {
		t.Fatalf("wstrchr result = 0x%08x, want 0x%08x", got, wideDestination+2)
	}
	if got := call(helperWStrchrSlot, wideDestination, 'X', 0); got != 0 {
		t.Fatalf("wstrchr missing result = 0x%08x, want null", got)
	}
	if got := call(helperWStrchrSlot, wideDestination, 0, 0); got != wideDestination+6 {
		t.Fatalf("wstrchr terminator result = 0x%08x, want 0x%08x", got, wideDestination+6)
	}
	if got := call(helperWStrSizeSlot, wideDestination, 0, 0); got != 8 {
		t.Fatalf("wstrsize = %d, want 8", got)
	}
	if err := runtime.cpu.WriteMemory(source, []byte("path/to/file.txt\x00")); err != nil {
		t.Fatal(err)
	}
	if got := call(helperStrrchrSlot, source, '/', 0); got != source+7 {
		t.Fatalf("strrchr result = 0x%08x, want 0x%08x", got, source+7)
	}
	if err := runtime.cpu.WriteMemory(source, []byte{0xb0, 0xa1, 'A', 0}); err != nil {
		t.Fatal(err)
	}
	convertedWide := heapBase + 0x780
	if got := call(helperStrToWStrSlot, source, convertedWide, 8); got != convertedWide {
		t.Fatalf("strtowstr return = 0x%08x, want destination", got)
	}
	convertedBack := heapBase + 0x7c0
	if got := call(helperWStrToStrSlot, convertedWide, convertedBack, 8); got != convertedBack {
		t.Fatalf("wstrtostr return = 0x%08x, want destination", got)
	}
	back := make([]byte, 4)
	if err := runtime.cpu.ReadMemory(convertedBack, back); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back, []byte{0xb0, 0xa1, 'A', 0}) {
		t.Fatalf("wide round trip = %v", back)
	}
	shortWide := heapBase + 0x800
	if err := runtime.cpu.WriteRegister(cpu.RegisterR3, ^uint32(0)); err != nil {
		t.Fatal(err)
	}
	if got := call(helperWStrNCopyNSlot, shortWide, 6, wideSource); got != 2 {
		t.Fatalf("wstrncopyn copied = %d, want 2", got)
	}
	shortData := make([]byte, 6)
	if err := runtime.cpu.ReadMemory(shortWide, shortData); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(shortData, []byte{'K', 0, 'T', 0, 0, 0}) {
		t.Fatalf("wstrncopyn bytes = %v", shortData)
	}
	if err := runtime.cpu.WriteMemory(heapBase+0x500, []byte(" \t-123tail\x00")); err != nil {
		t.Fatal(err)
	}
	if got := int32(call(helperAtoiSlot, heapBase+0x500, 0, 0)); got != -123 {
		t.Fatalf("atoi result = %d, want -123", got)
	}

	randomAt := heapBase + 0x300
	if got := call(helperGetRandSlot, randomAt, 4, 0); got != 0 {
		t.Fatalf("GetRand result = %d, want success", got)
	}
	random := make([]byte, 4)
	if err := runtime.cpu.ReadMemory(randomAt, random); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(random, make([]byte, 4)) {
		t.Fatal("GetRand left the destination unchanged")
	}

	if err := runtime.RunCallbacks(context.Background(), 2500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := call(helperGetUpTimeMSSlot, 0, 0, 0); got != 2500 {
		t.Fatalf("GetUpTimeMS = %d, want 2500", got)
	}
	if got := call(helperGetSecondsSlot, 0, 0, 0); got != 630_720_002 {
		t.Fatalf("GetSeconds = %d, want deterministic calendar time", got)
	}
	// A host-chosen start date replaces the fixed base and keeps running: the
	// handset's Korean local time is what GETJULIANDATE later breaks down.
	runtime.SetWallEpoch(time.Date(2026, time.November, 26, 5, 3, 20, 0, time.UTC).UnixMilli())
	chosen := call(helperGetSecondsSlot, 0, 0, 0)
	chosenAt := heapBase + 0x700
	call(helperGetJulianDateSlot, chosen, chosenAt, 0)
	chosenJulian := make([]byte, 14)
	if err := runtime.cpu.ReadMemory(chosenAt, chosenJulian); err != nil {
		t.Fatal(err)
	}
	for index, want := range []uint16{2026, 11, 26, 14, 3, 22, 4} {
		if got := binary.LittleEndian.Uint16(chosenJulian[index*2:]); got != want {
			t.Fatalf("chosen Julian field %d = %d, want %d", index, got, want)
		}
	}
	runtime.SetWallEpoch(0)
	if got := call(helperGetSecondsSlot, 0, 0, 0); got != 630_720_002 {
		t.Fatalf("GetSeconds after clearing the start date = %d", got)
	}
	julianAt := heapBase + 0x600
	call(helperGetJulianDateSlot, 630_720_000, julianAt, 0)
	julian := make([]byte, 14)
	if err := runtime.cpu.ReadMemory(julianAt, julian); err != nil {
		t.Fatal(err)
	}
	wantJulian := []uint16{2000, 1, 1, 0, 0, 0, 6}
	for index, want := range wantJulian {
		if got := binary.LittleEndian.Uint16(julian[index*2:]); got != want {
			t.Fatalf("Julian field %d = %d, want %d", index, got, want)
		}
	}
}

func TestStdlibStrtoulHandlesBasesSignsAndEndPointers(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	stringAddress := heapBase + 0x500
	endAddress := heapBase + 0x600
	tests := []struct {
		name       string
		input      string
		base       uint32
		want       uint32
		endOffset  uint32
		nullEndPtr bool
	}{
		{name: "hex", input: "0x2a", base: 16, want: 42, endOffset: 4},
		{name: "auto octal", input: "077tail", base: 0, want: 63, endOffset: 3},
		{name: "signed hex", input: "  -0x1fzzz", base: 0, want: ^uint32(30), endOffset: 7},
		{name: "explicit octal", input: "0x2a", base: 8, want: 0, endOffset: 1},
		{name: "binary", input: "1012", base: 2, want: 5, endOffset: 3},
		{name: "base 36", input: "Z", base: 36, want: 35, endOffset: 1},
		{name: "overflow", input: "4294967296", base: 10, want: ^uint32(0), endOffset: 10},
		{name: "no digits", input: "  +xyz", base: 10, want: 0, endOffset: 0},
		{name: "null end pointer", input: "7f", base: 16, want: 127, nullEndPtr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := runtime.cpu.WriteMemory(stringAddress, append([]byte(test.input), 0)); err != nil {
				t.Fatal(err)
			}
			if err := runtime.cpu.WriteMemory(endAddress, []byte{0xff, 0xff, 0xff, 0xff}); err != nil {
				t.Fatal(err)
			}
			endPointer := endAddress
			if test.nullEndPtr {
				endPointer = 0
			}
			for register, value := range map[uint32]uint32{
				cpu.RegisterR0: stringAddress,
				cpu.RegisterR1: endPointer,
				cpu.RegisterR2: test.base,
				cpu.RegisterLR: returnTrap | 1,
			} {
				if err := runtime.cpu.WriteRegister(register, value); err != nil {
					t.Fatal(err)
				}
			}
			handled, _, _, err := runtime.handleAppletMethodTrap(helperMethodTrapBase + helperStrtoulSlot*2 + 2)
			if err != nil || !handled {
				t.Fatalf("strtoul handled=%v err=%v", handled, err)
			}
			if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != test.want {
				t.Fatalf("strtoul result=0x%08x err=%v, want 0x%08x", got, err, test.want)
			}
			var encoded [4]byte
			if err := runtime.cpu.ReadMemory(endAddress, encoded[:]); err != nil {
				t.Fatal(err)
			}
			wantEnd := uint32(0xffffffff)
			if !test.nullEndPtr {
				wantEnd = stringAddress + test.endOffset
			}
			if got := binary.LittleEndian.Uint32(encoded[:]); got != wantEnd {
				t.Fatalf("strtoul end pointer=0x%08x, want 0x%08x", got, wantEnd)
			}
		})
	}
}

func TestSprintfSupportsBoundedStringAndIntegerFormats(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	destination, formatAt, textAt := heapBase+0x100, heapBase+0x200, heapBase+0x300
	if err := runtime.cpu.WriteMemory(formatAt, []byte("%s-%03d-%x%%\x00")); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteMemory(textAt, []byte("giftkart\x00")); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: destination,
		cpu.RegisterR1: formatAt,
		cpu.RegisterR2: textAt,
		cpu.RegisterR3: 7,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	var thirdArgument [4]byte
	binary.LittleEndian.PutUint32(thirdArgument[:], 0x2a)
	if err := runtime.cpu.WriteMemory(stackBase, thirdArgument[:]); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterSP, stackBase); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(helperMethodTrapBase + helperSprintfSlot*2 + 2)
	if err != nil || !handled {
		t.Fatalf("sprintf handled=%v err=%v", handled, err)
	}
	text, err := runtime.readCString(destination)
	if err != nil {
		t.Fatal(err)
	}
	if text != "giftkart-007-2a%" {
		t.Fatalf("sprintf result = %q, want giftkart-007-2a%%", text)
	}
	if err := runtime.cpu.WriteMemory(formatAt, []byte("%c%c\x00")); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR0, destination); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, formatAt); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR2, 'K'); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR3, 'T'); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runtime.handleAppletMethodTrap(helperMethodTrapBase + helperSprintfSlot*2 + 2); err != nil {
		t.Fatal(err)
	}
	if text, err := runtime.readCString(destination); err != nil || text != "KT" {
		t.Fatalf("sprintf %%c result = %q err=%v, want KT", text, err)
	}
}

func TestSprintfNarrowCharactersPreserveAdjacentGuestMemory(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	const destination = heapBase + 0x500
	const formatAt = heapBase + 0x300
	if err := runtime.cpu.WriteMemory(formatAt, []byte("%c%c\x00")); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteMemory(destination, []byte{0xaa, 0xaa, 0xaa, 0xaa, 0x28, 0x00, 0x00, 0x03}); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: destination,
		cpu.RegisterR1: formatAt,
		cpu.RegisterR2: 0xbc,
		cpu.RegisterR3: 0xad,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.formatResourceName(); err != nil {
		t.Fatal(err)
	}
	var result [8]byte
	if err := runtime.cpu.ReadMemory(destination, result[:]); err != nil {
		t.Fatal(err)
	}
	want := [8]byte{0xbc, 0xad, 0x00, 0xaa, 0x28, 0x00, 0x00, 0x03}
	if result != want {
		t.Fatalf("sprintf output and adjacent word = %x, want %x", result, want)
	}
	if count, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || count != 2 {
		t.Fatalf("sprintf byte count = %d, err=%v, want 2", count, err)
	}
}

func TestSprintfSupportsARM32LongArguments(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	destination, formatAt := heapBase+0x500, heapBase+0x300
	if err := runtime.cpu.WriteMemory(formatAt, []byte(strings.Repeat("%ld,", 16)+"\x00")); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: destination,
		cpu.RegisterR1: formatAt,
		cpu.RegisterR2: ^uint32(0),
		cpu.RegisterR3: 2,
		cpu.RegisterSP: stackBase,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	stackArgs := make([]byte, 14*4)
	for index := 0; index < 14; index++ {
		binary.LittleEndian.PutUint32(stackArgs[index*4:], uint32(index+3))
	}
	if err := runtime.cpu.WriteMemory(stackBase, stackArgs); err != nil {
		t.Fatal(err)
	}
	if err := runtime.formatResourceName(); err != nil {
		t.Fatal(err)
	}
	got, err := runtime.readCString(destination)
	if err != nil {
		t.Fatal(err)
	}
	const want = "-1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,"
	if got != want {
		t.Fatalf("sprintf 16 %%ld arguments = %q, want %q", got, want)
	}
}

func TestWideSprintfSupportsARM32LongArguments(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	destination, formatAt := heapBase+0x700, heapBase+0x800
	format := encodeGuestWideString(utf16.Encode([]rune("n=%ld u=%lu")))
	if err := runtime.cpu.WriteMemory(formatAt, format); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: destination,
		cpu.RegisterR1: 128,
		cpu.RegisterR2: formatAt,
		cpu.RegisterR3: ^uint32(0),
		cpu.RegisterSP: stackBase,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	var second [4]byte
	binary.LittleEndian.PutUint32(second[:], 42)
	if err := runtime.cpu.WriteMemory(stackBase, second[:]); err != nil {
		t.Fatal(err)
	}
	if err := runtime.formatGuestWideString(); err != nil {
		t.Fatal(err)
	}
	units, err := runtime.readGuestWideString(destination)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(utf16.Decode(units)); got != "n=-1 u=42" {
		t.Fatalf("wsprintf long arguments = %q, want n=-1 u=42", got)
	}
}

func TestLegacyIconViewControlMaintainsItemsAndSelection(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	call := func(slot uint32, r1, r2, r3 uint32) uint32 {
		t.Helper()
		for register, value := range map[uint32]uint32{
			cpu.RegisterR0: menuCtlObject,
			cpu.RegisterR1: r1,
			cpu.RegisterR2: r2,
			cpu.RegisterR3: r3,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(menuCtlTrapBase + slot*2 + 2)
		if err != nil || !handled {
			t.Fatalf("menu slot %d handled=%v err=%v", slot, handled, err)
		}
		value, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	var stackArgs [8]byte
	binary.LittleEndian.PutUint32(stackArgs[4:], 0x12345678)
	if err := runtime.cpu.WriteMemory(stackBase, stackArgs[:]); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterSP, stackBase); err != nil {
		t.Fatal(err)
	}
	if got := call(12, 0, 0, 42); got != 1 {
		t.Fatalf("AddItem = %d, want true", got)
	}
	if got := call(26, 0, 0, 0); got != 1 {
		t.Fatalf("GetItemCount = %d, want 1", got)
	}
	if got := call(18, 0, 0, 0); got != 42 {
		t.Fatalf("GetSel = %d, want 42", got)
	}
	dataAt := heapBase + 0x100
	if got := call(14, 42, dataAt, 0); got != 1 {
		t.Fatalf("GetItemData = %d, want true", got)
	}
	var encoded [4]byte
	if err := runtime.cpu.ReadMemory(dataAt, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(encoded[:]); got != 0x12345678 {
		t.Fatalf("menu item data = 0x%08x", got)
	}
}

func TestFileReadNullDestinationReturnsZeroWithoutAdvancing(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	const file = heapBase + 0x80
	runtime.files["data.bin"] = []byte("data")
	runtime.fileHandles[file] = &brewFile{path: "data.bin", offset: 1}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: file,
		cpu.RegisterR1: 0,
		cpu.RegisterR2: 2,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.readGuestFile(); err != nil {
		t.Fatal(err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 0 {
		t.Fatalf("null-buffer read result=%d err=%v, want 0", got, err)
	}
	if runtime.fileHandles[file].offset != 1 {
		t.Fatalf("null-buffer read advanced offset to %d", runtime.fileHandles[file].offset)
	}
}

func TestIFileTruncateChangesGuestVisibleContents(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	const file = heapBase + 0x80
	runtime.files["data.bin"] = []byte("abcdef")
	runtime.fileHandles[file] = &brewFile{path: "data.bin"}
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	truncate := func(size, wantStatus uint32) {
		t.Helper()
		if err := runtime.cpu.WriteRegister(cpu.RegisterR0, file); err != nil {
			t.Fatal(err)
		}
		if err := runtime.cpu.WriteRegister(cpu.RegisterR1, size); err != nil {
			t.Fatal(err)
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(fileTrapBase + 8*2 + 2)
		if err != nil || !handled {
			t.Fatalf("Truncate handled=%v err=%v", handled, err)
		}
		if status, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || status != wantStatus {
			t.Fatalf("Truncate status=%d err=%v, want %d", status, err, wantStatus)
		}
	}
	truncate(3, 0)
	if got := runtime.files["data.bin"]; !bytes.Equal(got, []byte("abc")) {
		t.Fatalf("shrunk file = %q", got)
	}
	truncate(5, 0)
	if got := runtime.files["data.bin"]; !bytes.Equal(got, []byte{'a', 'b', 'c', 0, 0}) {
		t.Fatalf("extended file = %v", got)
	}
	truncate(heapSize+1, 1)
	if got := runtime.files["data.bin"]; len(got) != 5 {
		t.Fatalf("rejected truncate changed size to %d", len(got))
	}
}

func TestOpenFilesKeepIndependentOffsets(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	runtime.files["data.bin"] = []byte("abcd")
	path := heapBase + 0x100
	if err := runtime.cpu.WriteMemory(path, []byte("data.bin\x00")); err != nil {
		t.Fatal(err)
	}
	open := func() uint32 {
		t.Helper()
		if err := runtime.cpu.WriteRegister(cpu.RegisterR1, path); err != nil {
			t.Fatal(err)
		}
		if err := runtime.openGuestFile(); err != nil {
			t.Fatal(err)
		}
		object, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil || object == 0 {
			t.Fatalf("open file object = 0x%08x err=%v", object, err)
		}
		return object
	}
	first, second := open(), open()
	if first == second {
		t.Fatalf("two open files shared object 0x%08x", first)
	}
	read := func(object, destination, count uint32) string {
		t.Helper()
		for register, value := range map[uint32]uint32{
			cpu.RegisterR0: object,
			cpu.RegisterR1: destination,
			cpu.RegisterR2: count,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		if err := runtime.readGuestFile(); err != nil {
			t.Fatal(err)
		}
		data := make([]byte, count)
		if err := runtime.cpu.ReadMemory(destination, data); err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := read(first, heapBase+0x200, 1); got != "a" {
		t.Fatalf("first read = %q, want a", got)
	}
	if got := read(second, heapBase+0x210, 2); got != "ab" {
		t.Fatalf("second read = %q, want ab", got)
	}
	if got := read(first, heapBase+0x220, 1); got != "b" {
		t.Fatalf("first resumed read = %q, want b", got)
	}
	runtime.releaseInterfaceObject(first)
	if runtime.fileHandles[first] != nil {
		t.Fatal("released file handle remains live")
	}
	if runtime.fileHandles[second] == nil {
		t.Fatal("releasing first file closed second handle")
	}
}

func TestOpenFileCreateModeMakesMissingGuestFile(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	path := heapBase + 0x100
	if err := runtime.cpu.WriteMemory(path, []byte("topgun2.tmp\x00")); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, path); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR2, 1); err != nil {
		t.Fatal(err)
	}
	if err := runtime.openGuestFile(); err != nil {
		t.Fatal(err)
	}
	if object, _ := runtime.cpu.ReadRegister(cpu.RegisterR0); object != 0 {
		t.Fatalf("read-only open of absent file = 0x%08x", object)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR2, 4); err != nil {
		t.Fatal(err)
	}
	if err := runtime.openGuestFile(); err != nil {
		t.Fatal(err)
	}
	object, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil || object == 0 {
		t.Fatalf("create-mode open = 0x%08x, %v", object, err)
	}
	if contents, found := runtime.files["topgun2.tmp"]; !found || len(contents) != 0 {
		t.Fatalf("created file found=%v size=%d", found, len(contents))
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, path); err != nil {
		t.Fatal(err)
	}
	if err := runtime.testGuestFile(); err != nil {
		t.Fatal(err)
	}
	if status, _ := runtime.cpu.ReadRegister(cpu.RegisterR0); status != 0 {
		t.Fatalf("created file test status = %d", status)
	}
}

func TestFileMgrMkDirCreatesDirectoryAndReportsExistingPath(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	path := heapBase + 0x100
	if err := runtime.cpu.WriteMemory(path, []byte("fs:/~/save\\slots\x00")); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: path,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	mkdir := func(want uint32) {
		t.Helper()
		handled, _, _, err := runtime.handleAppletMethodTrap(fileMgrTrapBase + 5*2 + 2)
		if err != nil || !handled {
			t.Fatalf("MkDir handled=%v err=%v", handled, err)
		}
		if status, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || status != want {
			t.Fatalf("MkDir status=%d err=%v, want %d", status, err, want)
		}
	}
	mkdir(0)
	if _, ok := runtime.directories["save/slots"]; !ok {
		t.Fatal("MkDir did not record the normalized directory")
	}
	if err := runtime.testGuestFile(); err != nil {
		t.Fatal(err)
	}
	if status, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || status != 0 {
		t.Fatalf("Test of directory status=%d err=%v", status, err)
	}
	mkdir(1)
	if err := runtime.cpu.WriteMemory(path, []byte("\x00")); err != nil {
		t.Fatal(err)
	}
	mkdir(1)
}

func TestSprintfSupportsSignedIntegerAlias(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	destination := heapBase + 0x500
	format := heapBase + 0x580
	if err := runtime.cpu.WriteMemory(format, []byte("count=%i\x00")); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: destination,
		cpu.RegisterR1: format,
		cpu.RegisterR2: ^uint32(16),
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.formatResourceName(); err != nil {
		t.Fatal(err)
	}
	text, err := runtime.readCString(destination)
	if err != nil {
		t.Fatal(err)
	}
	if text != "count=-17" {
		t.Fatalf("sprintf %%i result = %q, want count=-17", text)
	}
}

func TestLegacySoundAndActiveAppletContracts(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	runtime.activeApplet = heapBase + 0x900
	runtime.activeClassID = 0x01020304
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 8*2 + 2)
	if err != nil || !handled {
		t.Fatalf("ActiveApplet handled=%v err=%v", handled, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != runtime.activeClassID {
		t.Fatalf("ActiveApplet = 0x%08x err=%v, want ClassID 0x%08x", got, err, runtime.activeClassID)
	}
	appInfo := heapBase + 0x980
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: runtime.activeClassID,
		cpu.RegisterR2: appInfo,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err = runtime.handleAppletMethodTrap(shellMethodTrapBase + 3*2 + 2)
	if err != nil || !handled {
		t.Fatalf("QueryClass handled=%v err=%v", handled, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 1 {
		t.Fatalf("QueryClass = %d err=%v, want true", got, err)
	}
	appInfoData := make([]byte, 20)
	if err := runtime.cpu.ReadMemory(appInfo, appInfoData); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(appInfoData[:4]); got != runtime.activeClassID {
		t.Fatalf("AEEAppInfo.cls = 0x%08x, want 0x%08x", got, runtime.activeClassID)
	}
	if got := binary.LittleEndian.Uint16(appInfoData[18:20]); got != 0x0210 {
		t.Fatalf("AEEAppInfo.wFlags = 0x%04x, want GAME|RUNNING", got)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err = runtime.handleAppletMethodTrap(helperMethodTrapBase + helperCurrentAppletSlot*2 + 2)
	if err != nil || !handled {
		t.Fatalf("GetAppInstance handled=%v err=%v", handled, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != runtime.activeApplet {
		t.Fatalf("GetAppInstance = 0x%08x err=%v, want IApplet 0x%08x", got, err, runtime.activeApplet)
	}
	if handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 28*2 + 2); err != nil || !handled {
		t.Fatalf("MessageBoxText handled=%v err=%v", handled, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 1 {
		t.Fatalf("MessageBoxText = %d err=%v, want true", got, err)
	}

	out := heapBase + 0xa00
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: Sound10ClassID,
		cpu.RegisterR2: out,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.createShellInstance(); err != nil {
		t.Fatal(err)
	}
	var encoded [4]byte
	if err := runtime.cpu.ReadMemory(out, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(encoded[:]); got != soundObject {
		t.Fatalf("Sound10 object = 0x%08x, want 0x%08x", got, soundObject)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, 0); err != nil {
		t.Fatal(err)
	}
	if err := runtime.createShellInstance(); err != nil {
		t.Fatal(err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 3 {
		t.Fatalf("unsupported CreateInstance status = %d err=%v, want AEE_ECLASSNOTSUPPORT", got, err)
	}
	if err := runtime.cpu.ReadMemory(out, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(encoded[:]); got != 0 {
		t.Fatalf("unsupported CreateInstance object = 0x%08x, want null", got)
	}
}

func TestShellAppletLaunchContracts(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	runtime.activeClassID = 0x01020304

	call := func(slot uint32, classID uint32) uint32 {
		t.Helper()
		for register, value := range map[uint32]uint32{
			cpu.RegisterR1: classID,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + slot*2 + 2)
		if err != nil || !handled {
			t.Fatalf("IShell slot %d handled=%v err=%v", slot, handled, err)
		}
		result, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	if got := call(5, runtime.activeClassID); got != 0 {
		t.Fatalf("StartApplet(active) = %d, want SUCCESS", got)
	}
	if got := call(5, 0x01010eb4); got != 3 {
		t.Fatalf("StartApplet(unsupported) = %d, want AEE_ECLASSNOTSUPPORT", got)
	}
	if got := call(7, runtime.activeClassID); got != 1 {
		t.Fatalf("CanStartApplet(active) = %d, want true", got)
	}
	if got := call(7, 0x01010eb4); got != 0 {
		t.Fatalf("CanStartApplet(unsupported) = %d, want false", got)
	}
}

func TestShellCloseAppletRequestsStop(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 6*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IShell::CloseApplet handled=%v err=%v", handled, err)
	}
	if status, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || status != 0 {
		t.Fatalf("CloseApplet status=%d err=%v, want success", status, err)
	}
	if !runtime.TakeCloseRequest() || runtime.TakeCloseRequest() {
		t.Fatal("CloseApplet request was not delivered exactly once")
	}
}

func TestShellTimerExpirationAdvancesDuringGuestPolling(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	callback := moduleBase + 0x40
	context := heapBase + 0x80
	runtime.timers = []brewCallback{{
		function:  callback,
		context:   context,
		remaining: 3 * time.Millisecond,
	}}

	for call, want := range []uint32{2, 1, 0} {
		for register, value := range map[uint32]uint32{
			cpu.RegisterR1: callback,
			cpu.RegisterR2: context,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 13*2 + 2)
		if err != nil || !handled {
			t.Fatalf("GetTimerExpiration call %d handled=%v err=%v", call, handled, err)
		}
		got, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("GetTimerExpiration call %d = %d, want %d", call, got, want)
		}
	}
	if runtime.clock != 3*time.Millisecond {
		t.Fatalf("clock = %v, want 3ms", runtime.clock)
	}
}

func TestShellTimerDistinctDeadlinesAndWildcardCancellation(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	context := heapBase + 0x80
	setTimer := func(function uint32, delay uint32) {
		t.Helper()
		for register, value := range map[uint32]uint32{
			cpu.RegisterR1: delay,
			cpu.RegisterR2: function,
			cpu.RegisterR3: context,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 11*2 + 2)
		if err != nil || !handled {
			t.Fatalf("SetTimer handled=%v err=%v", handled, err)
		}
	}

	setTimer(1, 10)
	if len(runtime.timers) != 0 {
		t.Fatalf("null-derived callback queued timers: %#v", runtime.timers)
	}
	setTimer(moduleBase+0x40, 10)
	setTimer(moduleBase+0x40, 20)
	setTimer(moduleBase+0x40, 20)
	if len(runtime.timers) != 3 || runtime.timers[0].remaining != 10*time.Millisecond || runtime.timers[1].remaining != 20*time.Millisecond || runtime.timers[2].remaining != 20*time.Millisecond {
		t.Fatalf("timers = %#v, want 10ms, 20ms, and 20ms timers", runtime.timers)
	}
	setTimer(moduleBase+0x80, 30)
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: 0,
		cpu.RegisterR2: context,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 12*2 + 2)
	if err != nil || !handled {
		t.Fatalf("CancelTimer wildcard handled=%v err=%v", handled, err)
	}
	if len(runtime.timers) != 0 {
		t.Fatalf("wildcard cancel left timers: %#v", runtime.timers)
	}
	runtime.coalesceIdenticalTimers = true
	setTimer(moduleBase+0x40, 20)
	setTimer(moduleBase+0x40, 20)
	if len(runtime.timers) != 1 {
		t.Fatalf("coalesced timers = %#v, want one 20ms timer", runtime.timers)
	}
}

func TestTimerCallbackClearsUnspecifiedArgumentRegisters(t *testing.T) {
	module := make([]byte, 16)
	for offset, instruction := range []uint32{
		0xe5801000, // str r1, [r0]
		0xe5802004, // str r2, [r0, #4]
		0xe5803008, // str r3, [r0, #8]
		0xe12fff1e, // bx lr
	} {
		binary.LittleEndian.PutUint32(module[offset*4:], instruction)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	for register := cpu.RegisterR1; register <= cpu.RegisterR3; register++ {
		if err := runtime.cpu.WriteRegister(register, 0xffffffff); err != nil {
			t.Fatal(err)
		}
	}
	runtime.timers = []brewCallback{{function: moduleBase, context: outputAddr}}
	if err := runtime.RunCallbacks(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	var encoded [12]byte
	if err := runtime.cpu.ReadMemory(outputAddr, encoded[:]); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 3; index++ {
		if got := binary.LittleEndian.Uint32(encoded[index*4:]); got != 0 {
			t.Fatalf("callback r%d = 0x%08x, want zero", index+1, got)
		}
	}
}

func TestShellGetHandlerReturnsImplementedBMPViewer(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	name := heapBase + 0xa80
	if err := runtime.cpu.WriteMemory(name, []byte("image/bmp\x00")); err != nil {
		t.Fatal(err)
	}
	call := func(handlerType uint32, pointer uint32) uint32 {
		t.Helper()
		for register, value := range map[uint32]uint32{
			cpu.RegisterR1: handlerType,
			cpu.RegisterR2: pointer,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 32*2 + 2)
		if err != nil || !handled {
			t.Fatalf("GetHandler handled=%v err=%v", handled, err)
		}
		value, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if got := call(0, name); got != WinBMPClassID {
		t.Fatalf("BMP viewer handler = 0x%08x, want WinBMP 0x%08x", got, WinBMPClassID)
	}
	if err := runtime.cpu.WriteMemory(name, []byte("IMAGE/BMP\x00")); err != nil {
		t.Fatal(err)
	}
	if got := call(0, name); got != WinBMPClassID {
		t.Fatalf("case-insensitive BMP viewer handler = 0x%08x", got)
	}
	if got := call(1, name); got != 0 {
		t.Fatalf("sound handler for BMP = 0x%08x, want unsupported", got)
	}
	if err := runtime.cpu.WriteMemory(name, []byte("image/png\x00")); err != nil {
		t.Fatal(err)
	}
	if got := call(0, name); got != 0 {
		t.Fatalf("unimplemented PNG viewer handler = 0x%08x, want unsupported", got)
	}
}

func TestShellCreatesLegacySoftKeyControl(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	out := heapBase + 0xb00
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: SoftKeyCtl10ClassID,
		cpu.RegisterR2: out,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.createShellInstance(); err != nil {
		t.Fatal(err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 0 {
		t.Fatalf("SoftKeyCtl CreateInstance status=%d err=%v", got, err)
	}
	var encoded [4]byte
	if err := runtime.cpu.ReadMemory(out, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(encoded[:]); got != menuCtlObject {
		t.Fatalf("SoftKeyCtl object=0x%08x, want menu control 0x%08x", got, menuCtlObject)
	}
}

func TestKTFServiceCreateAndSetupContracts(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	out := heapBase + 0xa40
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: KTFServiceClassID,
		cpu.RegisterR2: out,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.createShellInstance(); err != nil {
		t.Fatal(err)
	}
	var encoded [4]byte
	if err := runtime.cpu.ReadMemory(out, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(encoded[:]); got != ktfServiceObject {
		t.Fatalf("KTF service object = 0x%08x, want 0x%08x", got, ktfServiceObject)
	}
	if err := runtime.cpu.ReadMemory(ktfServiceObject, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(encoded[:]); got != ktfServiceVTable {
		t.Fatalf("KTF service vtable = 0x%08x, want 0x%08x", got, ktfServiceVTable)
	}
	for _, slot := range []uint32{2, 3} {
		if err := runtime.cpu.WriteRegister(cpu.RegisterR0, ktfServiceObject); err != nil {
			t.Fatal(err)
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(ktfServiceTrapBase + slot*2 + 2)
		if err != nil || !handled {
			t.Fatalf("IKTFService slot %d handled=%v err=%v", slot, handled, err)
		}
		if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 0 {
			t.Fatalf("IKTFService slot %d status=%d err=%v", slot, got, err)
		}
	}
	if err := runtime.cpu.ReadMemory(ktfServiceVTable+5*4, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got, want := binary.LittleEndian.Uint32(encoded[:]), ktfServiceTrapBase+5*2|1; got != want {
		t.Fatalf("KTF network send slot = 0x%08x, want 0x%08x", got, want)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: ktfServiceObject,
		cpu.RegisterR1: heapBase + 0x800,
		cpu.RegisterR2: 15,
		cpu.RegisterR3: 0xdc2ae9d3,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, pc, mode, err := runtime.handleAppletMethodTrap(ktfServiceTrapBase + 5*2 + 2)
	if err != nil || !handled || pc != returnTrap || mode != cpu.ModeThumb {
		t.Fatalf("KTF network send handled=%v pc=0x%08x mode=%v err=%v", handled, pc, mode, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != ^uint32(1) {
		t.Fatalf("KTF offline send status=0x%08x err=%v, want -2", got, err)
	}
}

func TestSoundPlayerSetUsesInputDiscriminator(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	out := heapBase + 0xb00
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: SoundPlayerClassID,
		cpu.RegisterR2: out,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.createShellInstance(); err != nil {
		t.Fatal(err)
	}
	var encoded [4]byte
	if err := runtime.cpu.ReadMemory(out, encoded[:]); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(encoded[:]); got != soundPlayerObject {
		t.Fatalf("SoundPlayer object = 0x%08x, want 0x%08x", got, soundPlayerObject)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: 2,
		cpu.RegisterR2: heapBase + 0xc00,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(soundPlayerTrapBase + 3*2 + 2)
	if err != nil || !handled {
		t.Fatalf("ISoundPlayer Set handled=%v err=%v", handled, err)
	}
}

func TestLegacySoundToneAndVibrationMethodsAreNonblocking(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	for _, slot := range []uint32{6, 7, 8, 10} {
		handled, _, _, err := runtime.handleAppletMethodTrap(soundTrapBase + slot*2 + 2)
		if err != nil || !handled {
			t.Fatalf("ISound slot %d handled=%v err=%v", slot, handled, err)
		}
	}
}

func TestHeapMallocAndFreeContracts(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, 17); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(heapTrapBase + 2*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IHeap Malloc handled=%v err=%v", handled, err)
	}
	address, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil || address != heapBase {
		t.Fatalf("IHeap Malloc = 0x%08x err=%v, want 0x%08x", address, err, heapBase)
	}
	if runtime.heapNext != heapBase+24 {
		t.Fatalf("aligned heap next = 0x%08x, want 0x%08x", runtime.heapNext, heapBase+24)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, address); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err = runtime.handleAppletMethodTrap(heapTrapBase + 4*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IHeap Free handled=%v err=%v", handled, err)
	}
	if runtime.heapNext != heapBase {
		t.Fatalf("heap next after free = 0x%08x, want 0x%08x", runtime.heapNext, heapBase)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, 17); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runtime.handleAppletMethodTrap(heapTrapBase + 2*2 + 2); err != nil {
		t.Fatal(err)
	}
	if reused, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || reused != address {
		t.Fatalf("reused allocation = 0x%08x err=%v, want 0x%08x", reused, err, address)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR1, address); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err = runtime.handleAppletMethodTrap(shellMethodTrapBase + 20*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IShell FreeResData handled=%v err=%v", handled, err)
	}
	if runtime.heapNext != heapBase {
		t.Fatalf("heap next after FreeResData = 0x%08x, want 0x%08x", runtime.heapNext, heapBase)
	}
}

func TestHelperMallocReturnsNullForZeroSize(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	if err := runtime.cpu.WriteRegister(cpu.RegisterR0, 0); err != nil {
		t.Fatal(err)
	}
	if err := runtime.returnAllocation(); err != nil {
		t.Fatal(err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 0 {
		t.Fatalf("malloc(0) = 0x%08x err=%v, want NULL", got, err)
	}
}

func TestReleaseReclaimsImageAndBitmapAllocations(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	object, err := runtime.createNativeBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.heapNext == heapBase {
		t.Fatal("native bitmap did not allocate guest memory")
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: object,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runtime.runAppletCode(context.Background(), releaseTrap, cpu.ModeThumb, "release bitmap"); err != nil {
		t.Fatal(err)
	}
	if runtime.heapNext != heapBase {
		t.Fatalf("heap next after bitmap release = 0x%08x, want 0x%08x", runtime.heapNext, heapBase)
	}
}

func TestFreeReclaimsRuntimeOwnedBitmapPixels(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	object, err := runtime.createNativeBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.heapNext == heapBase {
		t.Fatal("native bitmap did not allocate guest memory")
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: object,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runtime.runAppletCode(context.Background(), freeTrap, cpu.ModeThumb, "free bitmap"); err != nil {
		t.Fatal(err)
	}
	if runtime.heapNext != heapBase {
		t.Fatalf("heap next after bitmap free = 0x%08x, want 0x%08x", runtime.heapNext, heapBase)
	}
}

func TestTAPIStatusUsesStableSyntheticIdentity(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	destination := heapBase + 0x700
	sentinel := []byte{0xde, 0xad, 0xbe, 0xef}
	if err := runtime.cpu.WriteMemory(destination+20, sentinel); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: destination,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(tapiTrapBase + 3*2 + 2)
	if err != nil || !handled {
		t.Fatalf("ITAPI GetStatus handled=%v err=%v", handled, err)
	}
	status := make([]byte, 20)
	if err := runtime.cpu.ReadMemory(destination, status); err != nil {
		t.Fatal(err)
	}
	if got := string(status[:16]); got != "000000000000000\x00" {
		t.Fatalf("mobile ID = %q", got)
	}
	if flags := binary.LittleEndian.Uint16(status[17:19]); flags != 1<<6 {
		t.Fatalf("TAPI flags = 0x%x, want registered", flags)
	}
	gotSentinel := make([]byte, len(sentinel))
	if err := runtime.cpu.ReadMemory(destination+20, gotSentinel); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotSentinel, sentinel) {
		t.Fatalf("TAPI status overwrote caller storage: got %x, want %x", gotSentinel, sentinel)
	}
}

func TestNet11ServiceStaysOfflineWithoutHostNetworkAccess(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
		t.Fatal(err)
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(netTrapBase + 6*2 + 2)
	if err != nil || !handled {
		t.Fatalf("INetMgr NetStatus handled=%v err=%v", handled, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 4 {
		t.Fatalf("INetMgr NetStatus = %d err=%v, want NET_PPP_CLOSED", got, err)
	}
}

func TestShellDeregistersOfflineNetworkNotifications(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	runtime.activeClassID = 0x010134d9
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: shellObject,
		cpu.RegisterR1: runtime.activeClassID,
		cpu.RegisterR2: Net11ClassID,
		cpu.RegisterR3: 0,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	trap := shellMethodTrapBase + 34*2 + 2
	handled, _, _, err := runtime.handleAppletMethodTrap(trap)
	if err != nil || !handled {
		t.Fatalf("IShell RegisterNotify mask zero handled=%v err=%v", handled, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 0 {
		t.Fatalf("IShell RegisterNotify status=%d err=%v, want SUCCESS", got, err)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR3, 2); err != nil {
		t.Fatal(err)
	}
	if handled, _, _, err := runtime.handleAppletMethodTrap(trap); err != nil || !handled || runtime.netNotifyMask != 2 {
		t.Fatalf("register NMASK_CLOSED handled=%v err=%v mask=%d", handled, err, runtime.netNotifyMask)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR3, 0); err != nil {
		t.Fatal(err)
	}
	if handled, _, _, err := runtime.handleAppletMethodTrap(trap); err != nil || !handled || runtime.netNotifyMask != 0 {
		t.Fatalf("deregister NMASK_CLOSED handled=%v err=%v mask=%d", handled, err, runtime.netNotifyMask)
	}
	if err := runtime.cpu.WriteRegister(cpu.RegisterR3, 0x8000); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runtime.handleAppletMethodTrap(trap); err == nil || !strings.Contains(err.Error(), "IShell vtable slot 34 is not implemented") {
		t.Fatalf("unsupported network mask must remain unsupported, got %v", err)
	}
}

func TestMissingBREWPreferencesLeaveCallerBufferUntouched(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	destination, stack := heapBase+0x900, heapBase+0x980
	want := []byte{0xaa, 0xbb, 0xcc, 0xdd}
	if err := runtime.cpu.WriteMemory(destination, want); err != nil {
		t.Fatal(err)
	}
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(want)))
	if err := runtime.cpu.WriteMemory(stack, size[:]); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR3: destination,
		cpu.RegisterSP: stack,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 23*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IShell GetPrefs handled=%v err=%v", handled, err)
	}
	if got, err := runtime.cpu.ReadRegister(cpu.RegisterR0); err != nil || got != 1 {
		t.Fatalf("IShell GetPrefs = %d err=%v, want EFAILED", got, err)
	}
	got := make([]byte, len(want))
	if err := runtime.cpu.ReadMemory(destination, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("preference buffer changed: got %x want %x", got, want)
	}
}

func TestBREWPreferencesRoundTripWithinRuntime(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	runtime.preferences = make(map[brewPreferenceKey][]byte)
	buffer, stack := heapBase+0xa00, heapBase+0xb00
	want := []byte{1, 2, 3, 4, 5}
	if err := runtime.cpu.WriteMemory(buffer, want); err != nil {
		t.Fatal(err)
	}
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(want)))
	if err := runtime.cpu.WriteMemory(stack, size[:]); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: 0x01015391,
		cpu.RegisterR2: 0x65,
		cpu.RegisterR3: buffer,
		cpu.RegisterSP: stack,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	if handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 24*2 + 2); err != nil || !handled {
		t.Fatalf("SetPrefs handled=%v err=%v", handled, err)
	}
	if err := runtime.cpu.WriteMemory(buffer, make([]byte, len(want))); err != nil {
		t.Fatal(err)
	}
	if handled, _, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 23*2 + 2); err != nil || !handled {
		t.Fatalf("GetPrefs handled=%v err=%v", handled, err)
	}
	got := make([]byte, len(want))
	if err := runtime.cpu.ReadMemory(buffer, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("preferences = %v, want %v", got, want)
	}
}

func TestDecodeSplashUsesEmbeddedBMPContract(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 120, 61))
	for y := 0; y < source.Bounds().Dy(); y++ {
		for x := 0; x < source.Bounds().Dx(); x++ {
			source.SetRGBA(x, y, color.RGBA{R: uint8(x * 2), G: uint8(y * 4), B: 0x55, A: 0xff})
		}
	}
	var encoded bytes.Buffer
	if err := bmp.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}
	mif := make([]byte, mifSplashOffset+encoded.Len())
	copy(mif[mifSplashOffset:], encoded.Bytes())
	decoded, err := decodeSplash(mif)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds() != source.Bounds() {
		t.Fatalf("decoded bounds = %v, want %v", decoded.Bounds(), source.Bounds())
	}
}

func TestMatchRejectsEveryUnauthenticatedArchive(t *testing.T) {
	if _, matched, err := Match([]byte("PK\x03\x04synthetic")); err != nil || matched {
		t.Fatalf("unauthenticated archive matched=%v err=%v", matched, err)
	}
}

func TestMatchAcceptsGenericSingleModulePackage(t *testing.T) {
	module := make([]byte, 8)
	binary.LittleEndian.PutUint32(module[0:], 0xe92d400c)
	mif := make([]byte, 64)
	for offset, value := range map[int]uint32{0: 0x00010011, 4: 0x10001, 8: 32, 12: 8, 16: 40, 20: 1, 24: 48, 28: 16} {
		binary.LittleEndian.PutUint32(mif[offset:], value)
	}
	binary.LittleEndian.PutUint32(mif[40:], 48)
	binary.LittleEndian.PutUint32(mif[44:], 64)
	binary.LittleEndian.PutUint32(mif[48:], 0x01023456)
	var archive bytes.Buffer
	w := zip.NewWriter(&archive)
	for name, data := range map[string][]byte{"game.mif": mif, "bin/game.mod": module, "bin/game.sig": []byte("unverified carrier signature")} {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	pkg, matched, err := Match(archive.Bytes())
	if err != nil || !matched {
		t.Fatalf("generic archive matched=%v err=%v", matched, err)
	}
	if len(pkg.ClassIDs) != 1 || pkg.ClassIDs[0] != 0x01023456 || pkg.Splash != nil {
		t.Fatalf("generic package = %+v", pkg)
	}
	if pkg.Authenticated {
		t.Fatal("generic package was reported as authenticated")
	}
}

func TestKnownModuleVeneerAcceptsOnlyBoundedARMBranchStubs(t *testing.T) {
	module := make([]byte, 0x700)
	binary.LittleEndian.PutUint32(module, 0xea0001a9) // B module+0x6ac.
	if !knownModuleVeneer(module) {
		t.Fatal("bounded ARM branch veneer was rejected")
	}

	for name, first := range map[string]uint32{
		"target before module": 0xeafffffd,
		"target after module":  0xea7fffff,
		"branch with link":     0xeb000000,
	} {
		t.Run(name, func(t *testing.T) {
			binary.LittleEndian.PutUint32(module, first)
			if knownModuleVeneer(module) {
				t.Fatalf("unsafe module veneer %#08x was accepted", first)
			}
		})
	}
}

func TestMatchAcceptsGenericSplitPackage(t *testing.T) {
	module := make([]byte, 8)
	binary.LittleEndian.PutUint32(module, 0xe92d400e)
	mif := make([]byte, 64)
	for offset, value := range map[int]uint32{0: 0x00010011, 4: 0x10001, 8: 32, 12: 8, 16: 40, 20: 1, 24: 48, 28: 16} {
		binary.LittleEndian.PutUint32(mif[offset:], value)
	}
	binary.LittleEndian.PutUint32(mif[40:], 48)
	binary.LittleEndian.PutUint32(mif[44:], 64)
	binary.LittleEndian.PutUint32(mif[48:], 0x01023456)

	writeArchive := func(files map[string][]byte) []byte {
		t.Helper()
		var archive bytes.Buffer
		writer := zip.NewWriter(&archive)
		for name, data := range files {
			entry, err := writer.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return archive.Bytes()
	}
	inner := writeArchive(map[string][]byte{
		"bin/game.mod": module,
		"bin/game.sig": []byte("unverified carrier signature"),
		"data.bar":     []byte("resource"),
	})
	outer := writeArchive(map[string][]byte{
		"game.mif":    mif,
		"payload.zip": inner,
	})
	pkg, matched, err := Match(outer)
	if err != nil || !matched {
		t.Fatalf("split archive matched=%v err=%v", matched, err)
	}
	if len(pkg.ClassIDs) != 1 || pkg.ClassIDs[0] != 0x01023456 || !bytes.Equal(pkg.Module, module) {
		t.Fatalf("split package = %+v", pkg)
	}
	if _, ok := pkg.Files["payload.zip"]; ok {
		t.Fatal("split package retained nested carrier ZIP")
	}
}

func TestOEMStrSizeHelperContract(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	address := heapBase + 0xc00
	call := func(pointer uint32) uint32 {
		t.Helper()
		if err := runtime.cpu.WriteRegister(cpu.RegisterR0, pointer); err != nil {
			t.Fatal(err)
		}
		if err := runtime.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
			t.Fatal(err)
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(helperMethodTrapBase + helperOEMStrSizeSlot*2 + 2)
		if err != nil || !handled {
			t.Fatalf("OEMSTRSIZE handled=%v err=%v", handled, err)
		}
		value, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if got := call(0); got != 0 {
		t.Fatalf("OEMSTRSIZE(NULL)=%d, want 0", got)
	}
	if err := runtime.cpu.WriteMemory(address, []byte{0}); err != nil {
		t.Fatal(err)
	}
	if got := call(address); got != 0 {
		t.Fatalf("OEMSTRSIZE(empty)=%d, want 0", got)
	}
	if err := runtime.cpu.WriteMemory(address, []byte("hello\x00")); err != nil {
		t.Fatal(err)
	}
	if got := call(address); got != 6 {
		t.Fatalf("OEMSTRSIZE(hello)=%d, want 6", got)
	}
}

func TestMIFApplicationClassIDAcceptsPrivateIDsAndRejectsServicesOrUnboundedRecords(t *testing.T) {
	metadata := loaderbrew.Metadata{IndexOffset: 32, IndexCount: 1, DataOffset: 40, DataSize: 8}
	data := make([]byte, 48)
	binary.LittleEndian.PutUint32(data[32:], 40)
	binary.LittleEndian.PutUint32(data[36:], 48)
	serviceClassIDs := []uint32{
		ShellClassID, DisplayClassID, HeapClassID, FileMgrClassID,
		OptionalDeviceClassID, KTFServiceClassID, SoundPlayerClassID,
		GraphicsClassID, Sound10ClassID, MemAStreamClassID, TAPIClassID,
		Net11ClassID, TextCtl10ClassID, IconViewCtl10ClassID,
		SoftKeyCtl10ClassID, MenuCtl10ClassID, DateCtl10ClassID,
		ClockCtl10ClassID, WinBMPClassID, BitmapClassID,
	}
	for _, classID := range serviceClassIDs {
		binary.LittleEndian.PutUint32(data[40:], classID)
		if _, ok := mifApplicationClassID(metadata, data); ok {
			t.Fatalf("service ClassID 0x%08x was accepted as an application ClassID", classID)
		}
	}
	for _, classID := range []uint32{0x26001000, 0x00456788} {
		binary.LittleEndian.PutUint32(data[40:], classID)
		if got, ok := mifApplicationClassID(metadata, data); !ok || got != classID {
			t.Fatalf("private ClassID 0x%08x parsed as 0x%08x ok=%v", classID, got, ok)
		}
	}
	binary.LittleEndian.PutUint32(data[40:], 0x01023456)
	binary.LittleEndian.PutUint32(data[36:], 52)
	if _, ok := mifApplicationClassID(metadata, data); ok {
		t.Fatal("out-of-bounds final MIF record was accepted")
	}
}

func TestLookupGuestFileUsesUniqueRelativeSuffix(t *testing.T) {
	runtime := &Runtime{files: map[string][]byte{"1234/data.bin": {1, 2, 3}}}
	data, name, ok := runtime.lookupGuestFile("Data.BIN")
	if !ok || name != "1234/data.bin" || !bytes.Equal(data, []byte{1, 2, 3}) {
		t.Fatalf("relative lookup data=%v name=%q ok=%v", data, name, ok)
	}
	runtime.files["other/data.bin"] = []byte{4}
	if _, _, ok := runtime.lookupGuestFile("data.bin"); ok {
		t.Fatal("ambiguous relative package path was accepted")
	}
}
