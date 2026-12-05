package ktf

import (
	"context"
	"testing"
)

// A program may define any number of MCTimers: on the handset an unarmed
// timer is only the caller's struct. Defining more than the host's timer
// table holds ended the title with a host error (issue #670).
func TestKTFWIPICTimersAreNotLimitedByDefinitions(t *testing.T) {
	r := newTestRuntime(t)
	limit := int(r.Services.Config.Limits.MaxTimers)
	base, err := r.Heap.Allocate(uint32(limit+8)*4, true)
	check(t, err)
	define := func(index int) uint32 {
		t.Helper()
		address := base + uint32(index)*4
		setKTFWIPICCallArguments(t, r, []uint32{address, ImageBase | 1})
		if result, err := ktfKernelDefineTimer(context.Background(), r); err != nil || result != 0 {
			t.Fatalf("define timer %d = %d, %v", index, int32(result), err)
		}
		return address
	}
	set := func(address uint32) {
		t.Helper()
		setKTFWIPICCallArguments(t, r, []uint32{address, 500, 0, 7})
		if result, err := ktfKernelSetTimer(context.Background(), r); err != nil || result != 0 {
			t.Fatalf("set timer 0x%08x = %d, %v", address, int32(result), err)
		}
	}
	armed := define(0)
	set(armed)
	idle := define(1)
	for index := 2; index < limit+8; index++ {
		define(index)
	}
	// The armed timer kept its host timer through the reclaim, and a timer
	// that gave its own back is armed again like any other.
	if timer := r.wipicTimers[armed]; timer == nil || !timer.active || r.wipicTimerServices[armed] == 0 {
		t.Fatal("the armed timer lost its host timer")
	}
	if _, err := r.Services.Timers.Get(r.wipicTimerServices[armed], r.ServiceOwner); err != nil {
		t.Fatalf("the armed timer's host timer is gone: %v", err)
	}
	set(idle)
	if timer := r.wipicTimers[idle]; !timer.active || timer.callback != ImageBase|1 || timer.parameter != 7 {
		t.Fatalf("re-armed timer = %+v", *timer)
	}
}
