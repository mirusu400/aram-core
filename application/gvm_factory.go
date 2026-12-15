package application

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/application/internal/gvmhost"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/gvm"
	"github.com/mirusu400/aram-core/loader"
	"github.com/mirusu400/aram-core/loader/gnex"
	"github.com/mirusu400/aram-core/profile"
	shared "github.com/mirusu400/aram-core/runtime"
)

const (
	// GVMKernelProfileID explicitly opts into bounded initial-dispatch diagnostics.
	// It is not a playability, rendering, input, timer-delivery or save-state profile.
	GVMKernelProfileID = "gvm-kernel-v1/skt/diagnostic"
	// GVMOperationalProfileID opts hash-qualified SKT corpora into event-dispatch
	// execution and presentation. It is not general GNEX support.
	GVMOperationalProfileID           = "gvm-kernel-v1/skt/operational"
	GVMOperationalSHA256              = "97fe208a02530ca21c6b47d7fa73cd60271aeeddd2305d2a972a217c97a4124f"
	GVMHackSignOperationalSHA256      = "3ddab790645e84c2d91ffb675d3842717da2a2c8c02d012ca800b20a7a55c9c0"
	GVMRagnarokOperationalSHA256      = "5c73bf6960bea012368232de7398284cb628b8969c74b8ea1311aea740a49f25"
	GVMNomOperationalSHA256           = "213e52c594bce9110bf9c78a3cb8fbdcf483d6d5c22c6d8c2da7f0cbef15f4e9"
	GVMFruitOperationalSHA256         = "d3cd7bcd6da306bfcc4c22d61f356d657f738c4ce1c52bdf213b64b46ecf4cc5"
	GVMMashiOperationalSHA256         = "5606569896e8e32aac04f9b2c2e09e91e6f3ebbb28b77bb0a2416ddfe2568437"
	GVMFantasyOperationalSHA256       = "c3605afd1699b57b06fd9d244248c6cb8b16d5f8dbe9bbdbd6ae5e8e17fabfb3"
	GVMStripOperationalSHA256         = "010a180b2b62d101d1ed42dfc8d26f4a22e2d84782685b8182fa149b330e286c"
	GVMNorthOperationalSHA256         = "8e1fe3b2690246c5ef0a7c515232aac62fc9e5f64af77b41b25a9d92ed4b1074"
	GVMNomAlternateSHA256             = "192cbe77da2a0bd590de85597dffe8649073867f72a74a7d1da03d16064805d4"
	GVMFruitAlternateSHA256           = "aa8b15a034ee4e5e7b034c733fccbd78f5ba4ce85789524346f1f083000f97e4"
	GVMFantasyAlternateSHA256         = "701358f8c4f0b8b6018630c83a8b5f30cf6fd192592a86c7d75f36f7ba5fb3a5"
	GVMNorthAlternateSHA256           = "8d6f2315f6b470124af8e9757d2d67a4ee9713432d762e52fb291d823497f17d"
	GVMKangHoDongOperationalSHA256    = "e1f8bc9c0e99fd9614427ac36c470777bd2a52df10f2acdd2b276ed72a6986b4"
	GVMCleanTimeOperationalSHA256     = "1500a7a3be1dab83e2e6212ec740a57e157d433068031e10f6dc383cf3465846"
	GVMSwordMasterOperationalSHA256   = "e1b2a614fb1e2d6b850b101fd0d26478e7d7f58cba004cfe3955995a87393792"
	GVMCrowOperationalSHA256          = "b7c4cf261fd128e8b5692fb38b5a56bf74b84cf63bccefc15804e202a9716521"
	GVMHeroLegendOperationalSHA256    = "3200793549cace4f64de37d8fbd851393abca42bc41bb3705f1d3aaf39a7fda8"
	GVMFightOinyongOperationalSHA256  = "f1fe501d0e8e4075ec1c0158d66fc31353fd221caad725bdaa474e5c4b175189"
	GVMFightOinyong2OperationalSHA256 = "a917e494a47d55e140bca181b16a3315d8482d0bff600693bace998d5212937c"
	GVMShiningStoneOperationalSHA256  = "757c56d2ce1ea7616702676929f0bb90f67dedeeb491408cd0c56595876d4974"
	defaultGVMWidth                   = int32(240)
	defaultGVMHeight                  = int32(240)
	// The qualified titles lay out from the LCD size the loader seeds into
	// reserved symbols 1 and 2; 128x160 is a handset size all of them support.
	operationalGVMWidth         = int32(128)
	operationalGVMHeight        = int32(160)
	defaultGVMBudget            = uint64(1)
	defaultGVMOperationalBudget = uint64(1_000_000)
	// SKT gamma level 3 is the neutral handset default. Titles may replace it
	// through opcode 59 before drawing.
	operationalGVMInitialMapping = uint8(3)
)

type gvmOperationalConfig struct {
	width            int32
	height           int32
	orientation      gvmhost.DisplayOrientation
	northMediaSuffix bool
	nomMediaTail     bool
}

var operationalGVM = gvmOperationalConfig{width: operationalGVMWidth, height: operationalGVMHeight}

func gvmWith(update func(*gvmOperationalConfig)) gvmOperationalConfig {
	config := operationalGVM
	update(&config)
	return config
}

