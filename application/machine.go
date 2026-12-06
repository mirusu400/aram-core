// Package application implements ARAM's WIPI native-application machine.
package application

import (
	"context"
	"errors"
	"fmt"
	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	raptorrt "github.com/mirusu400/aram-core/application/internal/raptor"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	"github.com/mirusu400/aram-core/netauth"
	"image"
	"image/color"
	"image/draw"
	"sort"
	"sync"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/application/internal/guestgeom"
	"github.com/mirusu400/aram-core/application/internal/minigame"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/loader"
	shared "github.com/mirusu400/aram-core/runtime"
	"github.com/mirusu400/aram-networkd/protocol"
)

const (
	DefaultProfileID = guest.DefaultProfileID
	DefaultStackBase = guest.DefaultStackBase
	DefaultStackSize = guest.DefaultStackSize
	DefaultRunBudget = uint64(1)
	// DefaultHandsetRunBudget models the application CPU time available on a
	// mid-2000s ARM9 handset during one 60 Hz video quantum. Product adapters
	// use this value while deterministic tools can retain DefaultRunBudget or
	// request another deliberately small slice.
	DefaultHandsetRunBudget = uint64(750_000)
	// DefaultRaptorFrameRunBudget lets software-rendered Raptor callbacks
	// reach their timer/presentation boundaries within a video quantum.
	// This is a bounded product execution allowance, not a CPU clock model.
	DefaultRaptorFrameRunBudget = uint64(24_000_000)
	// DefaultKTFHandsetRunBudget models the application CPU time available on
	// a mid-2000s ARM9 KTF handset during one 60 Hz video quantum. It is kept
	// separate from DefaultRunBudget so deterministic tools can still request
	// deliberately tiny execution slices.
	DefaultKTFHandsetRunBudget = uint64(1_000_000)
	DefaultMemoryLimit         = uint64(512 << 20)
	maxApplicationSize         = int64(512 << 20)
	// KTF Java applications need enough instructions per host video quantum
	// for their cooperative game and paint threads to make visible progress.
	// A 1K slice leaves several real titles in initialization indefinitely at
	// ordinary 60 Hz frontend scheduling.
	ktfTaskSlicesPerQuantumMax = 64
	// ktfPresentsPerQuantumMax bounds how many frames the guest may submit
	// inside one presentation quantum before the quantum ends. Four is the
	// measured knee: 메이플스토리 궁수편's main menu is fully on screen for 5 frames
	// at one, 61 at two and 67 at four, and no higher value improves it, while
	// eight is already enough for 스파이더맨3 to overflow the Java task table.
	ktfPresentsPerQuantumMax = 4
	// ktfQuantumStepsMax bounds how many pieces one KTF presentation quantum
	// may be handed to the guest in. Stopping the clock on a title's own timer
	// deadlines needs only one or two pieces; the cap keeps a title that sleeps
	// in one-millisecond steps from paying for a service advance per
	// millisecond, at the cost of rounding the rest of that quantum as before.
	ktfQuantumStepsMax = 8
	// guest.WIPIFrameDuration is the guest time one native-WIPI, Raptor, or EADS
	// presentation quantum advances.
)

var (
	ErrUnsupportedSource = errors.New("unsupported WIPI application source")
	ErrInvalidState      = guest.ErrInvalidState
)

type CPUFactory func() cpu.Backend

