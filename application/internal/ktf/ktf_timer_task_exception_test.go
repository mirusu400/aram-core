package ktf

import (
	"context"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// A TimerTask ended by an uncaught exception must leave the timer table. The
// entry otherwise names a finished task whose slot is handed to another
// (issue #670).
func TestKTFTimerTaskEndedByExceptionLeavesTheTimerTable(t *testing.T) {
	for _, periodMS := range []uint64{0, 100} {
		runtime := newTestRuntime(t)
		procedure := runtime.RegisterHostCall(
			"synthetic.timer.throw",
			func(context.Context, *Runtime) (uint32, error) {
				return 0, &ktfUnhandledJavaException{
					name:    "java/lang/NullPointerException",
					detail:  0x10001000,
					Context: "synthetic timer throw",
				}
			},
		)
		const instance = uint32(0x10002000)
		failing, err := runtime.NewTask(procedure|1, nil, 0)
		check(t, err)
		failing.timerTask, failing.timerOwner, failing.timerPeriodMS = instance, 0x10003000, periodMS
		other, err := runtime.NewTask(procedure|1, nil, 0)
		check(t, err)
		runtime.Tasks = append(runtime.Tasks, failing, other)
		runtime.javaTimerTasks[instance] = failing
		runtime.javaTimerTaskStates[instance] = ktfJavaTimerScheduled

		result := runtime.RunTaskSlice(context.Background(), 16)
		if result.Err != nil || result.Reason != cpu.StopBudget {
			t.Fatalf("period %d: result = %+v", periodMS, result)
		}
		if _, listed := runtime.javaTimerTasks[instance]; listed {
			t.Fatalf("period %d: the finished task is still in the timer table", periodMS)
		}
		want := ktfJavaTimerExecuted
		if periodMS != 0 {
			want = ktfJavaTimerCancelled
		}
		if got := runtime.javaTimerTaskStates[instance]; got != want {
			t.Fatalf("period %d: timer state = %d, want %d", periodMS, got, want)
		}
	}
}
