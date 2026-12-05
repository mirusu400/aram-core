package ktf

import "testing"

// A component nothing reaches any more gives up its toolkit state, while one
// reached only through its container keeps its own, its listener and
// whatever its state names (issue #661).
func TestKTFAbandonedLWCComponentsAreCollected(t *testing.T) {
	r := newTestRuntime(t)
	object := func() uint32 {
		instance, err := r.NewHostJavaObject("java/lang/Object")
		check(t, err)
		return instance
	}
	container, child, title, listener, data := object(), object(), object(), object(), object()
	r.lwcComponents[container] = &ktfLWCComponent{}
	r.lwcChildren[container] = []uint32{child}
	r.lwcComponents[child] = &ktfLWCComponent{Parent: container, title: title}
	r.listeners[child], r.lwcEventData[child], r.lwcMaxLengths[child] = listener, data, 12

	lost, lostChild, lostListener := object(), object(), object()
	r.lwcComponents[lost] = &ktfLWCComponent{}
	r.lwcChildren[lost] = []uint32{lostChild}
	r.lwcComponents[lostChild] = &ktfLWCComponent{Parent: lost}
	r.listeners[lostChild], r.lwcEventData[lostChild], r.lwcMaxLengths[lostChild] = lostListener, lostListener, 4

	r.AddGCRootWalker(func(mark func(uint32)) { mark(container) })
	r.collectJavaHeap()

	live := func(instance uint32) bool {
		return r.Heap.Root().Allocations[instance] != 0
	}
	for name, instance := range map[string]uint32{"container": container, "child": child, "title": title, "listener": listener, "event data": data} {
		if !live(instance) {
			t.Fatalf("the shown %s was collected", name)
		}
	}
	if r.lwcComponents[child] == nil || r.lwcComponents[child].title != title || len(r.lwcChildren[container]) != 1 ||
		r.listeners[child] != listener || r.lwcEventData[child] != data || r.lwcMaxLengths[child] != 12 {
		t.Fatal("a shown component lost toolkit state")
	}
	for _, instance := range []uint32{lost, lostChild} {
		if _, kept := r.lwcComponents[instance]; kept {
			t.Fatalf("abandoned component 0x%08x kept its state", instance)
		}
	}
	if len(r.lwcChildren) != 1 || len(r.listeners) != 1 || len(r.lwcEventData) != 1 || len(r.lwcMaxLengths) != 1 {
		t.Fatalf("abandoned entries remain: children %d, listeners %d, event data %d, lengths %d",
			len(r.lwcChildren), len(r.listeners), len(r.lwcEventData), len(r.lwcMaxLengths))
	}
	if live(lostListener) {
		t.Fatal("the abandoned component's listener was kept")
	}
}

// The annunciator is the handset's status bar. A title sets it shown or
// hidden through an object it need not keep, and the card's height follows
// that setting for the rest of the run.
func TestKTFAnnunciatorStateOutlivesTheObjectTheTitleDropped(t *testing.T) {
	r := newTestRuntime(t)
	annunciator, err := r.NewHostJavaObject("java/lang/Object")
	check(t, err)
	state := &ktfLWCComponent{shown: true}
	r.initializeLWCAnnunciator(state)
	r.lwcComponents[annunciator] = state
	before := r.DefaultCardHeight()

	r.collectJavaHeap()
	if r.lwcComponents[annunciator] != state {
		t.Fatal("the annunciator's state was collected with the object the title dropped")
	}
	if after := r.DefaultCardHeight(); after != before {
		t.Fatalf("card height changed from %d to %d across a collection", before, after)
	}
}
