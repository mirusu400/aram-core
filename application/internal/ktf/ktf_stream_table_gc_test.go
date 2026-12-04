package ktf

import "testing"

// Stream bookkeeping and the painted-card record describe guest objects; they
// must not keep those objects, or what they reach, alive (issue #661).
func TestKTFStreamAndCardTablesFollowTheirObjects(t *testing.T) {
	r := newTestRuntime(t)
	wrapper, err := r.NewHostJavaObject("java/io/DataOutputStream")
	check(t, err)
	target, err := r.NewHostJavaObject("java/io/ByteArrayOutputStream")
	check(t, err)
	input, err := r.NewHostJavaObject("java/io/ByteArrayInputStream")
	check(t, err)
	card, err := r.NewHostJavaObject("org/kwis/msp/lcdui/Card")
	check(t, err)
	r.outputTargets[wrapper] = target
	r.outputStreams[target] = []byte("pending")
	r.inputStreams[input] = &ktfInputStream{data: []byte("unread")}
	r.paintInitializedCards[card] = true

	held := true
	r.AddGCRootWalker(func(mark func(uint32)) {
		if held {
			mark(wrapper)
		}
	})
	r.collectJavaHeap()
	// A live wrapper keeps the stream it writes to, and that stream's bytes.
	if string(r.outputStreams[target]) != "pending" || r.outputTargets[wrapper] != target {
		t.Fatal("collection dropped a stream a live wrapper still writes to")
	}
	if r.inputStreams[input] != nil || r.paintInitializedCards[card] {
		t.Fatal("unreachable stream or card kept its host entry")
	}
	if _, live := r.Heap.Root().Allocations[card]; live {
		t.Fatal("a card nothing references survived because it had been painted")
	}

	held = false
	r.collectJavaHeap()
	if len(r.outputTargets) != 0 || len(r.outputStreams) != 0 {
		t.Fatalf("dead streams left %d targets and %d buffers", len(r.outputTargets), len(r.outputStreams))
	}
}

// Nothing reads System.out back, so what a title prints must not accumulate.
func TestKTFSystemOutIsNotRetained(t *testing.T) {
	r := newTestRuntime(t)
	stream, err := r.NewHostJavaObject("java/io/PrintStream")
	check(t, err)
	r.systemPrintStream = stream
	for index := 0; index < 1000; index++ {
		check(t, r.appendOutputBytes(stream, []byte("frame log line\n")))
	}
	if retained := len(r.outputStreams[stream]); retained != 0 {
		t.Fatalf("System.out retained %d bytes", retained)
	}
}
