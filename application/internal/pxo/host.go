package pxo

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/mirusu400/aram-core/cpu"
)

const (
	GuestHeapBase       = uint32(0x10000000)
	GuestHeapSize       = uint32(16 << 20)
	FramebufferBase     = uint32(0x20000000)
	FramebufferWidth    = 176
	FramebufferHeight   = 220
	FramebufferByteSize = uint32(FramebufferWidth * FramebufferHeight * 2)

	maxMenuItems    = 64
	maxHandsetText  = 64
	handsetSegments = 2
)

// MenuItem is one entry the guest appended to the handset menu widget.
type MenuItem struct {
	Label string
	ID    uint32
}

// Host supplies the small LG handset service surface used by PXO1 games.
// Most of the game engine, resource decoder and renderer live in the guest;
// the handset supplies raw work memory, persistent integer properties, an
// RGB565 display pointer, event-handler registration and a few UI primitives.
type Host struct {
	CPU cpu.Backend

	mu                sync.Mutex
	Handlers          map[uint32]uint32
	ActiveHandler     uint32
	Properties        map[uint32]uint32
	MenuSelection     uint32
	PresentCount      uint64
	menuTitle         string
	menuItems         []MenuItem
	heapMapped        bool
	framebufferMapped bool
	heapCursor        uint32
	tick              uint32
}

func NewHost(backend cpu.Backend) *Host {
	return &Host{
		CPU:           backend,
		Handlers:      make(map[uint32]uint32),
		Properties:    make(map[uint32]uint32),
		heapCursor:    GuestHeapBase,
		MenuSelection: 0,
	}
}

func (h *Host) Dispatch(_ context.Context, runtime *Runtime, call Call) (uint32, error) {
	if h == nil || h.CPU == nil || runtime == nil {
		return 0, fmt.Errorf("PXO1 host is unavailable")
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	switch {
	case call.Group == 0x40 && call.Ordinal == 0x145 && len(call.Args) == 2:
		h.Handlers[call.Args[0]] = call.Args[1]
		return 1, nil
	case call.Group == 0x40 && (call.Ordinal == 0x14b || call.Ordinal == 0x141) && len(call.Args) == 1:
		h.ActiveHandler = call.Args[0]
		return 1, nil
	case call.Group == 0x48 && call.Ordinal == 0x32a && len(call.Args) == 2:
		h.Properties[call.Args[0]] = call.Args[1]
		return 1, nil
	case call.Group == 0x48 && call.Ordinal == 0x2e2 && len(call.Args) == 1:
		return h.Properties[call.Args[0]], nil
	case call.Group == 0x48 && call.Ordinal == 0x165 && len(call.Args) == 1:
		return h.allocate(call.Args[0])
	case call.Group == 0x48 && call.Ordinal == 0x164:
		// The handset allocator accepts frees, but the game obtains one arena and
		// suballocates it for its lifetime. Keeping the mapped arena is equivalent
		// until reset and avoids invalidating guest pointers still in flight.
		return 1, nil
	case call.Group == 0x40 && call.Ordinal == 0xc0:
		if err := h.ensureFramebuffer(); err != nil {
			return 0, err
		}
		return FramebufferBase, nil
	case call.Group == 0x44 && call.Ordinal == 0x49 && len(call.Args) == 1:
		// The handset menu widget is created empty; its owner then supplies the
		// title and entries.
		h.menuTitle, h.menuItems, h.MenuSelection = "", nil, 0
		return 0, nil
	case call.Group == 0x44 && call.Ordinal == 0xda && len(call.Args) == 2:
		h.menuTitle = handsetText(runtime, call.Args[1])
		return 0, nil
	case call.Group == 0x44 && call.Ordinal == 0x110 && len(call.Args) == 4:
		if len(h.menuItems) < maxMenuItems {
			h.menuItems = append(h.menuItems, MenuItem{Label: handsetText(runtime, call.Args[1]), ID: call.Args[3]})
		}
		return 0, nil
	case call.Group == 0x44 && call.Ordinal == 0x5f && len(call.Args) >= 2:
		h.menuKey(call.Args[1])
		return 1, nil
	case call.Group == 0x44 && call.Ordinal == 0x127:
		return h.MenuSelection, nil
	case call.Group == 0x44 && call.Ordinal == 0x46 && len(call.Args) == 1:
		return handsetColour(call.Args[0]), nil
	case call.Group == 0x40 && (call.Ordinal == 0xc7 || call.Ordinal == 0xdb || call.Ordinal == 0x13d):
		h.PresentCount++
		return uint32(h.PresentCount), nil
	case call.Group == 0x40 && call.Ordinal == 0x120:
		h.tick += 16
		return h.tick, nil
	case call.Group == 0x48 && call.Ordinal == 0x347:
		// A deterministic nonzero clock/random seed is enough for the bundled
		// engines; the game advances it through its own per-frame state.
		h.tick = h.tick*1664525 + 1013904223
		return h.tick, nil
	default:
		return 0, nil
	}
}

func (h *Host) Handler(id uint32) uint32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.Handlers[id]
}

