package skvmhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/mirusu400/aram-core/application/internal/guestgeom"
	"path"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/application/internal/quirkdb"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader/j2me"
	skloader "github.com/mirusu400/aram-core/loader/skvm"
	"github.com/mirusu400/aram-core/profile"
	shared "github.com/mirusu400/aram-core/runtime"
	skengine "github.com/mirusu400/aram-core/skvm"
	"image"
	"sort"
	"sync"
	"time"
)

const (
	ProfileID                = "wipi-1.2.1/skt/generic"
	skvmMachineStateMagic    = "ARAMSKM\x00"
	skvmMachineStateVersion  = uint32(1)
	maxSKVMMachineStateBytes = uint64(1024 << 20)
	maxSKVMPendingInputs     = 1024
	defaultSKVMRunBudget     = uint64(10_000_000)
)

type Machine struct {
	runtimeID              string
	stateMagic             string
	nativePolicy           skengine.NativePolicy
	mu                     sync.Mutex
	state                  machinecore.State
	source                 machinecore.Source
	mainClass              string
	classData              map[string][]byte
	cheatRegions           []classCheatRegion
	imageSHA256            string
	vm                     *skengine.VM
	services               *shared.Services
	hasSaveData            bool
	owner                  shared.OwnerID
	started                bool
	midlet                 uint32
	input                  []machinecore.InputEvent
	initialState           []byte
	wallEpoch              int64
	frameQuantum           time.Duration
	closed                 bool
	audioGeneration        uint64
	audioGenerationPending bool
	audioEpochGuestNS      int64
	audioCursorSample      uint64
	audioCursorValid       bool
	mediaOutputRevision    uint64
	debugFramebuffer       *debugFramebufferCache
	widthFallback          widthFallback
}

func New(
	ctx context.Context,
	source machinecore.Source,
	pkg skloader.Package,
	framebufferSize image.Point,
	outputSampleRate uint32,
	outputChannels uint8,
) (*Machine, error) {
	return NewWithGuestWidth(ctx, source, pkg, framebufferSize, outputSampleRate, outputChannels, guestgeom.Widening{}, "")
}

// NewWithGuestWidth creates an SKVM guest with an optional wider handset canvas.
// fallbackFont names the handset face for guest text; empty keeps the default.
func NewWithGuestWidth(
	ctx context.Context,
	source machinecore.Source,
	pkg skloader.Package,
	framebufferSize image.Point,
	outputSampleRate uint32,
	outputChannels uint8,
	widening guestgeom.Widening,
	fallbackFont string,
) (*Machine, error) {
	app := Application{MainClass: pkg.Descriptor.MainClass, Properties: pkg.Descriptor.Raw,
		Classes: make(map[string][]byte, len(pkg.Classes)), Resources: pkg.Resources, RecordStores: pkg.RecordStores}
	for name, class := range pkg.Classes {
		app.Classes[name] = class.Data
	}
	return newJavaMachine(ctx, source, app, &pkg, framebufferSize, outputSampleRate, outputChannels, widening, true, fallbackFont)
}

// newJavaMachine creates a Java guest. For an SKT package, probeCanvas lets a
// throwaway run decide the canvas when nothing in the package names one; the
// probe's own machine is created with it off. An empty fallbackFont keeps the
// default handset face.
func newJavaMachine(ctx context.Context, source machinecore.Source, app Application, legacy *skloader.Package,
	framebufferSize image.Point, outputSampleRate uint32, outputChannels uint8, widening guestgeom.Widening,
	probeCanvas bool, fallbackFont string) (*Machine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	size := framebufferSize
	if size.X <= 0 || size.Y <= 0 {
		size = image.Pt(240, 320)
	}
	inferred := size
	if legacy != nil {
		var named bool
		inferred, named = inferSKVMFramebufferSizeFromAssets(size, app.Resources)
		size = skvmTitleCanvas(source, *legacy, inferred)
		if probeCanvas && !named && skvmCanvasNeedsProbe(source, *legacy, inferred, size) {
			size = skvmProbedCanvas(source, app, *legacy, size)
		}
	}
	spec := javaMachineSpec{
		source: source, app: app, legacy: legacy, native: size, inferred: inferred,
		outputSampleRate: outputSampleRate, outputChannels: outputChannels, fallbackFont: fallbackFont,
	}
	// Resolve the title's native geometry before widening it. Package canvas
	// inference and exact-title compatibility still use the native dimensions.
	machine, err := buildJavaMachine(spec, widening.Apply(size.X, size.Y))
	if err != nil {
		return nil, err
	}
	machine.armWidthFallback(spec)
	return machine, nil
}

