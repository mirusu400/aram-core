package brewrt

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// A library that clears its receive buffer after ISHELL_SendEvent must have
// its event handled before the call returns.
func TestShellSendEventHandlesEventBeforeReturning(t *testing.T) {
	module := make([]byte, 28)
	for index, word := range []uint32{
		0xe59f4010, 0xe5841000, 0xe5842004, 0xe5843008, // ldr r4, =outputAddr; store r1-r3
		0xe3a00001, 0xe12fff1e, outputAddr, // return TRUE
	} {
		binary.LittleEndian.PutUint32(module[index*4:], word)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtime.appletObject = heapBase
	runtime.activeClassID = 0x01012b00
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
	binary.LittleEndian.PutUint32(encoded[0:4], 0x194)
	binary.LittleEndian.PutUint32(encoded[4:8], 0x030024d8)
	if err := runtime.cpu.WriteMemory(stack, encoded[0:8]); err != nil {
		t.Fatal(err)
	}
	callerReturn := uint32(moduleBase + 0x40)
	for register, value := range map[uint32]uint32{
		cpu.RegisterR1: 0, // ISHELL_SendEvent
		cpu.RegisterR2: runtime.activeClassID,
		cpu.RegisterR3: 0x7001,
		cpu.RegisterR4: 0x44444444,
		cpu.RegisterSP: stack,
		cpu.RegisterLR: callerReturn,
	} {
		if err := runtime.cpu.WriteRegister(register, value); err != nil {
			t.Fatal(err)
		}
	}
	handled, pc, _, err := runtime.handleAppletMethodTrap(shellMethodTrapBase + 21*2 + 2)
	if err != nil || !handled || pc != callerReturn {
		t.Fatalf("SendEvent handled=%v pc=0x%08x err=%v", handled, pc, err)
	}
	if len(runtime.postedEvents) != 0 {
		t.Fatalf("SendEvent queued %d events", len(runtime.postedEvents))
	}
	result := make([]byte, 12)
	if err := runtime.cpu.ReadMemory(outputAddr, result); err != nil {
		t.Fatal(err)
	}
	if event, wParam, dwParam := binary.LittleEndian.Uint32(result[0:4]), binary.LittleEndian.Uint32(result[4:8]), binary.LittleEndian.Uint32(result[8:12]); event != 0x7001 || wParam != 0x194 || dwParam != 0x030024d8 {
		t.Fatalf("handled event 0x%x wParam 0x%x dwParam 0x%x", event, wParam, dwParam)
	}
	for register, want := range map[uint32]uint32{
		cpu.RegisterR0: 1,
		cpu.RegisterR4: 0x44444444,
		cpu.RegisterSP: stack,
		cpu.RegisterLR: callerReturn,
	} {
		if got, err := runtime.cpu.ReadRegister(register); err != nil || got != want {
			t.Fatalf("r%d = 0x%08x, want 0x%08x (%v)", register, got, want, err)
		}
	}
	if runtime.guestContext != nil || runtime.sentEventDepth != 0 {
		t.Fatal("nested event state leaked")
	}
	if err := runtime.RunCallbacks(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
}
