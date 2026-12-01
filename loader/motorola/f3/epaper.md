# MOTOFONE F3 electronic paper display

The F3 display connector routes SPI chip select 0 to the EPD module. A
[physical teardown](https://www.edn.com/under-the-hood-moto-fone-is-elegant-yet-simple/)
identifies two Solomon Systech SSD1621 dies on its PCB. The module presents
eight segment banks on the bus. Two rows of six fixed character cells and
status pictograms share 182 electrodes. The glass retains the visible
pattern with the display power removed.

## Transport and update

The R3T621_G_15.38.19R ROM initializes the 32-bit LoCosto MSSPI registers at
0x061c9d0c. SET1, SET2 and CTRL are at offsets 0x24, 0x28 and 0x2c from
0x09e00000. The ROM selects device 0 with a 32-clock transfer. Its write
routine at 0x061c9d72 stages a word in TX (0x34), starts CTRL bit 1, and polls
STATUS (0x30) bit 1. The exchange routine at 0x061c9d92 starts bit 0, waits
for both status bits, then reads RX (0x38).

The stock routine at 0x0611b818 packs its logical electrode array into eight
24-bit banks. It writes A0, A2, A4, A6, E0, E2, E4 and E6, then transmits
0x80400000. An independently measured full update uses 0x80800000. A refresh
latches the banks together. The emulator treats the waveform as instantaneous
and the modeled ambient temperature as 25 °C. Busy-pin interrupts, analog
waveform timing and temperature changes require additional modeling.

## Reconstruction

`Banks` exposes the eight latched words. `Snapshot` is nil until firmware
supplies every bank and requests a refresh. It draws an independent schematic
of both character rows, punctuation, navigation arrows and battery/radio
meters. Individual electrode shapes also represent the two phone symbols,
home, mute, lock, status clock and message envelope. Each stroke follows
its own physical electrode. The display has no
hardware pixel resolution. The 200 × 248 rendering uses approximate geometry.

`Unplaced` reports remaining physical outputs whose state differs from the
background, including unmapped pictograms. Those outputs retain their raw
values. A clean bitmap with unplaced outputs may be missing visible symbols.
A uniform clear and an isolated driver fixture are also insufficient to
establish the handset's first screen.

The physical connector, panel type and electrical measurements come from
[Steve Markgraf's experiment](https://wiki.steve-m.de/epaper_display).
[His measured pin data](https://github.com/steve-m/epaperclock/blob/e0d367606057d17cfad60020b24e85888bcc5a24/src/segments.h)
identifies the character and meter wiring. The published list assigns both
the clock colon and speaker to A0 bit 8. The clock program independently
operates that bit as the colon. The speaker's position is left unresolved.
See the [Motorola MOTOFONE F3 Quick Start Guide](https://www.mobilgyujtemeny.hu/letolt/User%20manual/Motorola/motorola_f3_usermanual_en.pdf)
for the handset's status and action displays.
