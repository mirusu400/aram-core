# Motorola firmware inspection

Run from the repository root with one extracted firmware file, or both pieces of an F3 set in either order.

```sh
go run ./cmd/aram-motorola-inspect firmware.mot
go run ./cmd/aram-motorola-inspect code.bin resource.bin
go run ./cmd/aram-motorola-inspect --startup 100 firmware.mot
go run ./cmd/aram-motorola-inspect --screen C139-idle.png firmware.mot
go run ./cmd/aram-motorola-inspect --boot 60000000 --screen C139-formatting.png firmware.mot
go run ./cmd/aram-motorola-inspect --screen C155.png --language-pack LP12_C155_0484.mot --flex FLEX_90_61_M304.mot C155_0.4.84.mot
```

Place `--` before a relative filename that starts with a dash, for example `--startup 1 -- -firmware.mot`.

For C215 03.21, run `go run ./cmd/aram-motorola-inspect --screen C215.png C215.03.21.BIN`.
On a fresh flash image the firmware initializes its filesystem, plays HELLOMOTO and displays
“Searching for Network..”. On the interactive board, press and release End to reach the
clock, Phonebook and Calls softkeys. The board models the handset without cellular service.

C155 build 0.4.84 ships its language pack and carrier configuration (FLEX) in separate S-records. Supply the matching files with `--language-pack` and `--flex` when running the board. With LP12 and FLEX M304, the phone formats its filesystem, restarts, plays the Motorola animation and displays “Вставьте SIM” (Insert SIM). A screen capture with both companions defaults to 340 million virtual ticks. The base image on its own displays a language-pack error. The JSON report records the SHA-256 of each supplied companion.

For an F3 board run, `--f3-boot-rom PATH` supplies a local 32-byte LoCosto vector capture or the vector table from a 64 KiB chip ROM image. The F3 application and resource files remain required. The loader checks the vector instruction layout. The ROM digest in the report identifies the caller's input. After an electronic-paper refresh the report includes the latched electrode banks and any active outputs whose positions are unknown.

The F3 `board.dsp` object counts the blocks and words transferred by the application. Its `word_pc` is a C54x program word address. On build 15.38.19R the downloaded DSP program branches to on-chip PROM0 at `0xa302`. The application and resource files supply no code there. The `epd_refreshes` counter shows whether the original firmware has refreshed the display.

The command validates the container or vector structure and matches the complete input hashes against the built-in profiles for C139, C155, C215, C350, F3, and V60s. An exact match writes one JSON report to standard output. The `pieces` array gives sizes, SHA-256 digests and zero-based indexes in argument order.

S-record reports include the declared entry address. P2K reports include the section count and encoded data-byte count, including repeated bytes across sections. C215 and V60s reset addresses are image-relative. F3 reports its code piece index and its linked reset addresses. All addresses are hexadecimal strings.

For C139, C155, and F3, `--startup N` runs up to N instructions from reset with firmware ROM mapped. The decimal instruction budget ranges from 1 to 1,000,000. The optional `startup` object gives the requested budget, retired instruction count, CPU program counter, and stop reason. A `budget` stop reports the next program counter. A `memory_fault` stop includes the instruction PC, accessed address, width in bytes, and access type (`read`, `write`, or `fetch`). Writes also report the value as a hexadecimal string. The retired count excludes the faulting instruction.

`--boot N` runs the C139, C155, or F3 board from reset for up to one billion virtual ticks. The JSON `board` object reports elapsed ticks, retired CPU instructions, the CPU stop, guest display writes, watchdog resets when present, and dimensions when a frame is available. Time can advance while the CPU clock is gated. A hardware access that the board cannot service ends execution and appears in the report.

`--screen PATH` saves the current guest display to a new PNG. The default for C139 is 220 million virtual ticks. Use `--boot N` to capture another point in the boot sequence. On a fresh C139 E86.1.0.01, 60 million ticks shows filesystem formatting. By 220 million the handset has restarted, played the Motorola animation and reached the SIM-absent screen. Each invocation begins with a fresh in-memory flash image.

Exit code 0 indicates a successful report or help, including a reported memory fault. Exit code 1 indicates an inspection, probe, or output error, and 2 indicates invalid arguments. When no frame is available, requesting a PNG writes the board report, leaves the destination untouched and exits with 1. Diagnostics use piece indexes, model names, and format names.
