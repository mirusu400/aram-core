package skvm

import (
	"fmt"
	"strings"

	shared "github.com/mirusu400/aram-core/runtime"
)

const rmsMetadataPrefix = "\x00aram-rms."

func rmsVersionKey(name string) string  { return rmsMetadataPrefix + "version:" + name }
func rmsModifiedKey(name string) string { return rmsMetadataPrefix + "modified:" + name }

type RecordStoreMetadata struct {
	Name           string
	Version        int32
	ModifiedMillis int64
}

type PersistentStorage struct {
	Storage shared.StoragePersistenceState
	RMS     []RecordStoreMetadata
}

// ExportPersistence includes metadata from both open and closed Java stores.
func (vm *VM) ExportPersistence() PersistentStorage {
	save := PersistentStorage{Storage: vm.services.Storage.ExportPersistence()}
	open := make(map[string]*Object)
	for _, object := range vm.heap {
		if handle, ok := object.Native.(*recordStoreState); ok && handle.id != 0 {
			open[handle.name] = object
		}
	}
	for _, store := range save.Storage.RecordStores {
		if store.Owner != vm.serviceOwner {
			continue
		}
		version, ok := vm.hostStatic[rmsVersionKey(store.Name)]
		modified := vm.hostStatic[rmsModifiedKey(store.Name)]
		if object := open[store.Name]; object != nil {
			version, ok = object.Fields[rmsVersionField]
			modified = object.Fields[rmsModifiedField]
		}
		if ok {
			v, _ := version.Int()
			m, _ := modified.Long()
			save.RMS = append(save.RMS, RecordStoreMetadata{Name: store.Name, Version: v, ModifiedMillis: m})
		}
	}
	return save
}

// ImportPersistence replaces the title's storage, including metadata introduced
// after the original save-data format. Paused titles may still have Java handles.
func (vm *VM) ImportPersistence(save PersistentStorage) error {
	stores := make(map[string]RecordStoreMetadata, len(save.Storage.RecordStores))
	for _, store := range save.Storage.RecordStores {
		if store.Owner == vm.serviceOwner {
			stores[store.Name] = RecordStoreMetadata{ModifiedMillis: vm.services.Clock.WallMillis()}
		}
	}
	for i, meta := range save.RMS {
		if _, ok := stores[meta.Name]; !ok || (i > 0 && meta.Name <= save.RMS[i-1].Name) {
			return fmt.Errorf("invalid RMS metadata for store %q", meta.Name)
		}
		stores[meta.Name] = meta
	}
	if err := vm.services.Storage.ImportPersistence(save.Storage); err != nil {
		return err
	}
	for key := range vm.hostStatic {
		if strings.HasPrefix(key, rmsMetadataPrefix) {
			delete(vm.hostStatic, key)
		}
	}
	for name, meta := range stores {
		vm.hostStatic[rmsVersionKey(name)] = IntValue(meta.Version)
		vm.hostStatic[rmsModifiedKey(name)] = LongValue(meta.ModifiedMillis)
	}
	for _, object := range vm.heap {
		if object.Class == "javax/microedition/rms/RecordEnumeration" {
			// The backup may have different records with the same RMS version.
			delete(object.Fields, rmsEnumVersionField)
			continue
		}
		handle, ok := object.Native.(*recordStoreState)
		if !ok || handle.id == 0 {
			continue
		}
		meta, exists := stores[handle.name]
		if !exists {
			handle.id = 0
			delete(object.Fields, rmsExtraOpensField)
			delete(object.Fields, rmsListenersField)
			continue
		}
		// Import assigns new service IDs to the validated stores.
		handle.id, _ = vm.services.Storage.OpenRecordStore(vm.serviceOwner, handle.name)
		object.Fields[rmsVersionField] = IntValue(meta.Version)
		object.Fields[rmsModifiedField] = LongValue(meta.ModifiedMillis)
	}
	return nil
}
