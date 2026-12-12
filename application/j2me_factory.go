package application

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/skvmhost"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader"
	"github.com/mirusu400/aram-core/loader/brew"
	"github.com/mirusu400/aram-core/loader/gnex"
	"github.com/mirusu400/aram-core/loader/j2me"
)

func (f Factory) createJ2MEMachine(ctx context.Context, input *applicationInput, java *packageProbe[j2me.Package]) (machinecore.Machine, bool, error) {
	source, data := input.source, input.data
	// This fallback follows SKVM, KTF and Raptor. Do not steal existing native,
	// GVM or Android archives merely because they also contain MIDlet metadata.
	if container, err := input.container.inspect(data, loader.InspectContainer); err == nil && len(container.Images) > 0 {
		return nil, false, nil
	}
	if !java.checked || java.err != nil {
		if _, err := input.gnex.inspect(data, gnex.Inspect); !errors.Is(err, gnex.ErrNotPackage) {
			return nil, false, nil
		}
		if _, err := brew.Inspect(data); !errors.Is(err, brew.ErrNotPackage) {
			return nil, false, nil
		}
	}
	if _, android := loader.AndroidPackage(data); android {
		return nil, false, nil
	}
	pkg, err := java.inspect(data, j2me.Inspect)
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
	machine, err := skvmhost.NewJ2MEWithGuestWidth(ctx, source, pkg, f.FramebufferSize, f.OutputSampleRate, f.OutputChannels, f.guestWidening(), f.FallbackFont)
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

// standaloneJARCandidate inspects directory metadata only. Ambiguous or
// malformed archives retain the original loader order and diagnostics.
func standaloneJARCandidate(data []byte) bool {
	if !bytes.HasPrefix(data, []byte("PK\x03\x04")) || len(data) > j2me.MaxArchiveSize {
		return false
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) > j2me.MaxArchiveEntries {
		return false
	}
	manifest := false
	for _, member := range zr.File {
		name := strings.ReplaceAll(member.Name, "\\", "/")
		ext := path.Ext(name)
		if strings.EqualFold(ext, ".msd") || strings.EqualFold(ext, ".sgs") ||
			strings.EqualFold(ext, ".mif") || strings.EqualFold(ext, ".daf") {
			return false
		}
		if strings.EqualFold(name, "META-INF/MANIFEST.MF") {
			manifest = true
		}
	}
	return manifest
}
