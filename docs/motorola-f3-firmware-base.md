# Motorola F3 firmware-mode base

The initial Motorola F3 support accepts exactly two filename-independent input
pieces. It recognizes the `0x180000`-byte code image and the `0x32000`-byte
resource image from bounded structural reads, then requires the exact SHA-256
pair before normalization or reconstruction.

The code image itself provides the load and reset evidence. Its ARM vector table
uses addresses based at `0x06080000`; the original reset word `0xea000024`
branches to `0x06080098`. `StepFirstOriginalInstruction` applies only that
original branch and reports the resulting architectural PC. No firmware byte is
patched, no dump state is restored, and no control flow or MMIO value is
injected.

The original Motorola RSD Lite SBF contains both raw pieces in full. In the
decompressed SBF (SHA-256 `e744557d95b3f6dea641ec6bcf123ada2cda0e9400d720451b48f212e459e2e2`),
the payloads begin at file offsets `0x8c90` and `0x3acad`. The big-endian
length and destination immediately before each payload give the resource range
`[0x0600e000, 0x06040000)` and code range `[0x06080000, 0x06200000)`.
Both ranges match the complete hashes in the exact profile.
[Motorola R3T621_G_15.38.19R download package](https://firmware.center/firmware/Motorola/FONE%20F3%20%28D_GSM%29/Flash%20Files/MFFT%2C%20PST%2C%20RSD%20Lite/R3T621_G_15.38.19R/)

`ProbeStartup(ctx, set, pkg, budget)` verifies the build, maps the reconstructed
code as read-only ROM, and runs from reset in the portable interpreter. On
`R3T621_G_15.38.19R` it retires three ARM instructions (the reset branch and
two literal loads). At `0x060800a0` the CPU attempts a 16-bit write of `0x2002`
to unmapped address `0xffff9800`. The returned fault identifies the instruction
and the attempted write. A budget of three stops immediately before the store.

Private reference validation is opt-in. Set
`ARAM_MOTOROLA_F3_REFERENCE_DIR` to a directory containing the two original
`.bin` pieces and run `go test -tags=firmware_reference ./loader/motorola/f3`.
The test records no paths or firmware bytes.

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
