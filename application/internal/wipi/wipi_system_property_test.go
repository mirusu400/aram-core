package wipi

import "testing"

// LGT titles query ROAMING_AREA before they connect and refuse the network
// unless the value starts with '0'. 검은방2 showed "로밍지역 서비스 불가" for
// its ranking with an empty value.
func TestGetSystemPropertyReportsTheHomeArea(t *testing.T) {
	runtime := newPublicRuntime(t)
	key, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(key, []byte("ROAMING_AREA"), -1); err != nil {
		t.Fatal(err)
	}
	output, err := runtime.Heap.Allocate(8, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(output, []byte("xxxxxxxx")))
	if got := dispatchPublicAPI(t, runtime, "MC_knlGetSystemProperty", key, output, 8).Low; got != 1 {
		t.Fatalf("ROAMING_AREA length = %d, want 1", got)
	}
	if value, err := runtime.ReadCString(output); err != nil || string(value) != "0" {
		t.Fatalf("ROAMING_AREA = %q, %v; want home area 0", value, err)
	}
}
