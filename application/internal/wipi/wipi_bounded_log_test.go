package wipi

import "testing"

func TestAppendBoundedKeepsNewestEntries(t *testing.T) {
	var logs []int
	for value := 0; value < MaxSavedLogs*3+7; value++ {
		logs = appendBounded(logs, value, MaxSavedLogs)
		if len(logs) > MaxSavedLogs {
			t.Fatalf("log holds %d entries after %d appends, limit %d", len(logs), value+1, MaxSavedLogs)
		}
	}
	last := MaxSavedLogs*3 + 6
	for index, value := range logs {
		if want := last - (len(logs) - 1 - index); value != want {
			t.Fatalf("entry %d = %d, want %d", index, value, want)
		}
	}
	if len(logs) != MaxSavedLogs {
		t.Fatalf("log holds %d entries, want %d", len(logs), MaxSavedLogs)
	}
}
