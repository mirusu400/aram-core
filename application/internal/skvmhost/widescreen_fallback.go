package skvmhost

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"

	machinecore "github.com/mirusu400/aram-core/core"
	shared "github.com/mirusu400/aram-core/runtime"
	skengine "github.com/mirusu400/aram-core/skvm"
)

// Experimental widescreen hands a Java title a canvas wider than the handset
// it was built for. Some titles size tables from the width they are told and
// then index past them: the exception escapes a callback, the machine absorbs
// it as a handset would, and the title never gets past its loading screen. A
// list of such titles by hash misses every patched or rebuilt copy, so the
// machine recovers on its own instead: when a widened title lets an exception
// escape, or faults, before the player has pressed anything, it is built
// again at its own width, centred in the requested output, and started over.
// Nothing the player did is lost, and the storage the first start found is
// carried across.

// widthFallback is a machine's one chance to rebuild a widened title at its
// native width. Callers hold m.mu.
type widthFallback struct {
	// spec rebuilds the title while the fallback is still possible: from a
	// widened build until the first input or loaded state.
	spec *javaMachineSpec
	// startSave is the title's storage as its first Start found it.
	startSave  skengine.PersistentStorage
	startSaved bool
	// output is the widened width the output keeps after a rebuild; frames are
	// centred in it.
	output int
	// fault is what narrowed the title, once something has.
	fault string
	// generation counts rebuilds, so a wrapper holding patches in guest memory
	// can tell that the memory it patched is gone.
	generation uint64
}

// armWidthFallback keeps spec when the build widened the title past its native
// canvas.
func (m *Machine) armWidthFallback(spec javaMachineSpec) {
	if int(m.services.Config.Device.ScreenWidth) > spec.native.X {
		m.widthFallback.spec = &spec
	}
}

// drop ends the fallback window: the player has acted, or the session
// continues from a loaded state.
func (f *widthFallback) drop() {
	f.spec = nil
	f.startSave = skengine.PersistentStorage{}
}

// present centres a frame narrower than the output the title had before it
// was rebuilt at its native width.
func (f *widthFallback) present(frame *image.NRGBA) *image.NRGBA {
	bounds := frame.Bounds()
	if f.output <= bounds.Dx() {
		return frame
	}
	output := image.NewNRGBA(image.Rect(0, 0, f.output, bounds.Dy()))
	draw.Draw(output, output.Bounds(), image.Black, image.Point{}, draw.Src)
	left := (f.output - bounds.Dx()) / 2
	draw.Draw(output, bounds.Add(image.Pt(left, 0)), frame, bounds.Min, draw.Src)
	return output
}

// ImageGeneration counts how many times the machine has built its title again
// by itself. Guest memory patched before a change holds none of those patches
// afterward.
func (m *Machine) ImageGeneration() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.widthFallback.generation
}

// WidescreenFault describes what made a widened title fall back to its native
// width, or is empty.
func (m *Machine) WidescreenFault() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.widthFallback.fault
}

func (m *Machine) Start(ctx context.Context) error {
	m.noteWidenedStart()
	return m.recoverWidenedTitle(ctx, m.start(ctx))
}

func (m *Machine) StepFrame(ctx context.Context) error {
	return m.recoverWidenedTitle(ctx, m.stepFrame(ctx))
}

// noteWidenedStart records the storage the first Start of a widened title
// finds, so a rebuild at native width starts from the same saves.
func (m *Machine) noteWidenedStart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.widthFallback.spec == nil || m.widthFallback.startSaved ||
		m.state != machinecore.StateReady {
		return
	}
	save := m.vm.ExportPersistence()
	for _, store := range save.Storage.RecordStores {
		if store.Owner != m.owner {
			// Without the storage the first start saw, a rebuild could not
			// promise the same saves; keep the title as it is instead.
			m.widthFallback.drop()
			return
		}
	}
	m.widthFallback.startSave = save
	m.widthFallback.startSaved = true
}

