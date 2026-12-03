package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	raptorrt "github.com/mirusu400/aram-core/application/internal/raptor"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	"image"
	"image/color"
	"image/draw"
	"io"
	"sort"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/application/internal/minigame"
	"github.com/mirusu400/aram-core/application/internal/quirkdb"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/gnex32"
	"github.com/mirusu400/aram-core/loader"
	"github.com/mirusu400/aram-core/loader/brew"
	"github.com/mirusu400/aram-core/loader/daf"
	"github.com/mirusu400/aram-core/loader/eads"
	"github.com/mirusu400/aram-core/loader/gnex"
	"github.com/mirusu400/aram-core/loader/ktf"
	"github.com/mirusu400/aram-core/loader/raptor"
	"github.com/mirusu400/aram-core/wipi"
)

func (m *Machine) Load(ctx context.Context, source machinecore.Source) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return cpu.ErrClosed
	}
	if m.state != machinecore.StateEmpty {
		return fmt.Errorf("load from %s: %w", m.state, ErrInvalidState)
	}
	defer m.attachNetworkProviders()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := source.Validate(); err != nil {
		return fmt.Errorf("load application: %w", err)
	}
	if source.Size > maxApplicationSize {
		return fmt.Errorf("load %q: source size %d exceeds limit", source.Name, source.Size)
	}

	data, err := io.ReadAll(io.NewSectionReader(source.ReaderAt, 0, source.Size))
	if err != nil {
		return fmt.Errorf("read application at offset 0x0: %w", err)
	}
	if int64(len(data)) != source.Size {
		return fmt.Errorf("read application at offset 0x%x: %w", len(data), io.ErrUnexpectedEOF)
	}
	digest := sha256.Sum256(data)
	actualSHA256 := hex.EncodeToString(digest[:])
	if source.SHA256 != "" && !strings.EqualFold(source.SHA256, actualSHA256) {
		return fmt.Errorf(
			"load %q: SHA-256 mismatch: expected %s, got %s",
			source.Name,
			source.SHA256,
			actualSHA256,
		)
	}
	source.SHA256 = actualSHA256
	if profile, ok := quirkdb.LookupKTFBareJARProfile(actualSHA256); ok {
		ktfPackage, inspectErr := ktf.InspectBareJAR(data, ktf.Descriptor{
			AID:           profile.AID,
			PID:           profile.PID,
			MainClass:     profile.MainClass,
			DisplayWidth:  profile.DisplayWidth,
			DisplayHeight: profile.DisplayHeight,
		})
		if inspectErr != nil {
			return fmt.Errorf("inspect recognized bare KTF WIPI JAR: %w", inspectErr)
		}
		return m.loadKTF(ctx, source, ktfPackage)
	}
	ktfPackage, ktfErr := ktf.Inspect(data)
	if ktfErr == nil {
		return m.loadKTF(ctx, source, ktfPackage)
	}
	if errors.Is(ktfErr, ktf.ErrProtectedContent) {
		return fmt.Errorf(
			"%w: inspect KTF WIPI package: %v",
			ErrUnsupportedSource,
			ktfErr,
		)
	}
	if !errors.Is(ktfErr, ktf.ErrNotPackage) {
		var formatErr *ktf.FormatError
		if !errors.As(ktfErr, &formatErr) ||
			formatErr.Path != "archive" ||
			!strings.HasPrefix(formatErr.Reason, "invalid ZIP:") {
			return fmt.Errorf("inspect KTF WIPI package: %w", ktfErr)
		}
	}
	raptorPackage, raptorErr := raptor.Inspect(data)
	if raptorErr == nil {
		return m.loadRaptor(ctx, source, raptorPackage)
	}
	if !errors.Is(raptorErr, raptor.ErrNotPackage) {
		var formatErr *raptor.FormatError
		if !errors.As(raptorErr, &formatErr) ||
			formatErr.Path != "archive" ||
			!strings.HasPrefix(formatErr.Reason, "invalid ZIP:") {
			return fmt.Errorf("inspect Raptor WIPI-C package: %w", raptorErr)
		}
	}
	dafPackage, dafErr := daf.Inspect(data)
	if dafErr == nil {
		return m.loadDAF(ctx, source, dafPackage)
	}
	if !errors.Is(dafErr, daf.ErrNotPackage) {
		return fmt.Errorf("inspect SKT WIPI-C package: %w", dafErr)
	}
	container, err := loader.InspectContainer(data)
	if err != nil || len(container.Images) == 0 {
		// An SKT GNEX (SinjiSoft GVM) title is a ZIP too, and its .SGS
		// payload has no ABHS/EADS records for InspectContainer to find, so
		// it also lands here. The factory starts exact-hash GVM 1/2
		// titles earlier; other packages, including GNEX version 4,
		// reach this recognition-only fallback.
		gnexPackage, gnexErr := gnex.Inspect(data)
		if gnexErr == nil {
			if gnexPackage.Header.FormatVersion == 4 {
				image, decodeErr := gnex.DecodeGNEX32Image(gnexPackage.SGS)
				if decodeErr != nil {
					return fmt.Errorf("inspect GNEX32 execution image: %w", decodeErr)
				}
				_, preflightErr := gnex32.Preflight(image)
				reason := fmt.Sprintf(
					"%q is a structurally valid GNEX32 title (%q, SHA-256 %s), but no qualified compatibility profile establishes its device and media behavior",
					source.Name, gnexPackage.Header.Title, actualSHA256,
				)
				if preflightErr != nil {
					reason += fmt.Sprintf("; opcode/service/media capability preflight failed: %v", preflightErr)
				} else {
					reason += "; opcode/service/media capability preflight passed"
				}
				return &UnsupportedPlatformError{
					Kind:      loader.KindGNEX,
					ProfileID: GNEX32UnqualifiedProfileID,
					Reason:    reason,
				}
			}
			return &UnsupportedPlatformError{
				Kind:      loader.KindGNEX,
				ProfileID: "gvm-container-v1/skt/generic",
				Reason: fmt.Sprintf("%q is an SKT GNEX title (%q); %s",
					source.Name, gnexPackage.Header.Title,
					"ARAM recognizes SinjiSoft GVM packages but does not yet execute this GVM bytecode"),
			}
		}
		// An Android package is a ZIP too, so it survives every WIPI loader
		// above and lands here. Say what it is instead of reporting the last
		// container scan's "no valid ABHS or EADS records", which reads as a
		// broken WIPI title rather than a file this emulator never runs.
		if wrapped, android := loader.AndroidPackage(data); android {
			relation := "is"
			if wrapped {
				relation = "contains"
			}
			return fmt.Errorf(
				"%w: %q %s an Android application package; ARAM runs WIPI "+
					"titles, not Android applications",
				ErrUnsupportedSource,
				source.Name,
				relation,
			)
		}
		if !errors.Is(gnexErr, gnex.ErrNotPackage) {
			var formatErr *gnex.FormatError
			if !errors.As(gnexErr, &formatErr) || formatErr.Path != "archive" ||
				!strings.HasPrefix(formatErr.Reason, "invalid ZIP:") {
				return fmt.Errorf("inspect GNEX package: %w", gnexErr)
			}
		}
		// A validated MIF envelope and opaque MOD identify a BREW container,
		// not a loadable ARM image. Keep WIPI/GNEX/Android precedence and
		// never create a machine until the module loading ABI is established.
		if brewPackage, brewErr := brew.Inspect(data); brewErr == nil {
			return &UnsupportedPlatformError{
				Kind:      loader.KindBREW,
				ProfileID: "brew-container-v1/unknown/generic",
				Reason:    fmt.Sprintf("BREW package recognized (%d module(s)); ARAM does not yet execute BREW modules", len(brewPackage.Modules)),
			}
		} else if !errors.Is(brewErr, brew.ErrNotPackage) {
			var formatErr *brew.FormatError
			if !errors.As(brewErr, &formatErr) || formatErr.Path != "archive" ||
				!strings.HasPrefix(formatErr.Reason, "invalid ZIP:") {
				return fmt.Errorf("inspect BREW package: %w", brewErr)
			}
		}
		if err == nil {
			err = ErrUnsupportedSource
		}
		return fmt.Errorf("inspect WIPI application: %w", err)
	}
	selected := container.Images[0]
	recordDigest := sha256.Sum256(data[selected.RecordOffset:selected.RecordEnd()])
	recordSHA256 := hex.EncodeToString(recordDigest[:])
	nativeProfile, useNativeRuntime := quirkdb.LookupEADSRuntime(selected.Name, actualSHA256, recordSHA256)
	requiredMemory := uint64(selected.TextSize) +
		uint64(selected.BSSSize) +
		uint64(DefaultStackSize) +
		uint64(wipi.SystemSize) +
		uint64(wipi.TrampolineSize) +
		uint64(guest.HeapSize)
	if useNativeRuntime {
		requiredMemory += uint64(minigame.ImageHeapSize)
	}
	if requiredMemory > m.memoryLimit {
		return fmt.Errorf(
			"load %q: guest memory %d exceeds limit %d",
			source.Name,
			requiredMemory,
			m.memoryLimit,
		)
	}
	text, err := eads.ExtractText(data, selected)
	if err != nil {
		return fmt.Errorf("extract EADS image: %w", err)
	}

	if err := m.cpu.Map(
		selected.TextBase,
		selected.TextSize,
		cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute,
	); err != nil {
		return fmt.Errorf("map EADS text: %w", err)
	}
	if err := m.cpu.WriteMemory(selected.TextBase, text); err != nil {
		return fmt.Errorf("copy EADS text: %w", err)
	}
	if err := m.cpu.Map(
		selected.DataBase,
		selected.BSSSize,
		cpu.PermissionRead|cpu.PermissionWrite,
	); err != nil {
		return fmt.Errorf("map EADS BSS: %w", err)
	}
	if err := m.cpu.Map(
		DefaultStackBase,
		DefaultStackSize,
		cpu.PermissionRead|cpu.PermissionWrite,
	); err != nil {
		return fmt.Errorf("map application stack: %w", err)
	}
	if err := wipirt.MapRuntimeMemory(m.cpu); err != nil {
		return err
	}
	if useNativeRuntime && nativeProfile.Width > 0 && nativeProfile.Height > 0 {
		m.frame = image.NewRGBA(image.Rect(0, 0, applyGuestWidthOverride(nativeProfile.Width, m.guestWidthOverride), nativeProfile.Height))
	}
	profileID := source.ProfileID
	carrier := "unknown"
	if profileID == "" {
		if useNativeRuntime {
			profileID = nativeProfile.ID
			carrier = nativeProfile.Carrier
		} else {
			profileID = DefaultProfileID
		}
	}
	publicRuntime, err := wipirt.NewRuntimeForProfile(
		m.cpu,
		m.frame,
		profileID,
		carrier,
		32,
		"wipi-c",
		m.fallbackFont,
		m.outputSampleRate,
		m.outputChannels,
	)
	if err != nil {
		return fmt.Errorf("initialize public WIPI runtime: %w", err)
	}
	if err := publicRuntime.SetWallEpoch(m.wallEpochMillis); err != nil {
		return fmt.Errorf("initialize public WIPI wall clock: %w", err)
	}
	m.wipi = publicRuntime
	publicRuntime.OfflineCarrierAuth = m.offlineCarrierAuth
	publicRuntime.CarrierExchange = m.carrierExchange
	publicRuntime.InvokeSync = func(
		callbackContext context.Context,
		callback wipirt.GuestCallback,
	) (uint32, error) {
		_, value, callbackErr := m.invokeWIPICallback(callbackContext, callback)
		return value, callbackErr
	}
	if err := m.installWIPIResources(); err != nil {
		return err
	}
	if useNativeRuntime {
		createRuntime := minigame.NewRuntime
		if nativeProfile.Legacy {
			createRuntime = minigame.NewLegacyRuntime
		}
		if nativeProfile.TimerBootstrap {
			createRuntime = minigame.NewTimerRuntime
		}
		runtime, runtimeErr := createRuntime(
			m.cpu,
			m.frame,
			publicRuntime,
			selected.DataBase,
			selected.BSSSize,
			selected.GuestEntry(),
		)
		if runtimeErr != nil {
			return fmt.Errorf("initialize native OEM runtime: %w", runtimeErr)
		}
		if nativeProfile.Pointer {
			runtime.EnablePointerInput()
		}
		m.minigame = runtime
	}

	entry := selected.GuestEntry()
	if err := m.cpu.WriteRegister(cpu.RegisterSP, DefaultStackBase+DefaultStackSize); err != nil {
		return fmt.Errorf("initialize stack pointer: %w", err)
	}
	if err := m.cpu.WriteRegister(cpu.RegisterLR, guest.ReturnSentinel|1); err != nil {
		return fmt.Errorf("initialize link register: %w", err)
	}
	if err := m.cpu.WriteRegister(cpu.RegisterPC, entry&^uint32(1)); err != nil {
		return fmt.Errorf("initialize entry point: %w", err)
	}
	if err := m.cpu.WriteRegister(cpu.RegisterCPSR, cpu.StatusThumb); err != nil {
		return fmt.Errorf("initialize Thumb execution mode: %w", err)
	}
	initialContext, err := m.cpu.SaveContext()
	if err != nil {
		return fmt.Errorf("capture initial CPU context: %w", err)
	}

	source.ProfileID = profileID
	m.source = source
	m.info = ImageInfo{
		Name:       selected.Name,
		ProfileID:  profileID,
		SourceKind: loader.KindEADS,
		ImageSHA256: imageSHA256(loader.KindEADS, []imageSegment{
			{
				Address:    selected.TextBase,
				Size:       selected.TextSize,
				Writable:   true,
				Executable: true,
				Data:       text,
			},
			{
				Address:  selected.DataBase,
				Size:     selected.BSSSize,
				Writable: true,
			},
		}),
		EntryPoint:  entry,
		Mode:        cpu.ModeThumb,
		TextAddress: selected.TextBase,
		TextSize:    selected.TextSize,
		BSSAddress:  selected.DataBase,
		BSSSize:     selected.BSSSize,
	}
	m.initialText = append([]byte(nil), text...)
	m.initialContext = initialContext
	m.state = machinecore.StateReady
	draw.Draw(m.frame, m.frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	return nil
}

