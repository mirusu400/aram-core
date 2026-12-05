package ktf

import (
	"math"
	"sort"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// hasMNState reports whether this runtime drives a relocatable MN client.
// Only such a runtime writes the schema that carries the tables below.
func (r *Runtime) hasMNState() bool {
	return r.mnInterface != 0 || r.mnGOT != 0 || r.mnContext != 0 ||
		len(r.mnMembers) != 0 || len(r.mnLinkedLayouts) != 0 || len(r.mnCallParameterWords) != 0
}

// writeMNState saves what the MN glue has resolved so far. The guest image
// keeps the resolved entry points in its member cells, so a state loaded
// without the arity recorded beside them faulted on the next direct call.
// mnCallFrames is consumed within one helper call and is never live here.
func (r *Runtime) writeMNState(w *guest.StateWriter) {
	w.U32(r.mnInterface)
	w.U32(r.mnGOT)
	w.U32(r.mnContext)
	names := make([]string, 0, len(r.mnMembers))
	for name := range r.mnMembers {
		names = append(names, name)
	}
	sort.Strings(names)
	w.U32(uint32(len(names)))
	for _, name := range names {
		w.String16(name)
		w.U32(r.mnMembers[name])
	}
	w.U32(uint32(len(r.mnLinkedLayouts)))
	for _, object := range guest.SortedUint32Keys(r.mnLinkedLayouts) {
		w.U32(object)
	}
	w.U32(uint32(len(r.mnCallParameterWords)))
	for _, target := range guest.SortedUint32Keys(r.mnCallParameterWords) {
		w.U32(target)
		w.U32(uint32(int32(r.mnCallParameterWords[target])))
	}
}

type ktfMNState struct {
	present                   bool
	mnInterface, got, context uint32
	members                   map[string]uint32
	linked                    map[uint32]bool
	parameterWords            map[uint32]int
}

func readMNState(d *guest.StateDecoder) (ktfMNState, error) {
	state := ktfMNState{present: true, mnInterface: d.U32(), got: d.U32(), context: d.U32()}
	count := d.U32()
	if count > maxKTFStateEntries {
		return state, d.Fail("KTF MN member quota")
	}
	state.members = make(map[string]uint32, count)
	previousName := ""
	for index := range count {
		name, handle := d.String16(), d.U32()
		if d.Err != nil {
			return state, d.Err
		}
		if name == "" || handle == 0 || index != 0 && name <= previousName {
			return state, d.Fail("invalid KTF MN member")
		}
		state.members[name], previousName = handle, name
	}
	count = d.U32()
	if count > maxKTFStateEntries {
		return state, d.Fail("KTF MN layout quota")
	}
	state.linked = make(map[uint32]bool, count)
	var previous uint32
	for range count {
		object := d.U32()
		if d.Err != nil {
			return state, d.Err
		}
		if object <= previous {
			return state, d.Fail("noncanonical KTF MN linked class")
		}
		state.linked[object], previous = true, object
	}
	count = d.U32()
	if count > maxKTFStateEntries {
		return state, d.Fail("KTF MN call target quota")
	}
	state.parameterWords = make(map[uint32]int, count)
	previous = 0
	for range count {
		target, words := d.U32(), int32(d.U32())
		if d.Err != nil {
			return state, d.Err
		}
		if target <= previous || words < -1 || words > math.MaxUint8 {
			return state, d.Fail("invalid KTF MN call target")
		}
		state.parameterWords[target], previous = int(words), target
	}
	return state, d.Err
}

// restoreMNState replaces the MN tables with a state's. A state from before
// they were saved leaves this runtime's own in place, as it always has: for a
// state of the same title they are the best record there is.
func (r *Runtime) restoreMNState(state ktfMNState) {
	r.mnCallFrames = nil
	if !state.present {
		return
	}
	r.mnInterface, r.mnGOT, r.mnContext = state.mnInterface, state.got, state.context
	r.mnMembers = guest.CloneMap(state.members)
	r.mnLinkedLayouts = guest.CloneMap(state.linked)
	r.mnCallParameterWords = guest.CloneMap(state.parameterWords)
}