var gvmOperationalCorpora = map[string]gvmOperationalConfig{
	GVMOperationalSHA256:         operationalGVM,
	GVMHackSignOperationalSHA256: operationalGVM,
	GVMRagnarokOperationalSHA256: operationalGVM,
	GVMNomOperationalSHA256: gvmWith(func(c *gvmOperationalConfig) {
		c.orientation = gvmhost.DisplayOrientationAlternate
		c.nomMediaTail = true
	}),
	GVMFruitOperationalSHA256:   operationalGVM,
	GVMMashiOperationalSHA256:   operationalGVM,
	GVMFantasyOperationalSHA256: operationalGVM,
	GVMStripOperationalSHA256:   operationalGVM,
	GVMNorthOperationalSHA256:   gvmWith(func(c *gvmOperationalConfig) { c.northMediaSuffix = true }),
	GVMNomAlternateSHA256: gvmWith(func(c *gvmOperationalConfig) {
		c.orientation = gvmhost.DisplayOrientationAlternate
		c.nomMediaTail = true
	}),
	GVMFruitAlternateSHA256:           operationalGVM,
	GVMFantasyAlternateSHA256:         operationalGVM,
	GVMNorthAlternateSHA256:           gvmWith(func(c *gvmOperationalConfig) { c.northMediaSuffix = true }),
	GVMKangHoDongOperationalSHA256:    operationalGVM,
	GVMCleanTimeOperationalSHA256:     operationalGVM,
	GVMSwordMasterOperationalSHA256:   operationalGVM,
	GVMCrowOperationalSHA256:          operationalGVM,
	GVMHeroLegendOperationalSHA256:    operationalGVM,
	GVMFightOinyongOperationalSHA256:  operationalGVM,
	GVMFightOinyong2OperationalSHA256: operationalGVM,
	GVMShiningStoneOperationalSHA256:  operationalGVM,
}

var (
	ErrGVMInputUnavailable = errors.New("application: GVM input delivery is unavailable")
	ErrGVMStateUnavailable = errors.New("application: GVM save states are unavailable")
	errGVMTimerBoundary    = errors.New("application: GVM timer delivery boundary")
)

// gvmTimerBoundary models GVM2X's three guest timer slots (host timer IDs
// 0x1000..0x1002). Natively they are the only source of event-entry
// dispatches: each WM_TIMER publishes its slot in symbol 0 and runs the
// event entry (sub_41E450).
type gvmTimerBoundary struct {
	mode     uint8
	interval int16
	selector uint16
	reached  bool
	terminal bool
	frame    uint64
	slots    [3]gvmTimerSlot
}

type gvmTimerSlot struct {
	interval int16
	selector uint16
	nextTick uint64
	active   bool
}

func (s *gvmTimerBoundary) RequestGVMTimer(interval int16, selector uint16) error {
	return s.RequestGVMTimerMode(0, interval, selector)
}

func (s *gvmTimerBoundary) RequestGVMTimerMode(mode uint8, interval int16, selector uint16) error {
	s.mode = mode
	s.interval, s.selector = interval, selector
	s.reached = true
	if s.terminal {
		return errGVMTimerBoundary
	}
	if mode >= uint8(len(s.slots)) {
		return fmt.Errorf("invalid GVM timer mode %d", mode)
	}
	// The native timer installer ignores intervals below 10 ms. A zero or
	// negative interval cancels the slot through its separate cancel path.
	if interval >= 10 {
		s.slots[mode] = gvmTimerSlot{
			interval: interval,
			selector: selector,
			nextTick: s.frame*1000 + uint64(interval)*60,
			active:   true,
		}
	}
	return nil
}

func (s *gvmTimerBoundary) CancelGVMTimerMode(mode uint8) error {
	if mode < uint8(len(s.slots)) {
		s.slots[mode] = gvmTimerSlot{}
	}
	if s.reached && s.mode == mode {
		s.mode, s.interval, s.selector, s.reached = 0, 0, 0, false
	}
	return nil
}

// advanceFrame moves the timer clock by one emulated 60 Hz frame.
func (s *gvmTimerBoundary) advanceFrame() { s.frame++ }

// takeDue reports whether a slot fires in the current frame and schedules its
// next tick. Like coalesced WM_TIMER messages, a slot fires at most once per
// frame. A zero selector makes the slot one-shot; other selectors repeat.
// Callers ask slot by slot so a dispatch that cancels or re-arms a later slot
// takes effect within the same frame.
func (s *gvmTimerBoundary) takeDue(mode uint8) bool {
	if int(mode) >= len(s.slots) {
		return false
	}
	slot := &s.slots[mode]
	now := s.frame * 1000
	if !slot.active || now < slot.nextTick {
		return false
	}
	if slot.selector == 0 {
		slot.active = false
	} else {
		period := uint64(slot.interval) * 60
		for slot.nextTick <= now {
			slot.nextTick += period
		}
	}
	return true
}

type gvmFramePublisher struct {
	mu       sync.Mutex
	latest   image.Image
	presents uint64
}

func (p *gvmFramePublisher) PublishGVMFrame(frame image.Image) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.latest = frame
	p.presents++
	return nil
}

func (p *gvmFramePublisher) snapshot() (image.Image, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.latest, p.presents
}

type gvmDecodedMediaServices struct {
	clock         *shared.Clock
	registry      *shared.Registry
	media         *shared.Media
	events        *shared.EventBus
	owner         shared.OwnerID
	audioType     int32
	revision      uint64
	revisionEpoch time.Duration
}

func newGVMDecodedMediaServices(clock *shared.Clock) (*gvmDecodedMediaServices, error) {
	if clock == nil {
		return nil, fmt.Errorf("initialize GVM audio: %w", shared.ErrInvalidArgument)
	}
	registry := shared.NewRegistry(shared.DefaultMaxObjects)
	media, err := shared.NewMedia(registry, shared.DefaultMediaLimits())
	if err != nil {
		return nil, err
	}
	return &gvmDecodedMediaServices{
		clock:     clock,
		registry:  registry,
		media:     media,
		events:    shared.NewEventBus(shared.DefaultMaxEvents, shared.DefaultMaxEventData),
		owner:     1,
		audioType: 5,
	}, nil
}

