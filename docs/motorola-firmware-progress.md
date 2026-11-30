# Motorola firmware implementation progress

This note records only measured loader and first-instruction behavior. It does
not claim a C215 board model, cold boot, UI, or peripheral support.

## Exact C215 reference

The built-in `motorola.c215.03.21` profile is selected only when a single
firmware piece has both of these values:

- size: `5,838,480` bytes;
- SHA-256: `03c8cb25c849051f708f1af3a7db5f6fa3363a952a9620cd111a5c5a93dc50b1`.

Host filenames and paths are not retained or matched. The public loader reads a
bounded header after `firmwareset` hashes the declared random-access source. The
observed header has an ARM unconditional branch at file offset `0` and the ASCII
marker `QCOM` at offset `0x20`. The original reset word decodes, using ARM's
architectural PC bias, from logical address `0` to logical address `0x1C74`.

The normalized base of zero is deliberately a file-relative logical address. It
is not evidence that the handset exposes flash at physical address zero.

## Demonstrated execution boundary

The current ARM interpreter executes the unchanged four-byte reset branch for a
budget of exactly one instruction and stops at PC `0x00001C74`. This uses no
guest patch, host-preloaded memory dump, or permissive MMIO fallback. Both a
synthetic public fixture and the opt-in exact private reference gate exercise the
same path.

No instruction at `0x1C74` is included in the present support claim. Selecting a
CPU variant or mapping more of the image without board evidence would turn a
format observation into an invented machine.

## Next hardware boundary

Further execution requires evidence for the C215 CPU/core and its reset-visible
ROM or flash alias. Once that is established, the next trace should map only the
evidenced executable and RAM regions, enter the original code at the architectural
reset address, and stop at the first unsupported memory or coprocessor access.
That access can then define the first explicit device contract. Unknown MMIO must
continue to fault rather than read as zero or discard writes.

The private gate is enabled by setting `ARAM_MOTOROLA_C215_REFERENCE` to an
authorized extracted image before running `go test ./loader/motorola/c215`.
