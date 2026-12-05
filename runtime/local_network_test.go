package runtime

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
)

func localSocket(t *testing.T, s *Services, host string, port uint16) ServiceID {
	t.Helper()
	id, err := s.Network.OpenSocket(1, 2, 1)
	check(t, err)
	check(t, s.Network.ConnectSocket(1, id, host, port))
	check(t, s.CompleteSocketResponse(1, id, true, 0))
	return id
}

func funterPacket(code uint16, body []byte) []byte {
	p := make([]byte, 8+len(body))
	binary.LittleEndian.PutUint32(p, uint32(len(p)))
	binary.LittleEndian.PutUint16(p[4:], 0xffff)
	binary.LittleEndian.PutUint16(p[6:], code)
	copy(p[8:], body)
	return p
}

func TestLocalServerFailureDoesNotConsumeRequest(t *testing.T) {
	for _, failure := range []string{"frame", "buffer", "events", "replay"} {
		t.Run(failure, func(t *testing.T) {
			config := Config{}
			config.Limits = DefaultLimits()
			if failure == "buffer" {
				config.Limits.Network.MaxBufferBytes = 8
			}
			if failure == "events" {
				config.Limits.MaxEvents = 1
			}
			if failure == "replay" {
				config.ReplayMode = ReplayRecord
				config.Limits.Replay.MaxEntries = 1
			}
			s, err := NewServices(config)
			check(t, err)
			id := localSocket(t, s, "222.237.78.175", 40240)
			request := []byte{0, 0, 0, 3, 'I', 'R', 9}
			if failure == "frame" {
				request = []byte{0xff, 0xff, 0xff, 0xff}
			}
			before := s.Snapshot()
			if n, err := s.WriteSocketRequest(1, id, request); err == nil || n != 0 {
				t.Fatalf("failed write = %d, %v", n, err)
			}
			if !reflect.DeepEqual(before, s.Snapshot()) {
				t.Fatal("failed request mutated services")
			}
		})
	}
}

func TestLocalServersCoalescedFramesAndReplay(t *testing.T) {
	config := Config{ReplayMode: ReplayRecord}
	s, err := NewServices(config)
	check(t, err)
	id := localSocket(t, s, "211.110.18.253", 8503)
	request := []byte{2, 0, 0xf8, 0x2a, 2, 0, 0xf8, 0x2a}
	_, err = s.WriteSocketRequest(1, id, request)
	check(t, err)
	want := []byte{3, 0, 0xf9, 0x2a, 0, 3, 0, 0xf9, 0x2a, 0}
	got, err := s.Network.SocketRead(1, id, 100)
	check(t, err)
	if !bytes.Equal(got, want) {
		t.Fatalf("coalesced response = %x", got)
	}
	log := s.Replay.Snapshot()
	log.Mode = ReplayPlayback
	config.ReplayMode = ReplayPlayback
	playback, err := NewServices(config)
	check(t, err)
	check(t, playback.Replay.Restore(log))
	playbackID := localSocket(t, playback, "211.110.18.253", 8503)
	_, err = playback.WriteSocketRequest(1, playbackID, request)
	check(t, err)
	got, err = playback.Network.SocketRead(1, playbackID, 100)
	check(t, err)
	if !bytes.Equal(got, want) || playback.Replay.Snapshot().Cursor != uint32(len(log.Entries)) {
		t.Fatal("local reply replay diverged")
	}
}

func TestLocalServerStateRejectsInvalidFile(t *testing.T) {
	s, err := NewServices(Config{})
	check(t, err)
	localSocket(t, s, "211.115.203.17", 15102)
	for _, mutate := range []func(*SocketState){
		func(socket *SocketState) { socket.LocalFile = "../escape" },
		func(socket *SocketState) { socket.LocalFile = "item.dat"; socket.Host = "127.0.0.1" },
	} {
		before := s.Snapshot()
		invalid := s.Snapshot()
		mutate(&invalid.Network.Sockets[0])
		if err := s.Restore(invalid); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("invalid local state = %v", err)
		}
		if !reflect.DeepEqual(before, s.Snapshot()) {
			t.Fatal("invalid state mutated services")
		}
	}
}

