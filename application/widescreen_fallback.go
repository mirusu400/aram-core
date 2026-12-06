package application

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"

	"github.com/mirusu400/aram-core/application/internal/guest"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
)

// Experimental widescreen hands a title a frame wider than the handset it was
// built for. Some titles size layout tables from the screen they are told
// about and fault during start-up when it is wider than the ones they know.
// A list of such titles by image hash misses every patched or rebuilt copy, so
// the machine recovers on its own instead: when a title faults in a widened
// frame before the player has pressed anything, it is loaded again at its own
// width, centred in the requested output, and started over. Nothing the player
// did is lost, and the storage the first start found is carried across.
//
// A title that also faults at its own width reports that fault, naming the
// widescreen fault that came first.

// widthFallback is a machine's one chance to reload a widened title at its
// native width. Callers hold m.mu.
type widthFallback struct {
	// application holds the loaded bytes while the fallback is still possible:
	// from a widened load until the first input or loaded state.
	application []byte
	// resources are the factory's resources as Create received them, before a
	// loader merged a package's own into the machine's copy.
	resources map[string][]byte
	// startSave is the title's storage as its first Start found it.
	startSave  []byte
	startSaved bool
	// fault is the widened-frame fault that narrowed the title, once one has.
	fault string
	// generation counts reloads, so a wrapper holding patches in guest memory
	// can tell that the memory it patched is gone.
	generation uint64
}

// ImageGeneration counts how many times the machine has loaded its
// application again by itself. Guest memory patched before a change holds
// none of those patches afterward.
func (m *Machine) ImageGeneration() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.widthFallback.generation
}

// WidescreenFault names the fault that made a widened title load again at its
// native width, or is empty.
func (m *Machine) WidescreenFault() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.widthFallback.fault
}

// keepApplicationForWidthFallback keeps the bytes Load read while a widened
// title could still fall back to its native width. Callers hold m.mu.
func (m *Machine) keepApplicationForWidthFallback(data []byte) {
	m.widthFallback.application = nil
	// Only a machine that knows how to make a fresh CPU backend can reload.
	if m.guestWidening.Enabled() && m.widthFallback.fault == "" && m.newCPU != nil {
		m.widthFallback.application = data
	}
}

// armWidthFallback decides, once Create has loaded the title, whether it can
// fall back: only a title the widening actually widened can.
func (m *Machine) armWidthFallback(resources map[string][]byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.widthFallback.application == nil || !m.widenedPastNativeLocked() {
		m.widthFallback.application = nil
		return
	}
	m.widthFallback.resources = guest.CloneSliceMap(resources)
}

// widenedPastNativeLocked reports whether the guest draws into a frame wider
// than the title was built for. Callers hold m.mu.
func (m *Machine) widenedPastNativeLocked() bool {
	return m.nativeGuestWidth > 0 && m.frame.Bounds().Dx() > m.nativeGuestWidth
}

// dropWidthFallbackLocked ends the fallback window: the player has acted, or
// the session continues from a loaded state. Callers hold m.mu.
func (m *Machine) dropWidthFallbackLocked() {
	m.widthFallback.application = nil
	m.widthFallback.resources = nil
	m.widthFallback.startSave = nil
}

// noteWidenedStart records the storage the first Start of a widened title
// finds, so a reload at native width starts from the same saves.
func (m *Machine) noteWidenedStart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.widthFallback.application == nil || m.widthFallback.startSaved {
		return
	}
	if m.state == machinecore.StateRunning || m.closed {
		return
	}
	save, err := m.exportSaveDataLocked()
	if err != nil {
		// Without the storage the first start saw, a reload could not promise
		// the same saves; keep the title as it is instead.
		m.dropWidthFallbackLocked()
		return
	}
	m.widthFallback.startSave = save
	m.widthFallback.startSaved = true
}

// recoverWidenedFault reloads a title that faulted in a widened frame at its
// native width and starts it again. Any other error is returned unchanged.
func (m *Machine) recoverWidenedFault(ctx context.Context, cause error) error {
	if cause == nil || errors.Is(cause, context.Canceled) ||
		errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, cpu.ErrClosed) {
		return cause
	}
	m.mu.Lock()
	if m.closed || m.state != machinecore.StateFaulted ||
		m.widthFallback.application == nil || !m.widthFallback.startSaved ||
		m.widthFallback.fault != "" || !m.widenedPastNativeLocked() {
		m.mu.Unlock()
		return cause
	}
	data := m.widthFallback.application
	widened := m.frame.Bounds().Dx()
	m.widthFallback.application = nil
	m.widthFallback.fault = fmt.Sprintf("faulted in a %d-pixel widescreen frame: %v", widened, cause)
	m.mu.Unlock()

	if err := m.reloadAtNativeWidth(ctx, data); err != nil {
		return fmt.Errorf("%w; reload at native width: %v", cause, err)
	}
	if err := m.start(ctx); err != nil {
		return fmt.Errorf("%w (at native width, after it first faulted in a %d-pixel widescreen frame: %v)",
			err, widened, cause)
	}
	return nil
}

// reloadAtNativeWidth discards the faulted guest and loads data again into a
// fresh CPU backend at the title's native width, keeping the output as wide
// as it was.
func (m *Machine) reloadAtNativeWidth(ctx context.Context, data []byte) error {
	m.mu.Lock()
	output := m.presentationBounds().Dx()
	source := m.source
	resources := m.widthFallback.resources
	startSave := m.widthFallback.startSave
	hadSaveData := m.hasSaveData
	raptor := m.raptor
	m.mu.Unlock()

	// The faulted guest is discarded; failures tearing it down change nothing
	// about the reload.
	if raptor != nil {
		_ = raptor.DestroyRaptorJava()
	}
	m.mu.Lock()
	m.destroyGuestServicesLocked()
	m.mu.Unlock()
	_ = m.cpu.Close()

	backend := m.newCPU()
	if backend == nil {
		return machinecore.ErrBackendUnavailable
	}
	m.mu.Lock()
	m.cpu = backend
	m.wipi, m.minigame, m.ktf, m.raptor, m.clet = nil, nil, nil, nil, nil
	m.ktfStarted = false
	m.info = ImageInfo{}
	m.initialText, m.initialContext = nil, nil
	m.initialResources = guest.CloneSliceMap(resources)
	m.lastResult = cpu.Result{}
	m.ktfPresentsPerQuantum = 0
	m.frame = image.NewRGBA(image.Rect(0, 0, m.factoryFrameSize.X, m.factoryFrameSize.Y))
	// A loader that sizes the frame itself recomputes this; the others keep
	// the factory frame and present it in the width the title had before.
	m.presentationWidth = 0
	if output > m.factoryFrameSize.X {
		m.presentationWidth = output
	}
	m.leftAnchor = leftAnchor{}
	m.state = machinecore.StateEmpty
	m.beginAudioGeneration(0)
	m.widthFallback.generation++
	m.requestIDs.nextSession()
	m.mu.Unlock()

	source.ReaderAt = bytes.NewReader(data)
	source.Size = int64(len(data))
	if err := m.Load(ctx, source); err != nil {
		return err
	}
	if err := m.ImportSaveData(startSave); err != nil {
		return err
	}
	m.mu.Lock()
	m.hasSaveData = hadSaveData
	m.dropWidthFallbackLocked()
	m.mu.Unlock()
	m.applyAudioMixMode()
	return nil
}
