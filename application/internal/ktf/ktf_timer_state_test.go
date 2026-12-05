package ktf

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

func TestKTFTimerWorkerSurvivesSaveRestore(t *testing.T) {
	r := newTestRuntime(t)
	first, err := r.NewTask(ImageBase|1, nil, 0)
	check(t, err)
	next, err := r.NewTask(ImageBase|1, nil, 1)
	check(t, err)
	r.Tasks = []*Task{first, next}
	r.TickMS = 100
	check(t, r.Services.Clock.Advance(100*time.Millisecond))
	first.timerTask, first.timerOwner, first.timerDeadlineMS = 11, 1, 80
	first.timerStarted, first.WakeAtMS = true, 150
	next.timerTask, next.timerOwner, next.timerDeadlineMS = 12, 1, 100
	next.timerPeriodMS, next.timerFixedRate = 50, true
	r.javaTimerTasks = map[uint32]*Task{11: first, 12: next}
	r.javaTimerTaskStates = map[uint32]uint8{11: ktfJavaTimerScheduled, 12: ktfJavaTimerScheduled, 13: ktfJavaTimerCancelled}
	var output bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&output)))
	decoder := guest.StateDecoder{Reader: bytes.NewReader(output.Bytes())}
	saved, err := ParseState(r, &decoder)
	check(t, err)
	started := false
	check(t, RestoreState(r, r.CPU, saved, &started))
	if r.HasRunnableTask() {
		t.Fatal("restore started another callback on the sleeping Timer's worker")
	}
	if r.javaTimerTasks[11] != r.Tasks[0] || r.javaTimerTasks[12] != r.Tasks[1] || r.javaTimerTaskStates[13] != ktfJavaTimerCancelled {
		t.Fatal("restore lost TimerTask identity or cancellation state")
	}
	if task := r.Tasks[1]; task.timerPeriodMS != 50 || !task.timerFixedRate || task.timerDeadlineMS != 100 {
		t.Fatal("restore lost the periodic callback's schedule")
	}
	r.TickMS = 150
	if r.nextRunnableTask() != r.Tasks[0] {
		t.Fatal("restore did not resume the existing callback first")
	}
	r.Tasks[0].Done = true
	if r.nextRunnableTask() != r.Tasks[1] {
		t.Fatal("restore did not release the next callback")
	}

	// Version 15 ends before the timer extension and must still be readable.
	var extension bytes.Buffer
	// Use the original bytes' snapshot, before mutating task completion.
	r.Tasks[0].Done = false
	check(t, r.writeJavaTimerState(guest.NewStateWriter(&extension)))
	// Version 17's serial-order section follows it, one word per task.
	legacy := bytes.Clone(output.Bytes()[:output.Len()-extension.Len()-4*len(r.Tasks)])
	binary.LittleEndian.PutUint32(legacy[4:8], ktfStateSchemaV15)
	decoder = guest.StateDecoder{Reader: bytes.NewReader(legacy)}
	_, err = ParseState(r, &decoder)
	check(t, err)
}

func TestKTFTimerStateRejectsInvalidOwnership(t *testing.T) {
	for _, state := range []ktfJavaTimersSnapshot{
		{Tasks: []ktfJavaTimerTaskSnapshot{{Owner: 1}}},
		{Tasks: []ktfJavaTimerTaskSnapshot{{Instance: 11}}, States: map[uint32]uint8{11: ktfJavaTimerScheduled}},
		// A live task whose TimerTask has no status at all.
		{Tasks: []ktfJavaTimerTaskSnapshot{{Instance: 11, Owner: 1}}, States: map[uint32]uint8{12: ktfJavaTimerCancelled}},
		{Tasks: []ktfJavaTimerTaskSnapshot{{}}, States: map[uint32]uint8{11: 4}},
	} {
		encoded, err := shared.MarshalStateComponent(state)
		check(t, err)
		var output bytes.Buffer
		writer := guest.NewStateWriter(&output)
		writer.U32(uint32(len(encoded)))
		writer.Write(encoded)
		decoder := guest.StateDecoder{Reader: bytes.NewReader(output.Bytes())}
		if _, err := readJavaTimerState(&decoder, make([]ktfTaskSnapshot, 1)); err == nil {
			t.Fatalf("accepted invalid timer state %+v", state)
		}
	}
}