func TestFunterSavedSelectionAndTerminalStatuses(t *testing.T) {
	s, err := NewServices(Config{})
	check(t, err)
	check(t, s.Storage.MountPackage(map[string][]byte{"tail.bin": bytes.Repeat([]byte{0x42}, 8193)}))
	id := localSocket(t, s, "211.115.203.17", 15102)
	body := make([]byte, 32)
	copy(body[16:], "tail.bin")
	_, err = s.WriteSocketRequest(1, id, funterPacket(1602, body))
	check(t, err)
	_, err = s.Network.SocketRead(1, id, 10000)
	check(t, err)
	encoded, err := s.MarshalBinary()
	check(t, err)
	clone, err := NewServices(Config{})
	check(t, err)
	check(t, clone.UnmarshalBinary(encoded))
	_, err = clone.WriteSocketRequest(1, id, funterPacket(1604, binary.LittleEndian.AppendUint32(nil, 8192)))
	check(t, err)
	got, err := clone.Network.SocketRead(1, id, 100)
	check(t, err)
	if !bytes.Equal(got, funterPacket(1605, []byte{0, 0, 0, 0, 1, 0, 0, 0, 0x42})) {
		t.Fatalf("saved selection = %x", got)
	}
	_, err = clone.WriteSocketRequest(1, id, funterPacket(1604, binary.LittleEndian.AppendUint32(nil, 8193)))
	check(t, err)
	got, err = clone.Network.SocketRead(1, id, 100)
	check(t, err)
	if !bytes.Equal(got, funterPacket(1605, []byte{131, 0, 0, 0})) {
		t.Fatalf("EOF = %x", got)
	}
	for i := range body {
		body[i] = 0
	}
	copy(body[16:], "../private")
	_, err = clone.WriteSocketRequest(1, id, funterPacket(1602, body))
	check(t, err)
	got, err = clone.Network.SocketRead(1, id, 100)
	check(t, err)
	if !bytes.Equal(got, funterPacket(1603, []byte{1, 0, 0, 0})) {
		t.Fatalf("invalid path = %x", got)
	}
}

func TestFunterArchiveDownloadContinuationAndState(t *testing.T) {
	s, err := NewServices(Config{})
	check(t, err)
	content := bytes.Repeat([]byte{0x5a}, 8195)
	check(t, s.Storage.MountPackage(map[string][]byte{"item.dat": content, "too-long-to-fit-in-16.dat": {1}}))
	id := localSocket(t, s, "211.115.203.17", 15102)
	_, err = s.WriteSocketRequest(1, id, funterPacket(1600, nil))
	check(t, err)
	got, err := s.Network.SocketRead(1, id, 1024)
	check(t, err)
	wantBody := make([]byte, 12+28)
	binary.LittleEndian.PutUint32(wantBody[8:], 1)
	binary.LittleEndian.PutUint32(wantBody[20:], uint32(len(content)))
	copy(wantBody[24:], "item.dat")
	if !bytes.Equal(got, funterPacket(1601, wantBody)) {
		t.Fatalf("listing = %x", got)
	}
	body := make([]byte, 32)
	copy(body[16:], "item.dat")
	request := funterPacket(1602, body)
	_, err = s.WriteSocketRequest(1, id, request[:9])
	check(t, err)
	encoded, err := s.MarshalBinary()
	check(t, err)
	clone, err := NewServices(Config{})
	check(t, err)
	check(t, clone.UnmarshalBinary(encoded))
	for _, current := range []*Services{s, clone} {
		_, err = current.WriteSocketRequest(1, id, request[9:])
		check(t, err)
		got, err = current.Network.SocketRead(1, id, 10000)
		check(t, err)
		if len(got) != 8208 || binary.LittleEndian.Uint16(got[6:]) != 1603 || binary.LittleEndian.Uint32(got[12:]) != 8192 || !bytes.Equal(got[16:], content[:8192]) {
			t.Fatalf("first chunk = %x (%d)", got[:min(len(got), 16)], len(got))
		}
		_, err = current.WriteSocketRequest(1, id, funterPacket(1604, binary.LittleEndian.AppendUint32(nil, 8192)))
		check(t, err)
		got, err = current.Network.SocketRead(1, id, 100)
		check(t, err)
		if binary.LittleEndian.Uint16(got[6:]) != 1605 || !bytes.Equal(got[16:], content[8192:]) {
			t.Fatalf("continuation = %x", got)
		}
	}
	if !reflect.DeepEqual(s.Snapshot(), clone.Snapshot()) {
		t.Fatal("saved partial request resumed differently")
	}
}

