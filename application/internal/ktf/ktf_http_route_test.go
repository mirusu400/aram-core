package ktf

import (
	"bytes"
	"context"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

type ktfRoute struct{ calls int }

const ktfRouteURL = "https://local.invalid/ktf"

func (*ktfRoute) Matches(url string) bool { return url == ktfRouteURL }
func (p *ktfRoute) Exchange(method, url string, headers []shared.HTTPProperty, body []byte) (int32, []shared.HTTPProperty, []byte) {
	p.calls++
	return 206, []shared.HTTPProperty{{Name: "X-Reply", Value: method}}, append([]byte{0, 255}, body...)
}

func TestKTFHTTPRoutedStreamResumesWithoutProvider(t *testing.T) {
	r := newTestRuntime(t)
	provider := new(ktfRoute)
	r.Services.HTTPRoutes = provider
	params := allocWords(t, r, 4)
	set := func(receiver uint32, args ...uint32) {
		check(t, r.writeWords(params, append([]uint32{receiver}, args...)))
		r.NativeParameterBase = params
	}
	restore := func() {
		t.Helper()
		r.NativeParameterBase = 0
		var b bytes.Buffer
		check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&b)))
		state, err := ParseState(r, &guest.StateDecoder{Reader: bytes.NewReader(b.Bytes())})
		check(t, err)
		started := false
		check(t, RestoreState(r, r.CPU, state, &started))
	}
	open := func() uint32 {
		t.Helper()
		s, err := r.newOfflineMSFSocket(newJavaString(t, r, ktfRouteURL))
		check(t, err)
		return s
	}
	socket := open()
	call := func(receiver uint32, name, desc string, args ...uint32) uint32 {
		t.Helper()
		set(receiver, args...)
		result, err := r.handleMSFSocketMethod(name, desc)
		check(t, err)
		return result
	}
	call(socket, "setRequestMethod", "(Ljava/lang/String;)V", newJavaString(t, r, "POST"))
	output := call(socket, "getOutputStream", "()Ljava/io/OutputStream;")
	buf, err := r.newJavaByteArray([]byte{5})
	check(t, err)
	set(output, buf)
	_, err = r.handleOutputStreamMethod("write", "([B)V")
	check(t, err)
	restore()
	if r.Services.HTTPRoutes != provider || call(socket, "getResponseCode", "()I") != 206 {
		t.Fatal("mapped request could not complete after restore")
	}
	header := call(socket, "getHeaderField", "(Ljava/lang/String;)Ljava/lang/String;", newJavaString(t, r, "x-reply"))
	if r.javaStringValue(header) != "POST" {
		t.Fatal("mapped response header lost")
	}
	input := call(socket, "getInputStream", "()Ljava/io/InputStream;")
	read := func() uint32 {
		t.Helper()
		set(input)
		v, err := r.handleInputStreamMethod(context.Background(), "read", "()I")
		check(t, err)
		return v
	}
	if read() != 0 {
		t.Fatal("expected first response byte")
	}
	r.Services.HTTPRoutes = nil
	restore()
	if r.Services.HTTPRoutes != nil || read() != 255 || read() != 5 || read() != ^uint32(0) || call(socket, "getResponseCode", "()I") != 206 {
		t.Fatal("partially consumed response changed after removing route")
	}
	if provider.calls != 1 || call(open(), "getResponseCode", "()I") != 503 {
		t.Fatal("new MSF socket did not use its normal offline response")
	}
}