// javaMachineSpec is a Java title with its native canvas resolved: everything
// buildJavaMachine needs to make the machine again at another width.
type javaMachineSpec struct {
	source           machinecore.Source
	app              Application
	legacy           *skloader.Package
	native, inferred image.Point
	outputSampleRate uint32
	outputChannels   uint8
	fallbackFont     string
}

// buildJavaMachine creates the Java guest for spec with a canvas width wide,
// at the native height.
func buildJavaMachine(spec javaMachineSpec, width int) (*Machine, error) {
	source, app, legacy, inferred := spec.source, spec.app, spec.legacy, spec.inferred
	outputSampleRate, outputChannels, fallbackFont := spec.outputSampleRate, spec.outputChannels, spec.fallbackFont
	size := image.Pt(width, spec.native.Y)
	config := shared.DefaultConfig()
	if fallbackFont != "" {
		config.FallbackFont = fallbackFont
	}
	if source.ProfileID == j2me.LGTProfileID {
		if epoch, ok := quirkdb.LookupLGTWallEpoch(source.SHA256, app.MainClass); ok {
			config.WallEpochMillis = epoch
		}
	}
	if outputSampleRate != 0 {
		config.Limits.Media.OutputSampleRate = outputSampleRate
	}
	if outputChannels != 0 {
		config.Limits.Media.OutputChannels = outputChannels
	}
	runtimeID, stateMagic, nativePolicy, err := configureJavaIdentity(&config, source, legacy != nil)
	if err != nil {
		return nil, err
	}
	config.Device.ScreenWidth = int32(size.X)
	config.Device.ScreenHeight = int32(size.Y)
	config.Device.ScreenFormat = shared.PixelRGBA8888
	config.Device.Capabilities = []shared.DeviceCapability{
		{Name: "audio", Enabled: true},
		{Name: "backlight", Enabled: true},
		{Name: "browser", Enabled: true},
		{Name: "graphics", Enabled: true},
		{Name: "images", Enabled: true},
		{Name: "text", Enabled: true},
		{Name: "vibration", Enabled: true},
	}
	if legacy != nil {
		applySKVMTitleCompatibility(&config, source, *legacy, inferred)
	}
	services, err := shared.NewServices(config)
	if err != nil {
		return nil, fmt.Errorf("initialize Java shared services: %w", err)
	}
	budget := skvmRunBudget(source)
	owner, err := services.Coordinator.Register(runtimeID, budget)
	if err != nil {
		return nil, fmt.Errorf("register Java adapter: %w", err)
	}
	for _, packaged := range app.RecordStores {
		store, err := services.Storage.CreateRecordStore(owner, packaged.Name)
		if err != nil {
			return nil, fmt.Errorf(
				"install Java record store %q: %w",
				packaged.Name,
				err,
			)
		}
		records := make(map[uint32][]byte, len(packaged.Records))
		for _, record := range packaged.Records {
			records[record.ID] = record.Data
		}
		if err := services.Storage.ReplaceRecords(
			owner,
			store,
			packaged.NextID,
			records,
		); err != nil {
			return nil, fmt.Errorf(
				"install Java record store %q records: %w",
				packaged.Name,
				err,
			)
		}
	}
	classData := make(map[string][]byte, len(app.Classes))
	for name, class := range app.Classes {
		classData[name] = append([]byte(nil), class...)
	}
	cheatRegions, err := buildClassCheatRegions(classData)
	if err != nil {
		return nil, err
	}
	vm, err := skengine.NewWithNativePolicy(classData, services, owner, nativePolicy)
	if err != nil {
		return nil, err
	}
	vm.InstructionLimit = skengine.DefaultInstructionLimit
	if err := vm.SetResourcesChecked(app.Resources); err != nil {
		return nil, fmt.Errorf("mount Java resources: %w", err)
	}
	if legacy != nil {
		if err := vm.SetXFileResourcesChecked(skvmXFileResources(*legacy)); err != nil {
			return nil, fmt.Errorf("mount SKVM installed files: %w", err)
		}
	}
	vm.SetProperties(app.Properties)
	if err := services.Coordinator.Transition(
		owner,
		shared.LifecycleReady,
		services.Clock.Monotonic(),
		services.Events,
	); err != nil {
		return nil, fmt.Errorf("ready Java adapter: %w", err)
	}
	machine := &Machine{
		runtimeID:           runtimeID,
		stateMagic:          stateMagic,
		nativePolicy:        nativePolicy,
		state:               machinecore.StateReady,
		source:              source,
		mainClass:           app.MainClass,
		classData:           classData,
		cheatRegions:        cheatRegions,
		imageSHA256:         vm.ClassSHA256(),
		vm:                  vm,
		services:            services,
		owner:               owner,
		frameQuantum:        config.FrameDuration,
		audioGeneration:     1,
		mediaOutputRevision: services.Media.OutputRevision(),
	}
	machine.initialState, err = vm.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("capture initial Java state: %w", err)
	}
	return machine, nil
}

