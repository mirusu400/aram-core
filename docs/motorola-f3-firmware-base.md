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

The resource piece is retained as a bounded opaque region. Its load address is
intentionally unknown: the two source files do not establish one.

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
