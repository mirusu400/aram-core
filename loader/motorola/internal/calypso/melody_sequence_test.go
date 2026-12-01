package calypso

import "testing"

func TestBootScoreFIFO(t *testing.T) {
	// A delta of one tick between program and note, followed by a
	// two-tick delta before track end. Bytes after FF 2F 00 are padding.
	song := melodySequence{playing: true, data: []byte{0, 0xc1, 4, 1, 0x91, 60, 80, 2, 2, 0xff, 0x2f, 0, 0, 0}}
	if err := song.advance(scoreTickCycles-1, 10); err != nil || len(song.data) != 11 || song.status != 0 {
		t.Fatalf("before note: %+v, %v", song, err)
	}
	if err := song.advance(scoreTickCycles, 10); err != nil || len(song.data) != 6 || song.status != 0x80 {
		t.Fatalf("on note: %+v, %v", song, err)
	}
	song.status = 0
	if err := song.advance(3*scoreTickCycles, 10); err != nil || song.playing || song.status != 0x40 || len(song.data) != 2 {
		t.Fatalf("track end: %+v, %v", song, err)
	}
}

func TestBootScorePartialEvent(t *testing.T) {
	song := melodySequence{playing: true, data: []byte{0, 0x91, 60, 80, 0x81}}
	if err := song.advance(0, 1); err != nil || len(song.data) != 5 || !song.playing {
		t.Fatal("partial gate consumed", err)
	}
	song.data = append(song.data, 1, 0, 0xff, 0x2f, 0)
	if err := song.advance(0, 1); err != nil || song.playing || len(song.data) != 0 {
		t.Fatal("refill not consumed", err)
	}
	song = melodySequence{playing: true, data: []byte{0, 0xff, 0x12, 0}}
	if err := song.advance(0, 1); err == nil {
		t.Fatal("unmodeled meta event accepted")
	}
}
