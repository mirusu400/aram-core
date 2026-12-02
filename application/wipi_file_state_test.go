package application

import (
	"bytes"
	"testing"
)

func TestWIPIFileCursorsSurviveSaveState(t *testing.T) {
	for _, mode := range []string{"appenders open", "appenders closed", "read past EOF"} {
		t.Run(mode, func(t *testing.T) {
			m := newSyntheticMachine(t)
			call := func(name string, args ...uint32) uint32 {
				t.Helper()
				return dispatchPublicAPI(t, m.wipi, name, args...).Low
			}
			want := func(got, expected uint32) {
				t.Helper()
				if got != expected {
					t.Fatalf("file API returned %d, want %d", int32(got), expected)
				}
			}
			name := call("MC_knlCalloc", 16)
			data := call("MC_knlCalloc", 16)
			check(t, m.wipi.CPU.WriteMemory(name, []byte("score.dat\x00")))
			check(t, m.wipi.CPU.WriteMemory(data, []byte("ABCXY")))
			fd := call("MC_fsOpen", name, 8, 0)
			want(call("MC_fsWrite", fd, data, 3), 3)
			var a, b uint32
			if mode == "read past EOF" {
				want(call("MC_fsSeek", fd, 10, 0), 10)
				want(call("MC_fsRead", fd, data, 1), 0)
				want(call("MC_fsTell", fd), 10)
				want(call("MC_fsSeek", fd, 0, 1), 10)
			} else {
				a, b = call("MC_fsOpen", name, 2, 0), call("MC_fsOpen", name, 2, 0)
				want(call("MC_fsWrite", a, data+3, 1), 1)
				want(call("MC_fsWrite", b, data+4, 1), 1)
				if mode == "appenders closed" {
					want(call("MC_fsClose", a), 0)
					want(call("MC_fsClose", b), 0)
				}
			}
			var saved bytes.Buffer
			check(t, m.SaveState(&saved))
			check(t, m.LoadState(bytes.NewReader(saved.Bytes())))
			expected := "ABCXY"
			switch mode {
			case "read past EOF":
				want(call("MC_fsTell", fd), 10)
				want(call("MC_fsWrite", fd, data+3, 1), 1)
				expected = "ABC\x00\x00\x00\x00\x00\x00\x00X"
			case "appenders open":
				want(call("MC_fsTell", b), 5)
				want(call("MC_fsSeek", a, 0, 0), 0)
				want(call("MC_fsWrite", a, data+3, 1), 1)
				expected += "X"
			}
			want(call("MC_fsSeek", fd, 0, 0), 0)
			want(call("MC_fsRead", fd, data, 16), uint32(len(expected)))
			got := make([]byte, len(expected))
			check(t, m.wipi.CPU.ReadMemory(data, got))
			if string(got) != expected {
				t.Fatalf("file after restore = %q, want %q", got, expected)
			}
		})
	}
}