// raptorNullGuardSize covers a typical instance's small field offsets, which
// is the only shape of null dereference this guard is meant to absorb.
const raptorNullGuardSize = 0x1000

func (m *Machine) loadRaptor(
	ctx context.Context,
	source machinecore.Source,
	pkg raptor.Package,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	requiredMemory := raptorrt.RequiredMemory(pkg.Image)
	if requiredMemory > m.memoryLimit {
		return fmt.Errorf(
			"load %q: Raptor guest memory %d exceeds limit %d",
			source.Name,
			requiredMemory,
			m.memoryLimit,
		)
	}
	text, bss, err := raptorrt.PrimarySections(pkg.Image)
	if err != nil {
		return fmt.Errorf("load Raptor image: %w", err)
	}
	if err := raptorrt.MapRaptorImage(m.cpu, pkg.Image); err != nil {
		return err
	}
	// A real handset leaves address 0 unmapped too - a linker convention that
	// turns a null-field dereference into a hardware abort the firmware
	// catches and re-delivers as a Java NullPointerException. Raptor has no
	// equivalent guest exception unwinding (there is nowhere to unwind an AOT
	// C++-EH frame to), so the same access here took the whole machine down
	// instead of the one caught exception a device would see (턴 and
	// 훼밀리마트타이쿤 both null-deref a small instance-field offset deep into
	// a run). Mapping this range read/write only - never executable, so a
	// genuine wild jump through a null vtable slot still faults - lets a
	// stray small-offset access read back zero and a stray write land
	// harmlessly instead of stopping the title outright. Best effort: a title
	// whose own sections legitimately start at or near 0 already owns this
	// range, and the call below is left to fail silently for it.
	_ = m.cpu.Map(0, raptorNullGuardSize, cpu.PermissionRead|cpu.PermissionWrite)
	if err := m.cpu.Map(
		DefaultStackBase,
		DefaultStackSize,
		cpu.PermissionRead|cpu.PermissionWrite,
	); err != nil {
		return fmt.Errorf("map Raptor application stack: %w", err)
	}
	if err := wipirt.MapRuntimeMemory(m.cpu); err != nil {
		return err
	}
	profileID := source.ProfileID
	if profileID == "" {
		profileID = raptorrt.ProfileID
	}
	publicRuntime, err := wipirt.NewRuntimeForProfile(
		m.cpu,
		m.frame,
		profileID,
		"lgt",
		16,
		"lgt-raptor",
		m.fallbackFont,
		m.outputSampleRate,
		m.outputChannels,
	)
	if err != nil {
		return fmt.Errorf("initialize public WIPI runtime for Raptor: %w", err)
	}
	if err := publicRuntime.SetWallEpoch(m.wallEpochMillis); err != nil {
		return fmt.Errorf("initialize Raptor wall clock: %w", err)
	}
	m.wipi = publicRuntime
	publicRuntime.OfflineCarrierAuth = m.offlineCarrierAuth
	publicRuntime.CarrierExchange = m.carrierExchange
	publicRuntime.InvokeSync = func(
		callbackContext context.Context,
		callback wipirt.GuestCallback,
	) (uint32, error) {
		_, value, callbackErr := m.invokeWIPICallback(callbackContext, callback)
		return value, callbackErr
	}
	m.initialResources = raptorrt.MergeResources(pkg.Resources, m.initialResources)
	if err := m.installWIPIResources(); err != nil {
		return err
	}
	// LGT titles also address their package contents through MC_fs with the
	// shared access mode (e.g. 제노니아1 probes data/*.zt1 with MC_fsIsExist
	// before deciding whether to download them from the carrier server), so
	// expose the JAR contents to the shared filesystem namespace as well.
	publicRuntime.RegisterSharedPackageFiles(pkg.Resources)
	runtime, err := raptorrt.NewRuntimeWithOptions(
		m.cpu,
		publicRuntime,
		pkg,
		raptorRuntimeOptions(source, pkg, m.frame.Bounds().Size()),
	)
	if err != nil {
		return err
	}
	runtime.Net = m.raptorNet
	m.raptor = runtime

	for register, value := range map[uint32]uint32{
		cpu.RegisterR0:   raptorrt.KernelBase,
		cpu.RegisterR1:   raptorrt.DletBase,
		cpu.RegisterR2:   raptorrt.WIPICBase,
		cpu.RegisterSP:   DefaultStackBase + DefaultStackSize,
		cpu.RegisterLR:   guest.ReturnSentinel | 1,
		cpu.RegisterPC:   pkg.Image.Entry,
		cpu.RegisterCPSR: cpu.StatusThumb,
	} {
		if err := m.cpu.WriteRegister(register, value); err != nil {
			return fmt.Errorf("initialize Raptor register %d: %w", register, err)
		}
	}
	initialContext, err := m.cpu.SaveContext()
	if err != nil {
		return fmt.Errorf("capture initial Raptor CPU context: %w", err)
	}
	source.ProfileID = profileID
	m.source = source
	m.info = ImageInfo{
		Name:        pkg.Descriptor.AID,
		ProfileID:   profileID,
		SourceKind:  loader.KindRaptor,
		ImageSHA256: raptorImageSHA256(pkg.Image),
		EntryPoint:  pkg.Image.Entry | 1,
		Mode:        cpu.ModeThumb,
		TextAddress: text.Address,
		TextSize:    text.Size,
		BSSAddress:  bss.Address,
		BSSSize:     bss.Size,
	}
	m.initialText = append([]byte(nil), text.Data...)
	m.initialContext = initialContext
	m.state = machinecore.StateReady
	draw.Draw(m.frame, m.frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	return nil
}

func (m *Machine) loadKTF(
	ctx context.Context,
	source machinecore.Source,
	pkg ktf.Package,
) error {
	requiredMemory := uint64(len(pkg.Client)) +
		uint64(pkg.BSSSize) +
		uint64(DefaultStackSize) +
		uint64(ktfrt.HostSize) +
		uint64(guest.HeapSize)
	if requiredMemory > m.memoryLimit {
		return fmt.Errorf(
			"load %q: KTF guest memory %d exceeds limit %d",
			source.Name,
			requiredMemory,
			m.memoryLimit,
		)
	}
	profileID := source.ProfileID
	if profileID == "" {
		profileID = ktfrt.ProfileID
	}
	// KTF descriptors normally name the handset screen the title was built for.
	// Apply only exact-package corrections for known mismatched metadata.
	guestWidthOverride := m.guestWidthOverride
	m.presentationWidth = 0
	if quirkdb.KTFNativeWidthOnly(source.SHA256) {
		guestWidthOverride = 0
	}
	if width, height := ktfrt.EffectiveDisplaySize(pkg); width > 0 &&
		height > 0 {
		if quirkdb.KTFNativeWidthOnly(source.SHA256) {
			m.presentationWidth = applyGuestWidthOverride(width, m.guestWidthOverride)
		}
		// The descriptor resize would otherwise discard an experimental
		// widescreen override set on the factory, so reapply it here, keeping the
		// descriptor's native height.
		width = applyGuestWidthOverride(width, guestWidthOverride)
		if bounds := m.frame.Bounds(); bounds.Dx() != width || bounds.Dy() != height {
			m.frame = image.NewRGBA(image.Rect(0, 0, width, height))
		}
	} else if guestWidthOverride > 0 {
		// No descriptor resize happened; widen the frame the factory created.
		if bounds := m.frame.Bounds(); guestWidthOverride > bounds.Dx() {
			m.frame = image.NewRGBA(image.Rect(0, 0,
				applyGuestWidthOverride(bounds.Dx(), guestWidthOverride), bounds.Dy()))
		}
	}
	runtime, err := ktfrt.NewRuntimeForProfile(
		m.cpu,
		pkg,
		m.frame,
		profileID,
		m.fallbackFont,
		m.outputSampleRate,
		m.outputChannels,
	)
	if err != nil {
		return err
	}
	if err := runtime.SetWallEpoch(m.wallEpochMillis); err != nil {
		return fmt.Errorf("initialize KTF wall clock: %w", err)
	}
	runtime.DeferThreads = true
	if limit, ok := ktfrt.PresentationLimit(pkg); ok {
		m.ktfPresentsPerQuantum = limit
	} else {
		m.ktfPresentsPerQuantum = 0
	}
	if err := runtime.MapImageAndHost(); err != nil {
		return err
	}
	result, executable, err := runtime.Bootstrap(ctx)
	if err != nil {
		return fmt.Errorf(
			"bootstrap KTF application at PC 0x%08x after %d instructions: %w",
			result.PC,
			result.Instructions,
			err,
		)
	}
	if err := runtime.Initialize(ctx); err != nil {
		return err
	}
	source.ProfileID = profileID
	m.source = source
	m.info = ImageInfo{
		Name:       pkg.Descriptor.AID,
		ProfileID:  profileID,
		SourceKind: loader.KindKTF,
		ImageSHA256: imageSHA256(loader.KindKTF, []imageSegment{
			{
				Address:    ktfrt.ImageBase,
				Size:       uint32(len(pkg.Client)),
				Writable:   true,
				Executable: true,
				Data:       pkg.Client,
			},
			{
				Address:  ktfrt.ImageBase + uint32(len(pkg.Client)),
				Size:     pkg.BSSSize,
				Writable: true,
			},
		}),
		EntryPoint:  ktfrt.ImageBase | 1,
		Mode:        cpu.ModeThumb,
		TextAddress: ktfrt.ImageBase,
		TextSize:    uint32(len(pkg.Client)),
		BSSAddress:  ktfrt.ImageBase + uint32(len(pkg.Client)),
		BSSSize:     pkg.BSSSize,
	}
	if runtime.Exe.Name != "" {
		m.info.Name = runtime.Exe.Name
	}
	if executable == 0 {
		return errors.New("KTF bootstrap returned a null executable")
	}
	m.ktf = runtime
	m.initialText = append([]byte(nil), pkg.Client...)
	m.state = machinecore.StateReady
	draw.Draw(m.frame, m.frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	return nil
}

func (m *Machine) installWIPIResources() error {
	if m.wipi == nil {
		return nil
	}
	if len(m.initialResources) == 0 {
		return nil
	}
	if result := m.wipi.RegisterResources(m.initialResources); result < 0 {
		// Fall back to per-resource registration so the failing entry is named.
		resourceNames := make([]string, 0, len(m.initialResources))
		for name := range m.initialResources {
			resourceNames = append(resourceNames, name)
		}
		sort.Strings(resourceNames)
		for _, name := range resourceNames {
			if r := m.wipi.RegisterResource(name, m.initialResources[name]); r < 0 {
				return fmt.Errorf("register WIPI resource %q: error %d", name, r)
			}
		}
		return fmt.Errorf("register WIPI resources: error %d", result)
	}
	return nil
}
