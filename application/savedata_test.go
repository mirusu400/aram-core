package application

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/gob"
	"testing"

	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	machinecore "github.com/mirusu400/aram-core/core"
	shared "github.com/mirusu400/aram-core/runtime"
)

func newSyntheticKTFMachine(t *testing.T) *Machine {
	t.Helper()
	// Give this machine a runnable GameMain so both starting it and retrying
	// a canceled start exercise class loading, construction and startApp.
	client := append(syntheticKTFClient(), make([]byte, 0x100)...)
	const base = ktfrt.ImageBase
	word := func(offset int, value uint32) { binary.LittleEndian.PutUint32(client[offset:], value) }
	word(0x170, base+0x31)                              // GetClass
	copy(client[0x30:], []byte{0x00, 0x48, 0x70, 0x47}) // ldr r0,[pc]; bx lr
	word(0x34, base+0x200)
	word(0x208, base+0x220) // descriptor
	word(0x20c, base+0x250) // vtable
	word(0x220, base+0x2a0)
	word(0x22c, base+0x248)
	word(0x238, 2)
	word(0x248, base+0x260)
	word(0x24c, base+0x280)
	for i, offset := range []int{0x260, 0x280} {
		word(offset, base+0x21) // empty method
		word(offset+4, base+0x200)
		word(offset+12, base+0x2b0+uint32(i)*0x10)
	}
	copy(client[0x2a0:], "GameMain")
	copy(client[0x2b1:], "()V+<init>")
	copy(client[0x2c1:], "([Ljava/lang/String;)V+startApp")
	jar := testZIP(t, map[string][]byte{"client.bin4096": client})
	archive := testZIP(t, map[string][]byte{
		"01020304.jar": jar,
		"__adf__": []byte(
			"PID:PD000001\nAID:01020304\nMClass:GameMain\n",
		),
	})
	created, err := NewFactory().Create(
		context.Background(),
		machinecore.Source{
			Name: "savedata.zip", ReaderAt: bytes.NewReader(archive),
			Size: int64(len(archive)),
		},
	)
	check(t, err)
	machine := created.(*Machine)
	t.Cleanup(func() { _ = machine.Close() })
	return machine
}

// A KTF title that creates a record store on its first run must find that
// store through the Java DataBase adapter on the next launch. Restoring save
// data only into the storage service leaves the adapter believing the store is
// missing, so the title reopens it with create=true and the service rejects the
// name as already taken, faulting the machine.
func TestImportSaveDataRebindsKTFDatabases(t *testing.T) {
	source := newSyntheticKTFMachine(t)
	store := &ktfrt.Database{
		Name:       "dg100conf",
		RecordSize: 128,
		Records:    [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}},
	}
	serviceID, err := source.ktf.Services.Storage.CreateRecordStore(
		source.ktf.ServiceOwner,
		store.Name,
	)
	check(t, err)
	check(t, source.ktf.Services.Storage.ReplaceRecords(
		source.ktf.ServiceOwner,
		serviceID,
		2,
		map[uint32][]byte{0: {1, 2, 3, 4}, 1: {5, 6, 7, 8}},
	))
	source.ktf.DatabaseStores[store.Name] = store
	source.ktf.DatabaseServices[store.Name] = serviceID

	saved, err := source.ExportSaveData()
	check(t, err)
	if len(saved) == 0 {
		t.Fatal("exported KTF save data is empty")
	}

	restored := newSyntheticKTFMachine(t)
	check(t, restored.ImportSaveData(saved))
	adopted := restored.ktf.DatabaseStores[store.Name]
	if adopted == nil {
		t.Fatalf(
			"restored KTF databases = %v, want %q",
			restored.ktf.DatabaseStores,
			store.Name,
		)
	}
	if len(adopted.Records) != 2 ||
		!bytes.Equal(adopted.Records[0], []byte{1, 2, 3, 4}) ||
		!bytes.Equal(adopted.Records[1], []byte{5, 6, 7, 8}) {
		t.Fatalf("restored KTF records = %v", adopted.Records)
	}
	if adopted.RecordSize != 128 {
		t.Fatalf("restored KTF record size = %d, want 128", adopted.RecordSize)
	}
	adoptedService := restored.ktf.DatabaseServices[store.Name]
	if adoptedService == 0 {
		t.Fatal("restored KTF database has no storage service")
	}
	if _, err := restored.ktf.Services.Storage.RecordCount(
		restored.ktf.ServiceOwner,
		adoptedService,
	); err != nil {
		t.Fatalf("restored KTF database service is unusable: %v", err)
	}
}

