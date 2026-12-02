package c215

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestMatrixReadsOnlySelectedContacts(t *testing.T) {
	msm := &registerBank{msm: true}
	board := &Board{msm: msm}
	msm.allowWrites([]uint16{0x668}, system.Width16)
	for _, step := range []struct {
		key          string
		pressed      bool
		output, want uint32
	}{
		{"digit-1", true, 0x3e, 0x1f},
		{"digit-2", true, 0x3a, 0x1c},
		{"end", true, 0x3e, 0x0f},
		{"digit-2", false, 0x3a, 0x0e},
		{"end", false, 0x3a, 0x1e},
	} {
		if err := board.SetKey(step.key, step.pressed); err != nil {
			t.Fatal(err)
		}
		if err := msm.Write(0x668, system.Width16, step.output); err != nil {
			t.Fatal(err)
		}
		got, err := msm.Read(0x670, system.Width16)
		if err != nil || got != step.want {
			t.Fatalf("input for outputs %#x = %#x, %v; want %#x", step.output, got, err, step.want)
		}
	}
}
