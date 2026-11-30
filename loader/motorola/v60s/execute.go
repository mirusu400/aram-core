package v60s

import (
	"context"
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
)

const loadChunkBytes = 1 << 20

// Load maps the normalized flat JTAG image into an application backend and copies
// the original bytes unchanged. It does not install MMIO, hooks, patches, or
// execution traps. The backend API has no post-load protection operation, so
// the private mapping remains writable as well as readable/executable.
func (i JTAGImage) Load(backend cpu.Backend) error {
	if backend == nil {
		return fmt.Errorf("load Motorola JTAG image: nil CPU backend")
	}
	if i.Size() <= 0 || i.Size() > int64(^uint32(0)) {
		return fmt.Errorf("load Motorola JTAG image: %w", ErrInvalidLayout)
	}
	permissions := cpu.PermissionRead | cpu.PermissionWrite | cpu.PermissionExecute
	if err := backend.Map(i.mappingAddress, uint32(i.Size()), permissions); err != nil {
		return fmt.Errorf("map Motorola JTAG image: %w", err)
	}
	buffer := make([]byte, loadChunkBytes)
	for offset := int64(0); offset < i.Size(); {
		count := min(int64(len(buffer)), i.Size()-offset)
		chunk := buffer[:int(count)]
		if _, err := i.piece.ReadAt(chunk, offset); err != nil {
			return fmt.Errorf("read Motorola JTAG image at 0x%x: %w", offset, err)
		}
		if err := backend.WriteMemory(i.mappingAddress+uint32(offset), chunk); err != nil {
			return fmt.Errorf("write Motorola JTAG image at 0x%x: %w", offset, err)
		}
		offset += count
	}
	return nil
}

// ExecuteResetInstruction retires exactly the original reset-vector
// instruction. The resulting PC must equal the statically decoded target.
// Continuing beyond this proof boundary requires a device-specific bus model.
func (i JTAGImage) ExecuteResetInstruction(ctx context.Context, backend cpu.Backend) (cpu.Result, error) {
	if ctx == nil {
		return cpu.Result{}, fmt.Errorf("execute Motorola reset vector: nil context")
	}
	if err := i.Load(backend); err != nil {
		return cpu.Result{}, err
	}
	result := backend.Run(ctx, i.resetAddress, cpu.ModeARM, 1)
	if result.Err != nil || result.Reason != cpu.StopBudget || result.Instructions != 1 || result.PC != i.resetTarget {
		return result, fmt.Errorf(
			"execute Motorola reset vector: reason=%d instructions=%d pc=0x%x target=0x%x: %v",
			result.Reason, result.Instructions, result.PC, i.resetTarget, result.Err,
		)
	}
	return result, nil
}