// Factory creates a fresh application machine for each source. The portable
// interpreter is the default so product portability does not depend on CGO or
// executable host memory.
type Factory struct {
	NewCPU    CPUFactory
	RunBudget uint64
	// FrameRunBudget is the generic native-WIPI execution budget for one
	// presentation quantum. Zero inherits RunBudget.
	FrameRunBudget uint64
	// RaptorFrameRunBudget overrides FrameRunBudget for Raptor callbacks.
	// Zero inherits FrameRunBudget, including deliberately small debug slices.
	RaptorFrameRunBudget uint64
	// PXOFrameRunBudget bounds one LG PXO1 callback. Zero uses the PXO1
	// product default; it does not inherit the much smaller WIPI quantum.
	PXOFrameRunBudget uint64
	KTFRunBudget      uint64
	MemoryLimit       uint64
	FramebufferSize   image.Point
	// GuestWidthOverride widens the guest framebuffer to at least this many
	// pixels (experimental widescreen), keeping each loader's native height. Zero
	// leaves the native width. Unlike FramebufferSize it survives loaders that
	// resize the frame from a package descriptor (KTF), because it is reapplied
	// after that resize. A title only fills the extra width if it lays its scene
	// out from the runtime-reported screen size.
	GuestWidthOverride int
	// GuestAspect widens the guest framebuffer to at least the title's native
	// height scaled by X/Y (experimental widescreen), so titles built for
	// different handset heights come out at one shape. The zero value leaves
	// the native width; with GuestWidthOverride the wider request wins.
	GuestAspect image.Point
	Resources   map[string][]byte
	// RaptorNet, when set, services the LGT carrier network/DRM ordinals
	// (106/238) for raptor titles. The composition root (aram-emu) injects an
	// aram-networkd backend; leaving it nil keeps the default behavior.
	RaptorNet       netauth.Backend
	RankingExchange shared.RankingExchange
	SocketExchange  shared.SocketExchange
	HTTPRoutes      shared.HTTPRouteProvider
	// OfflineCarrierAuth acknowledges LGT carrier billing-auth socket requests
	// so an auth-gated title (테일즈위버's 게임시작 login) reaches gameplay offline
	// instead of blocking on its connecting screen forever, the way a live
	// carrier would answer. NewFactory enables it; set it false to opt out.
	OfflineCarrierAuth bool
	CarrierExchange    protocol.CarrierExchange
	// FallbackFont selects the embedded handset bitmap font used to render
	// guest text that has no glyphs of its own. Empty inherits the runtime
	// default (galmuri9); "neodgm" selects the softer NeoDunggeunmo look.
	FallbackFont string
	// WallEpochMillis is the wall-clock time (Unix milliseconds, UTC) the guest
	// clock reads when the machine starts. Zero keeps the fixed default
	// (runtime.DefaultWallEpochMillis), which is what makes headless runs
	// reproducible; a product host passes the user's clock so a title that
	// keeps a calendar or measures time away from the game sees a real date.
	// It is a clock setting, not part of the service configuration, so a state
	// saved under one start time loads under another.
	WallEpochMillis int64
	// AudioMixMode selected the enhanced "mixing" audio policy, where a looping
	// track was detached from its clip and kept playing over one-shot effects
	// instead of the title being able to silence it. That policy violated WIPI
	// stop and clip-lifetime semantics and has been removed, so the flag no
	// longer changes playback: concurrent clips mix in both settings, and a
	// guest Stop always stops. It is still accepted, saved, and restored so
	// existing settings and save states keep loading. It is a playback
	// preference, deliberately kept out of the profile configuration hash so it
	// never changes a title's deterministic identity.
	//
	// TODO: retire the setting through aram-frontend and aram-emu, or give it a
	// real behaviour again; the frontend still offers it as a live choice.
	AudioMixMode bool
	// OutputSampleRate overrides the audio render rate (Hz). Zero inherits the
	// runtime default (44,100). SMAF FM synthesis renders one operator/envelope
	// tick per output sample, so a lower rate (e.g. 22,050) trades audio quality
	// for roughly proportional CPU savings on weak hardware. Like AudioMixMode,
	// this is a playback preference, not part of a title's deterministic
	// identity.
	OutputSampleRate uint32
	// OutputChannels overrides the audio render channel count. Zero inherits the
	// runtime default (mono); one selects mono and two selects stereo. Like the
	// sample rate, this is a playback preference rather than part of a title's
	// deterministic identity.
	OutputChannels uint8
	// AllowUntrustedBREW explicitly opts the embedding product into executing
	// structurally validated BREW modules whose carrier signature is present but
	// not cryptographically verified by aram-core. The default is false. Exact
	// hash-qualified reference packages remain available without this opt-in.
	AllowUntrustedBREW bool
}

