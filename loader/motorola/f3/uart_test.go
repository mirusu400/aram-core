package f3

import (
	"testing"

	"github.com/mirusu400/aram-core/loader/motorola/internal/calypso"
	"github.com/mirusu400/aram-core/system"
)

func TestLoCostoUARTResetAnd13x(t *testing.T) {
	u := &locoUART{core: calypso.NewUART()}
	write := func(off, v uint32) {
		t.Helper()
		if err := u.Write(off, system.Width8, v); err != nil {
			t.Fatal(err)
		}
	}
	check := func(off, want uint32) {
		t.Helper()
		v, err := u.Read(off, system.Width8)
		if err != nil || v != want {
			t.Fatalf("UART %#x = %#x, %v; want %#x", off, v, err, want)
		}
	}
	write(0x2a, 0x13)
	check(0x2c, 1)
	check(0x10, 7)
	write(6, 0x83)
	write(0, 8)
	check(0, 8)
	write(6, 3)
	write(0x10, 3)
	check(0x10, 3)
	write(0, 0x42)
	check(0xa, 0x60)
	write(0x2e, 0x70)
	check(0x2e, 0x70)
	if _, err := u.Read(1, system.Width8); err == nil {
		t.Fatal("accepted an odd register lane")
	}
}
