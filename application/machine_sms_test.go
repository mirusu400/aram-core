package application

import (
	"bytes"
	"context"
	"testing"

	"github.com/mirusu400/aram-core/cheat"
	machinecore "github.com/mirusu400/aram-core/core"
)

func TestKTFHandsetSMSInboxAcrossResetAndRewind(t *testing.T) {
	jar := testZIP(t, map[string][]byte{"client.bin4096": syntheticKTFClient()})
	archive := testZIP(t, map[string][]byte{
		"01020304.jar": jar,
		"__adf__":      []byte("PID:PD000001\nAID:01020304\nMClass:GameMain\n"),
	})
	ctx := context.Background()
	created, err := NewFactory().Create(ctx, machinecore.Source{
		Name: "inbox.zip", ReaderAt: bytes.NewReader(archive), Size: int64(len(archive)),
	})
	check(t, err)
	machine, err := created.(*Machine).WithCheats(cheat.Options{})
	check(t, err)
	defer machine.Close()
	if !machine.AcceptsSMSMessage() {
		t.Fatal("wrapped KTF machine did not expose its inbox")
	}
	for range 254 {
		check(t, machine.ReceiveSMSMessage("010", []byte("m")))
	}
	var snapshot bytes.Buffer
	check(t, machine.SaveState(&snapshot))
	check(t, machine.Reset(ctx))
	check(t, machine.ReceiveSMSMessage("010", []byte("last")))
	if machine.ReceiveSMSMessage("010", []byte("overflow")) == nil {
		t.Fatal("reset lost messages")
	}
	check(t, machine.LoadState(bytes.NewReader(snapshot.Bytes())))
	check(t, machine.ReceiveSMSMessage("010", []byte("rewound")))
	if machine.ReceiveSMSMessage("010", []byte("overflow")) == nil {
		t.Fatal("rewound inbox did not retain the saved messages")
	}
}