func gvmEncodedSound(data []byte) (string, []byte, error) {
	if len(data) < 6 || data[0] != 2 || data[1] != 0 {
		return "", nil, fmt.Errorf("%w: unsupported GVM audio discriminator", shared.ErrMediaUnsupported)
	}
	payload := data[2:]
	switch string(payload[:4]) {
	case "MMMD":
		return "audio/mmf", payload, nil
	case "MThd":
		return "audio/midi", payload, nil
	case "RIFF":
		return "audio/wav", payload, nil
	default:
		return "", nil, fmt.Errorf("%w: unsupported GVM audio payload", shared.ErrMediaUnsupported)
	}
}

func (s *gvmDecodedMediaServices) LoadGVMMedia(index uint16, data []byte) error {
	mediaType, payload, err := gvmEncodedSound(data)
	if err != nil {
		return fmt.Errorf("load GVM media %d: %w", index, err)
	}
	registry := shared.NewRegistry(shared.DefaultMaxObjects)
	media, err := shared.NewMedia(registry, shared.DefaultMediaLimits())
	if err != nil {
		return fmt.Errorf("load GVM media %d: %w", index, err)
	}
	clip, err := media.CreateClip(s.owner, mediaType, uint64(len(payload)))
	if err != nil {
		return fmt.Errorf("load GVM media %d: %w", index, err)
	}
	if _, err := media.Append(s.owner, clip, payload); err != nil {
		return fmt.Errorf("load GVM media %d: %w", index, err)
	}
	if err := media.Prepare(s.owner, clip); err != nil {
		return fmt.Errorf("load GVM media %d: %w", index, err)
	}
	if err := media.Play(s.owner, clip, 1); err != nil {
		return fmt.Errorf("load GVM media %d: %w", index, err)
	}
	// Install only after the entire replacement has decoded and started. A bad
	// resource therefore cannot tear down the currently sounding clip.
	s.media = media
	s.registry = registry
	s.events = shared.NewEventBus(shared.DefaultMaxEvents, shared.DefaultMaxEventData)
	s.bumpRevision()
	return nil
}

func (s *gvmDecodedMediaServices) ResetGVMAudio(audioType int32) error {
	if audioType != 5 && audioType != 6 {
		return fmt.Errorf("reset GVM audio type %d: %w", audioType, shared.ErrInvalidArgument)
	}
	registry := shared.NewRegistry(shared.DefaultMaxObjects)
	media, err := shared.NewMedia(registry, shared.DefaultMediaLimits())
	if err != nil {
		return err
	}
	s.media = media
	s.registry = registry
	s.events = shared.NewEventBus(shared.DefaultMaxEvents, shared.DefaultMaxEventData)
	s.audioType = audioType
	s.bumpRevision()
	return nil
}

func (s *gvmDecodedMediaServices) bumpRevision() {
	if s.revision == ^uint64(0) {
		s.revision = 1
	} else {
		s.revision++
	}
	s.revisionEpoch = s.clock.Monotonic()
}

func (s *gvmDecodedMediaServices) advance(delta time.Duration) error {
	start := s.clock.Monotonic()
	end := start + delta
	if end < start {
		return fmt.Errorf("advance GVM audio: %w", shared.ErrLimitExceeded)
	}
	if err := s.media.Advance(start, end, s.events); err != nil {
		return err
	}
	if err := s.clock.Advance(delta); err != nil {
		return err
	}
	for {
		if _, ready := s.events.PopReady(end); !ready {
			break
		}
	}
	return nil
}

func (s *gvmDecodedMediaServices) drainTimed() (shared.AudioBuffer, time.Duration, uint64) {
	audio, start := s.media.DrainTimed()
	if len(audio.PCM16) == 0 {
		start = s.revisionEpoch
	}
	return audio, start, s.revision
}

// GVMDiagnosticBoundary describes the first host-service boundary reached by
// the explicit GVM diagnostic profile. It is diagnostic evidence, not delivery.
type GVMDiagnosticBoundary struct {
	Kind     string
	Interval int16
	Selector uint16
}

const maxGVMPendingKeys = 1024

type gvmScheduledKey struct {
	At  time.Duration
	Key profile.KeyCode
}

// A canceled dispatch retains the VM's PC and stacks. Keep its host-side
// progress too, so resuming cannot fire a timer twice, lose the rest of a
// frame, or reset the instruction budget. At a frame boundary all fields
// are zero. Each timer slot is claimed before entering its guest code.
type gvmProgress struct {
	SlotsDone    uint8
	Remaining    time.Duration
	Instructions uint64
	InputCode    uint16
}

const gvmFrameDuration = time.Second / 60

type gvmMachine struct {
	mu                     sync.Mutex
	state                  machinecore.State
	source                 machinecore.Source
	packageSGS             []byte
	vm                     *gvm.VM
	timer                  *gvmTimerBoundary
	budget                 uint64
	lastResult             cpu.Result
	operational            bool
	fallbackFont           string
	wallEpochMillis        int64
	endEntry               uint32
	eventEntry             uint32
	inputEntry             uint32
	frames                 *gvmFramePublisher
	clock                  *shared.Clock
	random                 *shared.Random
	display                *gvmhost.DisplayAdapter
	mediaServices          *gvmDecodedMediaServices
	persistent             *gvmPersistentStore
	hostRequests           *gvmHostRequests
	requestIDs             externalRequestSequences
	width                  int32
	height                 int32
	orientation            gvmhost.DisplayOrientation
	pendingKeys            []gvmScheduledKey
	progress               gvmProgress
	inputDispatches        uint64
	lastInputCode          uint16
	lastInputResult        cpu.Result
	reservedSymbols        bool
	northMediaSuffix       bool
	nomMediaTail           bool
	audioGeneration        uint64
	audioGenerationPending bool
	audioEpochGuestNS      int64
	audioCursorSample      uint64
	audioCursorValid       bool
	mediaOutputRevision    uint64
	closed                 bool
}

