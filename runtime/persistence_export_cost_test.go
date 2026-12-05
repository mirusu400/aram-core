package runtime

import (
	goruntime "runtime"
	"testing"
)

// Exporting save data copies the save, not the read-only package it sits
// beside (issue #673).
func TestExportPersistenceDoesNotCopyThePackage(t *testing.T) {
	_, _, storage := newTestStorage(t)
	check(t, storage.MountPackage(map[string][]byte{"big.bin": make([]byte, 8<<20)}))
	check(t, storage.WriteFile(NamespacePrivate, "save.dat", []byte("save")))

	var before, after goruntime.MemStats
	goruntime.ReadMemStats(&before)
	var exported StoragePersistenceState
	for round := 0; round < 8; round++ {
		exported = storage.ExportPersistence()
	}
	goruntime.ReadMemStats(&after)
	if len(exported.Files) != 1 || string(exported.Files[0].Data) != "save" {
		t.Fatalf("exported files = %+v", exported.Files)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		t.Fatalf("eight exports beside an 8 MiB package allocated %d bytes", allocated)
	}
}
