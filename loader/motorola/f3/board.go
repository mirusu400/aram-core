package f3

import (
	"context"
	"fmt"
	"image"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
)

const MaxBoardInstructions = romprobe.MaxBoardInstructions

// BoardResult carries the CPU stop. Screen stays nil until the EPD commits a
// frame sent by the guest.
type BoardResult struct {
	DSP DSPStatus
	StartupTrace
	Screen             *image.RGBA
	PixelWrites        uint64 // The segmented EPD receives bank writes, so this remains zero.
	EPDRefreshes       uint64
	EPDBanks           [8]uint32
	UnplacedElectrodes [8]uint32
}

// BootBoard starts the exact F3 flash pair at its reset vector with the
// LoCosto board attached. All state is local to this invocation.
func BootBoard(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64) (BoardResult, error) {
	return bootBoard(ctx, set, pkg, budget, nil)
}

func bootBoard(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64, vectors []byte) (BoardResult, error) {
	if ctx == nil || budget == 0 || budget > MaxBoardInstructions {
		return BoardResult{}, fmt.Errorf("F3 board requires a context and a budget in 1..%d", MaxBoardInstructions)
	}
	if err := ctx.Err(); err != nil {
		return BoardResult{}, err
	}
	layout, err := Normalize(set, pkg)
	if err != nil {
		return BoardResult{}, err
	}
	bus := system.NewBus()
	if err := mapBootVectors(bus, vectors); err != nil {
		return BoardResult{}, err
	}
	epd, err := mapEPaperSPI(bus)
	if err != nil {
		return BoardResult{}, err
	}
	flash := newBootFlash()
	for _, region := range []Region{layout.Code, layout.Resource} {
		if !region.AddressKnown {
			return BoardResult{}, fmt.Errorf("unknown F3 %s address", region.Role)
		}
		data, err := readRegion(set, region)
		if err != nil {
			return BoardResult{}, err
		}
		start := uint64(region.LoadAddress) - f3FlashBase
		if start > f3FlashSize || uint64(len(data)) > f3FlashSize-start {
			return BoardResult{}, fmt.Errorf("F3 %s image outside NOR", region.Role)
		}
		copy(flash.data[int(start):], data)
	}
	if err = bus.MapXIP("m58wr016", f3FlashBase, f3FlashSize, flash); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapRAM("locosto-sram", 0x08000000, 320*1024); err != nil {
		return BoardResult{}, err
	}
	dsp := new(leadDSP)
	if err = bus.MapMMIO("locosto-dsp-api", dspBase, uint32(len(dsp.ram)), dsp); err != nil {
		return BoardResult{}, err
	}
	clock := &locoClock{}
	if err = clock.Reset(); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapMMIO("locosto-inth", 0xfffffa00, 0x60, clock); err != nil {
		return BoardResult{}, err
	}
	clock.lcd.Reset()
	if err = bus.MapMMIO("parallel-lcd", 0xffffa000, 10, &clock.lcd); err != nil {
		return BoardResult{}, err
	}
	if err = mapLoCostoResetDevices(bus, clock); err != nil {
		return BoardResult{}, err
	}
	if clock.i2c, err = mapTritonI2C(bus); err != nil {
		return BoardResult{}, err
	}
	keys := &locoKeypad{}
	keys.Reset()
	if err = bus.MapMMIO("locosto-keypad", 0xfffeb800, 0x1a, keys); err != nil {
		return BoardResult{}, err
	}
	if err = mapLoCostoUART(bus); err != nil {
		return BoardResult{}, err
	}
	drp := &drpLoader{words: make(map[uint32]uint16)}
	if err = mapDRPLoader(bus, drp); err != nil {
		return BoardResult{}, err
	}
	tpu, err := mapTimingUnit(bus)
	if err != nil {
		return BoardResult{}, err
	}
	clock.tpu, clock.drp = tpu, drp
	tpu.clock = clock
	trace, err := runF3Board(ctx, boardBus{Bus: bus, tpu: tpu, drp: drp, dsp: dsp}, layout.Reset.ResetAddress, budget, vectors != nil, clock)
	result := BoardResult{DSP: dsp.DSPStatus, StartupTrace: trace, EPDRefreshes: epd.Refreshes(), EPDBanks: epd.Banks(), UnplacedElectrodes: epd.Unplaced()}
	if result.UnplacedElectrodes == [8]uint32{} && epd.hasContent() {
		result.Screen = epd.Snapshot()
	}
	return result, err
}

// On the F3's x16 external bus a halfword selects a physical NOR word.
// Its multivendor identification routine actually issues STRH at 0x06005555.
// Other bus targets retain their normal alignment checks.
type boardBus struct {
	*system.Bus
	tpu *timingUnit
	drp *drpLoader
	dsp *leadDSP
}

func flashBusAddress(addr uint32, width int) uint32 {
	if width == 2 && addr >= f3FlashBase && addr < f3FlashBase+f3FlashSize {
		return addr &^ 1
	}
	return addr
}

func (b boardBus) Read(addr uint32, data []byte, perm cpu.Permissions) error {
	if err := b.checkDRP(addr); err != nil {
		return err
	}
	if err := b.Bus.Read(flashBusAddress(addr, len(data)), data, perm); err != nil {
		return fetchExceptionVector(addr, data, perm, err)
	}
	if addr >= tritonI2CBase && addr < tritonI2CBase+0x20 {
		return b.tpu.clock.sampleI2C()
	}
	return nil
}

// REG_ON runs independently of the ARM. Until completion, accesses that
// depend on its intermediate RF state cannot return a stale value.
func (b boardBus) checkDRP(addr uint32) error {
	if addr >= 0xffff0000 && addr < 0xffff5000 && b.drp.regOnPC != 0 {
		return fmt.Errorf("pending DRP2 REG_ON at %#x (first instruction %#08x)", b.drp.regOnPC, b.drp.regOnIR)
	}
	return nil
}

func (b boardBus) Write(addr uint32, data []byte, perm cpu.Permissions) error {
	if err := b.checkDRP(addr); err != nil {
		return err
	}
	if err := b.Bus.Write(flashBusAddress(addr, len(data)), data, perm); err != nil {
		return err
	}
	if addr == 0xfffffd04 && len(data) == 1 {
		return b.dsp.resetLine(data[0]&2 != 0)
	}
	if addr == 0xffff0500 && b.drp.regOnPC != 0 {
		return b.drp.dispatchRegOn(b.Bus)
	}
	if addr >= tritonI2CBase && addr < tritonI2CBase+0x20 {
		return b.tpu.clock.sampleI2C()
	}
	// The sequencer can issue bus transactions after the MCU store completes.
	if addr == tpuControlBase {
		return b.tpu.run(b)
	}
	return nil
}
