# Compal LCD capture

Both boards attach their LCD to chip select 0 of the Calypso uWire master. Bit 8 of each nine-bit word selects data or a command. The guest writes the word left-aligned to the 16-bit DATA register. The controller completes an active transfer synchronously. Other chip selects, reads from the LCD and other transfer lengths are unsupported.

| Board | Panel path | Guest display writes |
|---|---|---|
| C139 / E86 | Toppoly TD014, 96 × 64 | Inclusive window and cursor registers 0x10 through 0x15 followed by high-byte-first RGB565 data. The original clear routine also sets 0x17 before its pixel stream. |
| C155 / E99 | SSD1783, 98 × 67 | The firmware selects normal column scan, RGB order and packed RGB444. Each column address covers two pixels encoded in three bytes. The inverse-display command changes visible colors while retaining GRAM. |

The implementation captures the panel configuration used by these two original builds. The optional reference tests invoke their original LCD subroutines in isolation. They check a 6,144-pixel black clear on E86 and a 6,566-pixel inverse-mode clear on E99. A nonuniform, fully written surface at the end of an address-window transfer is available through `HasContent`. Classifying that surface as the OS startup screen also requires a run from reset.

The hardware sources are the [E86/E99 build definitions](https://github.com/osmocom/osmocom-bb/blob/master/src/target/firmware/Makefile), [Calypso uWire driver](https://github.com/osmocom/osmocom-bb/blob/master/src/target/firmware/calypso/uwire.c), [TD014 driver](https://github.com/osmocom/osmocom-bb/blob/master/src/target/firmware/fb/fb_td014.c), [E99 panel driver](https://github.com/osmocom/osmocom-bb/blob/master/src/target/firmware/fb/fb_ssd1783.c), and [Solomon Systech SSD1783 series grayscale data arrangements](https://www.displayfuture.com/Display/datasheet/controller/SSD1783.pdf#page=38). The production E99 firmware configures 12 bits per pixel. The linked Osmocom example configures its own 8-bit framebuffer.
