package motorola

import (
	"bytes"
	"context"
	"github.com/mirusu400/aram-core/firmwareset"
	"testing"
)

func TestPackPartitionsAndIdentity(t *testing.T) {
	flash := bytes.Repeat([]byte{0xff}, 16)
	main := Image{Segments: []Segment{{Address: 0, Bytes: []byte{0xff, 0xff}}}}
	part := packPartition{name: "test", start: 0, end: 16}
	for _, bad := range []Segment{{1, []byte{1}}, {16, []byte{1}}, {0xfffffff0, make([]byte, 32)}} {
		if err := part.install(flash, main, Image{Segments: []Segment{{3, []byte{2}}, bad}}); err == nil || !bytes.Equal(flash, bytes.Repeat([]byte{0xff}, 16)) {
			t.Fatalf("installed invalid pack at %#x", bad.Address)
		}
	}
	if err := part.install(flash, main, Image{Segments: []Segment{{2, []byte{1}}, {12, []byte{2}}}}); err != nil || flash[2] != 1 || flash[12] != 2 || flash[3] != 0xff {
		t.Fatalf("sparse install: %v", err)
	}
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: bytes.NewReader([]byte("S")), Size: 1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{C155R0484ProfileID, C139E861001ProfileID} {
		if err = (BoardPacks{Language: set}).load(context.Background(), BuildProfile{ID: id}, main, flash); err == nil {
			t.Fatal("unmatched service S-record accepted")
		}
	}
	if c155Language.end != c155Flex.start {
		t.Fatal("service partitions no longer adjacent")
	}
}
