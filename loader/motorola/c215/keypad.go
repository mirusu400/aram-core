package c215

import "fmt"

// Each column output at 0x03000668 selects four active-low row inputs
// at 0x03000670. The original scanner uses the five column bits 1..5.
var keypad = [5][4]string{
	{"digit-4", "digit-5", "digit-6", "left"},
	{"digit-1", "digit-2", "digit-3", "up"},
	{"send", "menu", "pound", "digit-0"},
	{"soft-left", "right", "soft-right", "down"},
	{"digit-7", "digit-8", "digit-9", "star"},
}

func (b *Board) Controls() []string {
	controls := []string{"end"}
	for _, column := range keypad {
		for _, control := range column {
			if control != "" {
				controls = append(controls, control)
			}
		}
	}
	return controls
}

// SetKey changes a physical contact. The guest scanner handles debounce,
// key translation and repeat on its own 25 ms polling timer.
func (b *Board) SetKey(key string, pressed bool) error {
	if key == "end" {
		b.msm.endPressed = pressed
		return nil
	}
	if key != "" {
		for col, rows := range keypad {
			for row, label := range rows {
				if key == label {
					mask := byte(1 << row)
					if pressed {
						b.msm.keys[col] |= mask
					} else {
						b.msm.keys[col] &^= mask
					}
					return nil
				}
			}
		}
	}
	return fmt.Errorf("unsupported C215 key %q", key)
}

func (b *registerBank) keyInputs() byte {
	rows := byte(0x1f)
	if b.endPressed {
		rows &^= 0x10
	}
	for col, keys := range b.keys {
		if b.latches[0x668/4]&(2<<col) == 0 {
			rows &^= keys
		}
	}
	return rows
}
