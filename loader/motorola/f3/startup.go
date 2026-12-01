package f3

import (
	"context"
	"fmt"

	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
)

const MaxStartupInstructions = romprobe.MaxInstructions

// StartupTrace reports the CPU stop and, for a rejected bus access, the
// instruction and access that ended the run.
type StartupTrace = romprobe.Result

// StartupFault describes a rejected bus access. Width is in bytes. Value is
// the little-endian value supplied by the CPU on a write.
type StartupFault = romprobe.Fault

// ProbeStartup runs the exact build from reset with only its code image mapped
// as ROM. The budget ranges from 1 through MaxStartupInstructions. Setup
// errors are returned directly. The result records CPU stops and faults.
func ProbeStartup(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64) (StartupTrace, error) {
	return probeStartupWithRegistry(ctx, set, pkg, BuiltinRegistry(), budget)
}

func probeStartupWithRegistry(ctx context.Context, set firmwareset.Set, pkg Package, registry Registry, budget uint64) (StartupTrace, error) {
	if ctx == nil || budget == 0 || budget > MaxStartupInstructions {
		return StartupTrace{}, fmt.Errorf("startup probe requires a context and a budget in 1..%d", MaxStartupInstructions)
	}
	if err := ctx.Err(); err != nil {
		return StartupTrace{}, err
	}
	image, err := ReconstructResetImageWithRegistry(set, pkg, registry)
	if err != nil {
		return StartupTrace{}, err
	}
	return romprobe.Run(ctx, []romprobe.Segment{{Address: image.LoadAddress, Bytes: image.Bytes}}, image.EntryAddress, budget)
}
