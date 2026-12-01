# Motorola F3 firmware-mode base

The stock `R3T621_G_15.38.19R` release reaches the Nucleus scheduler and gates
the ARM clock with its next PC at `0x061c8104` after 1,133,105 retired instructions. At
2,000,000 elapsed board ticks, the EPD refresh count is zero and the screen is
unavailable. The board starts at the application's reset vector. The earlier
handset bootloader (MBM) and its peripheral state at handoff are missing from
the release.

## Release images and entry point

Motorola F3 support accepts exactly two filename-independent input
pieces. It recognizes the `0x180000`-byte code image and the `0x32000`-byte
resource image from bounded structural reads, then requires the exact SHA-256
pair before normalization or reconstruction.

The code image itself provides the load and reset evidence. Its ARM vector table
uses addresses based at `0x06080000`. The original reset word `0xea000024`
branches to `0x06080098`. `StepFirstOriginalInstruction` applies only that
original branch and reports the resulting architectural PC.

The original Motorola RSD Lite SBF contains both raw pieces in full. In the
decompressed SBF (SHA-256 `e744557d95b3f6dea641ec6bcf123ada2cda0e9400d720451b48f212e459e2e2`),
the payloads begin at file offsets `0x8c90` and `0x3acad`. The big-endian
length and destination immediately before each payload give the resource range
`[0x0600e000, 0x06040000)` and code range `[0x06080000, 0x06200000)`.
Both ranges match the complete hashes in the exact profile. The first 56 KiB
of NOR, `[0x06000000, 0x0600e000)`, are absent. The SBF also carries a
RAM-resident service downloader that reports a restart to MBM. All nine
examined F3 service packages omit this boot area. [F3 flash-file catalog](https://firmware.center/firmware/Motorola/FONE%20F3%20%28D_GSM%29/Flash%20Files/) and
[Motorola R3T621_G_15.38.19R download package](https://firmware.center/firmware/Motorola/FONE%20F3%20%28D_GSM%29/Flash%20Files/MFFT%2C%20PST%2C%20RSD%20Lite/R3T621_G_15.38.19R/)

`ProbeStartup(ctx, set, pkg, budget)` verifies the build, maps the reconstructed
code as read-only ROM, and runs from reset in the portable interpreter. On
`R3T621_G_15.38.19R` it retires three ARM instructions (the reset branch and
two literal loads). At `0x060800a0` the CPU attempts a 16-bit write of `0x2002`
to unmapped address `0xffff9800`. The returned fault identifies the instruction
and the attempted write. A budget of three stops immediately before the store.

Run the board with the two original pieces in either order.

```sh
go run ./cmd/aram-motorola-inspect --boot 2000000 code.bin resource.bin
```

Private reference validation is opt-in. Set
`ARAM_MOTOROLA_F3_REFERENCE_DIR` to a directory containing the two original
`.bin` pieces and run `go test -tags=firmware_reference ./loader/motorola/f3`.
The test records no paths or firmware bytes.

## Board initialization

`BootBoard` maps both verified pieces, 320 KiB of MCU SRAM, and 16K 16-bit
words of DSP interface RAM. The application initializes stacks and RAM,
disables both watchdogs, programs the DPLL, masks interrupts, resets the six
DMA channels and configures GPIO before accessing the Triton power-management
I²C controller. Clock lock and idle DMA channel reset complete synchronously.
The model starts with idle external GPIO inputs and no pending interrupts.
The first Triton control read is at guest PC `0x06148f78`, after 161,782
retired instructions. F3's electrophoretic panel uses SPI and 182 segments.
The result's screen stays nil while there is no guest display update.
[TI LoCosto startup assembly](https://github.com/WA9ACE/PeekLinux/blob/24327182a829108dc2625a8c6ff4ad6e5e6d5a60/peek-build/m23/csw-system/init_common/int_loc_1_15.s)
and [F3 panel measurements](https://wiki.steve-m.de/epaper_display).

U601 is a TWL3031 Triton-Lite. A diode from VBAT and a 10 µF capacitor
supply its VBACKUP pin. A fresh board starts with the capacitor discharged.
The RTC calendar and alarm dates reset to January 1, and RTC status bit 7
records the loss of backup power until the guest acknowledges it. The F3
reads this flag at `0x06149352` and copies it to `0x0803f125` during its
register sweep. The RTC generates interrupts for enabled alarms and timers.
The P1 interrupt controller acknowledges both status bytes when either is
written. [Motorola F3 schematic, sheet 4](https://firmware.center/firmware/Motorola/FONE%20F3%20%28D_GSM%29/Service%20Docs/Sch_F3_A2_C_L3_Rev.A_8488629Z01.pdf#page=4)
and [TI T3031 datasheet v1.5, sections 12 and 13, in the LoCosto documentation archive](https://www.freecalypso.org/pub/GSM/LoCosto/PSL1DOC.tar.xz).

The board now executes the application's ST x16 NOR identification, block
unlock, erase, and word-program operations. It starts with erased NOR outside
the two verified images, including the four file-system blocks at
`0x06040000..0x0607ffff`. The model uses four independently readable
512 KiB banks and top parameter blocks. Its electronic signature is
`0x0020/0x8823`, the published M58WR016KU top-block part. The Motorola
schematic labels the fitted part M58WR016QU. Program and erase complete
synchronously, and the in-memory flash belongs to one cold boot.
[Motorola F3 schematic, sheet 3](https://firmware.center/firmware/Motorola/FONE%20F3%20%28D_GSM%29/Service%20Docs/Sch_F3_A2_C_L3_Rev.A_8488629Z01.pdf#page=3)
and [M58WR016KU electrical and command specifications](https://media.digikey.com/pdf/Data%20Sheets/Micron%20Technology%20Inc%20PDFs/M58WR0xxKL_KU.pdf).

The MCU writes the DRP2 shared RAM, script RAM, and configuration tables.
The emulated RF chip is a LoCosto 1.1 with unprogrammed trim fuses. This
hardware configuration exposes silicon ID 3 and clears the EFUSE0L valid
bit, selecting the guest's own nominal calibration path. The release files
identify neither a specific handset's silicon revision nor its factory trim.
The exact application retires 815,429 instructions before reading the TPU
control register at `0xfffff000`, from Thumb PC `0x061bb3ec`.
[TI DRP2 register definitions](https://github.com/WA9ACE/PeekLinux/blob/24327182a829108dc2625a8c6ff4ad6e5e6d5a60/peek-build/m23/L1/layer1/drp/drp_api.h)
and [TI DRP initialization and eFuse handling](https://github.com/WA9ACE/PeekLinux/blob/24327182a829108dc2625a8c6ff4ad6e5e6d5a60/peek-build/m23/L1/layer1/drp/drp_main.c#L5020-L5116).

The guest programs the LoCosto timing and processing unit (TPU) through
`0xfffff000` and its banked 512-word scenario window at `0xffff9000`.
The first scenario sleeps. The second synchronizes the timing unit, performs
OCP writes to the DRP shared word `0x2ff0` and command register `0x0500`,
and requests RF script 0 (REG_ON) at guest-supplied DRP address `0x20e4`.
The functional TPU advances synchronously between programmed quarter-bit
deadlines. The independent DRP2 sequencer recognizes the uploaded REG_ON
implementation, powers its RF regulators and restores 34 receiver control
words from the guest's SRAM calibration table after 337 quarter-bits. A
different script upload remains pending and reports its entry on access.
[TI TPU specifications, section 27](https://www.freecalypso.org/pub/GSM/Calypso/cal207_v1.05.pdf#page=134)
and [TI LoCosto OCP transfer definitions](https://github.com/WA9ACE/PeekLinux/blob/24327182a829108dc2625a8c6ff4ad6e5e6d5a60/peek-build/m23/L1/layer1/drp/drp_main.c#L267-L382).

The ARM continues DSP patch initialization independently. At Thumb PC
`0x061ba530`, after 838,235 instructions, it reads a 16-bit DSP patch header
from address zero. The first slot in the six-element patch pointer table is
NULL. This data access would read the chip boot ROM's reset-vector halfword.
The application downloads provide no boot ROM for this address. The SROM
distributed with PeekLinux maps separately at `0x08050000`.

The documented ARM reset branch has a nonzero displacement into the 64 KiB
boot ROM. For this single halfword read, the board runs all 16,381 candidate
displacements in a separate interpreter. It permits only interrupt-masked
Thumb execution, identical passive bus accesses, and a byte-identical final
CPU context for every candidate. The guest's five instructions compare the
halfword, follow its rejection path, and restore the saved register from the
stack. If the proof fails or the caller's budget ends inside the interval, the
board reports the original fault. The concrete-vector and proven paths reach
the same clock gate and display state in the reference test.

`BootBoardWithBootROM` accepts a local 32-byte LoCosto vector capture or
the first eight vector words of a 64 KiB local boot ROM image. The caller
supplies the chip revision and provenance by choosing the input. Validation
checks the ARM reset branch lands in the ROM and all seven exception vectors
redirect to internal SRAM. The boot area and the physical boot ROM alias
expose precisely these bytes at `0x00000000` and `0x09000000`. To exercise
this optional path in the private test, set `ARAM_MOTOROLA_F3_BOOT_ROM`.
TI's LoCosto Technical Reference Manual SWPU092J covers the two aliases in
table 7-4, protected ROM accesses in §7.3.4, and the vector layout in §30.4.6.
[TI LoCosto reference documentation archive](https://www.freecalypso.org/pub/GSM/LoCosto/FGW/).

The default board also implements the seven documented exception-vector
instructions as ARM fetches. The application configures the external memory
controller, selects the MCU's UART, configures 13x asynchronous serial mode and
sends trace bytes. The unconnected UART drains synchronously. TI SWPU092J
tables 3-21 and 11-26 and chapter 19 describe the TIPB width adapter, CS2
control and UART wrapper. [TI LoCosto reference documentation archive](https://www.freecalypso.org/pub/GSM/LoCosto/FGW/).

## DSP download and ARM clock gate

The application asserts DSP reset, installs the three sections of the TI
LEAD bootstrap helper in shared RAM, and releases reset. The board recognizes
the hash of those uploaded sections and services their download protocol
synchronously. Block transfers preserve the program or data selection, full
word address, and original contents. The R3T621 application sends 7,911 words
in 16 blocks and starts its program at C54x word address `0x015c`.
[TI LoCosto BSP source archive](https://www.freecalypso.org/pub/GSM/LoCosto/).

The downloaded entry executes seven immediate stores and branches to `0xa302`
in DSP program page zero. SWPU092J table 2-4 places this address in the
chip's mask ROM. The release pair supplies no instruction at that address.
The DSP stays at that missing instruction while the ARM continues. The MCU
can read back its named Layer 1 configuration words during startup. Reads of
other shared words return a fault identifying the outstanding DSP fetch.
The default run observes zero DSP-to-ARM interrupts. [TI C54x instruction set, SPRU172C](https://www.ti.com/lit/ug/spru172c/spru172c.pdf).

At `0x061c8100`, the ARM clears the BIG_SLEEP bit in `CNTL_ARM_CLK`
(`0xfffffd00`). The next PC is `0x061c8104`. The board clock
continues at one virtual 52 MHz tick per active instruction, 48 ticks per GSM
quarter-bit, and 5,000 quarter-bits per TDMA frame. Main interrupt controller
IRQ4 is enabled. The MPU frame interrupt is still masked at the TPU, whose
`REG_IT_CTRL` at `0xfffff002` retains its reset value of 7. The release has
made no write to this register before the first sleep. TI documents the local
mask in SWPU092J section 16.1.4.4.1 and table 16-8.
[TI LoCosto technical reference manual archive](https://www.freecalypso.org/pub/GSM/LoCosto/FGW/).

IRQ4 dispatches to the Nucleus tick routine at `0x061c4258`. The scheduler
has 16 tasks suspended in `NU_Sleep`, including the LCD, MMI and SIM startup
paths that request a 22-tick delay. The OS clock at `0x08045924` is still
zero, with the next timeout five ticks away. With no wake event delivered, the
CPU stays gated for the rest of the two-million-tick run. The panel receives
no refresh command. [Exact-release regression](../loader/motorola/f3/reference_test.go)
and [F3 panel protocol](../loader/motorola/f3/epaper.md).

## Conditional frame-interrupt trace

A separate diagnostic run started the application with only the TPU's MPU
frame-interrupt mask cleared. This models a possible MBM handoff. Its value
on an actual F3 is unverified. With IRQ4 ticking, the original guest
initialized the keypad, watchdogs and parallel LCD interface. The F3's
external electronic-paper module uses MSSPI chip select 0. After 3,804,419
retired ARM instructions the guest had issued zero EPD refreshes.
[Motorola F3 board block diagram](https://firmware.center/firmware/Motorola/FONE%20F3%20%28D_GSM%29/Service%20Docs/BD_F3_L3_C_A3_v1.0.pdf).

At Thumb PC `0x060e34d2`, the ARM reads the halfword at `0xffd00212`,
`d_toneskb_status` in the DSP shared interface. Bit 9, `B_IT_COM_REQ`,
reports whether the DSP requests a communication interrupt for the next TDMA
frame. Both MCU inputs to the same decision, `l1_audio_it_com` and dynamic
download activity, were zero. The next ARM action therefore depends on the
DSP-produced bit. The model stops this read while DSP PROM0 word `0xa302`
is unavailable. The TI source names the bit in `l1audio_const.h` and tests it in
`l1_sync.c`. [TI LoCosto Layer 1 source archive](https://www.freecalypso.org/pub/GSM/LoCosto/FGW/TCS3.2_N5.24_M18_V1.11_M23BTH_PSL1_src.zip).

## Evidence needed from a handset

- Record the handset's software build and chip revision alongside the low-NOR
  MBM image or a trace from MBM into `0x06080000`. At the handoff and first
  clock gate, capture TPU `REG_IT_CTRL` (`0xfffff002`), the main interrupt
  masks and pending sources, and the source that wakes the MPU.
- Identify the matching C54x ROM revision and capture the program reached at
  PROM0 word `0xa302`, or timestamp the DSP's interrupt requests and updates
  to `d_toneskb_status` through the first panel refresh.
- Record the panel's 32-bit MSSPI chip-select-0 transactions from power-on
  through the first visible screen, including the bank values and refresh
  command. A photo taken at that refresh can verify the electrode mapping.
  [F3 panel measurements](https://wiki.steve-m.de/epaper_display).