func NewFactory() Factory {
	return Factory{
		NewCPU:      selectedCPUFactory(),
		RunBudget:   DefaultRunBudget,
		MemoryLimit: DefaultMemoryLimit,
		FramebufferSize: image.Point{
			X: 240,
			Y: 320,
		},
		// The carrier billing servers are permanently shut down, so a handset
		// today only ever meets the dead carrier ARAM emulates. Acknowledge its
		// auth handshake by default; the responder only touches carrier-framed
		// (0xffff) socket traffic, so titles that never talk to it are
		// unaffected.
		OfflineCarrierAuth: true,
	}
}

func (f Factory) Create(ctx context.Context, source machinecore.Source) (machinecore.Machine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if machine, matched, err := f.createGNEX32Machine(ctx, source); matched || err != nil {
		return machine, err
	}
	if machine, matched, err := f.createPXOMachine(ctx, source); matched || err != nil {
		return machine, err
	}
	if machine, matched, err := f.createGVMMachine(ctx, source); matched || err != nil {
		return machine, err
	}
	if machine, matched, err := f.createSKVMMachine(ctx, source); matched || err != nil {
		return machine, err
	}
	if machine, matched, err := f.createBREWMachine(ctx, source); matched || err != nil {
		return machine, err
	}
	newCPU := f.NewCPU
	if newCPU == nil {
		newCPU = func() cpu.Backend { return interpreter.New() }
	}
	backend := newCPU()
	if backend == nil {
		return nil, machinecore.ErrBackendUnavailable
	}
	budget := f.RunBudget
	if budget == 0 {
		budget = DefaultRunBudget
	}
	frameBudget := f.FrameRunBudget
	if frameBudget == 0 {
		frameBudget = budget
	}
	memoryLimit := f.MemoryLimit
	if memoryLimit == 0 {
		memoryLimit = DefaultMemoryLimit
	}
	size := f.FramebufferSize
	if size.X <= 0 || size.Y <= 0 {
		size = image.Pt(240, 320)
	}
	// Experimental widescreen: widen the initial frame, keeping its height. A
	// loader that resizes the frame from a package descriptor (KTF) reapplies the
	// widening afterward.
	widening := f.guestWidening()
	factorySize := size
	size.X = widening.Apply(size.X, size.Y)
	machine := &Machine{
		cpu:                  backend,
		state:                machinecore.StateEmpty,
		runBudget:            budget,
		ktfRunBudget:         f.KTFRunBudget,
		memoryLimit:          memoryLimit,
		guestWidening:        widening,
		factoryFrameSize:     factorySize,
		nativeGuestWidth:     factorySize.X,
		newCPU:               newCPU,
		frame:                image.NewRGBA(image.Rect(0, 0, size.X, size.Y)),
		initialResources:     guest.CloneSliceMap(f.Resources),
		frameRunBudget:       frameBudget,
		raptorFrameRunBudget: f.RaptorFrameRunBudget,
		raptorNet:            f.RaptorNet,
		rankingExchange:      f.RankingExchange,
		socketExchange:       f.SocketExchange,
		httpRoutes:           f.HTTPRoutes,
		offlineCarrierAuth:   f.OfflineCarrierAuth,
		carrierExchange:      f.CarrierExchange,
		fallbackFont:         f.FallbackFont,
		wallEpochMillis:      f.WallEpochMillis,
		audioMixMode:         f.AudioMixMode,
		outputSampleRate:     f.OutputSampleRate,
		outputChannels:       f.OutputChannels,
		audioGeneration:      1,
	}
	if err := machine.Load(ctx, source); err != nil {
		_ = backend.Close()
		return nil, err
	}
	machine.armWidthFallback(f.Resources)
	machine.applyAudioMixMode()
	return machine, nil
}

