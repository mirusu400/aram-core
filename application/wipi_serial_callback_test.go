package application

import (
	"context"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/cpu"
)

func TestWIPISerialReadCallback(t *testing.T) {
	for _, order := range []string{"arm before write", "arm after write", "external input", "read before delivery", "close before delivery"} {
		t.Run(order, func(t *testing.T) {
			m := newSyntheticMachine(t)
			call := func(name string, args ...uint32) uint32 {
				t.Helper()
				return dispatchPublicAPI(t, m.wipi, name, args...).Low
			}
			const proc = uint32(0x04000000)
			check(t, m.cpu.Map(proc, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
			// The Thumb callback increments the counter passed as its third argument.
			check(t, m.cpu.WriteMemory(proc, []byte{0x10, 0x68, 0x01, 0x30, 0x10, 0x60, 0x70, 0x47}))
			counter := wipiTestData(t, m, make([]byte, 4))
			data := wipiTestData(t, m, []byte("data"))
			fd := call("MC_srlOpen", 0, 0)
			arm := func() {
				if call("MC_srlSetReadCB", fd, proc|1, counter) != 0 {
					t.Fatal("registration failed")
				}
			}
			if order != "arm after write" {
				arm()
			}
			if order == "external input" {
				services := m.wipi.Services
				port := services.Network.Snapshot().Serial[0]
				check(t, services.InjectSerialResponse(port.Owner, port.ID, []byte("recv"), services.Clock.Monotonic()))
			} else {
				for range 2 {
					if call("MC_srlWrite", fd, data, 2) != 2 {
						t.Fatal("write failed")
					}
				}
			}
			if order == "arm after write" {
				arm()
			}
			want := uint32(1)
			switch order {
			case "read before delivery":
				if call("MC_srlRead", fd, data, 4) != 4 {
					t.Fatal("read failed")
				}
				want = 0
			case "close before delivery":
				if call("MC_srlClose", fd) != 0 {
					t.Fatal("close failed")
				}
				want = 0
			}
			for range 2 {
				_, _, err := m.pumpWIPICallbacks(context.Background(), 16*time.Millisecond)
				check(t, err)
			}
			if order == "external input" {
				buf := make([]byte, 4)
				if n := call("MC_srlRead", fd, data, 4); n != 4 {
					t.Fatalf("external read returned %d bytes", n)
				}
				check(t, m.cpu.ReadMemory(data, buf))
				if string(buf) != "recv" {
					t.Fatalf("received %q", buf)
				}
			}
			got, err := m.wipi.ReadU32(counter)
			check(t, err)
			if got != want {
				t.Fatalf("callback count = %d, want %d", got, want)
			}
		})
	}
}
