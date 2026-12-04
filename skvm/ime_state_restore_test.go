package skvm

import "testing"

// The input automaton indexes its key tables with the saved composing state,
// so a damaged save must be refused on load instead of panicking on the next
// key press (issue #672).
func TestRestoreNativeRejectsInvalidInputMethodState(t *testing.T) {
	valid := nativeState{Kind: "text-component-handler", Width: '2', Height: 1,
		References: []uint32{0, 0, 0, 1, '2', 1}}
	if _, _, err := restoreNative(valid); err != nil {
		t.Fatalf("valid input-method state: %v", err)
	}
	for name, mutate := range map[string]func(*nativeState){
		"mode":            func(s *nativeState) { s.Integer = 99 },
		"composing key":   func(s *nativeState) { s.Width = 'z' },
		"composing index": func(s *nativeState) { s.Height = 9 },
		"choseong":        func(s *nativeState) { s.References[0] = 19 },
		"jungseong":       func(s *nativeState) { s.References[1] = 21 },
		"jongseong":       func(s *nativeState) { s.References[2] = 28 },
		"last key":        func(s *nativeState) { s.References[4] = 'z' },
		"last index":      func(s *nativeState) { s.References[5] = 3 },
	} {
		damaged := valid
		damaged.References = append([]uint32(nil), valid.References...)
		mutate(&damaged)
		if _, _, err := restoreNative(damaged); err == nil {
			t.Errorf("accepted a damaged %s", name)
		}
	}
}
