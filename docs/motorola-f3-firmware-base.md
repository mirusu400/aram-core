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

Full startup execution is not claimed. At the branch target, the original code
loads literal operands and reaches its first unsupported device boundary at
`0x060800a0`: a halfword write of `0x2002` to absolute address `0xffff9800`.
A Motorola F3 SoC/register model or independently verified register semantics
are required before advancing through that access. The loader does not silently
absorb it or invent a response.

Private reference validation is opt-in. Set
`ARAM_MOTOROLA_F3_REFERENCE_DIR` to a directory containing the two original
`.bin` pieces and run `go test -tags=firmware_reference ./loader/motorola/f3`.
The test records no paths or firmware bytes.
