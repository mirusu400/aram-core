package skvm

import (
	shared "github.com/mirusu400/aram-core/runtime"
	"testing"
)

const skvmRouteURL = "https://local.invalid/skvm"

type skvmRoute struct{ t *testing.T }

func (p skvmRoute) Matches(url string) bool { return url == skvmRouteURL }
func (p skvmRoute) Exchange(method, url string, headers []shared.HTTPProperty, body []byte) (int32, []shared.HTTPProperty, []byte) {
	if method != "POST" || url != skvmRouteURL || len(headers) != 1 || headers[0] != (shared.HTTPProperty{Name: "x-game", Value: "skvm"}) || string(body) != "play" {
		p.t.Fatalf("guest request = %s %s %+v %q", method, url, headers, body)
	}
	return 201, []shared.HTTPProperty{{Name: "X-Reply", Value: "ready"}}, []byte{255, 0, 3}
}

func TestSKVMMappedHTTPGuestConnection(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	vm.Services().HTTPRoutes = skvmRoute{t: t}
	str := func(s string) Value { return ReferenceValue(vm.NewString(s)) }
	conn := mustReference(t, invokeTestNative(t, vm, "javax/microedition/io/Connector", "open", "(Ljava/lang/String;)Ljavax/microedition/io/Connection;", 0, str(skvmRouteURL)))
	http := func(name, desc string, args ...Value) Value {
		return invokeTestNative(t, vm, "javax/microedition/io/HttpConnection", name, desc, conn, args...)
	}
	http("setRequestMethod", "(Ljava/lang/String;)V", str("POST"))
	http("setRequestProperty", "(Ljava/lang/String;Ljava/lang/String;)V", str("X-Game"), str("skvm"))
	out := mustReference(t, http("openOutputStream", "()Ljava/io/OutputStream;"))
	invokeTestNative(t, vm, "java/io/OutputStream", "write", "([B)V", out, ReferenceValue(vm.NewByteArray([]byte("play"))))
	image, err := vm.MarshalBinary()
	check(t, err)
	check(t, vm.UnmarshalBinary(image))
	if mustInt(t, http("getResponseCode", "()I")) != 201 || mustStringValue(t, vm, http("getHeaderField", "(Ljava/lang/String;)Ljava/lang/String;", str("X-Reply"))) != "ready" {
		t.Fatal("guest response metadata incorrect")
	}
	input := mustReference(t, http("openInputStream", "()Ljava/io/InputStream;"))
	vm.Services().HTTPRoutes = nil
	for _, want := range []int32{255, 0, 3, -1} {
		if got := mustInt(t, invokeTestNative(t, vm, "java/io/InputStream", "read", "()I", input)); got != want {
			t.Fatalf("read = %d, want %d", got, want)
		}
	}
}