func (f Factory) createGVMMachine(ctx context.Context, input *applicationInput) (machinecore.Machine, bool, error) {
	source := input.source
	explicit := source.ProfileID == GVMKernelProfileID || source.ProfileID == GVMOperationalProfileID
	automatic := source.ProfileID == "" &&
		(source.Format == string(loader.KindGNEX) || source.Format == string(loader.KindJava))
	if !explicit && !automatic {
		return nil, false, nil
	}
	if err := input.read(ctx); err != nil {
		return nil, true, err
	}
	source, data := input.source, input.data
	actualSHA256 := source.SHA256
	config, qualified := gvmOperationalCorpora[actualSHA256]
	if automatic && !qualified {
		return nil, false, nil
	}
	pkg, err := gnex.Inspect(data)
	if err != nil {
		return nil, true, fmt.Errorf("inspect GVM application: %w", err)
	}
	operational := source.ProfileID == GVMOperationalProfileID || automatic
	if operational && !qualified {
		return nil, true, fmt.Errorf("load %q: operational GVM profile does not support outer SHA-256 %s", source.Name, actualSHA256)
	}
	if automatic {
		source.ProfileID = GVMOperationalProfileID
	}
	source.Format = string(loader.KindGNEX)
	budget := f.FrameRunBudget
	if budget == 0 {
		if operational {
			budget = defaultGVMOperationalBudget
		} else {
			budget = f.RunBudget
			if budget == 0 {
				budget = defaultGVMBudget
			}
		}
	}
	machine := &gvmMachine{
		state:            machinecore.StateReady,
		source:           source,
		packageSGS:       bytes.Clone(pkg.SGS),
		budget:           budget,
		operational:      operational,
		fallbackFont:     f.FallbackFont,
		wallEpochMillis:  f.WallEpochMillis,
		width:            config.width,
		height:           config.height,
		orientation:      config.orientation,
		northMediaSuffix: config.northMediaSuffix,
		nomMediaTail:     config.nomMediaTail,
	}
	if operational {
		headerOffset := pkg.Header.PrefixOffset
		if headerOffset < 0 || len(pkg.SGS)-headerOffset < 0x24 {
			return nil, true, fmt.Errorf("initialize operational GVM: SGS event entries at 0x20 and 0x22 are unavailable")
		}
		machine.endEntry = uint32(binary.LittleEndian.Uint16(pkg.SGS[headerOffset+0x1e : headerOffset+0x20]))
		machine.eventEntry = uint32(binary.LittleEndian.Uint16(pkg.SGS[headerOffset+0x20 : headerOffset+0x22]))
		machine.inputEntry = uint32(binary.LittleEndian.Uint16(pkg.SGS[headerOffset+0x22 : headerOffset+0x24]))
	}
	if err := machine.resetVMLocked(); err != nil {
		return nil, true, err
	}
	return machine, true, nil
}

func gvmAddressSpace(image gnex.ExecutionImage) gvm.AddressSpace {
	space := gvm.AddressSpace{
		FileStart:  uint32(image.SymbolFileStart),
		FileLength: uint32(image.SymbolFileEnd - image.SymbolFileStart),
		RAM:        image.SymbolRAM,
		Symbols:    make([]gvm.AddressSymbol, 0, len(image.Symbols)),
	}
	for _, symbol := range image.Symbols {
		binding := gvm.AddressSymbol{
			Region: gvm.AddressFile,
			Offset: uint32(symbol.BufferOffset - image.SymbolFileStart),
			Length: uint32(len(symbol.Data)),
		}
		if symbol.Mutable {
			binding.Region = gvm.AddressRAM
			binding.Offset = uint32(symbol.RAMOffset)
		}
		space.Symbols = append(space.Symbols, binding)
	}
	return space
}

