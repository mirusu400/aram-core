package system

import (
	"context"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
)

// With the processor clock gated and no budget, a stop request must end the
// run. Nothing executes to notice the backend's own stop flag, so the runner
// only returned at the next interrupt (issue #676).
func TestClockedRunnerHonoursStopWhileTheClockIsGated(t *testing.T) {
	backend := interpreter.New()
	check(t, backend.Map(0x1000, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
	writeClockedRunnerARM(t, backend, 0x1000, []uint32{
		0xe1a00000, // MOV r0, r0
		0xeafffffd, // B 0x1000
	})
	runner, err := NewClockedRunner(backend, backend, 64, &recordingClock{})
	check(t, err)
	halt := NewCPUHaltLine(backend, backend.Stop)
	runner.SetCPUHalt(halt)
	runner.halted = true

	done := make(chan cpu.Result, 1)
	go func() { done <- runner.Run(context.Background(), 0x1000, cpu.ModeARM, 0) }()
	time.Sleep(20 * time.Millisecond)
	runner.RequestStop()
	select {
	case result := <-done:
		if result.Reason != cpu.StopRequested {
			t.Fatalf("gated run ended with %+v", result)
		}
	case <-time.After(5 * time.Second):
		halt.lines.Store(1) // let the goroutine out before failing
		t.Fatal("a stop request was ignored while the clock was gated")
	}
}