// guestWidening is the factory's experimental widescreen request.
func (f Factory) guestWidening() guestgeom.Widening {
	return guestgeom.Widening{Width: f.GuestWidthOverride, Aspect: f.GuestAspect}
}

// SetAudioMixMode switches the audio policy on the running machine and
// remembers it for any later runtime (re)creation. It is safe to call while a
// title is loaded; the change is audible immediately, matching how mute and
// volume apply live rather than only on the next launch.
func (m *Machine) SetAudioMixMode(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := m.audioMixMode != on
	m.audioMixMode = on
	m.applyAudioMixMode()
	if changed {
		m.beginAudioGeneration(m.guestTimeLocked())
	}
}

// applyAudioMixMode pushes the selected audio policy onto whichever runtime is
// live. KTF and the shared WIPI runtime (which Raptor titles also boot) own the
// media service; the call is idempotent so it is safe to re-run after a state
// restore. The caller holds no lock during Factory.Create; SetAudioMixMode and
// LoadState call it under m.mu.
func (m *Machine) applyAudioMixMode() {
	if m.ktf != nil && m.ktf.Services != nil {
		m.ktf.Services.Media.SetAudioMixMode(m.audioMixMode)
	}
	if m.wipi != nil && m.wipi.Services != nil {
		m.wipi.Services.Media.SetAudioMixMode(m.audioMixMode)
	}
}

type ImageInfo struct {
	Name       string
	ProfileID  string
	SourceKind loader.Kind
	// ImageSHA256 identifies the loaded executable image rather than the file
	// that delivered it, so it survives re-archiving and repackaging. Cheats
	// and other hash-keyed data bind to it.
	ImageSHA256 string
	EntryPoint  uint32
	Mode        cpu.Mode
	TextAddress uint32
	TextSize    uint32
	BSSAddress  uint32
	BSSSize     uint32
	// CPUBackend is the identity name of the selected CPU backend (see
	// ARAM_CPU / cpu_select.go). It surfaces which core is executing the guest
	// so a swap is observable end-to-end through the product.
	CPUBackend string
}

type Machine struct {
	rankingExchange       shared.RankingExchange
	socketExchange        shared.SocketExchange
	httpRoutes            shared.HTTPRouteProvider
	mu                    sync.Mutex
	audioMu               sync.Mutex
	cpu                   cpu.Backend
	wipi                  *wipirt.Runtime
	minigame              *minigame.Runtime
	ktf                   *ktfrt.Runtime
	raptor                *raptorrt.Runtime
	clet                  *cletRuntime
	raptorNet             netauth.Backend
	offlineCarrierAuth    bool
	carrierExchange       protocol.CarrierExchange
	fallbackFont          string
	wallEpochMillis       int64
	audioMixMode          bool
	outputSampleRate      uint32
	outputChannels        uint8
	ktfStarted            bool
	state                 machinecore.State
	source                machinecore.Source
	info                  ImageInfo
	initialText           []byte
	initialContext        []byte
	initialResources      map[string][]byte
	lastResult            cpu.Result
	runBudget             uint64
	frameRunBudget        uint64
	raptorFrameRunBudget  uint64
	ktfRunBudget          uint64
	ktfPresentsPerQuantum int
	memoryLimit           uint64
	guestWidening         guestgeom.Widening
	factoryFrameSize      image.Point
	// nativeGuestWidth is the width the loaded title was built for, before
	// any widening.
	nativeGuestWidth       int
	newCPU                 CPUFactory
	widthFallback          widthFallback
	leftAnchor             leftAnchor
	presentationWidth      int
	frame                  *image.RGBA
	presentation           framePresentationCache
	input                  []machinecore.InputEvent
	closed                 bool
	hasSaveData            bool
	audioGeneration        uint64
	audioGenerationPending bool
	audioSampleRate        int
	audioChannels          int
	audioEpochGuestNS      int64
	publishedAudio         []machinecore.AudioChunk
	publishedAudioHead     int
	publishedAudioSamples  int
	publishedAudioDropped  uint64
	// audioCursorSample is the sample index one past the last published frame.
	// Chunk start indices are anchored to it rather than recomputed from guest
	// time, because the two disagree by a sample whenever an advance boundary
	// does not land on a whole output frame. A host that treats the stream as a
	// sample timeline reads that disagreement as a real discontinuity.
	audioCursorSample   uint64
	audioCursorValid    bool
	mediaOutputRevision uint64

	requestIDs externalRequestSequences
}

