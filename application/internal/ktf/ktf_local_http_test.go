package ktf

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

func TestKTFMSFLocalHTTPRankingStreamsAndRestore(t *testing.T) {
	r := newTestRuntime(t)
	params := allocWords(t, r, 4)
	setParams := func(receiver uint32, args ...uint32) {
		t.Helper()
		check(t, r.writeWords(params, append([]uint32{receiver}, args...)))
		r.NativeParameterBase = params
	}
	call := func(socket uint32, name, descriptor string, args ...uint32) uint32 {
		t.Helper()
		setParams(socket, args...)
		result, err := r.handleMSFSocketMethod(name, descriptor)
		check(t, err)
		return result
	}
	restore := func() {
		t.Helper()
		r.NativeParameterBase = 0
		var saved bytes.Buffer
		check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&saved)))
		decoder := guest.StateDecoder{Reader: bytes.NewReader(saved.Bytes())}
		state, err := ParseState(r, &decoder)
		check(t, err)
		started := false
		check(t, RestoreState(r, r.CPU, state, &started))
	}
	open := func(url string) uint32 {
		t.Helper()
		socket, err := r.newOfflineMSFSocket(newJavaString(t, r, url))
		check(t, err)
		return socket
	}
	post := func(path, body string) string {
		t.Helper()
		socket := open("http://wrs.welus.com/game/" + path)
		call(socket, "setRequestMethod", "(Ljava/lang/String;)V", newJavaString(t, r, "POST"))
		call(socket, "setRequestProperty", "(Ljava/lang/String;Ljava/lang/String;)V",
			newJavaString(t, r, "Content-Type"), newJavaString(t, r, "application/x-www-form-urlencoded"))
		output := call(socket, "getOutputStream", "()Ljava/io/OutputStream;")
		for i, part := range []string{body[:10], body[10:]} {
			buf, err := r.newJavaByteArray([]byte(part))
			check(t, err)
			setParams(output, buf)
			_, err = r.handleOutputStreamMethod("write", "([B)V")
			check(t, err)
			if i == 0 {
				restore()
			}
		}
		setParams(output)
		_, err := r.handleOutputStreamMethod("close", "()V")
		check(t, err)
		if code := call(socket, "getResponseCode", "()I"); code != 200 {
			t.Fatalf("POST response status = %d", code)
		}
		if reason := call(socket, "getResponseMessage", "()Ljava/lang/String;"); r.javaStringValue(reason) != "OK" {
			t.Fatalf("response message = %q", r.javaStringValue(reason))
		}
		header := call(socket, "getHeaderField", "(Ljava/lang/String;)Ljava/lang/String;", newJavaString(t, r, "content-length"))
		n, err := strconv.Atoi(r.javaStringValue(header))
		check(t, err)
		if n < 1 || call(socket, "getLength", "()J") != uint32(n) {
			t.Fatalf("response length = %d", n)
		}
		input := call(socket, "getInputStream", "()Ljava/io/InputStream;")
		result := new(strings.Builder)
		for i := 0; i < n; i++ {
			setParams(input)
			b, err := r.handleInputStreamMethod(context.Background(), "read", "()I")
			check(t, err)
			if b > 255 {
				t.Fatalf("unexpected EOF at %d", i)
			}
			result.WriteByte(byte(b))
			if i == 0 {
				restore()
			}
		}
		setParams(input)
		eof, err := r.handleInputStreamMethod(context.Background(), "read", "()I")
		check(t, err)
		if eof != ^uint32(0) {
			t.Fatal("missing end of HTTP response")
		}
		_, err = r.handleInputStreamMethod(context.Background(), "close", "()V")
		check(t, err)
		if call(socket, "getResponseCode", "()I") != 200 {
			t.Fatal("closing input stream invalidated HttpSocket")
		}
		call(socket, "close", "()V")
		return result.String()
	}
	const form = "gamename=welusia&order=a&phonenumber=01100000000"
	if body := post("updaterank.asp", form+"&score=2700"); !strings.HasSuffix(body, "\r\n\r\n0") {
		t.Fatalf("score submission result = %q", body)
	}
	if body := post("viewrank.asp", form+"&count=1"); !strings.Contains(body, "|1|01100000000|2700") {
		t.Fatalf("ranking response = %q", body)
	}
	if code := call(open("http://example.invalid/game/updaterank.asp"), "getResponseCode", "()I"); code != 503 {
		t.Fatalf("unknown host returned %d", code)
	}
}
