package wipi

import (
	"strconv"
	"strings"
	"testing"
)

func TestWIPIHTTPLocalRankingDeliversBodySocket(t *testing.T) {
	r := newPublicRuntime(t)
	guestString := func(s string) uint32 {
		t.Helper()
		address, err := r.Heap.Allocate(uint32(len(s)+1), true)
		check(t, err)
		_, err = r.writeCString(address, []byte(s), -1)
		check(t, err)
		return address
	}
	call := func(name string, args ...uint32) uint32 { return dispatchPublicAPI(t, r, name, args...).Low }
	const cb = 0x02000001
	roundTrip := func(path, form string) string {
		t.Helper()
		fd := call("MC_netHttpOpen", guestString("http://wrs.welus.com/game/"+path+".asp"))
		if rc := call("MC_netHttpSetRequestMethod", fd, guestString("POST"), guestString(form), uint32(len(form))); rc != 0 {
			t.Fatalf("set method = %d", int32(rc))
		}
		if call("MC_netHttpConnect", fd, cb, 42) != 0 || call("MC_netHttpGetResponseCode", fd) != 200 {
			t.Fatal("connect failed")
		}
		callback := r.PendingCallbacks[len(r.PendingCallbacks)-1]
		sd := callback.Args[1]
		if callback.Procedure != cb || callback.Args != ([4]uint32{fd, sd, 0, 42}) || int32(sd) <= 0 {
			t.Fatalf("callback %+v", callback)
		}
		length := call("MC_netHttpGetLength", fd)
		buffer, err := r.Heap.Allocate(length+16, true)
		check(t, err)
		call("MC_netHttpGetHeaderField", fd, guestString("content-LENGTH"), buffer, 16)
		header, err := r.ReadCString(buffer)
		check(t, err)
		if string(header) != strconv.Itoa(int(length)) {
			t.Fatalf("length %d / header %q", length, header)
		}
		call("MC_netSetReadCB", sd, cb, 17)
		if r.PendingCallbacks[len(r.PendingCallbacks)-1].Args != ([4]uint32{sd, 0, 17, 0}) {
			t.Fatal("body read callback missing")
		}
		if n := call("MC_netSocketRead", sd, buffer, 3); n != 3 {
			t.Fatalf("first read = %d", n)
		}
		if n := call("MC_netSocketRead", sd, buffer+3, length); n != length-3 {
			t.Fatalf("remaining read = %d", n)
		}
		if n := call("MC_netSocketRead", sd, buffer+length, 1); n != 0 {
			t.Fatalf("EOF = %d", n)
		}
		body := make([]byte, length)
		check(t, r.CPU.ReadMemory(buffer, body))
		call("MC_netSocketClose", sd)
		if n := call("MC_netSocketRead", sd, buffer, 1); int32(n) != -1 {
			t.Fatal("closed body socket readable")
		}
		call("MC_netHttpClose", fd)
		return string(body)
	}
	const fields = "gamename=welusia&order=a&phonenumber=01100000000&"
	if b := roundTrip("updaterank", fields+"score=2700"); !strings.HasSuffix(b, "\r\n\r\n0") {
		t.Fatalf("update %q", b)
	}
	if b := roundTrip("viewrank", fields+"count=5"); !strings.HasSuffix(b, "\r\n\r\n0|1|1|01100000000|2700|0|1|01100000000|2700") {
		t.Fatalf("view %q", b)
	}
}