func (m *Machine) State() machinecore.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Machine) Start(ctx context.Context) error {
	m.noteWidenedStart()
	return m.recoverWidenedFault(ctx, m.start(ctx))
}

func (m *Machine) start(ctx context.Context) error {
	m.mu.Lock()
	isMinigame := m.minigame != nil
	isKTF := m.ktf != nil
	isRaptor := m.raptor != nil
	isClet := m.clet != nil
	m.mu.Unlock()
	if isMinigame {
		return m.RenderFirstFrame(ctx)
	}
	if isKTF {
		return m.runKTFSlice(ctx, 0)
	}
	if isRaptor {
		return m.startRaptor(ctx)
	}
	if isClet {
		return m.startClet(ctx)
	}
	return m.runSlice(ctx, false)
}

func (m *Machine) Pause() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	switch m.state {
	case machinecore.StateRunning:
		if err := m.cpu.Stop(); err != nil {
			return err
		}
		if m.wipi != nil {
			if err := m.wipi.Services.Coordinator.Transition(
				m.wipi.ServiceOwner,
				shared.LifecyclePaused,
				m.wipi.Services.Clock.Monotonic(),
				m.wipi.Services.Events,
			); err != nil {
				return err
			}
		}
		if m.ktf != nil {
			if err := m.ktf.Services.Coordinator.Transition(
				m.ktf.ServiceOwner,
				shared.LifecyclePaused,
				m.ktf.Services.Clock.Monotonic(),
				m.ktf.Services.Events,
			); err != nil {
				return err
			}
		}
		m.state = machinecore.StatePaused
		m.beginAudioGeneration(m.guestTimeLocked())
		return nil
	case machinecore.StatePaused:
		return nil
	default:
		return fmt.Errorf("pause from %s: %w", m.state, ErrInvalidState)
	}
}

func (m *Machine) Resume() error {
	m.mu.Lock()
	isKTF := m.ktf != nil
	isRaptor := m.raptor != nil
	isClet := m.clet != nil
	m.mu.Unlock()
	if isKTF {
		return m.runKTFSlice(context.Background(), 0)
	}
	if isRaptor {
		return m.stepRaptorFrame(context.Background())
	}
	if isClet {
		return m.stepCletFrame(context.Background())
	}
	return m.runSlice(context.Background(), false)
}

func (m *Machine) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state == machinecore.StateEmpty {
		return fmt.Errorf("stop from %s: %w", m.state, ErrInvalidState)
	}
	if err := m.cpu.Stop(); err != nil {
		return err
	}
	if m.wipi != nil {
		if err := m.wipi.Services.Coordinator.Transition(
			m.wipi.ServiceOwner,
			shared.LifecycleStopped,
			m.wipi.Services.Clock.Monotonic(),
			m.wipi.Services.Events,
		); err != nil {
			return err
		}
	}
	if m.ktf != nil {
		if err := m.ktf.Services.Coordinator.Transition(
			m.ktf.ServiceOwner,
			shared.LifecycleStopped,
			m.ktf.Services.Clock.Monotonic(),
			m.ktf.Services.Events,
		); err != nil {
			return err
		}
	}
	m.state = machinecore.StateStopped
	m.beginAudioGeneration(m.guestTimeLocked())
	return nil
}

