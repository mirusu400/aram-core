package wipi

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// A transparency mask is cached by image handle. The state being restored may
// hold a different image at that handle, so the cache must not outlive a
// restore (issue #671).
func TestWIPIStateRestoreDropsCachedImageAlpha(t *testing.T) {
	runtime := newPublicRuntime(t)
	var buffer bytes.Buffer
	check(t, WriteState(runtime, runtime.CPU, guest.NewStateWriter(&buffer)))
	decoder := guest.StateDecoder{Reader: bytes.NewReader(buffer.Bytes())}
	saved, err := ParseState(runtime, &decoder)
	check(t, err)

	runtime.imageAlpha[0x1000] = &wipiImageAlpha{}
	check(t, runtime.RestoreState(saved))
	if len(runtime.imageAlpha) != 0 {
		t.Fatal("a restored state kept a transparency mask cached before it")
	}
}