func (m *gvmMachine) resetVMLocked() error {
	replacingVM := m.vm != nil
	image, err := gnex.DecodeExecutionImage(m.packageSGS)
	if err != nil {
		return fmt.Errorf("decode GVM execution image: %w", err)
	}
	m.reservedSymbols = m.operational && len(image.Symbols) >= 16
	if m.reservedSymbols {
		// The native loader (sub_41dfd0) seeds the reserved symbols, including
		// the LCD width and height titles lay their screens out from. Left at
		// zero, titles centre on the origin and divide by the screen size.
		image, err = PrepareGVMScalarPrefix(m.packageSGS, m.width, m.height)
		if err != nil {
			return fmt.Errorf("seed GVM reserved symbols: %w", err)
		}
		// The native start state (sub_4148F0) then publishes 1 in symbol 0
		// before it runs the entry.
		binary.LittleEndian.PutUint16(image.Symbols[0].Data, 1)
	}
	clock := new(shared.Clock)
	if err := clock.Restore(shared.ClockState{WallEpochMillis: m.wallEpochMillis, TimezoneOffsetMins: 540, Locale: "ko-KR"}); err != nil {
		return fmt.Errorf("initialize GVM diagnostic clock: %w", err)
	}
	random := shared.NewRandom(1, 4)
	if err := random.SetLCG214013Seed("gvm", 1); err != nil {
		return fmt.Errorf("initialize GVM diagnostic random stream: %w", err)
	}
	timer := &gvmTimerBoundary{terminal: !m.operational}
	width, height := defaultGVMWidth, defaultGVMHeight
	var display *gvmhost.DisplayAdapter
	var mediaServices *gvmDecodedMediaServices
	var media []gvm.MediaResource
	if m.operational {
		width, height = m.width, m.height
		m.frames = new(gvmFramePublisher)
		textConfig := shared.DefaultConfig()
		if m.fallbackFont != "" {
			textConfig.FallbackFont = m.fallbackFont
		}
		textServices, textErr := shared.NewServices(textConfig)
		if textErr != nil {
			return fmt.Errorf("initialize operational GVM text: %w", textErr)
		}
		display, err = gvmhost.NewDisplayAdapter(gvmhost.DisplayConfig{
			Width: int(width), Height: int(height),
			Orientation:    m.orientation,
			InitialMapping: operationalGVMInitialMapping,
			Palette:        gvmhost.SKTCompatibilityPalette{}, Publisher: m.frames,
			Text: textServices.Text, TextOwner: 1,
		})
		if err != nil {
			return fmt.Errorf("initialize operational GVM display: %w", err)
		}
		mediaServices, err = newGVMDecodedMediaServices(clock)
		if err != nil {
			return fmt.Errorf("initialize operational GVM audio: %w", err)
		}
		if m.persistent == nil {
			m.persistent = new(gvmPersistentStore)
		}
		media = make([]gvm.MediaResource, len(image.Media))
		if m.northMediaSuffix {
			if len(image.Media) <= 502 || !image.Media[502].Mutable || len(image.Media[502].Data) != 0 ||
				len(image.Media[79].Data) != 80 || bytes.IndexByte(image.Media[79].Data, 0) != 78 ||
				bytes.Count(image.Media[79].Data, []byte{'|'}) != 4 {
				return errors.New("north media boundary has unexpected source descriptor")
			}
		}
		if m.nomMediaTail && (len(image.Media) <= 161 || !bytes.Equal(image.Media[160].Data, []byte{12, 0}) ||
			image.Media[161].BufferOffset != image.Media[160].BufferOffset+2 ||
			uint64(image.Media[160].BufferOffset)+14 > uint64(len(image.Buffer))) {
			return errors.New("nom media boundary has unexpected source descriptor")
		}
		for i, record := range image.Media {
			media[i] = gvm.MediaResource{Data: record.Data}
			switch {
			case record.Mutable:
				media[i].Backing = gvm.MediaBackingArena
			case record.BufferOffset >= 0:
				media[i].Backing = gvm.MediaBackingFile
				media[i].FileOffset = record.BufferOffset
			}
		}
		if m.northMediaSuffix {
			media[502].VirtualSuffix = '|'
			media[502].HasVirtualSuffix = true
		}
		if m.nomMediaTail {
			// This exact title reads 12 bytes after a two-byte immutable
			// scalar. Keep the original contiguous SGS tail available to
			// that byte-indexing path within a bounded view.
			offset := image.Media[160].BufferOffset
			media[160].Data = image.Buffer[offset : offset+14]
		}
	} else {
		m.frames = nil
	}
	services := &gvm.ServiceConfig{
		DeviceQuery:    &gvm.DeviceQueryProfile{Width: width, Height: height, AudioType: 5},
		DeviceIdentity: &gvm.DeviceIdentityProfile{MIN: "0111234567", UserID: "98B49700F"},
		Clock:          clock, ClockPolicy: gvm.FixedOffsetNoDST,
		Random: random, RandomStream: "gvm",
		Timer: timer,
	}
	var hostRequests *gvmHostRequests
	if m.operational {
		hostRequests, err = newGVMHostRequests(clock)
		if err != nil {
			return fmt.Errorf("initialize GVM host requests: %w", err)
		}
		services.HostRequest = hostRequests
		services.EllipseOutline = display
		services.DisplayClear = display
		services.DisplayZero = display
		services.DisplayFill = display
		services.DisplayPresent = display
		services.DisplayCopy = display
		services.MappingSelect = display
		services.ColorSelect = display
		services.RectangleDraw = display
		services.LineDraw = display
		services.PointDraw = display
		services.EllipseDraw = display
		services.RectangleFill = display
		services.SpriteDraw = display
		services.SpriteTransform = display
		services.SpritePalette = display
		services.SpriteTransformPalette = display
		services.TextDraw = display
		services.AudioReset = mediaServices
		services.Media = media
		services.MediaFile = image.Buffer
		services.MediaLoad = mediaServices
		services.DataRead = m.persistent
		services.DataWrite = m.persistent
	}
	vm, err := gvm.NewWithAddressSpaceAndServices(
		image.Buffer,
		uint32(image.Entry),
		gvmAddressSpace(image),
		services,
	)
	if err != nil {
		return fmt.Errorf("initialize GVM kernel: %w", err)
	}
	m.vm = vm
	m.timer = timer
	m.clock = clock
	m.random = random
	m.display = display
	m.mediaServices = mediaServices
	m.hostRequests = hostRequests
	m.requestIDs.nextSession()
	if m.operational {
		m.mediaOutputRevision = mediaServices.revision
		if m.audioGeneration == 0 {
			m.audioGeneration = 1
		} else if replacingVM {
			m.nextGVMAudioGenerationLocked(0)
		}
	}
	m.lastResult = cpu.Result{}
	m.pendingKeys = nil
	m.progress = gvmProgress{}
	m.inputDispatches = 0
	m.lastInputCode = 0
	m.lastInputResult = cpu.Result{}
	return nil
}

func (m *gvmMachine) Load(context.Context, machinecore.Source) error {
	return fmt.Errorf("load from %s: %w", m.State(), ErrInvalidState)
}