func (m *Machine) Reset(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state == machinecore.StateRunning {
		return fmt.Errorf("reset from %s: %w", m.state, ErrInvalidState)
	}
	defer m.attachNetworkProviders()
	if err := ctx.Err(); err != nil {
		return err
	}
	m.beginAudioGeneration(0)
	m.leftAnchor = leftAnchor{}
	if m.ktf != nil {
		persistence, err := m.ktf.CapturePersistentState()
		if err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("capture KTF persistence for reset: %w", err)
		}
		pkg := m.ktf.Pkg
		profileID := m.info.ProfileID
		runtime, err := ktfrt.NewRuntimeForProfileRelaunch(
			m.cpu,
			pkg,
			m.frame,
			profileID,
			m.fallbackFont,
			m.outputSampleRate,
			m.outputChannels,
		)
		if err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("reset KTF services: %w", err)
		}
		if err := runtime.SetWallEpoch(m.wallEpochMillis); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("reset KTF wall clock: %w", err)
		}
		if err := runtime.RestorePersistentState(persistence); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		runtime.DeferThreads = true
		if err := runtime.ResetMappedMemory(); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		result, executable, err := runtime.Bootstrap(ctx)
		if err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf(
				"reset KTF bootstrap at PC 0x%08x after %d instructions: %w",
				result.PC,
				result.Instructions,
				err,
			)
		}
		if executable == 0 {
			m.state = machinecore.StateFaulted
			return errors.New("reset KTF bootstrap returned a null executable")
		}
		if err := runtime.Initialize(ctx); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("reset KTF runtime: %w", err)
		}
		m.ktf = runtime
		m.ktfStarted = false
		m.lastResult = cpu.Result{}
		m.input = nil
		draw.Draw(
			m.frame,
			m.frame.Bounds(),
			image.NewUniform(color.Black),
			image.Point{},
			draw.Src,
		)
		m.state = machinecore.StateReady
		m.requestIDs.nextSession()
		return nil
	}
	if len(m.initialContext) == 0 {
		return fmt.Errorf("reset without initial context: %w", ErrInvalidState)
	}
	var persistence wipirt.PersistentState
	if m.wipi != nil {
		var err error
		persistence, err = m.wipi.CapturePersistentState()
		if err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf(
				"capture public WIPI persistence for reset: %w",
				err,
			)
		}
	}
	if m.raptor != nil {
		javaStorage, databaseSizes := m.raptor.ExportJavaStorage()
		smsHost := m.raptor.SMSHost.Load()
		if err := m.raptor.RestoreImage(); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		if err := guest.ZeroMemory(m.cpu, DefaultStackBase, DefaultStackSize); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("clear Raptor stack: %w", err)
		}
		if err := m.wipi.Reset(); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("reset public WIPI runtime: %w", err)
		}
		if err := m.wipi.RestorePersistentState(persistence); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		if err := m.installWIPIResources(); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		if err := m.raptor.InstallInterfaces(); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		if javaStorage != nil {
			if err := m.raptor.ImportJavaStorage(*javaStorage, databaseSizes); err != nil {
				m.state = machinecore.StateFaulted
				return fmt.Errorf("restore Raptor Java storage for reset: %w", err)
			}
			if smsHost != nil {
				m.raptor.Java.Host.CopySMSInboxFrom(smsHost)
			}
		}
		if err := m.cpu.RestoreContext(m.initialContext); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("restore initial Raptor CPU context: %w", err)
		}
		m.lastResult = cpu.Result{}
		m.input = nil
		draw.Draw(m.frame, m.frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
		m.state = machinecore.StateReady
		m.requestIDs.nextSession()
		return nil
	}
	if err := m.cpu.WriteMemory(m.info.TextAddress, m.initialText); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("restore initial text: %w", err)
	}
	if err := guest.ZeroMemory(m.cpu, m.info.BSSAddress, m.info.BSSSize); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("clear BSS: %w", err)
	}
	if err := guest.ZeroMemory(m.cpu, DefaultStackBase, DefaultStackSize); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("clear stack: %w", err)
	}
	if m.clet != nil {
		if err := m.cpu.WriteMemory(m.clet.dataBase, m.clet.initialData); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("restore initial Clet data: %w", err)
		}
		m.clet.started = false
	}
	if m.wipi != nil {
		if err := m.wipi.Reset(); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("reset public WIPI runtime: %w", err)
		}
		if err := m.wipi.RestorePersistentState(persistence); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		if err := m.installWIPIResources(); err != nil {
			m.state = machinecore.StateFaulted
			return err
		}
		if m.clet != nil {
			if err := m.clet.installImports(m.cpu, m.wipi); err != nil {
				m.state = machinecore.StateFaulted
				return err
			}
		}
	}
	if m.minigame != nil {
		if err := m.minigame.Reset(); err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("reset MinigameQVGAOEM runtime: %w", err)
		}
	}
	if err := m.cpu.RestoreContext(m.initialContext); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("restore initial CPU context: %w", err)
	}
	m.lastResult = cpu.Result{}
	m.input = nil
	draw.Draw(m.frame, m.frame.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	m.state = machinecore.StateReady
	m.requestIDs.nextSession()
	return nil
}

