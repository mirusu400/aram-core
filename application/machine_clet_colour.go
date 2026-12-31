package application

import (
	"encoding/binary"
	"fmt"

	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/wipi"
)

// cletColourRoutines is where the colour conversions' guest code lives, in
// the executable trampoline page behind every stub.
const cletColourRoutines = wipi.TrampolineBase + 0x8000

// cletPixelFromRGB is MC_grpGetPixelFromRGB(red, green, blue) for the RGB565
// screen a Clet has.
var cletPixelFromRGB = []uint16{
	0x0600, // lsls r0, r0, #24
	0x0ec0, // lsrs r0, r0, #27
	0x02c0, // lsls r0, r0, #11
	0x0609, // lsls r1, r1, #24
	0x0e89, // lsrs r1, r1, #26
	0x0149, // lsls r1, r1, #5
	0x4308, // orrs r0, r1
	0x0612, // lsls r2, r2, #24
	0x0ed2, // lsrs r2, r2, #27
	0x4310, // orrs r0, r2
	0x4770, // bx   lr
}

// cletRGBFromPixel is MC_grpGetRGBFromPixel(pixel, *red, *green, *blue) for
// the same screen. A null pointer skips its component, and the pixel is
// returned as it came.
var cletRGBFromPixel = []uint16{
	0xb430, // push {r4, r5}
	0x2900, // cmp  r1, #0
	0xd005, // beq  green
	0x0404, // lsls r4, r0, #16
	0x0ee4, // lsrs r4, r4, #27
	0x00e5, // lsls r5, r4, #3
	0x08a4, // lsrs r4, r4, #2
	0x432c, // orrs r4, r5
	0x600c, // str  r4, [r1]
	0x2a00, // green: cmp r2, #0
	0xd005, // beq  blue
	0x0544, // lsls r4, r0, #21
	0x0ea4, // lsrs r4, r4, #26
	0x00a5, // lsls r5, r4, #2
	0x0924, // lsrs r4, r4, #4
	0x432c, // orrs r4, r5
	0x6014, // str  r4, [r2]
	0x2b00, // blue: cmp r3, #0
	0xd005, // beq  done
	0x06c4, // lsls r4, r0, #27
	0x0ee4, // lsrs r4, r4, #27
	0x00e5, // lsls r5, r4, #3
	0x08a4, // lsrs r4, r4, #2
	0x432c, // orrs r4, r5
	0x601c, // str  r4, [r3]
	0xbc30, // done: pop {r4, r5}
	0x4770, // bx   lr
}

// installColourRoutines writes the two colour conversions as guest code and
// returns their entry points by API name.
//
// A title that fades or tints part of its screen calls both for every pixel,
// frame after frame: White Day's dialogue scenes made 57,600 calls a frame,
// and leaving the guest for each one took longer than the frame lasts. On a
// handset these are plain functions, and here they need nothing but their
// arguments, so the guest runs them itself. The calls no longer pass the
// host, so they are absent from the API counters.
func installColourRoutines(backend cpu.Backend, runtime *wipirt.Runtime) (map[string]uint32, error) {
	if runtime.ScreenBitsPerPixel() != 16 {
		return nil, nil
	}
	entries := make(map[string]uint32, 2)
	address := cletColourRoutines
	for _, routine := range []struct {
		name string
		code []uint16
	}{
		{"MC_grpGetPixelFromRGB", cletPixelFromRGB},
		{"MC_grpGetRGBFromPixel", cletRGBFromPixel},
	} {
		encoded := make([]byte, 0, len(routine.code)*2)
		for _, instruction := range routine.code {
			encoded = binary.LittleEndian.AppendUint16(encoded, instruction)
		}
		if err := backend.WriteMemory(address, encoded); err != nil {
			return nil, fmt.Errorf("install %s: %w", routine.name, err)
		}
		entries[routine.name] = address | 1
		address += uint32(len(encoded)+15) &^ 15
	}
	return entries, nil
}