func (h *Host) Active() uint32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ActiveHandler
}

func (h *Host) Selection() uint32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.MenuSelection
}

// Menu returns the handset menu widget's title, entries and focused entry.
func (h *Host) Menu() (string, []MenuItem, uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.menuTitle, slices.Clone(h.menuItems), h.MenuSelection
}

// MenuKey applies a launcher navigation key to the handset-owned menu widget
// and reports whether the widget consumed it.
func (h *Host) MenuKey(code uint32) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.menuKey(code)
}

func (h *Host) menuKey(code uint32) bool {
	count := uint32(len(h.menuItems))
	if count == 0 {
		return false
	}
	switch code {
	case 0, 2:
		h.MenuSelection = (h.MenuSelection%count + count - 1) % count
	case 1, 3:
		h.MenuSelection = (h.MenuSelection + 1) % count
	default:
		return false
	}
	return true
}

func (h *Host) FramebufferMapped() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.framebufferMapped
}

func (h *Host) Presents() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.PresentCount
}

func (h *Host) allocate(size uint32) (uint32, error) {
	if size == 0 {
		return 0, nil
	}
	if !h.heapMapped {
		if err := h.CPU.Map(GuestHeapBase, GuestHeapSize, cpu.PermissionRead|cpu.PermissionWrite); err != nil {
			return 0, fmt.Errorf("map PXO1 work memory: %w", err)
		}
		h.heapMapped = true
	}
	aligned := (size + 7) &^ 7
	if aligned < size || uint64(h.heapCursor)+uint64(aligned) > uint64(GuestHeapBase)+uint64(GuestHeapSize) {
		// NULL, as an allocator out of memory answers. Frees are not
		// honoured here, so a long session does reach this; a host error
		// ended it where the game's own NULL check could have carried on.
		return 0, nil
	}
	address := h.heapCursor
	h.heapCursor += aligned
	return address, nil
}

func (h *Host) ensureFramebuffer() error {
	if h.framebufferMapped {
		return nil
	}
	// Reserve whole pages so other CPU backends can enforce page-granular maps.
	const mappedSize = uint32(0x20000)
	if err := h.CPU.Map(FramebufferBase, mappedSize, cpu.PermissionRead|cpu.PermissionWrite); err != nil {
		return fmt.Errorf("map PXO1 framebuffer: %w", err)
	}
	h.framebufferMapped = true
	return nil
}

// handsetText reads a PXO1 UI string: a NUL-terminated local-language string
// followed by a NUL-terminated English one. The host font covers ASCII only,
// so the first printable ASCII segment is shown.
func handsetText(runtime *Runtime, address uint32) string {
	for segment := 0; segment < handsetSegments; segment++ {
		text, next, ok := readHandsetString(runtime, address)
		if !ok {
			return ""
		}
		if text != "" && printableASCII(text) {
			return text
		}
		address = next
	}
	return ""
}

func readHandsetString(runtime *Runtime, address uint32) (string, uint32, bool) {
	text := make([]byte, 0, maxHandsetText)
	var value [1]byte
	for len(text) < maxHandsetText && address != ^uint32(0) {
		if err := runtime.ReadMemory(address, value[:]); err != nil {
			return "", 0, false
		}
		address++
		if value[0] == 0 {
			return string(text), address, true
		}
		text = append(text, value[0])
	}
	return "", 0, false
}

func printableASCII(text string) bool {
	for index := 0; index < len(text); index++ {
		if text[index] < 0x20 || text[index] > 0x7e {
			return false
		}
	}
	return true
}

func handsetColour(index uint32) uint32 {
	switch index {
	case 0, 1:
		return 0x0000
	case 2:
		return 0xf800
	case 3:
		return 0x07e0
	case 4:
		return 0x001f
	case 5:
		return 0xffe0
	case 6:
		return 0xf81f
	default:
		return 0xffff
	}
}
