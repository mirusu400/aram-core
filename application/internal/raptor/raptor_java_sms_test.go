package raptor

import (
	"bytes"
	"context"
	"testing"
)

func TestRaptorMSFSMSReceivesIntoOriginalGuestArray(t *testing.T) {
	_, r, java := newRaptorJavaMediaRuntime(t)
	check(t, r.SMSHost.Load().ReceiveSMSMessage("01012345678", []byte{0xb0, 0xa1, 0}))
	url, err := r.NewRaptorJavaString("sms://SHORTMESSAGE:read")
	check(t, err)
	writeRaptorJavaTestArguments(t, r, url)
	socket, err := r.callJavaHostMethod(context.Background(), raptorJavaMethod{
		className: "org/kwis/msf/io/URL", Name: "find", isStatic: true,
		descriptor: "(Ljava/lang/String;)Lorg/kwis/msf/io/Socket;",
	})
	check(t, err)
	class, err := r.ensureRaptorHostClass(java, "org/kwis/msf/io/Message")
	check(t, err)
	message, err := r.NewRaptorJavaObject(class.Holder)
	check(t, err)
	buffer, err := r.newRaptorJavaArray('B', 4)
	check(t, err)
	writeRaptorJavaTestArguments(t, r, message, buffer)
	_, err = r.callJavaHostMethod(context.Background(), raptorJavaMethod{
		className: "org/kwis/msf/io/Message", Name: "<init>", descriptor: "([B)V",
	})
	check(t, err)
	writeRaptorJavaTestArguments(t, r, socket.Low, message)
	_, err = r.callJavaHostMethod(context.Background(), raptorJavaMethod{
		className: "org/kwis/msf/io/Socket", Name: "recv", descriptor: "(Lorg/kwis/msf/io/Message;)V",
	})
	check(t, err)
	body, err := r.Public.ReadU32(buffer + 8)
	check(t, err)
	data := make([]byte, 4)
	check(t, r.CPU.ReadMemory(body+4, data))
	if !bytes.Equal(data, []byte{0xb0, 0xa1, 0, 0}) {
		t.Fatalf("guest SMS bytes = %x", data)
	}
	url, err = r.NewRaptorJavaString("sms://SHORTMESSAGE:send")
	check(t, err)
	writeRaptorJavaTestArguments(t, r, url)
	sender, err := r.callJavaHostMethod(context.Background(), raptorJavaMethod{
		className: "org/kwis/msf/io/URL", Name: "find", isStatic: true,
		descriptor: "(Ljava/lang/String;)Lorg/kwis/msf/io/Socket;",
	})
	check(t, err)
	check(t, r.CPU.WriteMemory(body+4, []byte{1, 2, 3}))
	writeRaptorJavaTestArguments(t, r, sender.Low, message)
	_, err = r.callJavaHostMethod(context.Background(), raptorJavaMethod{
		className: "org/kwis/msf/io/Socket", Name: "send", descriptor: "(Lorg/kwis/msf/io/Message;)V",
	})
	check(t, err)
	out := r.Public.Services.Device.Requests()
	if len(out) != 1 || out[0].Target != "01012345678" || !bytes.Equal(out[0].Data, []byte{1, 2, 3}) {
		t.Fatalf("public handset SMS outbox = %v", out)
	}
}