// FrameQuantum is the interval between GVM timer ticks.
func (*gvmMachine) FrameQuantum() time.Duration { return gvmFrameDuration }

// GuestTime reports the guest clock used for input scheduling.
func (m *gvmMachine) GuestTime() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clock == nil {
		return 0
	}
	return m.clock.Monotonic()
}

func (m *gvmMachine) State() machinecore.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *gvmMachine) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state != machinecore.StateReady {
		return fmt.Errorf("start from %s: %w", m.state, ErrInvalidState)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.operational {
		err := m.runOperationalLocked(ctx, -1)
		if err != nil && m.lastResult.Reason == cpu.StopRequested {
			// Start can continue a partially executed initializer at its saved PC.
			m.state = machinecore.StateReady
		}
		return err
	}
	return m.runLocked(ctx)
}

// runOperationalLocked continues the current dispatch, or with a timer slot
// of 0..2 first starts the event entry for that slot.
func (m *gvmMachine) runOperationalLocked(ctx context.Context, timerSlot int) error {
	m.state = machinecore.StateRunning
	if timerSlot >= 0 && m.vm.Halted() {
		// The native timer wrapper publishes the timer slot in symbol 0.
		started, err := m.vm.BeginSymbolDispatch(0, uint16(timerSlot), m.eventEntry)
		if err != nil {
			m.state = machinecore.StateFaulted
			return fmt.Errorf("begin operational GVM event dispatch at offset %d: %w", m.eventEntry, err)
		}
		if !started {
			m.lastResult = cpu.Result{Reason: cpu.StopExited, PC: uint32(m.vm.PC())}
			return nil
		}
	}
	completed := m.progress.Instructions
	for completed < m.budget {
		if err := ctx.Err(); err != nil {
			m.progress.Instructions = completed
			m.lastResult = cpu.Result{Reason: cpu.StopRequested, Instructions: completed, PC: uint32(m.vm.PC()), Err: err}
			return err
		}
		if err := m.vm.Step(); err != nil {
			m.lastResult = cpu.Result{Reason: cpu.StopFault, Instructions: completed, PC: uint32(m.vm.PC()), Err: err}
			m.state = machinecore.StateFaulted
			return fmt.Errorf("execute operational GVM at offset %d after %d instructions: %w", m.vm.PC(), completed, err)
		}
		completed++
		if m.vm.Halted() {
			m.lastResult = cpu.Result{Reason: cpu.StopExited, Instructions: completed, PC: uint32(m.vm.PC())}
			m.progress.Instructions = 0
			if m.progress.InputCode != 0 {
				m.inputDispatches++
				m.lastInputCode = m.progress.InputCode
				m.lastInputResult = m.lastResult
				m.progress.InputCode = 0
			}
			return m.finishGVMCloseRequestLocked()
		}
	}
	err := fmt.Errorf("operational GVM dispatch did not halt within %d instructions", m.budget)
	m.lastResult = cpu.Result{Reason: cpu.StopBudget, Instructions: completed, PC: uint32(m.vm.PC()), Err: err}
	m.state = machinecore.StateFaulted
	return err
}

func (m *gvmMachine) runLocked(ctx context.Context) error {
	m.state = machinecore.StateRunning
	var completed uint64
	for completed < m.budget {
		if err := ctx.Err(); err != nil {
			m.state = machinecore.StatePaused
			m.lastResult = cpu.Result{Reason: cpu.StopRequested, Instructions: completed, PC: uint32(m.vm.PC()), Err: err}
			return err
		}
		err := m.vm.Step()
		if err != nil {
			if errors.Is(err, errGVMTimerBoundary) {
				m.lastResult = cpu.Result{Reason: cpu.StopBreakpoint, Instructions: completed, PC: uint32(m.vm.PC())}
				// The diagnostic profile deliberately has no timer delivery or guest
				// redispatch. This boundary is terminal until an explicit reset.
				m.state = machinecore.StateStopped
				return nil
			}
			m.lastResult = cpu.Result{Reason: cpu.StopFault, Instructions: completed, PC: uint32(m.vm.PC()), Err: err}
			m.state = machinecore.StateFaulted
			return fmt.Errorf("execute GVM at offset %d after %d instructions: %w", m.vm.PC(), completed, err)
		}
		completed++
		if m.vm.Halted() {
			m.lastResult = cpu.Result{Reason: cpu.StopExited, Instructions: completed, PC: uint32(m.vm.PC())}
			m.state = machinecore.StateStopped
			return nil
		}
	}
	m.lastResult = cpu.Result{Reason: cpu.StopBudget, Instructions: completed, PC: uint32(m.vm.PC())}
	m.state = machinecore.StatePaused
	return nil
}

func (m *gvmMachine) Pause() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state == machinecore.StatePaused {
		return nil
	}
	if m.operational && m.state == machinecore.StateRunning {
		m.state = machinecore.StatePaused
		return nil
	}
	return fmt.Errorf("pause from %s: %w", m.state, ErrInvalidState)
}

func (m *gvmMachine) Resume() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state != machinecore.StatePaused {
		return fmt.Errorf("resume from %s: %w", m.state, ErrInvalidState)
	}
	if m.operational {
		m.state = machinecore.StateRunning
		return nil
	}
	return m.runLocked(context.Background())
}

func (m *gvmMachine) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state == machinecore.StateEmpty {
		return fmt.Errorf("stop from %s: %w", m.state, ErrInvalidState)
	}
	if err := m.discardGVMAudioLocked(); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("stop GVM audio: %w", err)
	}
	m.pendingKeys = nil
	m.progress = gvmProgress{}
	if m.hostRequests != nil {
		m.hostRequests.close = false
	}
	m.state = machinecore.StateStopped
	return nil
}

