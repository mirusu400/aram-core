package wipi

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// A clip created without a capacity takes data past the general 1 MiB field
// limit. Such a clip must still save and load (issue #671).
func TestWIPIStateSavesAClipLargerThanTheFieldLimit(t *testing.T) {
	runtime := newPublicRuntime(t)
	name, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(name, []byte("audio/midi\x00")))
	check(t, dispatchPublicAPIContext(t, t.Context(), runtime, "MC_mdaClipCreate", name, 0, 0))
	if len(runtime.MediaClips) != 1 {
		t.Fatalf("clip create left %d clips", len(runtime.MediaClips))
	}
	var clip *wipiMediaClip
	for _, clip = range runtime.MediaClips {
	}
	chunk := make([]byte, 512<<10)
	for len(clip.Data) < 2<<20 {
		if result, _, err := runtime.appendMediaData(clip, chunk); err != nil || result.Low != uint32(len(chunk)) {
			t.Fatalf("append at %d bytes: result=%#x err=%v", len(clip.Data), result.Low, err)
		}
	}

	var buffer bytes.Buffer
	if err := WriteState(runtime, runtime.CPU, guest.NewStateWriter(&buffer)); err != nil {
		t.Fatalf("saving a %d-byte clip: %v", len(clip.Data), err)
	}
	decoder := guest.StateDecoder{Reader: bytes.NewReader(buffer.Bytes())}
	saved, err := ParseState(runtime, &decoder)
	check(t, err)
	check(t, runtime.RestoreState(saved))
	for _, restored := range runtime.MediaClips {
		if len(restored.Data) != 2<<20 {
			t.Fatalf("restored clip holds %d bytes", len(restored.Data))
		}
	}
}