// A KTF title that writes its own private file (through either the Java File
// class or the WIPI-C file natives) must find that file again on its next
// launch. FileData is populated once at boot from the package's shipped P/
// template and otherwise only self-heals when a path is individually reopened
// or rewritten, so restoring save data into storage without also rebuilding
// FileData leaves a title-created file - one that was never part of that boot
// template - with no mirror entry. ktfWIPICFileRemove and ktfWIPICFileRename
// (application/internal/ktf/ktf_wipic_fs.go) trust that mirror key, not
// shared.Storage, as their existence check, so a native remove or rename of a
// file the title only just saved reports "does not exist" on the title's very
// next launch - the same class of fault AdoptPersistedDatabases fixed for
// record stores in issue #61, now fixed for files by AdoptPersistedFiles.
func TestImportSaveDataRebindsKTFFiles(t *testing.T) {
	source := newSyntheticKTFMachine(t)
	const filename = "/save1.dat"
	content := []byte{1, 2, 3, 4, 5}
	check(t, source.ktf.Services.Storage.WriteFile(
		shared.NamespacePrivate,
		filename,
		content,
	))

	saved, err := source.ExportSaveData()
	check(t, err)
	if len(saved) == 0 {
		t.Fatal("exported KTF save data is empty")
	}

	restored := newSyntheticKTFMachine(t)
	check(t, restored.ImportSaveData(saved))
	if got, ok := restored.ktf.FileData[filename]; !ok {
		t.Fatalf(
			"restored KTF FileData = %v, want an entry for %q",
			restored.ktf.FileData,
			filename,
		)
	} else if !bytes.Equal(got, content) {
		t.Fatalf("restored KTF file %q = %v, want %v", filename, got, content)
	}
}

// The public WIPI adapter keys record stores by mode and name. A restored save
// must land back under the same key, otherwise MC_dbOpenDataBase silently fails
// to create the store and the title loses its save.
func TestImportSaveDataRebindsWIPIDatabases(t *testing.T) {
	source := newSyntheticMachine(t)
	const key = "0:scores"
	database := &wipirt.Database{
		Name:       "scores",
		RecordSize: 4,
		Mode:       0,
		NextRecord: 2,
		Records:    map[int32][]byte{0: {9, 9, 9, 9}, 1: {8, 8, 8, 8}},
	}
	serviceID, err := source.wipi.Services.Storage.CreateRecordStore(
		source.wipi.ServiceOwner,
		key,
	)
	check(t, err)
	check(t, source.wipi.Services.Storage.ReplaceRecords(
		source.wipi.ServiceOwner,
		serviceID,
		2,
		map[uint32][]byte{0: {9, 9, 9, 9}, 1: {8, 8, 8, 8}},
	))
	source.wipi.Databases[key] = database
	source.wipi.DatabaseServices[key] = serviceID

	saved, err := source.ExportSaveData()
	check(t, err)
	restored := newSyntheticMachine(t)
	check(t, restored.ImportSaveData(saved))
	adopted := restored.wipi.Databases[key]
	if adopted == nil {
		t.Fatalf(
			"restored WIPI databases = %v, want %q",
			restored.wipi.Databases,
			key,
		)
	}
	if adopted.Name != "scores" || adopted.Mode != 0 ||
		adopted.NextRecord != 2 || adopted.RecordSize != 4 {
		t.Fatalf("restored WIPI database = %+v", adopted)
	}
	if !bytes.Equal(adopted.Records[0], []byte{9, 9, 9, 9}) ||
		!bytes.Equal(adopted.Records[1], []byte{8, 8, 8, 8}) {
		t.Fatalf("restored WIPI records = %v", adopted.Records)
	}
	if restored.wipi.DatabaseServices[key] == 0 {
		t.Fatal("restored WIPI database has no storage service")
	}
}

func TestImportSaveDataRebuildsWIPIFilesystemMirror(t *testing.T) {
	source := newSyntheticMachine(t)
	check(t, source.wipi.Services.Storage.MakeDirectory(
		shared.NamespacePrivate,
		"/sdkfs",
	))
	check(t, source.wipi.Services.Storage.WriteFile(
		shared.NamespacePrivate,
		"/sdkfs/persist.bin",
		[]byte("LIBWIPI1"),
	))

	saved, err := source.ExportSaveData()
	check(t, err)
	restored := newSyntheticMachine(t)
	check(t, restored.ImportSaveData(saved))
	if !restored.wipi.Directories["/private/sdkfs"] {
		t.Fatalf("restored directories = %v", restored.wipi.Directories)
	}
	if got := restored.wipi.Files["/private/sdkfs/persist.bin"]; !bytes.Equal(got, []byte("LIBWIPI1")) {
		t.Fatalf("restored WIPI file mirror = %q", got)
	}
	if len(restored.wipi.FileTimes) != 2 {
		t.Fatalf("restored WIPI timestamps = %v", restored.wipi.FileTimes)
	}
}