func (m *gvmMachine) Reset(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if m.state == machinecore.StateRunning && !m.operational {
		return fmt.Errorf("reset from %s: %w", m.state, ErrInvalidState)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.resetVMLocked(); err != nil {
		m.state = machinecore.StateFaulted
		return err
	}
	m.state = machinecore.StateReady
	return nil
}

func (m *gvmMachine) StepFrame(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.operational {
		if m.state != machinecore.StateRunning {
			return fmt.Errorf("step frame from %s: %w", m.state, ErrInvalidState)
		}
		if !m.vm.Halted() {
			// Resume before allowing any later timer or key to enter the VM.
			if err := m.runOperationalLocked(ctx, -1); err != nil || m.state != machinecore.StateRunning {
				return err
			}
		}
		if m.progress.SlotsDone == 0 {
			m.timer.advanceFrame()
			m.progress.Remaining = gvmFrameDuration
		}
		for m.progress.SlotsDone < uint8(len(m.timer.slots)) {
			slot := m.progress.SlotsDone
			m.progress.SlotsDone++
			if !m.timer.takeDue(slot) {
				continue
			}
			if err := m.prepareGVMTimerTickLocked(slot); err != nil {
				return err
			}
			if err := m.runOperationalLocked(ctx, int(slot)); err != nil {
				return err
			}
			if m.state != machinecore.StateRunning {
				// The dispatch asked the handset to exit or open the browser.
				return nil
			}
		}
		for len(m.pendingKeys) > 0 {
			next := m.pendingKeys[0]
			delay := next.At - m.clock.Monotonic()
			if delay > m.progress.Remaining {
				break
			}
			if delay > 0 {
				if err := m.advanceGVMAudioLocked(delay); err != nil {
					return err
				}
				m.progress.Remaining -= delay
			}
			m.pendingKeys = m.pendingKeys[1:]
			if err := m.dispatchGVMKeyLocked(ctx, next.Key); err != nil || m.state != machinecore.StateRunning {
				return err
			}
		}
		remaining := m.progress.Remaining
		m.progress = gvmProgress{}
		if remaining == 0 {
			return nil
		}
		return m.advanceGVMAudioLocked(remaining)
	}
	if m.state != machinecore.StatePaused && m.state != machinecore.StateReady {
		return fmt.Errorf("step frame from %s: %w", m.state, ErrInvalidState)
	}
	return m.runLocked(ctx)
}

// prepareGVMTimerTickLocked applies what GVM2X's timer wrapper (sub_41E450)
// does before the event entry. Slot 0 advances the frame counter in symbol 3
// modulo 5040 and its remainders by 2, 3 and 6 in symbols 4..6. Every slot
// then selects the palette blink phase from symbol 6.
func (m *gvmMachine) prepareGVMTimerTickLocked(slot uint8) error {
	if !m.reservedSymbols {
		return nil
	}
	fail := func(err error) error {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("prepare GVM timer slot %d: %w", slot, err)
	}
	if slot == 0 {
		raw, err := m.vm.SymbolWord(3)
		if err != nil {
			return fail(err)
		}
		// The native counters are signed 16-bit C remainders.
		counter := (int16(raw) + 1) % 5040
		for index, value := range [...]int16{counter, counter % 2, counter % 3, counter % 6} {
			if err := m.vm.SetSymbolWord(uint8(3+index), uint16(value)); err != nil {
				return fail(err)
			}
		}
	}
	raw, err := m.vm.SymbolWord(6)
	if err != nil {
		return fail(err)
	}
	// A guest-written phase outside the six rows has no portable meaning
	// (the native table index walks into a neighbouring gamma row), so the
	// current phase stays.
	if phase := int16(raw); phase >= 0 && phase < shared.SKTPalettePhases {
		if err := m.display.SetGVMPalettePhase(uint8(phase)); err != nil {
			return fail(err)
		}
	}
	return nil
}

func (m *gvmMachine) advanceGVMAudioLocked(delta time.Duration) error {
	if m.mediaServices == nil {
		return nil
	}
	if err := m.mediaServices.advance(delta); err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("advance operational GVM audio: %w", err)
	}
	return nil
}

func (m *gvmMachine) QueueInput(event machinecore.InputEvent) error {
	if err := event.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.operational || m.state != machinecore.StateRunning || m.vm == nil {
		return ErrGVMInputUnavailable
	}
	key, known := guest.InputKeyCode(event.Control)
	if !known {
		return ErrGVMInputUnavailable
	}
	if _, supported := gvmhost.SKTGuestCode(key); !supported && key != profile.KeyEnd {
		return ErrGVMInputUnavailable
	}
	// The native input entry only receives key presses.
	if !event.Pressed {
		return nil
	}
	if now := m.clock.Monotonic(); event.At <= now {
		if m.vm.Halted() {
			return m.dispatchGVMKeyLocked(context.Background(), key)
		}
		// A frame interrupted inside a dispatch must finish that dispatch first.
		event.At = now
	}
	if len(m.pendingKeys) >= maxGVMPendingKeys {
		return fmt.Errorf("GVM input queue is full")
	}
	index := sort.Search(len(m.pendingKeys), func(i int) bool { return m.pendingKeys[i].At > event.At })
	m.pendingKeys = slices.Insert(m.pendingKeys, index, gvmScheduledKey{At: event.At, Key: key})
	return nil
}

