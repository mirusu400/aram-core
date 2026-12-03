package application

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/skvmhost"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader"
	"github.com/mirusu400/aram-core/loader/brew"
	"github.com/mirusu400/aram-core/loader/gnex"
	"github.com/mirusu400/aram-core/loader/j2me"
)

func (f Factory) createJ2MEMachine(ctx context.Context, source machinecore.Source, data []byte) (machinecore.Machine, bool, error) {
	// This fallback follows SKVM, KTF and Raptor. Do not steal existing native,
	// GVM or Android archives merely because they also contain MIDlet metadata.
	if container, err := loader.InspectContainer(data); err == nil && len(container.Images) > 0 {
		return nil, false, nil
	}
	if _, err := gnex.Inspect(data); !errors.Is(err, gnex.ErrNotPackage) {
		return nil, false, nil
	}
	if _, err := brew.Inspect(data); !errors.Is(err, brew.ErrNotPackage) {
		return nil, false, nil
	}
	if _, android := loader.AndroidPackage(data); android {
		return nil, false, nil
	}
	pkg, err := j2me.Inspect(data)
	if errors.Is(err, j2me.ErrNotPackage) {
		return nil, false, nil
	}
	if errors.Is(err, j2me.ErrUnsupportedFeature) {
		return nil, true, fmt.Errorf("%w: inspect J2ME package: %w", ErrUnsupportedSource, err)
	}
	if err != nil {
		return nil, true, fmt.Errorf("inspect J2ME package: %w", err)
	}
	if source.ProfileID == "" {
		source.ProfileID = pkg.ProfileID
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if source.SHA256 != "" && !strings.EqualFold(source.SHA256, digest) {
		return nil, true, fmt.Errorf("load %q: SHA-256 mismatch: expected %s, got %s", source.Name, source.SHA256, digest)
	}
	source.SHA256 = digest
	machine, err := skvmhost.NewJ2MEWithGuestWidth(ctx, source, pkg, f.FramebufferSize, f.OutputSampleRate, f.OutputChannels, f.GuestWidthOverride, f.FallbackFont)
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
		return nil, true, fmt.Errorf("set J2ME wall clock: %w", err)
	}
	return machine, true, nil
}
