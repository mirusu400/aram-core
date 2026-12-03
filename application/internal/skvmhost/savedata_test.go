package skvmhost

import (
	"bytes"
	"encoding/gob"
	"testing"

	machinecore "github.com/mirusu400/aram-core/core"
	shared "github.com/mirusu400/aram-core/runtime"
	skengine "github.com/mirusu400/aram-core/skvm"
)

func TestSKVMSaveDataRoundTripsRecordStoresAcrossOwners(t *testing.T) {
	source := newSKVMSaveDataTestMachine(t, false)
	store, err := source.services.Storage.CreateRecordStore(source.owner, "progress")
	if err != nil {
		t.Fatal(err)
	}
	recordID, err := source.services.Storage.AddRecord(
		source.owner,
		store,
		[]byte("stage=7"),
	)
	if err != nil {
		t.Fatal(err)
	}

	backup := source.vm.ExportPersistence()
	backup.RMS = []skengine.RecordStoreMetadata{{Name: "progress", Version: 4, ModifiedMillis: 12345}}
	if err := source.vm.ImportPersistence(backup); err != nil {
		t.Fatal(err)
	}

	data, err := source.ExportSaveData()
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("ExportSaveData returned no SKVM record-store data")
	}

	target := newSKVMSaveDataTestMachine(t, true)
	if source.owner == target.owner {
		t.Fatal("test setup did not create different runtime owners")
	}
	if err := target.ImportSaveData(data); err != nil {
		t.Fatal(err)
	}
	exported, err := target.ExportSaveData()
	if err != nil {
		t.Fatal(err)
	}
	var envelope skvmSaveDataEnvelope
	if err := gob.NewDecoder(bytes.NewReader(exported)).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.RMS) != 1 || envelope.RMS[0] != backup.RMS[0] {
		t.Fatalf("restored metadata = %+v, want %+v", envelope.RMS, backup.RMS)
	}
	restored, err := target.services.Storage.OpenRecordStore(target.owner, "progress")
	if err != nil {
		t.Fatal(err)
	}
	got, err := target.services.Storage.Record(target.owner, restored, recordID)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "stage=7" {
		t.Fatalf("restored record = %q, want %q", got, "stage=7")
	}
}

func TestSKVMLastStoreDeletionSurvivesRelaunch(t *testing.T) {
	source := newSKVMSaveDataTestMachine(t, false)
	if data, err := source.ExportSaveData(); err != nil || len(data) != 0 {
		t.Fatalf("first launch returned %d bytes, err %v", len(data), err)
	}
	if _, err := source.services.Storage.CreateRecordStore(source.owner, "progress"); err != nil {
		t.Fatal(err)
	}
	saved, err := source.ExportSaveData()
	if err != nil {
		t.Fatal(err)
	}
	target := newSKVMSaveDataTestMachine(t, true)
	if err := target.ImportSaveData(saved); err != nil {
		t.Fatal(err)
	}
	id, err := target.services.Storage.OpenRecordStore(target.owner, "progress")
	if err != nil {
		t.Fatal(err)
	}
	if err := target.services.Storage.DeleteRecordStore(target.owner, id); err != nil {
		t.Fatal(err)
	}
	cleared, err := target.ExportSaveData()
	if err != nil || len(cleared) == 0 {
		t.Fatalf("cleared storage returned %d bytes, err %v", len(cleared), err)
	}
	if err := source.ImportSaveData(cleared); err != nil {
		t.Fatal(err)
	}
	if _, err := source.services.Storage.OpenRecordStore(source.owner, "progress"); err == nil {
		t.Fatal("deleted store survived relaunch")
	}
}

func TestSKVMSaveDataRejectsRunningMachine(t *testing.T) {
	machine := newSKVMSaveDataTestMachine(t, false)
	machine.state = machinecore.StateRunning
	if _, err := machine.ExportSaveData(); err == nil {
		t.Fatal("ExportSaveData succeeded while running")
	}
	if err := machine.ImportSaveData([]byte("not a save")); err == nil {
		t.Fatal("ImportSaveData succeeded while running")
	}
}

func newSKVMSaveDataTestMachine(t *testing.T, reserveOwner bool) *Machine {
	t.Helper()
	services, err := shared.NewServices(shared.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if reserveOwner {
		if _, err := services.Coordinator.Register("reserved", 1_000_000); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := services.Coordinator.Register("skvm-save-test", 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	vm, err := skengine.NewWithServices(nil, services, owner)
	if err != nil {
		t.Fatal(err)
	}
	return &Machine{
		vm:       vm,
		state:    machinecore.StatePaused,
		services: services,
		owner:    owner,
	}
}