// SetWallEpoch starts the guest wall clock at epochMillis and keeps it there
// across resets. Zero keeps the default, and so does a title whose exact
// package pins its own date (quirkdb.LGTWallEpochs): that date is what keeps
// the title's packaged save coherent.
func (m *Machine) SetWallEpoch(epochMillis int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if epochMillis == 0 || m.services.Config.WallEpochMillis != shared.DefaultWallEpochMillis {
		return nil
	}
	if err := m.services.Clock.SetWallEpoch(epochMillis); err != nil {
		return err
	}
	m.wallEpoch = epochMillis
	return nil
}

func skvmXFileResources(pkg skloader.Package) map[string][]byte {
	resources := make(map[string][]byte)
	packageRoot := path.Dir(path.Clean(strings.ReplaceAll(pkg.JARName, `\`, "/")))
	excluded := map[string]bool{
		strings.ToLower(pkg.JARName): true,
		strings.ToLower(pkg.MSDName): true,
		strings.ToLower(pkg.MODName): true,
		strings.ToLower(pkg.WMRName): true,
	}
	for archiveName, data := range pkg.Files {
		name := path.Clean(strings.ReplaceAll(archiveName, `\`, "/"))
		if excluded[strings.ToLower(name)] {
			continue
		}
		if packageRoot != "." {
			prefix := packageRoot + "/"
			if len(name) <= len(prefix) ||
				!strings.EqualFold(name[:len(prefix)], prefix) {
				continue
			}
			name = name[len(prefix):]
		}
		if strings.EqualFold(path.Dir(name), "rs") &&
			(strings.EqualFold(path.Ext(name), ".sb") ||
				strings.EqualFold(path.Ext(name), ".db")) {
			continue
		}
		resources[name] = data
	}
	return resources
}

func (m *Machine) Load(context.Context, machinecore.Source) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	return fmt.Errorf("load from %s: %w", m.state, guest.ErrInvalidState)
}

// GuestTime reports the guest clock used for input scheduling.
func (m *Machine) GuestTime() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.services == nil || m.services.Clock == nil {
		return 0
	}
	return m.services.Clock.Monotonic()
}

func (m *Machine) State() machinecore.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Machine) start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	if m.state != machinecore.StateReady {
		return fmt.Errorf("start from %s: %w", m.state, guest.ErrInvalidState)
	}
	before, err := m.beginExecutionLocked()
	if err != nil {
		return err
	}
	m.state = machinecore.StateRunning
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecycleRunning,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		m.state = machinecore.StateFaulted
		return err
	}
	reference, err := m.vm.Start(ctx, m.mainClass)
	if err == nil {
		m.midlet = reference
		m.started = true
		err = m.pumpAndPaintLocked(ctx, 0)
	}
	err = m.consumeHaltLocked(err)
	if err == nil {
		err = m.consumeInstructionsLocked(before)
	}
	if err != nil {
		return m.faultLocked(err)
	}
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecyclePaused,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		return m.faultLocked(err)
	}
	m.state = machinecore.StatePaused
	return nil
}

func (m *Machine) Pause() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	if m.state == machinecore.StatePaused {
		return nil
	}
	if m.state != machinecore.StateRunning {
		return fmt.Errorf("pause from %s: %w", m.state, guest.ErrInvalidState)
	}
	before, err := m.beginExecutionLocked()
	if err != nil {
		return m.faultLocked(err)
	}
	if m.started && m.midlet != 0 && !m.vm.Halted() {
		_, _, err = m.vm.InvokeVirtual(
			context.Background(),
			m.midlet,
			"pauseApp",
			"()V",
		)
		if err != nil && !errors.Is(err, skengine.ErrMethodNotFound) {
			return m.faultLocked(err)
		}
	}
	if err := m.consumeInstructionsLocked(before); err != nil {
		return m.faultLocked(err)
	}
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecyclePaused,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		return m.faultLocked(err)
	}
	m.state = machinecore.StatePaused
	m.resetAudioLocked(m.services.Clock.Monotonic())
	return nil
}

func (m *Machine) Resume() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	if m.state != machinecore.StatePaused {
		return fmt.Errorf("resume from %s: %w", m.state, guest.ErrInvalidState)
	}
	before, err := m.beginExecutionLocked()
	if err != nil {
		return err
	}
	m.state = machinecore.StateRunning
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecycleRunning,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		return m.faultLocked(err)
	}
	if m.started && m.midlet != 0 && !m.vm.Halted() {
		_, _, err = m.vm.InvokeVirtual(
			context.Background(),
			m.midlet,
			"startApp",
			"()V",
		)
		if err != nil && !errors.Is(err, skengine.ErrMethodNotFound) {
			return m.faultLocked(err)
		}
	}
	if err := m.pumpAndPaintLocked(context.Background(), 0); err != nil {
		return m.faultLocked(err)
	}
	if err := m.consumeInstructionsLocked(before); err != nil {
		return m.faultLocked(err)
	}
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecyclePaused,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		return m.faultLocked(err)
	}
	m.state = machinecore.StatePaused
	return nil
}

func (m *Machine) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	if m.state == machinecore.StateStopped {
		return nil
	}
	if m.state == machinecore.StateEmpty || m.state == machinecore.StateRunning {
		return fmt.Errorf("stop from %s: %w", m.state, guest.ErrInvalidState)
	}
	adapter, err := m.services.Coordinator.Adapter(m.owner)
	if err != nil {
		return err
	}
	var before uint64
	if m.started && m.midlet != 0 && !m.vm.Halted() {
		before, err = m.beginExecutionLocked()
		if err != nil {
			return m.faultLocked(err)
		}
		if adapter.Lifecycle != shared.LifecycleRunning {
			if err := m.services.Coordinator.Transition(
				m.owner,
				shared.LifecycleRunning,
				m.services.Clock.Monotonic(),
				m.services.Events,
			); err != nil {
				return m.faultLocked(err)
			}
		}
		_, _, err := m.vm.InvokeVirtual(
			context.Background(),
			m.midlet,
			"destroyApp",
			"(Z)V",
			skengine.IntValue(1),
		)
		if err != nil && !errors.Is(err, skengine.ErrMethodNotFound) {
			return m.faultLocked(err)
		}
		if err := m.consumeInstructionsLocked(before); err != nil {
			return m.faultLocked(err)
		}
	}
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecycleStopped,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		return m.faultLocked(err)
	}
	m.state = machinecore.StateStopped
	m.resetAudioLocked(m.services.Clock.Monotonic())
	return nil
}

func (m *Machine) Reset(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	if m.state == machinecore.StateRunning {
		return fmt.Errorf("reset from %s: %w", m.state, guest.ErrInvalidState)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	persistence := m.vm.ExportPersistence()
	for _, store := range persistence.Storage.RecordStores {
		if store.Owner != m.owner {
			m.state = machinecore.StateFaulted
			return fmt.Errorf(
				"capture Java persistence: record store %q belongs to owner %d, want %d",
				store.Name,
				store.Owner,
				m.owner,
			)
		}
	}
	if err := m.vm.UnmarshalBinary(m.initialState); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("reset Java state: %w", err)
	}
	m.services = m.vm.Services()
	if m.wallEpoch != 0 {
		if err := m.services.Clock.SetWallEpoch(m.wallEpoch); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("reset Java wall clock: %w", err)
		}
	}
	m.debugFramebuffer = nil
	for index := range persistence.Storage.RecordStores {
		persistence.Storage.RecordStores[index].Owner = m.owner
	}
	if err := m.vm.ImportPersistence(persistence); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("restore Java persistence after reset: %w", err)
	}
	m.input = nil
	m.started = false
	m.midlet = 0
	m.frameQuantum = m.services.Config.FrameDuration
	m.state = machinecore.StateReady
	m.resetAudioLocked(0)
	return nil
}

func (m *Machine) stepFrame(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	if m.state != machinecore.StatePaused {
		return fmt.Errorf("step from %s: %w", m.state, guest.ErrInvalidState)
	}
	before, err := m.beginExecutionLocked()
	if err != nil {
		return m.faultLocked(err)
	}
	m.state = machinecore.StateRunning
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecycleRunning,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		return m.faultLocked(err)
	}
	frameStartedAt := m.services.Clock.Monotonic()
	if err := m.pumpAndPaintLocked(ctx, m.services.Config.FrameDuration); err != nil {
		if !errors.Is(err, skengine.ErrHalted) {
			return m.faultLocked(err)
		}
		// A title can exit while an input callback is running, before this
		// frame's clock advance and presentation. Finish the frame without
		// entering guest code again.
		m.input = nil
		remaining := frameStartedAt + m.services.Config.FrameDuration - m.services.Clock.Monotonic()
		if remaining > 0 {
			if err := m.vm.Advance(ctx, remaining, nil); err != nil {
				return m.faultLocked(err)
			}
		}
		if err := m.presentFrameLocked(); err != nil {
			return m.faultLocked(err)
		}
	}
	if err := m.vm.CollectIfGrown(); err != nil {
		return m.faultLocked(err)
	}
	frameFinishedAt := m.services.Clock.Monotonic()
	if frameFinishedAt <= frameStartedAt {
		return m.faultLocked(fmt.Errorf("Java frame did not advance virtual time"))
	}
	m.frameQuantum = frameFinishedAt - frameStartedAt
	if err := m.consumeInstructionsLocked(before); err != nil {
		return m.faultLocked(err)
	}
	if err := m.services.Coordinator.Transition(
		m.owner,
		shared.LifecyclePaused,
		m.services.Clock.Monotonic(),
		m.services.Events,
	); err != nil {
		return m.faultLocked(err)
	}
	m.state = machinecore.StatePaused
	return nil
}

// consumeHaltLocked turns a title's own exit into an ordinary frame. A MIDlet
// that calls System.exit, Runtime.exit or notifyDestroyed has ended itself,
// which is not a failure of the machine: the VM stops running guest code and
// the host keeps presenting the last frame the title drew. Every other error
// passes through to the caller's fault handling.
func (m *Machine) consumeHaltLocked(err error) error {
	if err != nil && errors.Is(err, skengine.ErrHalted) {
		return nil
	}
	return err
}

func (m *Machine) pumpAndPaintLocked(
	ctx context.Context,
	delta time.Duration,
) error {
	if m.vm.Halted() {
		m.input = nil
		if err := m.vm.Advance(ctx, delta, nil); err != nil {
			return err
		}
		return m.presentFrameLocked()
	}
	start := m.services.Clock.Monotonic()
	if delta < 0 || delta > time.Duration(^uint64(0)>>1)-start {
		return fmt.Errorf("invalid Java frame duration %s", delta)
	}
	target := start + delta
	for len(m.input) != 0 && m.input[0].At <= target {
		event := m.input[0]
		m.input = m.input[1:]
		now := m.services.Clock.Monotonic()
		if event.At > now {
			if err := m.vm.Advance(
				ctx,
				event.At-now,
				func(ready shared.Event) error {
					return m.handleEventLocked(ctx, ready)
				},
			); err != nil {
				return err
			}
		}
		if err := m.services.QueueInput(
			m.owner,
			event.Control,
			event.Pressed,
			event.At,
		); err != nil {
			return err
		}
		if err := m.vm.Advance(
			ctx,
			0,
			func(ready shared.Event) error {
				return m.handleEventLocked(ctx, ready)
			},
		); err != nil {
			return err
		}
	}
	now := m.services.Clock.Monotonic()
	if now < target {
		if err := m.vm.Advance(
			ctx,
			target-now,
			func(ready shared.Event) error {
				return m.handleEventLocked(ctx, ready)
			},
		); err != nil {
			return err
		}
	} else if delta == 0 {
		if err := m.vm.Advance(
			ctx,
			0,
			func(ready shared.Event) error {
				return m.handleEventLocked(ctx, ready)
			},
		); err != nil {
			return err
		}
	}
	if err := m.vm.SyncDisplayLifecycle(ctx); err != nil {
		return err
	}
	if m.vm.RepaintPending() {
		m.reconcileNoticeErrorText()
		if err := m.vm.PaintCurrent(ctx); err != nil &&
			!errors.Is(err, skengine.ErrMethodNotFound) {
			return err
		}
	}
	return m.presentFrameLocked()
}

func (m *Machine) presentFrameLocked() error {
	frame, err := m.services.Graphics.PresentCommit(
		m.owner,
		m.vm.ScreenSurface(),
		shared.Rectangle{},
	)
	if err == nil {
		m.reuseDebugFramebufferLocked(frame)
	}
	return err
}

func (m *Machine) handleEventLocked(
	ctx context.Context,
	event shared.Event,
) error {
	if event.Owner != m.owner {
		return nil
	}
	switch event.Kind {
	case shared.EventInputPress, shared.EventInputRelease, shared.EventInputRepeat:
		key, ok := guest.InputKeyCode(event.Control)
		if !ok || m.vm.CurrentDisplay() == 0 {
			return nil
		}
		code, ok := skvmKeyCode(key)
		if m.services.Config.Device.ProfileID == j2me.LGTProfileID {
			code, ok = lgtKeyCode(key), true
		}
		if !ok {
			return nil
		}
		if event.Kind == shared.EventInputRepeat {
			// The SKT handset reports no Canvas repeat support. Its shared
			// input service still generates repeats for other runtimes.
			if m.nativePolicy == skengine.NativePolicySKT {
				return nil
			}
			return m.vm.KeyRepeat(ctx, code)
		}
		return m.vm.KeyEvent(ctx, code, event.Kind == shared.EventInputPress)
	default:
		return nil
	}
}

// skvmKeyCode translates a WIPI handset key to the SKT keypad code an SKVM
// MIDlet reads in keyPressed. Only the digits, '*' and '#' share the WIPI
// spelling; every function key has its own SKT code. The non-obvious codes
// were read out of the SKT corpus: 129 is always tested next to 8 on the paths
// that back out of a screen, 131 is always tested next to 148 on the paths
// that confirm, and SEND is 190 (코인마스터 declares KeyPad.SEND = 190 beside
// VOL_UP 194 and VOL_DN 195, 바운티블루스 switches on 190 next to the same
// side keys, and 닥터K accepts 190 alongside the digits).
//
// A key the SKT handset has no MIDlet code for is not delivered at all
// (ok=false). Passing the negative WIPI spelling through is not harmless:
// titles such as 코인마스터 index a 200-entry key table with the code, so
// SEND as -10 threw ArrayIndexOutOfBoundsException. END belongs to the phone,
// no SKT title in the corpus reads a code for END or a third soft key, and the
// side keys (194 up, 195 down, read off 드래곤나이트EX turning them straight
// into AudioSystem volume steps) are routed only to a whole-phone firmware
// session, so an application title never sees any of them.
func skvmKeyCode(key profile.KeyCode) (int32, bool) {
	switch key {
	case profile.KeyUp:
		return 141, true
	case profile.KeyLeft:
		return 142, true
	case profile.KeyRight:
		return 145, true
	case profile.KeyDown:
		return 146, true
	case profile.KeySelect:
		return 148, true
	case profile.KeySoft1:
		return 131, true
	case profile.KeySoft2:
		return 129, true
	case profile.KeyClear:
		return 8, true
	case profile.KeySend:
		return 190, true
	case profile.Key0, profile.Key1, profile.Key2, profile.Key3, profile.Key4,
		profile.Key5, profile.Key6, profile.Key7, profile.Key8, profile.Key9,
		profile.KeyAsterisk, profile.KeyPound:
		return int32(key), true
	default:
		return 0, false
	}
}

// LGT MIDlets receive the conventional MIDP canvas key codes. In particular,
// many compare -5 directly for FIRE, while others call getGameAction on the
// negative directional codes; SKT's positive handset codes break both paths.
func lgtKeyCode(key profile.KeyCode) int32 {
	switch key {
	case profile.KeyUp:
		return -1
	case profile.KeyDown:
		return -2
	case profile.KeyLeft:
		return -3
	case profile.KeyRight:
		return -4
	case profile.KeySelect:
		return -5
	case profile.KeySoft1:
		return -6
	case profile.KeySoft2:
		return -7
	case profile.KeyClear:
		return -8
	default:
		return int32(key)
	}
}

func inferSKVMFramebufferSize(
	fallback image.Point,
	resources map[string][]byte,
) image.Point {
	size, _ := inferSKVMFramebufferSizeFromAssets(fallback, resources)
	return size
}

// inferSKVMFramebufferSizeFromAssets also reports whether a package asset
// named the canvas, as opposed to the fallback being returned unchanged.
func inferSKVMFramebufferSizeFromAssets(
	fallback image.Point,
	resources map[string][]byte,
) (image.Point, bool) {
	// SKT descriptors do not consistently declare a display size. Full-screen
	// images commonly omit only a small handset status/soft-key strip, so use
	// those package assets to select the matching legacy canvas geometry.
	candidates := [...]image.Point{
		image.Pt(120, 160),
		image.Pt(128, 160),
		image.Pt(176, 208),
		image.Pt(176, 220),
		image.Pt(240, 320),
	}
	scores := make([]uint64, len(candidates))
	for _, data := range resources {
		config, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			continue
		}
		for index, candidate := range candidates {
			if config.Width == candidate.X &&
				config.Height <= candidate.Y &&
				config.Height >= candidate.Y-16 {
				scores[index] += uint64(config.Width * config.Height)
			}
		}
	}
	best := -1
	var bestScore uint64
	for index, score := range scores {
		if score > bestScore {
			best = index
			bestScore = score
		}
	}
	if best < 0 {
		return fallback, false
	}
	return candidates[best], true
}

func (m *Machine) consumeInstructionsLocked(before uint64) error {
	if m.vm.Instructions < before {
		return fmt.Errorf("Java instruction counter moved backwards")
	}
	return m.services.Coordinator.Consume(
		m.owner,
		m.vm.Instructions-before,
	)
}

func (m *Machine) beginExecutionLocked() (uint64, error) {
	if _, err := m.services.Coordinator.BeginQuantum(); err != nil {
		return 0, err
	}
	adapter, err := m.services.Coordinator.Adapter(m.owner)
	if err != nil {
		return 0, err
	}
	before := m.vm.Instructions
	if before > ^uint64(0)-adapter.RunBudget {
		return 0, fmt.Errorf("Java instruction counter exhausted")
	}
	m.vm.InstructionLimit = before + adapter.RunBudget
	return before, nil
}

func (m *Machine) QueueInput(event machinecore.InputEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("Java machine is closed")
	}
	if err := event.Validate(); err != nil {
		return err
	}
	if len(m.input) >= maxSKVMPendingInputs {
		return fmt.Errorf("input queue is full")
	}
	// The player has acted; reloading the title would discard it.
	m.widthFallback.drop()
	index := sort.Search(len(m.input), func(index int) bool {
		return m.input[index].At > event.At
	})
	m.input = append(m.input, machinecore.InputEvent{})
	copy(m.input[index+1:], m.input[index:])
	m.input[index] = event
	return nil
}

func (m *Machine) Framebuffer() image.Image {
	m.mu.Lock()
	defer m.mu.Unlock()
	frame := m.services.Graphics.LastFrame()
	if frame.Sequence != 0 {
		result := image.NewNRGBA(image.Rect(0, 0, int(frame.Width), int(frame.Height)))
		copy(result.Pix, frame.RGBA)
		return m.widthFallback.present(result)
	}
	pixels := m.vm.FrameRGBA()
	result := image.NewNRGBA(image.Rect(
		0,
		0,
		m.vm.ScreenWidth,
		m.vm.ScreenHeight,
	))
	copy(result.Pix, pixels)
	return m.widthFallback.present(result)
}

func (m *Machine) DrainAudio() machinecore.AudioChunk {
	m.mu.Lock()
	defer m.mu.Unlock()
	revision := m.services.Media.OutputRevision()
	audio, start := m.services.Media.DrainTimed()
	now := m.services.Clock.Monotonic()
	if audio.SampleRate <= 0 || audio.Channels <= 0 || len(audio.PCM16) == 0 ||
		len(audio.PCM16)%audio.Channels != 0 {
		if revision != m.mediaOutputRevision {
			m.nextAudioGenerationLocked(now)
			m.mediaOutputRevision = revision
		}
		if m.audioGenerationPending {
			m.audioGenerationPending = false
			return machinecore.AudioChunk{SampleRate: audio.SampleRate, Channels: audio.Channels,
				StartGuestNS: m.audioEpochGuestNS, Generation: m.audioGeneration}
		}
		return machinecore.AudioChunk{}
	}
	frames := len(audio.PCM16) / audio.Channels
	if revision != m.mediaOutputRevision {
		m.nextAudioGenerationLocked(start)
		m.mediaOutputRevision = revision
	}
	startSample := skvmSampleCursor(time.Duration(int64(start)-m.audioEpochGuestNS), audio.SampleRate)
	if m.audioCursorValid {
		slack := skvmSampleCursor(time.Millisecond, audio.SampleRate)
		if distanceWithin(startSample, m.audioCursorSample, slack) {
			startSample = m.audioCursorSample
		}
	}
	chunk := machinecore.AudioChunk{
		SampleRate:   audio.SampleRate,
		Channels:     audio.Channels,
		PCM16:        audio.PCM16,
		StartGuestNS: int64(start),
		StartSample:  startSample,
		Generation:   m.audioGeneration,
	}
	m.audioCursorSample = startSample + uint64(frames)
	m.audioCursorValid = true
	m.audioGenerationPending = false
	return chunk
}

func distanceWithin(left, right, limit uint64) bool {
	if left >= right {
		return left-right <= limit
	}
	return right-left <= limit
}

func skvmSampleCursor(elapsed time.Duration, sampleRate int) uint64 {
	if elapsed <= 0 || sampleRate <= 0 {
		return 0
	}
	seconds := uint64(elapsed / time.Second)
	remainder := uint64(elapsed % time.Second)
	return seconds*uint64(sampleRate) + remainder*uint64(sampleRate)/uint64(time.Second)
}

func (m *Machine) nextAudioGenerationLocked(epoch time.Duration) {
	if m.audioGeneration == 0 || m.audioGeneration == ^uint64(0) {
		m.audioGeneration = 1
	} else {
		m.audioGeneration++
	}
	m.audioGenerationPending = true
	m.audioEpochGuestNS = int64(max(epoch, 0))
	m.audioCursorSample = 0
	m.audioCursorValid = false
}

func (m *Machine) resetAudioLocked(epoch time.Duration) {
	if m.services != nil && m.services.Media != nil {
		_ = m.services.Media.Drain()
		m.mediaOutputRevision = m.services.Media.OutputRevision()
	}
	m.nextAudioGenerationLocked(epoch)
}

func (m *Machine) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.resetAudioLocked(m.services.Clock.Monotonic())
	if adapter, err := m.services.Coordinator.Adapter(m.owner); err == nil &&
		adapter.Lifecycle != shared.LifecycleDestroyed {
		_ = m.services.Coordinator.Transition(
			m.owner,
			shared.LifecycleDestroyed,
			m.services.Clock.Monotonic(),
			nil,
		)
	}
	m.closed = true
	m.state = machinecore.StateStopped
	return nil
}

func (m *Machine) faultLocked(cause error) error {
	m.state = machinecore.StateFaulted
	_ = m.services.Coordinator.Fault(
		m.owner,
		cause.Error(),
		m.services.Clock.Monotonic(),
		nil,
	)
	return cause
}

// Services exposes the shared service container for tests and diagnostics.
func (m *Machine) Services() *shared.Services { return m.services }

// Owner exposes the machine's shared-service owner ID for tests.
func (m *Machine) Owner() shared.OwnerID { return m.owner }

// VM exposes the underlying Java interpreter for tests and diagnostics.
func (m *Machine) VM() *skengine.VM { return m.vm }

// UncaughtGuestExceptions reports how many exceptions the title let escape an
// event callback or a thread, and the text of the most recent one. The title
// kept running past each of them, as it would on a handset; a tool that wants
// to stop at one, the way the session used to end there, compares the count
// between frames. The text is the fault the session used to end with, so a
// report keyed on it keeps matching the same defect.
func (m *Machine) UncaughtGuestExceptions() (uint64, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vm == nil {
		return 0, ""
	}
	count, last, _ := m.vm.UncaughtExceptions()
	return count, last.Text
}