func (m *gvmMachine) dispatchGVMKeyLocked(ctx context.Context, key profile.KeyCode) error {
	if key == profile.KeyEnd {
		return m.endGVMScriptLocked(ctx)
	}
	guestCode, _ := gvmhost.SKTGuestCode(key)
	started, err := m.vm.BeginSymbolDispatch(0, guestCode, m.inputEntry)
	if err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("begin operational GVM input dispatch at offset %d: %w", m.inputEntry, err)
	}
	if !started {
		m.lastResult = cpu.Result{Reason: cpu.StopExited, PC: uint32(m.vm.PC())}
		return nil
	}
	m.progress.InputCode = guestCode
	return m.runOperationalLocked(ctx, -1)
}

// endGVMScriptLocked is the END key. GVM2X does not pass code 15 to the
// input entry: it runs the script's end entry (header 0x1e, symbol 0
// untouched), stops its timers and sound, and closes the script
// (sub_4148F0, sub_41E420).
func (m *gvmMachine) endGVMScriptLocked(ctx context.Context) error {
	m.hostRequests.close = true
	if m.endEntry == 0 {
		return m.finishGVMCloseRequestLocked()
	}
	started, err := m.vm.BeginDispatch(m.endEntry)
	if err != nil {
		m.state = machinecore.StateFaulted
		return fmt.Errorf("begin operational GVM end dispatch at offset %d: %w", m.endEntry, err)
	}
	if !started {
		return m.finishGVMCloseRequestLocked()
	}
	return m.runOperationalLocked(ctx, -1)
}

func (m *gvmMachine) Framebuffer() image.Image {
	m.mu.Lock()
	frames := m.frames
	m.mu.Unlock()
	if frames == nil {
		return nil
	}
	frame, _ := frames.snapshot()
	return frame
}

// GVMPresentDiagnostics is an optional, narrow operational-profile diagnostic.
type GVMPresentDiagnostics interface{ GVMPresentCount() uint64 }

// GVMInputDispatchDiagnostics is an optional operational-profile observation
// of authenticated guest input callbacks. It does not imply a visual change.
type GVMInputDispatchDiagnostics struct {
	DispatchCount uint64
	GuestCode     uint16
	Result        cpu.Result
}

func (m *gvmMachine) GVMInputDispatchDiagnostics() GVMInputDispatchDiagnostics {
	m.mu.Lock()
	defer m.mu.Unlock()
	return GVMInputDispatchDiagnostics{
		DispatchCount: m.inputDispatches,
		GuestCode:     m.lastInputCode,
		Result:        m.lastInputResult,
	}
}

func (m *gvmMachine) GVMPresentCount() uint64 {
	m.mu.Lock()
	frames := m.frames
	m.mu.Unlock()
	if frames == nil {
		return 0
	}
	_, count := frames.snapshot()
	return count
}

func (m *gvmMachine) DrainAudio() machinecore.AudioChunk {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mediaServices == nil {
		return machinecore.AudioChunk{}
	}
	audio, start, revision := m.mediaServices.drainTimed()
	if audio.SampleRate <= 0 || audio.Channels <= 0 || len(audio.PCM16) == 0 ||
		len(audio.PCM16)%audio.Channels != 0 {
		if revision != m.mediaOutputRevision {
			m.nextGVMAudioGenerationLocked(start)
			m.mediaOutputRevision = revision
		}
		if m.audioGenerationPending {
			m.audioGenerationPending = false
			return machinecore.AudioChunk{
				SampleRate:   audio.SampleRate,
				Channels:     audio.Channels,
				StartGuestNS: m.audioEpochGuestNS,
				Generation:   m.audioGeneration,
			}
		}
		return machinecore.AudioChunk{}
	}
	frames := len(audio.PCM16) / audio.Channels
	if revision != m.mediaOutputRevision {
		m.nextGVMAudioGenerationLocked(start)
		m.mediaOutputRevision = revision
	}
	startSample := gvmSampleCursor(time.Duration(int64(start)-m.audioEpochGuestNS), audio.SampleRate)
	if m.audioCursorValid {
		slack := gvmSampleCursor(time.Millisecond, audio.SampleRate)
		if gvmDistanceWithin(startSample, m.audioCursorSample, slack) {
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

func gvmDistanceWithin(left, right, limit uint64) bool {
	if left >= right {
		return left-right <= limit
	}
	return right-left <= limit
}

func gvmSampleCursor(elapsed time.Duration, sampleRate int) uint64 {
	if elapsed <= 0 || sampleRate <= 0 {
		return 0
	}
	seconds := uint64(elapsed / time.Second)
	remainder := uint64(elapsed % time.Second)
	return seconds*uint64(sampleRate) + remainder*uint64(sampleRate)/uint64(time.Second)
}

func (m *gvmMachine) nextGVMAudioGenerationLocked(epoch time.Duration) {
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

func (m *gvmMachine) discardGVMAudioLocked() error {
	if m.mediaServices == nil {
		return nil
	}
	return m.mediaServices.ResetGVMAudio(m.mediaServices.audioType)
}

func (m *gvmMachine) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	err := m.discardGVMAudioLocked()
	m.closed = true
	m.vm = nil
	m.state = machinecore.StateStopped
	m.requestIDs.nextSession()
	if err != nil {
		return fmt.Errorf("close GVM audio: %w", err)
	}
	return nil
}

func (m *gvmMachine) SourceInfo() machinecore.Source {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.source
}

func (m *gvmMachine) LastResult() cpu.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastResult
}

func (m *gvmMachine) GVMDiagnosticBoundary() (GVMDiagnosticBoundary, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer == nil || !m.timer.reached {
		return GVMDiagnosticBoundary{}, false
	}
	return GVMDiagnosticBoundary{
		Kind:     "timer-request",
		Interval: m.timer.interval,
		Selector: m.timer.selector,
	}, true
}
