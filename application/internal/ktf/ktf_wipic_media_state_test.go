package ktf

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

func saveKTFTestState(t *testing.T, r *Runtime) ([]byte, uint32) {
	t.Helper()
	var buffer bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&buffer)))
	header := guest.StateDecoder{Reader: bytes.NewReader(buffer.Bytes())}
	header.U8()
	header.Reserved(3)
	schema := header.U32()
	check(t, header.Err)
	return buffer.Bytes(), schema
}

func restoreKTFTestState(t *testing.T, r *Runtime, state []byte) {
	t.Helper()
	decoder := guest.StateDecoder{Reader: bytes.NewReader(state)}
	saved, err := ParseState(r, &decoder)
	check(t, err)
	started := false
	check(t, RestoreState(r, r.CPU, saved, &started))
}

// A native media clip the title holds a handle to is still a clip after a
// state is loaded. The tables were not saved, so every MC_mda* call on a
// restored handle answered invalid and the title stayed silent (issue #667).
func TestKTFWIPICMediaClipsSurviveSaveRestore(t *testing.T) {
	r := newTestRuntime(t)
	handle := newKTFTestMediaClip(t, r, 4096)
	clip := r.wipicMediaClips[handle]
	clip.callback, clip.volume, clip.state = 0x1234, 37, 2
	clip.repeat, clip.endedUnstopped = true, true
	clip.data = []byte{1, 2, 3, 4, 5}
	service := r.wipicMediaServices[handle]
	r.pendingMediaCallbacks = []ktfPendingMediaCallback{{handle: handle, event: -3}}
	r.terminationRequested = true

	state, schema := saveKTFTestState(t, r)
	if schema != ktfStateSchemaV23 {
		t.Fatalf("a state with a native clip was written as schema %d", schema)
	}

	// The timeline being abandoned: the clip is gone and another one exists.
	delete(r.wipicMediaClips, handle)
	delete(r.wipicMediaServices, handle)
	r.wipicMediaClips[0x7777] = &ktfWIPICMediaClip{}
	r.wipicMediaServices[0x7777] = 99
	r.pendingMediaCallbacks, r.terminationRequested = nil, false

	restoreKTFTestState(t, r, state)
	got := r.wipicMediaClips[handle]
	if len(r.wipicMediaClips) != 1 || len(r.wipicMediaServices) != 1 || got == nil {
		t.Fatalf("restored %d clips and %d services", len(r.wipicMediaClips), len(r.wipicMediaServices))
	}
	if got.mediaType != clip.mediaType || got.capacity != 4096 || got.callback != 0x1234 ||
		got.volume != 37 || got.state != 2 || !got.repeat || got.rewindPending ||
		!got.endedUnstopped || !bytes.Equal(got.data, []byte{1, 2, 3, 4, 5}) {
		t.Fatalf("restored clip = %+v", *got)
	}
	if r.wipicMediaServices[handle] != service ||
		r.Services.Registry.Validate(service, r.ServiceOwner, shared.KindClip) != nil {
		t.Fatalf("restored clip service %d is not the saved clip %d", r.wipicMediaServices[handle], service)
	}
	if len(r.pendingMediaCallbacks) != 1 || r.pendingMediaCallbacks[0].handle != handle ||
		r.pendingMediaCallbacks[0].event != -3 || !r.terminationRequested {
		t.Fatalf("restored callbacks = %+v, terminating = %t", r.pendingMediaCallbacks, r.terminationRequested)
	}
}

// A runtime with no native clip writes the schema older releases read, and a
// state of that schema loads: it empties the tables instead of leaving the
// abandoned timeline's entries behind.
func TestKTFStateWithoutMediaClipsStaysOnTheOlderSchema(t *testing.T) {
	r := newTestRuntime(t)
	state, schema := saveKTFTestState(t, r)
	if schema >= ktfStateSchemaV23 {
		t.Fatalf("a state without native clips was written as schema %d", schema)
	}

	r.wipicMediaClips[0x7777] = &ktfWIPICMediaClip{}
	r.wipicMediaServices[0x7777] = 99
	r.pendingMediaCallbacks = []ktfPendingMediaCallback{{handle: 0x7777, event: 1}}
	r.terminationRequested = true

	restoreKTFTestState(t, r, state)
	if len(r.wipicMediaClips) != 0 || len(r.wipicMediaServices) != 0 ||
		len(r.pendingMediaCallbacks) != 0 || r.terminationRequested {
		t.Fatalf("an older state left %d clips, %d services, %d callbacks, terminating = %t",
			len(r.wipicMediaClips), len(r.wipicMediaServices), len(r.pendingMediaCallbacks), r.terminationRequested)
	}
}

// A saved clip whose service is not a clip of this owner is refused.
func TestKTFMediaStateRejectsAClipWithoutItsService(t *testing.T) {
	r := newTestRuntime(t)
	handle := newKTFTestMediaClip(t, r, 4096)
	r.wipicMediaServices[handle] = 0x7fff_0000_0001
	state, _ := saveKTFTestState(t, r)
	decoder := guest.StateDecoder{Reader: bytes.NewReader(state)}
	if _, err := ParseState(r, &decoder); err == nil {
		t.Fatal("a clip mapped to a service that is not a clip was accepted")
	}
}
