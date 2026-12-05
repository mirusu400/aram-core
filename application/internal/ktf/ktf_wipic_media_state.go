package ktf

import (
	"fmt"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

// hasWIPICMediaState reports whether the native media tables hold anything a
// state has to carry. A runtime without any writes the previous schema, which
// older releases still read.
func (r *Runtime) hasWIPICMediaState() bool {
	return len(r.wipicMediaClips) != 0 || len(r.pendingMediaCallbacks) != 0 || r.terminationRequested
}

func (r *Runtime) writeWIPICMediaState(w *guest.StateWriter) {
	w.U32(uint32(len(r.wipicMediaClips)))
	for _, handle := range guest.SortedUint32Keys(r.wipicMediaClips) {
		clip := r.wipicMediaClips[handle]
		w.U32(handle)
		w.U64(uint64(r.wipicMediaServices[handle]))
		w.String16(clip.mediaType)
		w.U32(clip.capacity)
		w.U32(clip.callback)
		w.U32(uint32(clip.volume))
		w.U8(clip.state)
		var flags uint8
		if clip.repeat {
			flags |= 1
		}
		if clip.rewindPending {
			flags |= 2
		}
		if clip.endedUnstopped {
			flags |= 4
		}
		w.U8(flags)
		w.U32(uint32(len(clip.data)))
		w.Write(clip.data)
	}
	w.U32(uint32(len(r.pendingMediaCallbacks)))
	for _, pending := range r.pendingMediaCallbacks {
		w.U32(pending.handle)
		w.U32(uint32(pending.event))
	}
	if r.terminationRequested {
		w.U8(1)
	} else {
		w.U8(0)
	}
}

type ktfWIPICMediaState struct {
	clips       map[uint32]*ktfWIPICMediaClip
	services    map[uint32]shared.ServiceID
	callbacks   []ktfPendingMediaCallback
	terminating bool
}

func readWIPICMediaState(d *guest.StateDecoder, services *shared.Services, owner shared.OwnerID) (ktfWIPICMediaState, error) {
	state := ktfWIPICMediaState{
		clips:    make(map[uint32]*ktfWIPICMediaClip),
		services: make(map[uint32]shared.ServiceID),
	}
	limits := services.Config.Limits.Media
	count := d.U32()
	if count > maxKTFStateEntries || count > limits.MaxClips {
		return state, d.Fail("KTF native media clip quota")
	}
	var previous uint32
	var total uint64
	used := make(map[shared.ServiceID]bool, count)
	for range count {
		handle := d.U32()
		if handle <= previous {
			return state, d.Fail("noncanonical KTF native media clip handle")
		}
		previous = handle
		service := shared.ServiceID(d.U64())
		clip := &ktfWIPICMediaClip{
			mediaType: d.String16(),
			capacity:  d.U32(),
			callback:  d.U32(),
			volume:    int32(d.U32()),
			state:     d.U8(),
		}
		flags := d.U8()
		size := d.U32()
		if d.Err != nil {
			return state, d.Err
		}
		switch clip.mediaType {
		case "audio/x-smaf", "audio/midi", "audio/wav":
		default:
			return state, d.Fail(fmt.Sprintf("invalid KTF native media clip 0x%08x type", handle))
		}
		total += uint64(size)
		if clip.capacity == 0 || uint64(clip.capacity) > limits.MaxSourceBytes ||
			size > clip.capacity || total > uint64(maxKTFStateMetadata) ||
			clip.state > 2 || flags > 7 || used[service] ||
			services.Registry.Validate(service, owner, shared.KindClip) != nil {
			return state, d.Fail(fmt.Sprintf("invalid KTF native media clip 0x%08x", handle))
		}
		used[service] = true
		clip.repeat = flags&1 != 0
		clip.rewindPending = flags&2 != 0
		clip.endedUnstopped = flags&4 != 0
		if size != 0 {
			clip.data = d.Bytes(int(size))
		}
		state.clips[handle] = clip
		state.services[handle] = service
	}
	count = d.U32()
	if count > maxKTFStateEntries {
		return state, d.Fail("KTF media callback quota")
	}
	state.callbacks = make([]ktfPendingMediaCallback, count)
	for index := range state.callbacks {
		state.callbacks[index] = ktfPendingMediaCallback{handle: d.U32(), event: int32(d.U32())}
	}
	terminating := d.U8()
	if d.Err != nil {
		return state, d.Err
	}
	if terminating > 1 {
		return state, d.Fail("invalid KTF termination flag")
	}
	state.terminating = terminating == 1
	return state, nil
}

// restoreWIPICMediaState replaces the native media tables with a state's. A
// state from before they were saved has none: the tables are emptied rather
// than left holding the entries of the timeline being abandoned, whose
// service IDs the restored services no longer answer to.
func (r *Runtime) restoreWIPICMediaState(state ktfWIPICMediaState) {
	r.wipicMediaClips = make(map[uint32]*ktfWIPICMediaClip, len(state.clips))
	for handle, clip := range state.clips {
		restored := *clip
		restored.data = append([]byte(nil), clip.data...)
		r.wipicMediaClips[handle] = &restored
	}
	r.wipicMediaServices = make(map[uint32]shared.ServiceID, len(state.services))
	for handle, service := range state.services {
		r.wipicMediaServices[handle] = service
	}
	r.pendingMediaCallbacks = append([]ktfPendingMediaCallback(nil), state.callbacks...)
	r.terminationRequested = state.terminating
}