// Save data that no longer carries a store the package shipped must also drop
// the adapter's stale service handle, so the next create call sees the same
// world the storage service does.
func TestImportSaveDataDropsUnsavedKTFDatabases(t *testing.T) {
	machine := newSyntheticKTFMachine(t)
	serviceID, err := machine.ktf.Services.Storage.CreateRecordStore(
		machine.ktf.ServiceOwner,
		"stale",
	)
	check(t, err)
	machine.ktf.DatabaseStores["stale"] = &ktfrt.Database{Name: "stale"}
	machine.ktf.DatabaseServices["stale"] = serviceID

	envelope := saveDataEnvelope{
		Magic: saveDataMagic,
		Storage: shared.StoragePersistenceState{
			Schema: shared.StoragePersistenceSchemaVersion,
		},
	}
	var buffer bytes.Buffer
	check(t, gob.NewEncoder(&buffer).Encode(envelope))
	check(t, machine.ImportSaveData(buffer.Bytes()))
	if len(machine.ktf.DatabaseStores) != 0 ||
		len(machine.ktf.DatabaseServices) != 0 {
		t.Fatalf(
			"KTF databases after import = %v / %v, want empty",
			machine.ktf.DatabaseStores,
			machine.ktf.DatabaseServices,
		)
	}
}

func TestWIPILastFileDeletionSurvivesRelaunch(t *testing.T) {
	m := newSyntheticMachine(t)
	saved, err := m.ExportSaveData()
	check(t, err)
	if len(saved) != 0 {
		t.Fatal("unused storage produced save data")
	}
	filename := wipiTestData(t, m, []byte("slot.dat\x00"))
	fd := dispatchPublicAPI(t, m.wipi, "MC_fsOpen", filename, 8, 0).Low
	if int32(fd) < 0 || dispatchPublicAPI(t, m.wipi, "MC_fsClose", fd).Low != 0 {
		t.Fatal("could not create slot")
	}
	saved, err = m.ExportSaveData()
	check(t, err)
	next := newSyntheticMachine(t)
	check(t, next.ImportSaveData(saved))
	filename = wipiTestData(t, next, []byte("slot.dat\x00"))
	if dispatchPublicAPI(t, next.wipi, "MC_fsRemove", filename, 0).Low != 0 {
		t.Fatal("could not delete slot")
	}
	cleared, err := next.ExportSaveData()
	check(t, err)
	if len(cleared) == 0 {
		t.Fatal("empty export would leave the previous slot on disk")
	}
	check(t, m.ImportSaveData(cleared))
	if dispatchPublicAPI(t, m.wipi, "MC_fsIsExist", wipiTestData(t, m, []byte("slot.dat\x00")), 0).Low != ^uint32(11) {
		t.Fatal("deleted slot restored")
	}
}

func TestKTFEmptyRecordRemainsLiveAcrossRelaunch(t *testing.T) {
	m := newSyntheticKTFMachine(t)
	store := &ktfrt.Database{Name: "scores", RecordSize: 8, Records: [][]byte{nil, {}, []byte("A")}}
	id, err := m.ktf.Services.Storage.CreateRecordStore(m.ktf.ServiceOwner, store.Name)
	check(t, err)
	check(t, m.ktf.Services.Storage.ReplaceRecords(m.ktf.ServiceOwner, id, 3, map[uint32][]byte{0: nil, 1: {}, 2: []byte("A")}))
	m.ktf.DatabaseStores[store.Name] = store
	m.ktf.DatabaseServices[store.Name] = id
	saved, err := m.ExportSaveData()
	check(t, err)
	next := newSyntheticKTFMachine(t)
	check(t, next.ImportSaveData(saved))
	check(t, next.Reset(context.Background()))
	var state bytes.Buffer
	check(t, next.SaveState(&state))
	check(t, next.LoadState(&state))
	records := next.ktf.DatabaseStores[store.Name].Records
	if len(records) != 3 || records[0] != nil || records[1] == nil || len(records[1]) != 0 || string(records[2]) != "A" {
		t.Fatalf("restored record slots = %#v", records)
	}
}