// A long-lived connection to a local endpoint must keep accepting requests
// after it has written more than the buffer limit in total (issue #664).
func TestLocalServerDropsServedRequestBytes(t *testing.T) {
	config := Config{}
	config.Limits = DefaultLimits()
	config.Limits.Network.MaxBufferBytes = 64
	s, err := NewServices(config)
	check(t, err)
	id := localSocket(t, s, "211.110.18.253", 8503)
	request := []byte{2, 0, 0xf8, 0x2a}
	want := []byte{3, 0, 0xf9, 0x2a, 0}
	for round := 0; round < 100; round++ {
		if _, err := s.WriteSocketRequest(1, id, request); err != nil {
			t.Fatalf("request %d: %v", round, err)
		}
		got, err := s.Network.SocketRead(1, id, 100)
		check(t, err)
		if !bytes.Equal(got, want) {
			t.Fatalf("request %d response = %x", round, got)
		}
	}
	info, err := s.Network.SocketInfo(1, id)
	check(t, err)
	if info.WriteBytes != 0 {
		t.Fatalf("served requests left %d written bytes", info.WriteBytes)
	}

	// A frame split across writes keeps its first half through a save.
	_, err = s.WriteSocketRequest(1, id, request[:3])
	check(t, err)
	encoded, err := s.MarshalBinary()
	check(t, err)
	restored, err := NewServices(config)
	check(t, err)
	check(t, restored.UnmarshalBinary(encoded))
	_, err = restored.WriteSocketRequest(1, id, request[3:])
	check(t, err)
	got, err := restored.Network.SocketRead(1, id, 100)
	check(t, err)
	if !bytes.Equal(got, want) {
		t.Fatalf("split request response = %x", got)
	}
}

// A connection nothing answers, and a serial port, keep only the newest bytes
// the title wrote. Writing past the buffer limit used to fail for the rest of
// the session (issue #664).
func TestUnansweredWritesKeepTheNewestBytes(t *testing.T) {
	config := Config{}
	config.Limits = DefaultLimits()
	config.Limits.Network.MaxBufferBytes = 64
	s, err := NewServices(config)
	check(t, err)
	socket := localSocket(t, s, "198.51.100.7", 4000)
	serial, err := s.Network.OpenSerial(1, 0)
	check(t, err)
	for round := 0; round < 100; round++ {
		packet := bytes.Repeat([]byte{byte(round)}, 10)
		if _, err := s.WriteSocketRequest(1, socket, packet); err != nil {
			t.Fatalf("socket write %d: %v", round, err)
		}
		if _, err := s.Network.SerialWrite(1, serial, packet); err != nil {
			t.Fatalf("serial write %d: %v", round, err)
		}
	}
	written, err := s.Network.SocketWritten(1, socket)
	check(t, err)
	if len(written) > 64 || len(written) < 10 || !bytes.Equal(written[len(written)-10:], bytes.Repeat([]byte{99}, 10)) {
		t.Fatalf("socket record after 100 writes = %d bytes ending %x", len(written), written[max(0, len(written)-10):])
	}
	// A single write larger than the whole buffer is still refused.
	if _, err := s.WriteSocketRequest(1, socket, make([]byte, 65)); err == nil {
		t.Fatal("a write larger than the buffer succeeded")
	}
	// The trimmed state saves and loads.
	state, err := s.MarshalBinary()
	check(t, err)
	restored, err := NewServices(config)
	check(t, err)
	check(t, restored.UnmarshalBinary(state))
}
