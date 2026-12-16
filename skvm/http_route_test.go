package skvm

import (
	"context"
	"testing"

	shared "github.com/mirusu400/aram-core/runtime"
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

const skvmDataRouteURL = "http://local.invalid/skvm-data"

type skvmDataRoute struct{ t *testing.T }

func (p skvmDataRoute) Matches(url string) bool { return url == skvmDataRouteURL }
func (p skvmDataRoute) Exchange(method, url string, _ []shared.HTTPProperty, body []byte) (int32, []shared.HTTPProperty, []byte) {
	if method != "POST" || url != skvmDataRouteURL || string(body) != "\x02\x00\xf8\x2a" {
		p.t.Fatalf("guest request = %s %s %q", method, url, body)
	}
	return 200, nil, []byte{3, 0, 0xf9, 0x2a}
}

// Titles reach the HTTP data streams through whichever interface they hold:
// InputConnection, OutputConnection, StreamConnection, ContentConnection or
// HttpConnection itself. Each invokeinterface must resolve to the same streams.
func TestSKVMHTTPDataStreamsResolveThroughEveryConnectionInterface(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	vm.Services().HTTPRoutes = skvmDataRoute{t: t}
	conn := mustReference(t, invokeTestNative(t, vm, "javax/microedition/io/Connector", "open",
		"(Ljava/lang/String;)Ljavax/microedition/io/Connection;", 0, ReferenceValue(vm.NewString(skvmDataRouteURL))))
	object, ok := vm.Object(conn)
	if !ok {
		t.Fatal("Connector.open returned no object")
	}
	open := func(declared, name, descriptor string) uint32 {
		t.Helper()
		native, ok := vm.resolveNative(object.Class, Reference{Class: declared, Name: name, Descriptor: descriptor}, 0xb9)
		if !ok {
			t.Fatalf("%s.%s does not resolve for %s", declared, name, object.Class)
		}
		value, _, err := native(context.Background(), vm, conn, nil)
		check(t, err)
		return mustReference(t, value)
	}
	input, output := [2]string{"openDataInputStream", "()Ljava/io/DataInputStream;"},
		[2]string{"openDataOutputStream", "()Ljava/io/DataOutputStream;"}
	for declared, methods := range map[string][][2]string{
		"javax/microedition/io/InputConnection":   {input},
		"javax/microedition/io/OutputConnection":  {output},
		"javax/microedition/io/StreamConnection":  {input, output},
		"javax/microedition/io/ContentConnection": {input, output},
		"javax/microedition/io/HttpConnection":    {input, output},
	} {
		for _, method := range methods {
			if _, ok := vm.resolveNative(object.Class, Reference{Class: declared, Name: method[0], Descriptor: method[1]}, 0xb9); !ok {
				t.Errorf("%s.%s does not resolve for %s", declared, method[0], object.Class)
			}
		}
	}
	invokeTestNative(t, vm, "javax/microedition/io/HttpConnection", "setRequestMethod", "(Ljava/lang/String;)V", conn, ReferenceValue(vm.NewString("POST")))
	writer := open("javax/microedition/io/OutputConnection", output[0], output[1])
	for _, b := range []int32{2, 0, 0xf8, 0x2a} {
		invokeTestNative(t, vm, "java/io/DataOutputStream", "writeByte", "(I)V", writer, IntValue(b))
	}
	reader := open("javax/microedition/io/StreamConnection", input[0], input[1])
	for _, want := range []int32{3, 0, 0xf9, 0x2a} {
		if got := mustInt(t, invokeTestNative(t, vm, "java/io/DataInputStream", "readUnsignedByte", "()I", reader)); got != want {
			t.Fatalf("readUnsignedByte = %#x, want %#x", got, want)
		}
	}
}
