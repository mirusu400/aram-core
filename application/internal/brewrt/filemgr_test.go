package brewrt

import (
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// fileMgrCall invokes one IFileMgr vtable slot with a NUL-terminated path in
// r1 and the given extra argument in r2, and returns r0.
func fileMgrCall(t *testing.T, r *Runtime, slot uint32, path string, r2 uint32) uint32 {
	t.Helper()
	const pathAddress = heapBase + 0x100
	if err := r.cpu.WriteMemory(pathAddress, append([]byte(path), 0)); err != nil {
		t.Fatal(err)
	}
	for register, value := range map[uint32]uint32{
		cpu.RegisterR0: fileMgrObject,
		cpu.RegisterR1: pathAddress,
		cpu.RegisterR2: r2,
		cpu.RegisterLR: returnTrap | 1,
	} {
		if err := r.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, _, _, err := r.handleAppletMethodTrap(fileMgrTrapBase + slot*2 + 2)
	if err != nil || !handled {
		t.Fatalf("IFileMgr slot %d (%q): handled=%t err=%v", slot, path, handled, err)
	}
	result, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestFileMgrGetLastErrorTracksFileOperations(t *testing.T) {
	r := newSyntheticRuntime(t)
	r.files["present.bin"] = []byte("data")
	const (
		openFile, getInfo, remove, test, freeSpace, lastError = 2, 3, 4, 7, 8, 9
		readOnly                                              = 1
	)
	lastErr := func() uint32 { return fileMgrCall(t, r, lastError, "", 0) }

	if got := fileMgrCall(t, r, openFile, "absent.bin", readOnly); got != 0 {
		t.Fatalf("missing OpenFile returned object %#x", got)
	}
	if got := lastErr(); got != brewEFileNoExists {
		t.Fatalf("GetLastError after missing OpenFile = %#x, want EFILENOEXISTS", got)
	}
	if got := lastErr(); got != brewEFileNoExists {
		t.Fatalf("repeated GetLastError = %#x, want the retained error", got)
	}

	file := fileMgrCall(t, r, openFile, "present.bin", readOnly)
	if file == 0 {
		t.Fatal("present OpenFile returned null")
	}
	if got := lastErr(); got != 0 {
		t.Fatalf("GetLastError after successful OpenFile = %#x, want SUCCESS", got)
	}
	if got := fileMgrCall(t, r, remove, "present.bin", 0); got == 0 {
		t.Fatal("Remove deleted a file that is still open")
	}
	if got := lastErr(); got != brewEFileOpen {
		t.Fatalf("GetLastError after Remove of an open file = %#x, want EFILEOPEN", got)
	}

	if got := fileMgrCall(t, r, test, "absent.bin", 0); got == 0 {
		t.Fatal("missing Test returned success")
	}
	if got := lastErr(); got != brewEFileNoExists {
		t.Fatalf("GetLastError after missing Test = %#x, want EFILENOEXISTS", got)
	}
	if got := fileMgrCall(t, r, getInfo, "absent.bin", heapBase+0x200); got == 0 {
		t.Fatal("missing GetInfo returned success")
	}
	if got := lastErr(); got != brewEFileNoExists {
		t.Fatalf("GetLastError after missing GetInfo = %#x, want EFILENOEXISTS", got)
	}
	if got := fileMgrCall(t, r, getInfo, "present.bin", 0); got == 0 {
		t.Fatal("GetInfo without an output buffer returned success")
	}
	if got := lastErr(); got != brewEBadParm {
		t.Fatalf("GetLastError after GetInfo without output = %#x, want EBADPARM", got)
	}
	if got := fileMgrCall(t, r, freeSpace, "", 0); got == 0 {
		t.Fatal("GetFreeSpace returned zero bytes")
	}
	if got := lastErr(); got != 0 {
		t.Fatalf("GetLastError after GetFreeSpace = %#x, want SUCCESS", got)
	}
}

func TestFileMgrRmDirRemovesOnlyEmptyCreatedDirectories(t *testing.T) {
	r := newSyntheticRuntime(t)
	const mkDir, rmDir, test, lastError = 5, 6, 7, 9
	lastErr := func() uint32 { return fileMgrCall(t, r, lastError, "", 0) }

	if got := fileMgrCall(t, r, rmDir, "save", 0); got == 0 {
		t.Fatal("RmDir removed a directory that does not exist")
	}
	if got := lastErr(); got != brewEFileNoExists {
		t.Fatalf("GetLastError after missing RmDir = %#x, want EFILENOEXISTS", got)
	}
	if got := fileMgrCall(t, r, mkDir, "fs:/~/save", 0); got != 0 {
		t.Fatalf("MkDir returned %d, want SUCCESS", got)
	}
	if got := fileMgrCall(t, r, mkDir, "save", 0); got == 0 {
		t.Fatal("duplicate MkDir succeeded")
	}
	if got := lastErr(); got != brewEFileExists {
		t.Fatalf("GetLastError after duplicate MkDir = %#x, want EFILEEXISTS", got)
	}
	if got := fileMgrCall(t, r, mkDir, "save/child", 0); got != 0 {
		t.Fatalf("nested MkDir returned %d, want SUCCESS", got)
	}
	if got := fileMgrCall(t, r, rmDir, "save", 0); got == 0 {
		t.Fatal("RmDir removed a directory that still holds a directory")
	}
	if got := lastErr(); got != brewEDirNotEmpty {
		t.Fatalf("GetLastError after RmDir of a non-empty directory = %#x, want EDIRNOTEMPTY", got)
	}
	if got := fileMgrCall(t, r, rmDir, "save/child/", 0); got != 0 {
		t.Fatalf("RmDir of the child returned %d, want SUCCESS", got)
	}

	r.files["save/slot1.dat"] = []byte{1}
	if got := fileMgrCall(t, r, rmDir, "save", 0); got == 0 {
		t.Fatal("RmDir removed a directory that still holds a file")
	}
	delete(r.files, "save/slot1.dat")
	if got := fileMgrCall(t, r, rmDir, "save", 0); got != 0 {
		t.Fatalf("RmDir of the emptied parent returned %d, want SUCCESS", got)
	}
	if got := lastErr(); got != 0 {
		t.Fatalf("GetLastError after RmDir = %#x, want SUCCESS", got)
	}
	if got := fileMgrCall(t, r, test, "save", 0); got == 0 {
		t.Fatal("Test still finds the removed directory")
	}
}
