package application

import (
	"bytes"
	"context"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/wipi"
)

// cletGraphicsPointer is what the guest finds in the graphics table for name.
func cletGraphicsPointer(t *testing.T, machine *Machine, name string) uint32 {
	t.Helper()
	family := cletImportFamilies()[cletGraphicsPackage]
	for slot := range uint32(cletImportSlots) {
		if api, ok := wipi.Resolve(family, slot*4); ok && api.Name == name {
			pointer, err := machine.wipi.ReadU32(
				cletImportTableBase + (cletGraphicsPackage*cletImportSlots+slot)*4)
			check(t, err)
			return pointer
		}
	}
	t.Fatalf("%s has no slot", name)
	return 0
}

// cletGuestCall runs the function at pointer as guest code, and requires that
// it returns to its caller without stopping for the host.
func cletGuestCall(t *testing.T, machine *Machine, pointer uint32, args ...uint32) uint32 {
	t.Helper()
	check(t, machine.cpu.WriteRegister(cpu.RegisterSP, guest.DefaultStackBase+guest.DefaultStackSize-0x100))
	check(t, machine.cpu.WriteRegister(cpu.RegisterLR, guest.ReturnSentinel|1))
	for register, value := range args {
		check(t, machine.cpu.WriteRegister(uint32(register), value))
	}
	result := machine.cpu.Run(context.Background(), pointer&^1, cpu.ModeThumb, 64)
	check(t, result.Err)
	if result.Reason != cpu.StopBreakpoint || result.PC&^3 != guest.ReturnSentinel {
		t.Fatalf("%#x stopped at %#x: %v", pointer, result.PC, result.Reason)
	}
	value, err := machine.cpu.ReadRegister(cpu.RegisterR0)
	check(t, err)
	return value
}

// The guest-side colour conversions answer exactly what the host's do: for
// every pixel, for components outside a byte, and with null pointers. A title
// calls them for each pixel of an effect, so they must not stop for the host,
// also after a reset or a restored state.
func TestCletColourConversionsRunInTheGuest(t *testing.T) {
	machine := newSyntheticClet(t)
	check(t, machine.Start(context.Background()))

	const untouched = 0xdeadbeef
	out := guest.DefaultStackBase + guest.DefaultStackSize - 0x80
	components := func(convert func(args ...uint32) uint32, pixel uint32, null int) [4]uint32 {
		t.Helper()
		args := []uint32{pixel, out, out + 4, out + 8}
		for index := range 3 {
			check(t, machine.wipi.WriteU32(out+uint32(index)*4, untouched))
			if null>>index&1 != 0 {
				args[index+1] = 0
			}
		}
		result := [4]uint32{convert(args...)}
		for index := range 3 {
			value, err := machine.wipi.ReadU32(out + uint32(index)*4)
			check(t, err)
			result[index+1] = value
		}
		return result
	}
	compare := func(pixelStep uint32) {
		t.Helper()
		toPixel := cletGraphicsPointer(t, machine, "MC_grpGetPixelFromRGB")
		toRGB := cletGraphicsPointer(t, machine, "MC_grpGetRGBFromPixel")
		guestRGB := func(args ...uint32) uint32 { return cletGuestCall(t, machine, toRGB, args...) }
		hostRGB := func(args ...uint32) uint32 {
			return cletCall(t, machine, "MC_grpGetRGBFromPixel", args...)
		}
		for pixel := uint32(0); pixel < 1<<16; pixel += pixelStep {
			// Bits above the pixel must not leak into it, and the null
			// combinations rotate through the pixels.
			spelled, null := pixel|pixel*0x9e37<<16, int(pixel/pixelStep%8)
			got, want := components(guestRGB, spelled, null), components(hostRGB, spelled, null)
			if got != want {
				t.Fatalf("pixel %#x null %03b: guest %#x, host %#x", spelled, null, got, want)
			}
		}
		for value := uint32(0); value < 1<<10; value++ {
			for _, rgb := range [][3]uint32{
				{value, 0, 0}, {0, value, 0}, {0, 0, value},
				{value * 0x01010101, value * 0x9e3779b9, ^value},
			} {
				got := cletGuestCall(t, machine, toPixel, rgb[:]...)
				want := cletCall(t, machine, "MC_grpGetPixelFromRGB", rgb[:]...)
				if got != want {
					t.Fatalf("rgb %#x: guest %#x, host %#x", rgb, got, want)
				}
			}
		}
	}
	compare(1)

	// A state from a build without the routines brings back a page that does
	// not have them.
	erase := func() {
		t.Helper()
		check(t, machine.cpu.WriteMemory(cletColourRoutines, make([]byte, 0x100)))
	}
	erase()
	var saved bytes.Buffer
	check(t, machine.SaveState(&saved))
	check(t, machine.LoadState(bytes.NewReader(saved.Bytes())))
	compare(251)
	erase()
	check(t, machine.Reset(context.Background()))
	check(t, machine.Start(context.Background()))
	compare(251)
}
