package motorola

import (
	"context"
	"fmt"

	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
)

const MaxStartupInstructions = romprobe.MaxInstructions

// StartupTrace contains the CPU stop and, for a rejected bus access, its originating instruction.
type StartupTrace = romprobe.Result

type StartupFault = romprobe.Fault

// ProbeStartup executes the reset prefix of a recognized S-record build. The
// caller obtains pkg from Inspect. Each call starts at the S-record entry with
// just its sparse segments mapped as ROM. CPU.Err describes execution faults;
// the separate error reports setup failures.
func ProbeStartup(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64) (StartupTrace, error) {
	if ctx == nil || budget == 0 || budget > MaxStartupInstructions {
		return StartupTrace{}, fmt.Errorf("startup probe requires a context and a budget in 1..%d", MaxStartupInstructions)
	}
	if err := ctx.Err(); err != nil {
		return StartupTrace{}, err
	}
	if _, err := BuiltinRegistry().Match(pkg); err != nil {
		return StartupTrace{}, err
	}
	image, err := Normalize(set, pkg)
	if err != nil {
		return StartupTrace{}, err
	}
	segments := make([]romprobe.Segment, len(image.Segments))
	for i, segment := range image.Segments {
		segments[i] = romprobe.Segment(segment)
	}
	return romprobe.Run(ctx, segments, image.EntryAddress, budget)
}
