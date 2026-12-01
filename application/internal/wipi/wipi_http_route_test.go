package wipi

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

type wipiRoute struct {
	t     *testing.T
	calls int
}

func (*wipiRoute) Matches(url string) bool { return url == "http://local.invalid/wipi" }
func (p *wipiRoute) Exchange(method, url string, headers []shared.HTTPProperty, body []byte) (int32, []shared.HTTPProperty, []byte) {
	p.calls++
	if !p.Matches(url) || method != "POST" || string(body) != "wipi" || len(headers) != 1 || headers[0] != (shared.HTTPProperty{Name: "x-game", Value: "wipi"}) {
		p.t.Fatalf("guest request = %s %s %+v %q", method, url, headers, body)
	}
	return 201, []shared.HTTPProperty{{Name: "X-Reply", Value: "ready"}}, []byte{0, 1, 2, 255}
}

func TestWIPIHTTPRoutedBodySocketSurvivesReplayAndConfigRemoval(t *testing.T) {
	var log shared.ReplayState
	for _, mode := range []shared.ReplayMode{shared.ReplayRecord, shared.ReplayPlayback} {
		r := newPublicRuntime(t)
		provider := &wipiRoute{t: t}
		if mode == shared.ReplayRecord {
			r.Services.HTTPRoutes = provider
			check(t, r.Services.Replay.SetMode(mode))
		} else {
			log.Mode = mode
			check(t, r.Services.Replay.Restore(log))
		}
		str := func(value string) uint32 {
			t.Helper()
			addr, err := r.Heap.Allocate(uint32(len(value)+1), true)
			check(t, err)
			_, err = r.writeCString(addr, []byte(value), -1)
			check(t, err)
			return addr
		}
		call := func(name string, args ...uint32) uint32 { return dispatchPublicAPI(t, r, name, args...).Low }
		const cb = 0x02000001
		fd := call("MC_netHttpOpen", str("http://local.invalid/wipi"))
		if call("MC_netHttpSetRequestMethod", fd, str("POST"), str("wipi"), 4) != 0 || call("MC_netHttpSetRequestProperty", fd, str("X-Game"), str("wipi")) != 0 || call("MC_netHttpConnect", fd, cb, 12) != 0 {
			t.Fatal("connect failed")
		}
		sd := r.PendingCallbacks[len(r.PendingCallbacks)-1].Args[1]
		buffer, err := r.Heap.Allocate(16, true)
		check(t, err)
		call("MC_netHttpGetHeaderField", fd, str("X-Reply"), buffer, 16)
		header, err := r.ReadCString(buffer)
		check(t, err)
		if call("MC_netHttpGetResponseCode", fd) != 201 || string(header) != "ready" || int32(sd) <= 0 || call("MC_netSocketRead", sd, buffer, 2) != 2 {
			t.Fatalf("routed response header=%q socket=%d", header, sd)
		}
		if mode == shared.ReplayRecord {
			log = r.Services.Replay.Snapshot()
			if provider.calls != 1 {
				t.Fatalf("provider called %d times", provider.calls)
			}
		}
		r.Services.HTTPRoutes = nil
		restore := func() {
			t.Helper()
			var state bytes.Buffer
			check(t, WriteState(r, r.CPU, guest.NewStateWriter(&state)))
			saved, err := ParseState(r, &guest.StateDecoder{Reader: bytes.NewReader(state.Bytes())})
			check(t, err)
			check(t, r.RestoreState(saved))
		}
		restore()
		if call("MC_netSocketRead", sd, buffer+2, 12) != 2 || call("MC_netSocketRead", sd, buffer+4, 1) != 0 {
			t.Fatal("response stream lost at restore")
		}
		var body [4]byte
		check(t, r.CPU.ReadMemory(buffer, body[:]))
		if body != ([4]byte{0, 1, 2, 255}) {
			t.Fatalf("restored body = %v", body)
		}
		call("MC_netSocketClose", sd)
		restore()
		if int32(call("MC_netSocketRead", sd, buffer, 1)) != -1 {
			t.Fatal("closed descriptor became readable after restore")
		}
	}
}
