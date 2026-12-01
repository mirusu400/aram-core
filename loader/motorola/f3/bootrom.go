package f3

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/system"
)

const (
	BootVectorSize = 8 * 4
	BootROMSize    = 64 << 10
)

// BootBoardWithBootROM accepts a caller-supplied LoCosto vector capture or
// 64 KiB chip ROM image in addition to the required F3 release pair. The
// firmware-visible vector page has two read-only aliases. The secure ROM
// subroutines beyond the supplied vectors are outside this board model.
func BootBoardWithBootROM(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64, rom []byte) (BoardResult, error) {
	if err := validateBootVectors(rom); err != nil {
		return BoardResult{}, err
	}
	return bootBoard(ctx, set, pkg, budget, rom[:BootVectorSize])
}

func validateBootVectors(rom []byte) error {
	if len(rom) != BootVectorSize && len(rom) != BootROMSize {
		return fmt.Errorf("LoCosto vector input must be %d or %d bytes", BootVectorSize, BootROMSize)
	}
	reset := binary.LittleEndian.Uint32(rom)
	target := 8 + (int32(reset<<8) >> 6)
	if reset>>24 != 0xea || target < BootVectorSize || target >= BootROMSize {
		return fmt.Errorf("invalid LoCosto reset vector %#08x", reset)
	}
	// TI SWPU092J §30.4.6: exception vectors redirect to internal SRAM
	// with ADD pc, pc, #0x08000000. ARM immediates have equivalent encodings.
	for i := 4; i < BootVectorSize; i += 4 {
		instr := binary.LittleEndian.Uint32(rom[i:])
		imm := bits.RotateLeft32(instr&0xff, -2*int(instr>>8&15))
		if instr&0xfffff000 != 0xe28ff000 || imm != 0x08000000 {
			return fmt.Errorf("invalid LoCosto exception vector at %#x", i)
		}
	}
	return nil
}

func mapBootVectors(bus *system.Bus, vectors []byte) error {
	if len(vectors) == 0 {
		return nil
	}
	if err := bus.MapROM("locosto-boot-vectors", 0, vectors); err != nil {
		return err
	}
	return bus.MapROM("locosto-boot-vectors-alias", 0x09000000, vectors)
}

// SWPU092J §30.4.6 and table 30-8 specify all seven exception instructions
// as ADD pc, pc, #0x08000000. ARM has several equivalent encodings for that
// constant. When no chip capture is mapped, supply an equivalent instruction
// only to the ARM fetch port. Data reads must still obtain the original bytes.
func fetchExceptionVector(addr uint32, dst []byte, perm cpu.Permissions, readErr error) error {
	if perm != cpu.PermissionExecute || len(dst) != 4 || addr&3 != 0 || !errors.Is(readErr, cpu.ErrInvalidAddress) {
		return readErr
	}
	if addr >= 0x09000000 {
		addr -= 0x09000000
	}
	if addr < 4 || addr >= BootVectorSize {
		return readErr
	}
	binary.LittleEndian.PutUint32(dst, 0xe28ff302)
	return nil
}
