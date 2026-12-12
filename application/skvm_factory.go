package application

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/skvmhost"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader/j2me"
	"github.com/mirusu400/aram-core/loader/ktf"
	"github.com/mirusu400/aram-core/loader/raptor"
	skloader "github.com/mirusu400/aram-core/loader/skvm"
)

func (f Factory) createSKVMMachine(
	ctx context.Context,
	input *applicationInput,
) (machinecore.Machine, bool, error) {
	if err := input.read(ctx); err != nil {
		return nil, true, err
	}
	source, data := input.source, input.data
	if len(data) < 4 || data[0] != 'P' || data[1] != 'K' {
		return nil, false, nil
	}
	// Preserve the established native-package precedence. Exact KTF or Raptor
	// packages continue through Machine.Load; only an unclaimed ZIP reaches
	// the SKVM probe.
	if _, inspectErr := input.ktf.inspect(data, ktf.Inspect); inspectErr == nil ||
		nativeKTFDiagnostic(inspectErr) {
		return nil, false, nil
	}
	if _, inspectErr := input.raptor.inspect(data, raptor.Inspect); inspectErr == nil ||
		nativeRaptorDiagnostic(inspectErr) {
		return nil, false, nil
	}
	// A standalone JAR can have a legacy descriptor layout accepted by
	// J2ME after checking its central-directory CRC. Only take this path
	// after a successful J2ME parse and with no competing package markers.
	var java packageProbe[j2me.Package]
	if standaloneJARCandidate(data) {
		if _, err := java.inspect(data, j2me.Inspect); err == nil {
			return f.createJ2MEMachine(ctx, input, &java)
		}
	}
	pkg, err := skloader.Inspect(data)
	if errors.Is(err, skloader.ErrNotPackage) {
		return f.createJ2MEMachine(ctx, input, &java)
	}
	var formatErr *skloader.FormatError
	if errors.As(err, &formatErr) &&
		formatErr.Path == "archive" &&
		strings.HasPrefix(formatErr.Reason, "invalid ZIP:") {
		// A corrupt outer ZIP has not supplied enough evidence to claim the
		// package as SKVM. Preserve the established native/generic probing
		// result so an ordinary or unsupported Java archive is not
		// misclassified as a malformed SKVM distribution.
		return nil, false, nil
	}
	if err != nil {
		return nil, true, fmt.Errorf("inspect SKVM package: %w", err)
	}
	machine, err := skvmhost.NewWithGuestWidth(
		ctx,
		source,
		pkg,
		f.FramebufferSize,
		f.OutputSampleRate,
		f.OutputChannels,
		f.guestWidening(),
		f.FallbackFont,
	)
	if errors.Is(err, skvmhost.ErrUnsupportedProfile) {
		return nil, true, fmt.Errorf("%w: %w", ErrUnsupportedSource, err)
	}
	if err != nil {
		return nil, true, err
	}
	machine.Services().RankingExchange = f.RankingExchange
	machine.Services().SocketExchange = f.SocketExchange
	machine.Services().HTTPRoutes = f.HTTPRoutes
	if err := machine.SetWallEpoch(f.WallEpochMillis); err != nil {
		return nil, true, fmt.Errorf("set SKVM wall clock: %w", err)
	}
	return machine, true, nil
}

func nativeKTFDiagnostic(err error) bool {
	if err == nil || errors.Is(err, ktf.ErrNotPackage) {
		return false
	}
	var formatErr *ktf.FormatError
	return !errors.As(err, &formatErr) ||
		formatErr.Path != "archive" ||
		!strings.HasPrefix(formatErr.Reason, "invalid ZIP:")
}

func nativeRaptorDiagnostic(err error) bool {
	if err == nil || errors.Is(err, raptor.ErrNotPackage) {
		return false
	}
	var formatErr *raptor.FormatError
	return !errors.As(err, &formatErr) ||
		formatErr.Path != "archive" ||
		!strings.HasPrefix(formatErr.Reason, "invalid ZIP:")
}