func (m *Machine) StepFrame(ctx context.Context) error {
	return m.recoverWidenedFault(ctx, m.stepFrame(ctx))
}

func (m *Machine) stepFrame(ctx context.Context) error {
	m.mu.Lock()
	isMinigame := m.minigame != nil
	isKTF := m.ktf != nil
	isRaptor := m.raptor != nil
	isClet := m.clet != nil
	m.mu.Unlock()
	if isMinigame {
		return m.stepMinigameFrame(ctx)
	}
	if isKTF {
		return m.runKTFSlice(ctx, ktfrt.FrameDuration)
	}
	if isRaptor {
		return m.stepRaptorFrame(ctx)
	}
	if isClet {
		return m.stepCletFrame(ctx)
	}
	_, stopped, err := m.pumpWIPICallbacks(ctx, guest.WIPIFrameDuration)
	if err != nil || stopped {
		return err
	}
	if err := m.runSlice(ctx, true); err != nil {
		return err
	}
	m.mu.Lock()
	pumpPending := m.state == machinecore.StatePaused &&
		len(m.wipi.PendingCallbacks) != 0
	m.mu.Unlock()
	if pumpPending {
		_, _, err = m.pumpWIPICallbacks(ctx, 0)
	}
	return err
}

func (m *Machine) QueueInput(event machinecore.InputEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if err := event.Validate(); err != nil {
		return err
	}
	if len(m.input) >= 1024 {
		return fmt.Errorf("input queue is full")
	}
	m.dropWidthFallbackLocked()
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
	if m.ktf != nil && m.ktf.Services != nil {
		// KTF Java paint callbacks draw cooperatively across several host
		// quanta. Exposing their shared working buffer here lets frontends see
		// partially cleared or half-drawn screens before recordPresentation
		// commits them. The graphics service keeps an immutable copy of the
		// most recently submitted frame for exactly this boundary.
		presented := m.ktf.Services.Graphics.LastFrame()
		if presented.Sequence != 0 {
			if centred := m.anchoredCopyLocked(presented.Image()); centred != nil {
				return centred
			}
			return m.presentGuestFrame(presented.Image())
		}
		blank := image.NewRGBA(m.presentationBounds())
		draw.Draw(
			blank,
			blank.Bounds(),
			image.NewUniform(color.Black),
			image.Point{},
			draw.Src,
		)
		return blank
	}
	return m.snapshotGuestFrame()
}