// recoverWidenedTitle rebuilds a widened title at its native width and starts
// it again when it faulted or let an exception escape before any input. Any
// other result is returned unchanged.
func (m *Machine) recoverWidenedTitle(ctx context.Context, cause error) error {
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return cause
	}
	m.mu.Lock()
	fallback := &m.widthFallback
	if m.closed || fallback.spec == nil || !fallback.startSaved {
		m.mu.Unlock()
		return cause
	}
	var reason string
	if count, last, _ := m.vm.UncaughtExceptions(); cause != nil && m.state == machinecore.StateFaulted {
		reason = "faulted: " + cause.Error()
	} else if cause == nil && count > 0 {
		reason = "let an exception escape: " + last.Text
	} else {
		m.mu.Unlock()
		return cause
	}
	spec, save := *fallback.spec, fallback.startSave
	widened := int(m.services.Config.Device.ScreenWidth)
	fallback.drop()
	fallback.fault = fmt.Sprintf("%s, in a %d-pixel widescreen frame", reason, widened)
	next, err := m.rebuildAtNativeWidthLocked(spec, save)
	if err != nil {
		// The widened title keeps running as it was.
		fallback.fault += fmt.Sprintf("; reload at native width: %v", err)
		m.mu.Unlock()
		return cause
	}
	m.adoptRebuildLocked(next, widened)
	fault := fallback.fault
	m.mu.Unlock()

	if err := m.start(ctx); err != nil {
		return fmt.Errorf("%w (at native width, after it %s)", err, fault)
	}
	return nil
}

// rebuildAtNativeWidthLocked builds spec at its native width with the storage
// the first start found and the wall clock this machine runs on. Callers
// hold m.mu.
func (m *Machine) rebuildAtNativeWidthLocked(spec javaMachineSpec, save skengine.PersistentStorage) (*Machine, error) {
	next, err := buildJavaMachine(spec, spec.native.X)
	if err != nil {
		return nil, err
	}
	for index := range save.Storage.RecordStores {
		save.Storage.RecordStores[index].Owner = next.owner
	}
	if err := next.vm.ImportPersistence(save); err != nil {
		return nil, fmt.Errorf("restore Java storage: %w", err)
	}
	// Host configuration the factory attached after building the title.
	next.services.RankingExchange = m.services.RankingExchange
	next.services.SocketExchange = m.services.SocketExchange
	next.services.HTTPRoutes = m.services.HTTPRoutes
	if m.wallEpoch != 0 {
		if err := next.services.Clock.SetWallEpoch(m.wallEpoch); err != nil {
			return nil, fmt.Errorf("restore Java wall clock: %w", err)
		}
		next.wallEpoch = m.wallEpoch
	}
	return next, nil
}

// adoptRebuildLocked replaces this machine's guest with next, a fresh build of
// the same title, and keeps the output widened width wide. Callers hold m.mu.
func (m *Machine) adoptRebuildLocked(next *Machine, widened int) {
	m.resetAudioLocked(m.services.Clock.Monotonic())
	if adapter, err := m.services.Coordinator.Adapter(m.owner); err == nil &&
		adapter.Lifecycle != shared.LifecycleDestroyed {
		_ = m.services.Coordinator.Transition(m.owner, shared.LifecycleDestroyed,
			m.services.Clock.Monotonic(), nil)
	}
	// Identity, source, classes and cheat regions describe the same title and
	// are kept; everything the guest built is replaced.
	m.vm = next.vm
	m.services = next.services
	m.owner = next.owner
	m.classData = next.classData
	m.initialState = next.initialState
	m.wallEpoch = next.wallEpoch
	m.frameQuantum = next.frameQuantum
	m.started = false
	m.midlet = 0
	m.input = nil
	m.debugFramebuffer = nil
	m.mediaOutputRevision = next.mediaOutputRevision
	m.state = machinecore.StateReady
	m.nextAudioGenerationLocked(0)
	m.widthFallback.output = widened
	m.widthFallback.generation++
}
