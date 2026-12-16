package wipi

import "testing"

// WIPI-C passes MC_netSocketConnect its port in network byte order. Titles
// convert the port with MC_utilHtons first; 알바타이쿤2 sends 40250 that way.
func TestWIPISocketConnectPortIsNetworkByteOrder(t *testing.T) {
	r := newPublicRuntime(t)
	descriptor := dispatchPublicAPI(t, r, "MC_netSocket", 2, 1).Low
	port := dispatchPublicAPI(t, r, "MC_utilHtons", 40250).Low
	if port != 15005 {
		t.Fatalf("MC_utilHtons(40250) = %d", port)
	}
	if got := dispatchPublicAPI(t, r, "MC_netSocketConnect", descriptor, 0x7f000001, port, 0, 0).Low; got != 0 {
		t.Fatalf("connect = %x", got)
	}
	info, err := r.Services.Network.SocketInfo(r.ServiceOwner, r.socketServices[int32(descriptor)])
	check(t, err)
	if info.Host != "127.0.0.1" || info.Port != 40250 {
		t.Fatalf("connected to %s:%d, want 127.0.0.1:40250", info.Host, info.Port)
	}
}