func (m *Machine) DrainAudio() machinecore.AudioChunk {
	if published := m.DrainPublishedAudio(); published.Generation != 0 {
		return published
	}
	m.mu.Lock()
	var audio shared.AudioBuffer
	var end time.Duration
	switch {
	case m.ktf != nil && m.ktf.Services != nil:
		audio = m.ktf.Services.Media.Drain()
		end = m.ktf.Services.Clock.Monotonic()
	case m.wipi != nil && m.wipi.Services != nil:
		audio = m.wipi.Services.Media.Drain()
		end = m.wipi.Services.Clock.Monotonic()
	default:
		m.mu.Unlock()
		return machinecore.AudioChunk{}
	}
	m.mu.Unlock()
	if len(audio.PCM16) == 0 || audio.SampleRate <= 0 || audio.Channels <= 0 {
		return m.DrainPublishedAudio()
	}
	frames := len(audio.PCM16) / audio.Channels
	duration := time.Duration(int64(frames) * int64(time.Second) / int64(audio.SampleRate))
	start := end - duration
	if start < 0 {
		start = 0
	}
	m.publishAudioBuffer(audio, start)
	return m.DrainPublishedAudio()
}

// closeRunWait bounds how long Close waits for a run in another goroutine to
// leave the backend. A run stops within one slice of being asked; the bound
// only keeps a Close made from inside that run from waiting on itself.
const closeRunWait = 2 * time.Second

// waitForRunToEnd asks the run in progress to stop and waits until it has
// put the machine's state back. Closing the backend under it released the
// translated code and guest memory the run was still executing in.
func (m *Machine) waitForRunToEnd() {
	deadline := time.Now().Add(closeRunWait)
	for {
		_ = m.cpu.Stop()
		m.mu.Lock()
		running := m.state == machinecore.StateRunning
		m.mu.Unlock()
		if !running || time.Now().After(deadline) {
			return
		}
		time.Sleep(200 * time.Microsecond)
	}
}

func (m *Machine) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.beginAudioGeneration(m.guestTimeLocked())
	running := m.state == machinecore.StateRunning
	m.mu.Unlock()

	if running {
		m.waitForRunToEnd()
	}
	var javaErr error
	if m.raptor != nil {
		javaErr = m.raptor.DestroyRaptorJava()
	}
	err := errors.Join(m.cpu.Close(), javaErr)

	m.mu.Lock()
	m.destroyGuestServicesLocked()
	m.state = machinecore.StateStopped
	m.requestIDs.nextSession()
	m.mu.Unlock()
	return err
}

// destroyGuestServicesLocked moves the guest's service adapters to their
// destroyed lifecycle. Callers hold m.mu.
func (m *Machine) destroyGuestServicesLocked() {
	if m.wipi != nil {
		if adapter, adapterErr := m.wipi.Services.Coordinator.Adapter(
			m.wipi.ServiceOwner,
		); adapterErr == nil && adapter.Lifecycle != shared.LifecycleDestroyed {
			_ = m.wipi.Services.Coordinator.Transition(
				m.wipi.ServiceOwner,
				shared.LifecycleDestroyed,
				m.wipi.Services.Clock.Monotonic(),
				nil,
			)
		}
	}
	if m.ktf != nil {
		if adapter, adapterErr := m.ktf.Services.Coordinator.Adapter(
			m.ktf.ServiceOwner,
		); adapterErr == nil && adapter.Lifecycle != shared.LifecycleDestroyed {
			_ = m.ktf.Services.Coordinator.Transition(
				m.ktf.ServiceOwner,
				shared.LifecycleDestroyed,
				m.ktf.Services.Clock.Monotonic(),
				nil,
			)
		}
	}
}

var _ machinecore.Factory = Factory{}
var _ machinecore.Machine = (*Machine)(nil)
