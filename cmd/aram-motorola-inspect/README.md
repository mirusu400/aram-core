# Motorola firmware inspection

Run from the repository root with one extracted firmware file, or both pieces of an F3 set in either order.

```sh
go run ./cmd/aram-motorola-inspect firmware.mot
go run ./cmd/aram-motorola-inspect code.bin resource.bin
```

The command validates the container or vector structure and matches the complete input hashes against the built-in profiles for C139, C155, C215, C350, F3, and V60s. An exact match writes one JSON report to standard output. The `pieces` array gives sizes, SHA-256 digests and zero-based indexes in argument order.

S-record reports include the declared entry address. P2K reports include the section count and encoded data-byte count, including repeated bytes across sections. C215 and V60s reset addresses are image-relative. F3 reports its code piece index and its linked reset addresses. All addresses are hexadecimal strings.

Exit code 0 indicates a match or help, 1 an input or output error, and 2 incorrect argument count. Diagnostics use piece indexes and format names.