func TestKTFTimerStatusDoesNotRetainFinishedCallbacks(t *testing.T) {
	r := newTestRuntime(t)
	// The runtime's heap base is itself a conservative root.
	_, err := r.AllocateWords(2)
	check(t, err)
	expired, err := r.AllocateWords(2)
	check(t, err)
	live, err := r.AllocateWords(2)
	check(t, err)
	r.javaTimerTaskStates[expired] = ktfJavaTimerExecuted
	r.javaTimerTaskStates[live] = ktfJavaTimerScheduled
	r.Tasks = []*Task{{timerTask: live, timerOwner: 1}}
	r.collectJavaHeap()
	if _, retained := r.javaTimerTaskStates[expired]; retained {
		t.Fatal("completed timer status kept an unreachable callback alive")
	}
	if r.javaTimerTaskStates[live] != ktfJavaTimerScheduled {
		t.Fatal("collection lost the running callback's timer status")
	}
}

// A state saved while a TimerTask is inside run() loads again. A one-shot is
// marked executed as it starts and a task that cancels itself finishes its
// run, so both are live without being scheduled; the loader used to refuse
// them, and with them the whole state (issue #670).
func TestKTFTimerStateKeepsATaskThatIsStillRunning(t *testing.T) {
	r := newTestRuntime(t)
	oneShot, err := r.NewTask(ImageBase|1, nil, 0)
	check(t, err)
	selfCancelled, err := r.NewTask(ImageBase|1, nil, 1)
	check(t, err)
	scheduled, err := r.NewTask(ImageBase|1, nil, 2)
	check(t, err)
	r.Tasks = []*Task{oneShot, selfCancelled, scheduled}
	oneShot.timerTask, oneShot.timerOwner, oneShot.timerStarted = 11, 1, true
	selfCancelled.timerTask, selfCancelled.timerOwner, selfCancelled.timerStarted = 12, 1, true
	selfCancelled.timerPeriodMS = 50
	scheduled.timerTask, scheduled.timerOwner = 13, 1
	r.javaTimerTasks = map[uint32]*Task{11: oneShot, 13: scheduled}
	r.javaTimerTaskStates = map[uint32]uint8{
		11: ktfJavaTimerScheduled,
		12: ktfJavaTimerCancelled,
		13: ktfJavaTimerScheduled,
	}
	r.beginJavaTimerTask(oneShot)
	if r.javaTimerTaskStates[11] != ktfJavaTimerExecuted || r.javaTimerTasks[11] != nil {
		t.Fatal("the one-shot was not marked executed as it started")
	}

	var output bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&output)))
	decoder := guest.StateDecoder{Reader: bytes.NewReader(output.Bytes())}
	saved, err := ParseState(r, &decoder)
	if err != nil {
		t.Fatalf("a state saved during run() was refused: %v", err)
	}
	started := false
	check(t, RestoreState(r, r.CPU, saved, &started))
	if len(r.javaTimerTasks) != 1 || r.javaTimerTasks[13] != r.Tasks[2] {
		t.Fatalf("restore put a running task back in the schedule: %d entries", len(r.javaTimerTasks))
	}
	if r.Tasks[0].Done || r.Tasks[1].Done || r.Tasks[0].timerTask != 11 || r.Tasks[1].timerTask != 12 {
		t.Fatal("restore lost the running tasks")
	}
	// The run in progress still completes without being scheduled again.
	check(t, r.completeJavaTimerTask(r.Tasks[1]))
	if r.javaTimerTaskStates[12] != ktfJavaTimerCancelled || r.javaTimerTasks[12] != nil {
		t.Fatal("the self-cancelled task was scheduled again after the load")
	}
}
