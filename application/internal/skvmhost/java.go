package skvmhost

import (
	"context"
	"errors"
	"fmt"
	"github.com/mirusu400/aram-core/application/internal/guestgeom"
	"image"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/quirkdb"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader/j2me"
	skloader "github.com/mirusu400/aram-core/loader/skvm"
	shared "github.com/mirusu400/aram-core/runtime"
	engine "github.com/mirusu400/aram-core/skvm"
)

// Application is the carrier-neutral Java host input. Installer-provided record
// stores are optional. J2ME never interprets SKT installer records as LGT data.
type Application struct {
	MainClass          string
	Properties         map[string]string
	Classes, Resources map[string][]byte
	RecordStores       []skloader.RecordStore
}

const j2meMachineStateMagic = "ARAMJ2M\x00"

// ErrUnsupportedProfile identifies a profile incompatible with the Java host.
// Application factories translate it to their public unsupported-source contract.
var ErrUnsupportedProfile = errors.New("unsupported Java profile")

func NewJ2ME(ctx context.Context, source machinecore.Source, pkg j2me.Package,
	size image.Point, sampleRate uint32, channels uint8) (*Machine, error) {
	return NewJ2MEWithGuestWidth(ctx, source, pkg, size, sampleRate, channels, guestgeom.Widening{}, "")
}

// NewJ2MEWithGuestWidth creates a J2ME guest with an optional wider handset canvas.
// fallbackFont names the handset face for guest text; empty keeps the default.
func NewJ2MEWithGuestWidth(ctx context.Context, source machinecore.Source, pkg j2me.Package,
	size image.Point, sampleRate uint32, channels uint8, widening guestgeom.Widening, fallbackFont string) (*Machine, error) {
	if source.ProfileID == j2me.LGTProfileID {
		size = lgtCanvas(source.SHA256, pkg, size)
	}
	return newJavaMachine(ctx, source, Application{MainClass: pkg.Descriptor.MainClass,
		Properties: pkg.Descriptor.Raw, Classes: pkg.Classes, Resources: pkg.Resources,
		RecordStores: pkg.RecordStores}, nil, size, sampleRate, channels, widening, false, fallbackFont)
}

// lgtCanvas picks an LGT MIDlet's canvas: package asset inference first,
// then an exact-package entry, then the display size the JAD declares.
func lgtCanvas(packageSHA256 string, pkg j2me.Package, size image.Point) image.Point {
	inferred := inferLGTFramebufferSize(size, pkg.Resources)
	if canvas, ok := quirkdb.LookupLGTCanvas(packageSHA256, pkg.Descriptor.MainClass, inferred.X, inferred.Y); ok {
		return image.Pt(canvas.Width, canvas.Height)
	}
	// MIDletX-LCD-Size names the display area the MIDlet was built for. 75
	// of the 105 LGT titles in the corpus declare 176,200, and on the
	// default 240x320 canvas they pick assets they do not ship or lay out
	// past their own tables: 테트리스2005 asks for intro2_2.png, its
	// 240x320 variant, finds nothing and draws a null image as soon as a
	// key starts the game; 화재진압119 stops at "Bad Download.". Only a
	// declaration narrower than the canvas inference left is applied, so a
	// title the inference or an exact entry already sized keeps its canvas.
	if declared, ok := lgtDeclaredLCDSize(pkg.Descriptor.Raw); ok && declared.X < inferred.X {
		return declared
	}
	return inferred
}

// lgtDeclaredLCDSize reads the JAD's "MIDletX-LCD-Size: width,height".
func lgtDeclaredLCDSize(properties map[string]string) (image.Point, bool) {
	value, ok := properties["MIDletX-LCD-Size"]
	if !ok {
		return image.Point{}, false
	}
	parts := strings.Split(value, ",")
	if len(parts) != 2 {
		return image.Point{}, false
	}
	var width, height int
	if _, err := fmt.Sscan(strings.TrimSpace(parts[0]), &width); err != nil {
		return image.Point{}, false
	}
	if _, err := fmt.Sscan(strings.TrimSpace(parts[1]), &height); err != nil {
		return image.Point{}, false
	}
	if width < 96 || width > 480 || height < 96 || height > 640 {
		return image.Point{}, false
	}
	return image.Pt(width, height), true
}

func inferLGTFramebufferSize(fallback image.Point, resources map[string][]byte) image.Point {
	// Some LGT MIDlets choose medium assets below 240 pixels and large assets
	// at 240 pixels. A package with only medium assets cannot render at 240.
	if fallback.X < 240 {
		return fallback
	}
	hasMedium := false
	for name := range resources {
		if strings.HasPrefix(name, "imgL/") || strings.HasPrefix(name, "logo/l_") {
			return fallback
		}
		if strings.HasPrefix(name, "imgM/") || strings.HasPrefix(name, "logo/m_") {
			hasMedium = true
		}
	}
	if hasMedium {
		return image.Pt(176, 220)
	}
	return fallback
}

func configureJavaIdentity(config *shared.Config, source machinecore.Source, legacy bool) (string, string, engine.NativePolicy, error) {
	if legacy {
		if source.ProfileID != "" && source.ProfileID != ProfileID {
			return "", "", 0, fmt.Errorf("%w: unsupported SKVM profile %q", ErrUnsupportedProfile, source.ProfileID)
		}
		config.Device.ProfileID = ProfileID
		config.Device.Carrier = "skt"
		return "skvm", skvmMachineStateMagic, engine.NativePolicySKT, nil
	}
	config.Device.ProfileID = j2me.ProfileID
	config.Device.WIPIVersion = ""
	config.Device.Carrier = "unknown"
	policy := engine.NativePolicyJ2ME
	switch source.ProfileID {
	case "", j2me.ProfileID:
	case j2me.LGTProfileID:
		config.Device.ProfileID = j2me.LGTProfileID
		config.Device.Carrier = "lgt"
		policy = engine.NativePolicyLGT
	default:
		return "", "", 0, fmt.Errorf("%w: unsupported J2ME profile %q", ErrUnsupportedProfile, source.ProfileID)
	}
	return "j2me", j2meMachineStateMagic, policy, nil
}

// SourceInfo reports Java identity without inventing ARM image/entry metadata.
// ReaderAt is intentionally omitted from this diagnostic contract.
func (m *Machine) SourceInfo() machinecore.Source {
	m.mu.Lock()
	defer m.mu.Unlock()
	return machinecore.Source{Name: m.source.Name, Size: m.source.Size, SHA256: m.source.SHA256, Format: m.runtimeID,
		ProfileID: m.services.Config.Device.ProfileID}
}
