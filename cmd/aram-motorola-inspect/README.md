# Motorola firmware inspection

Run from the repository root with one extracted firmware file, or both pieces of an F3 set in either order.

```sh
go run ./cmd/aram-motorola-inspect firmware.mot
go run ./cmd/aram-motorola-inspect code.bin resource.bin
go run ./cmd/aram-motorola-inspect --startup 100 firmware.mot
```

Place `--` before a relative filename that starts with a dash, for example `--startup 1 -- -firmware.mot`.

The command validates the container or vector structure and matches the complete input hashes against the built-in profiles for C139, C155, C215, C350, F3, and V60s. An exact match writes one JSON report to standard output. The `pieces` array gives sizes, SHA-256 digests and zero-based indexes in argument order.

S-record reports include the declared entry address. P2K reports include the section count and encoded data-byte count, including repeated bytes across sections. C215 and V60s reset addresses are image-relative. F3 reports its code piece index and its linked reset addresses. All addresses are hexadecimal strings.

For C139, C155, and F3, `--startup N` runs up to N instructions from reset with firmware ROM mapped. The decimal instruction budget ranges from 1 to 1,000,000. The optional `startup` object gives the requested budget, retired instruction count, CPU program counter, and stop reason. A `budget` stop reports the next program counter. A `memory_fault` stop includes the instruction PC, accessed address, width in bytes, and access type (`read`, `write`, or `fetch`). Writes also report the value as a hexadecimal string. The retired count excludes the faulting instruction.

Exit code 0 indicates a successful report or help, including a reported memory fault. Exit code 1 indicates an inspection, probe, or output error, and 2 indicates invalid arguments. Diagnostics use piece indexes, model names, and format names.
