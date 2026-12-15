package interpreter

import (
	"encoding/binary"

	"github.com/mirusu400/aram-core/cpu"
)

// accessAttribution names the instruction responsible for a physical access.
// It is built here rather than in the run loops because a guest retires far
// more instructions than it makes bus accesses: filling the whole struct per
// instruction cost more than the accesses it described.
func (b *Backend) accessAttribution() cpu.MemoryAccessContext {
	return cpu.MemoryAccessContext{
		InstructionAddress: b.instructionAddress,
		Instruction:        b.instructionRaw,
		LinkAddress:        b.regs[cpu.RegisterLR],
		StackAddress:       b.regs[cpu.RegisterSP],
		Mode:               b.mode,
		Attributed:         true,
	}
}

// invalidateDirectMemory is registered with a DirectMemoryBus. Returned RAM
// slices are only safe while the bus topology and observer configuration stay
// unchanged, so both the Go-side region windows and native host pointers leave
// together.
func (b *Backend) invalidateDirectMemory() {
	b.clearDataCaches()
	b.virtualData = nil
	b.tlbClear()
}

func (b *Backend) clearDataCaches() {
	clear(b.dataCache[:])
	clear(b.privateDataCache[:])
	clear(b.directDataCacheAlt[:])
	clear(b.directDataMissCache[:])
}

// virtualDataReadHit and virtualDataWriteHit are deliberately separate. Their
// callers already know the access direction and have verified that the MMU is
// enabled, so keeping the hot lookup small lets the Go compiler inline it into
// each scalar load/store instead of paying another function call per access.
func (b *Backend) virtualDataReadHit(address uint32, size int) ([]byte, int, bool) {
	cache := b.virtualData
	if cache == nil {
		return nil, 0, false
	}
	page := address >> 10
	entry := &cache.read[page&(virtualDataCacheEntries-1)]
	if entry.virtualPage != page|virtualDataValid || entry.gen != b.mappingGen ||
		entry.privileged != (b.regs[cpu.RegisterCPSR]&processorModeMask != uint32(processorModeUser)) {
		return nil, 0, false
	}
	pageOffset := int(address & 0x3ff)
	return entry.data, pageOffset, pageOffset+size <= 0x400
}

func (b *Backend) virtualDataWriteHit(address uint32, size int) ([]byte, int, bool) {
	cache := b.virtualData
	if cache == nil {
		return nil, 0, false
	}
	page := address >> 10
	entry := &cache.write[page&(virtualDataCacheEntries-1)]
	if entry.virtualPage != page|virtualDataValid || entry.gen != b.mappingGen ||
		entry.privileged != (b.regs[cpu.RegisterCPSR]&processorModeMask != uint32(processorModeUser)) {
		return nil, 0, false
	}
	pageOffset := int(address & 0x3ff)
	return entry.data, pageOffset, pageOffset+size <= 0x400
}

// invalidateVirtualDataAt forces the precise recovery access after a native
// TLB miss through readVirtual/writeVirtual. A warm 1 KiB Go-side window would
// otherwise service that recovery without calling noteVirtualTLB, so the same
// native instruction would miss forever despite observer-free RAM underneath.
func (b *Backend) invalidateVirtualDataAt(address uint32) {
	cache := b.virtualData
	if cache == nil {
		return
	}
	page := address >> 10
	index := page & (virtualDataCacheEntries - 1)
	if cache.read[index].virtualPage == page|virtualDataValid {
		cache.read[index] = virtualDataCacheEntry{}
	}
	if cache.write[index].virtualPage == page|virtualDataValid {
		cache.write[index] = virtualDataCacheEntry{}
	}
}

func (b *Backend) noteVirtualData(
	address, physical uint32,
	permission cpu.Permissions,
) {
	if b.directBus == nil || permission&cpu.PermissionExecute != 0 {
		return
	}
	physicalPage := physical &^ uint32(0x3ff)
	data, offset, _, ok := b.directData(physicalPage, 0x400, permission)
	if !ok {
		return
	}
	if b.virtualData == nil {
		b.virtualData = new(virtualDataCache)
	}
	data = data[offset : offset+0x400]
	page := address >> 10
	entry := &b.virtualData.read[page&(virtualDataCacheEntries-1)]
	if permission&cpu.PermissionWrite != 0 {
		entry = &b.virtualData.write[page&(virtualDataCacheEntries-1)]
	}
	*entry = virtualDataCacheEntry{
		data:        data,
		virtualPage: page | virtualDataValid,
		gen:         b.mappingGen,
		privileged:  b.currentlyPrivileged(),
	}
}

// directData returns a cached or freshly resolved plain-RAM span. Execute
// accesses deliberately stay on the instruction-fetch path; this window exists
// only to remove the bus mutex from ordinary guest loads and stores.
func (b *Backend) directData(
	address uint32,
	size int,
	permission cpu.Permissions,
) ([]byte, int, cpu.Permissions, bool) {
	if b.directBus == nil || permission&cpu.PermissionExecute != 0 {
		return nil, 0, 0, false
	}
	if data, offset, perms, ok := b.dataHit(address, size, permission); ok {
		return data, offset, perms, true
	}
	if data, offset, perms, ok := b.directDataAltHit(address, size, permission); ok {
		return data, offset, perms, true
	}
	var missSlot *uint32
	var missTag uint32
	if size > 0 && uint64(address&0x3ff)+uint64(size) <= 0x400 {
		page := address >> 10
		missTag = directDataMissValid | page | uint32(permission)<<22
		missIndex := (page ^ uint32(permission)*0x9e3779b9) & (directDataMissCacheEntries - 1)
		missSlot = &b.directDataMissCache[missIndex]
		if *missSlot == missTag {
			return nil, 0, 0, false
		}
	}
	mapped, ok := b.directBus.DirectMemoryRegion(address, size, permission)
	if !ok {
		if missSlot != nil {
			*missSlot = missTag
		}
		return nil, 0, 0, false
	}
	slot := int(permission)
	if slot >= len(b.dataCache) {
		return nil, 0, 0, false
	}
	b.directDataCacheAlt[slot] = b.dataCache[slot]
	b.dataCache[slot] = dataRegionCache{
		address: mapped.Address,
		perms:   mapped.Permissions,
		data:    mapped.Data,
	}
	return b.dataHit(address, size, permission)
}

func (b *Backend) directDataAltHit(
	address uint32,
	size int,
	permission cpu.Permissions,
) ([]byte, int, cpu.Permissions, bool) {
	slot := int(permission)
	if slot >= len(b.directDataCacheAlt) {
		return nil, 0, 0, false
	}
	entry := &b.directDataCacheAlt[slot]
	if entry.data == nil || entry.perms&permission != permission || address < entry.address {
		return nil, 0, 0, false
	}
	offset := uint64(address - entry.address)
	if offset+uint64(size) > uint64(len(entry.data)) {
		return nil, 0, 0, false
	}
	return entry.data, int(offset), entry.perms, true
}

func (b *Backend) readSystemBus(address uint32, destination []byte, permission cpu.Permissions) error {
	if data, offset, perms, ok := b.directData(address, len(destination), permission); ok {
		copy(destination, data[offset:offset+len(destination)])
		if b.tlb != nil && !b.mmuEnabled() {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return nil
	}
	var err error
	if b.contextBus != nil {
		err = b.contextBus.ReadContext(b.accessAttribution(), address, destination, permission)
	} else {
		err = b.systemBus.Read(address, destination, permission)
	}
	// Block translation can fetch instructions ahead of the PC. Only an
	// actual data access can stall the CPU at this instruction boundary.
	if permission&cpu.PermissionExecute == 0 {
		b.stopAfterAccess = b.stopped.Load()
	}
	return err
}

func (b *Backend) writeSystemBus(address uint32, source []byte, permission cpu.Permissions) error {
	if data, offset, perms, ok := b.directData(address, len(source), permission); ok {
		copy(data[offset:offset+len(source)], source)
		if !b.instructionCacheEnabled() {
			b.smcInvalidate(address, uint32(len(source)), cpu.PermissionExecute)
		}
		if b.tlb != nil && !b.mmuEnabled() {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return nil
	}
	var err error
	if b.contextBus != nil {
		err = b.contextBus.WriteContext(b.accessAttribution(), address, source, permission)
	} else {
		err = b.systemBus.Write(address, source, permission)
	}
	b.stopAfterAccess = b.stopped.Load()
	// Sparse RAM and observed writes bypass directData. With translation
	// enabled, writeVirtual invalidates the corresponding virtual range.
	if err == nil && !b.mmuEnabled() && !b.instructionCacheEnabled() {
		b.smcInvalidate(address, uint32(len(source)), cpu.PermissionExecute)
	}
	return err
}

// dataHit returns the cached data-region slice and the offset of a size-byte
// access within it when the cache fully covers the access with the required
// permission. It lets repeated data reads/writes with locality skip the sorted
// findRegion lookup, mirroring the executeData fetch cache.
func (b *Backend) dataHit(address uint32, size int, permission cpu.Permissions) ([]byte, int, cpu.Permissions, bool) {
	slot := int(permission)
	if slot >= len(b.dataCache) {
		return nil, 0, 0, false
	}
	entry := &b.dataCache[slot]
	if entry.data == nil ||
		entry.perms&permission != permission ||
		address < entry.address {
		return nil, 0, 0, false
	}
	offset := uint64(address - entry.address)
	if offset+uint64(size) > uint64(len(entry.data)) {
		return nil, 0, 0, false
	}
	return entry.data, int(offset), entry.perms, true
}

func privateDataCacheIndex(address uint32, permission cpu.Permissions) uint32 {
	return (address>>12 ^ address>>20 ^ uint32(permission)) & 63
}

// privateDataHit stays small enough to inline into scalar loads and stores.
// The page is only a cache index: the cached region's full bounds and access
// permissions must cover the entire operation, including unaligned accesses.
// WASM folds two redundant checks for positive scalar widths. Map guarantees
// address+len(data) <= 2^32,
// so an address below the region wraps its uint32 offset to at least len(data).
// The widened end check therefore rejects both ends, and empty slots, without
// separate lower-bound and nil-slice branches. Keep this private-mapping proof
// separate from directData, whose slices are supplied by an external bus.
func (b *Backend) privateDataHit(address uint32, size int, permission cpu.Permissions) ([]byte, int, cpu.Permissions, bool) {
	entry := &b.privateDataCache[privateDataCacheIndex(address, permission)]
	if foldPrivateScalarBounds {
		if size <= 0 || entry.perms&permission != permission {
			return nil, 0, 0, false
		}
	} else if entry.data == nil || entry.perms&permission != permission || address < entry.address {
		return nil, 0, 0, false
	}
	offset := uint64(address - entry.address)
	if offset+uint64(size) > uint64(len(entry.data)) {
		return nil, 0, 0, false
	}
	return entry.data, int(offset), entry.perms, true
}

// A region owns stable backing storage; mapping changes clear all entries.
func (b *Backend) cacheData(mapped *region, address uint32, access cpu.Permissions) {
	b.privateDataCache[privateDataCacheIndex(address, access)] = dataRegionCache{
		address: mapped.address,
		perms:   mapped.permissions,
		data:    mapped.data,
	}
}

func (b *Backend) read16(address uint32, permission cpu.Permissions) (uint16, error) {
	if b.physicalAccess {
		data := b.readScratch[:2]
		if b.mmuEnabled() {
			if direct, offset, ok := b.virtualDataReadHit(address, 2); ok {
				return binary.LittleEndian.Uint16(direct[offset : offset+2]), nil
			}
			if err := b.readVirtual(address, data, permission); err != nil {
				return 0, err
			}
			return binary.LittleEndian.Uint16(data), nil
		}
		if b.systemBus != nil {
			if err := b.readSystemBus(address, data, permission); err != nil {
				return 0, b.recordExternalAbort(address, permission, err)
			}
			return binary.LittleEndian.Uint16(data), nil
		}
	}
	if permission == cpu.PermissionExecute {
		return b.fetch16(address)
	}
	if data, offset, perms, ok := b.privateDataHit(address, 2, permission); ok {
		if b.tlb != nil {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return binary.LittleEndian.Uint16(data[offset : offset+2]), nil
	}
	mapped, offset, err := b.findRegion(address, permission)
	if err != nil {
		return 0, err
	}
	if len(mapped.data)-offset >= 2 {
		b.cacheData(mapped, address, permission)
		if b.tlb != nil {
			b.tlbNote(address, mapped.address, mapped.data, mapped.permissions)
		}
		return binary.LittleEndian.Uint16(mapped.data[offset : offset+2]), nil
	}
	var data [2]byte
	if err := b.copyOut(address, data[:], permission); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint16(data[:]), nil
}

// blockTransferAddress returns the first word an LDM/STM transfers. With
// CP15.A clear, ARMv5 block transfers ignore address bits [1:0]; unlike a
// single LDR, the loaded words are never rotated. Callers keep the original
// base for writeback, which preserves those low bits.
func (b *Backend) blockTransferAddress(address uint32) uint32 {
	if b.cp15.control&(1<<1) == 0 {
		return address &^ 3
	}
	return address
}

func (b *Backend) read32(address uint32, permission cpu.Permissions) (uint32, error) {
	// ARMv5 treats an unaligned word load as an aligned bus read followed by
	// a byte-lane rotation when CP15 alignment checking is disabled. Keeping
	// this at the scalar boundary also makes direct RAM and semantic system-bus
	// accesses agree.
	if lane := address & 3; lane != 0 && b.cp15.control&(1<<1) == 0 {
		value, err := b.read32(address&^3, permission)
		if err != nil {
			return 0, err
		}
		shift := lane * 8
		return value>>shift | value<<(32-shift), nil
	}
	if b.physicalAccess {
		data := b.readScratch[:4]
		if b.mmuEnabled() {
			if direct, offset, ok := b.virtualDataReadHit(address, 4); ok {
				return binary.LittleEndian.Uint32(direct[offset : offset+4]), nil
			}
			if err := b.readVirtual(address, data, permission); err != nil {
				return 0, err
			}
			return binary.LittleEndian.Uint32(data), nil
		}
		if b.systemBus != nil {
			if err := b.readSystemBus(address, data, permission); err != nil {
				return 0, b.recordExternalAbort(address, permission, err)
			}
			return binary.LittleEndian.Uint32(data), nil
		}
	}
	if permission == cpu.PermissionExecute {
		return b.fetch32(address)
	}
	if data, offset, perms, ok := b.privateDataHit(address, 4, permission); ok {
		if b.tlb != nil {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return binary.LittleEndian.Uint32(data[offset : offset+4]), nil
	}
	mapped, offset, err := b.findRegion(address, permission)
	if err != nil {
		return 0, err
	}
	if len(mapped.data)-offset >= 4 {
		b.cacheData(mapped, address, permission)
		if b.tlb != nil {
			b.tlbNote(address, mapped.address, mapped.data, mapped.permissions)
		}
		return binary.LittleEndian.Uint32(mapped.data[offset : offset+4]), nil
	}
	var data [4]byte
	if err := b.copyOut(address, data[:], permission); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(data[:]), nil
}

func (b *Backend) fetch16(address uint32) (uint16, error) {
	if b.physicalAccess {
		if b.instructionCacheEnabled() {
			data, err := b.fetchInstructionCache(address, 2)
			if err != nil {
				return 0, err
			}
			return binary.LittleEndian.Uint16(data), nil
		}
		data := b.readScratch[:2]
		if b.mmuEnabled() {
			if err := b.readVirtual(address, data, cpu.PermissionExecute); err != nil {
				return 0, err
			}
			return binary.LittleEndian.Uint16(data), nil
		}
		if b.systemBus != nil {
			if err := b.readSystemBus(address, data, cpu.PermissionExecute); err != nil {
				return 0, b.recordExternalAbort(address, cpu.PermissionExecute, err)
			}
			return binary.LittleEndian.Uint16(data), nil
		}
	}
	if address >= b.executeAddress {
		offset := uint64(address - b.executeAddress)
		if offset+2 <= uint64(len(b.executeData)) {
			index := int(offset)
			return uint16(b.executeData[index]) |
				uint16(b.executeData[index+1])<<8, nil
		}
	}
	mapped, offset, err := b.findRegion(address, cpu.PermissionExecute)
	if err != nil {
		return 0, err
	}
	if len(mapped.data)-offset < 2 {
		var data [2]byte
		if err := b.copyOut(address, data[:], cpu.PermissionExecute); err != nil {
			return 0, err
		}
		return binary.LittleEndian.Uint16(data[:]), nil
	}
	b.executeAddress = mapped.address
	b.executeData = mapped.data
	return uint16(mapped.data[offset]) |
		uint16(mapped.data[offset+1])<<8, nil
}

func (b *Backend) fetch32(address uint32) (uint32, error) {
	if b.physicalAccess {
		if b.instructionCacheEnabled() {
			data, err := b.fetchInstructionCache(address, 4)
			if err != nil {
				return 0, err
			}
			return binary.LittleEndian.Uint32(data), nil
		}
		data := b.readScratch[:4]
		if b.mmuEnabled() {
			if err := b.readVirtual(address, data, cpu.PermissionExecute); err != nil {
				return 0, err
			}
			return binary.LittleEndian.Uint32(data), nil
		}
		if b.systemBus != nil {
			if err := b.readSystemBus(address, data, cpu.PermissionExecute); err != nil {
				return 0, b.recordExternalAbort(address, cpu.PermissionExecute, err)
			}
			return binary.LittleEndian.Uint32(data), nil
		}
	}
	if address >= b.executeAddress {
		offset := uint64(address - b.executeAddress)
		if offset+4 <= uint64(len(b.executeData)) {
			index := int(offset)
			return uint32(b.executeData[index]) |
				uint32(b.executeData[index+1])<<8 |
				uint32(b.executeData[index+2])<<16 |
				uint32(b.executeData[index+3])<<24, nil
		}
	}
	mapped, offset, err := b.findRegion(address, cpu.PermissionExecute)
	if err != nil {
		return 0, err
	}
	if len(mapped.data)-offset < 4 {
		var data [4]byte
		if err := b.copyOut(address, data[:], cpu.PermissionExecute); err != nil {
			return 0, err
		}
		return binary.LittleEndian.Uint32(data[:]), nil
	}
	b.executeAddress = mapped.address
	b.executeData = mapped.data
	return uint32(mapped.data[offset]) |
		uint32(mapped.data[offset+1])<<8 |
		uint32(mapped.data[offset+2])<<16 |
		uint32(mapped.data[offset+3])<<24, nil
}

func (b *Backend) write16(address uint32, value uint16, permission cpu.Permissions) error {
	if b.physicalAccess {
		data := b.writeScratch[:2]
		binary.LittleEndian.PutUint16(data, value)
		if b.mmuEnabled() {
			if direct, offset, ok := b.virtualDataWriteHit(address, 2); ok {
				binary.LittleEndian.PutUint16(direct[offset:offset+2], value)
				if !b.instructionCacheEnabled() {
					b.smcInvalidate(address, 2, cpu.PermissionExecute)
				}
				return nil
			}
			return b.writeVirtual(address, data, permission)
		}
		if b.systemBus != nil {
			err := b.writeSystemBus(address, data, permission)
			return b.recordExternalAbort(address, permission, err)
		}
	}
	if data, offset, perms, ok := b.privateDataHit(address, 2, permission); ok {
		binary.LittleEndian.PutUint16(data[offset:offset+2], value)
		if b.jitBlocks != nil || b.nativeBlocks != nil {
			b.smcInvalidate(address, 2, perms)
		}
		if b.tlb != nil {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return nil
	}
	mapped, offset, err := b.findRegion(address, permission)
	if err != nil {
		return err
	}
	if len(mapped.data)-offset >= 2 {
		b.cacheData(mapped, address, permission)
		binary.LittleEndian.PutUint16(mapped.data[offset:offset+2], value)
		if b.jitBlocks != nil || b.nativeBlocks != nil {
			b.smcInvalidate(address, 2, mapped.permissions)
		}
		if b.tlb != nil {
			b.tlbNote(address, mapped.address, mapped.data, mapped.permissions)
		}
		return nil
	}
	var data [2]byte
	binary.LittleEndian.PutUint16(data[:], value)
	return b.copyIn(address, data[:], permission)
}

func (b *Backend) write32(address, value uint32, permission cpu.Permissions) error {
	// With CP15.A clear, ARM9 word stores drive an aligned word transfer; the
	// low address bits select no byte lane. Real handset firmware relies on
	// this while updating packed bootstrap records.
	if address&3 != 0 && b.cp15.control&(1<<1) == 0 {
		address &^= 3
	}
	if b.physicalAccess {
		data := b.writeScratch[:4]
		binary.LittleEndian.PutUint32(data, value)
		if b.mmuEnabled() {
			if direct, offset, ok := b.virtualDataWriteHit(address, 4); ok {
				binary.LittleEndian.PutUint32(direct[offset:offset+4], value)
				if !b.instructionCacheEnabled() {
					b.smcInvalidate(address, 4, cpu.PermissionExecute)
				}
				return nil
			}
			return b.writeVirtual(address, data, permission)
		}
		if b.systemBus != nil {
			err := b.writeSystemBus(address, data, permission)
			return b.recordExternalAbort(address, permission, err)
		}
	}
	if data, offset, perms, ok := b.privateDataHit(address, 4, permission); ok {
		binary.LittleEndian.PutUint32(data[offset:offset+4], value)
		if b.jitBlocks != nil || b.nativeBlocks != nil {
			b.smcInvalidate(address, 4, perms)
		}
		if b.tlb != nil {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return nil
	}
	mapped, offset, err := b.findRegion(address, permission)
	if err != nil {
		return err
	}
	if len(mapped.data)-offset >= 4 {
		b.cacheData(mapped, address, permission)
		binary.LittleEndian.PutUint32(mapped.data[offset:offset+4], value)
		if b.jitBlocks != nil || b.nativeBlocks != nil {
			b.smcInvalidate(address, 4, mapped.permissions)
		}
		if b.tlb != nil {
			b.tlbNote(address, mapped.address, mapped.data, mapped.permissions)
		}
		return nil
	}
	var data [4]byte
	binary.LittleEndian.PutUint32(data[:], value)
	return b.copyIn(address, data[:], permission)
}

func (b *Backend) read8(address uint32, permission cpu.Permissions) (byte, error) {
	if b.physicalAccess {
		data := b.readScratch[:1]
		if b.mmuEnabled() {
			if direct, offset, ok := b.virtualDataReadHit(address, 1); ok {
				return direct[offset], nil
			}
			if err := b.readVirtual(address, data, permission); err != nil {
				return 0, err
			}
			return data[0], nil
		}
		if b.systemBus != nil {
			if err := b.readSystemBus(address, data, permission); err != nil {
				return 0, b.recordExternalAbort(address, permission, err)
			}
			return data[0], nil
		}
	}
	if data, offset, perms, ok := b.privateDataHit(address, 1, permission); ok {
		if b.tlb != nil {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return data[offset], nil
	}
	mapped, offset, err := b.findRegion(address, permission)
	if err != nil {
		return 0, err
	}
	b.cacheData(mapped, address, permission)
	if b.tlb != nil {
		b.tlbNote(address, mapped.address, mapped.data, mapped.permissions)
	}
	return mapped.data[offset], nil
}

func (b *Backend) write8(address uint32, value byte, permission cpu.Permissions) error {
	if b.physicalAccess {
		data := b.writeScratch[:1]
		data[0] = value
		if b.mmuEnabled() {
			if direct, offset, ok := b.virtualDataWriteHit(address, 1); ok {
				direct[offset] = value
				if !b.instructionCacheEnabled() {
					b.smcInvalidate(address, 1, cpu.PermissionExecute)
				}
				return nil
			}
			return b.writeVirtual(address, data, permission)
		}
		if b.systemBus != nil {
			err := b.writeSystemBus(address, data, permission)
			return b.recordExternalAbort(address, permission, err)
		}
	}
	if data, offset, perms, ok := b.privateDataHit(address, 1, permission); ok {
		data[offset] = value
		if b.jitBlocks != nil || b.nativeBlocks != nil {
			b.smcInvalidate(address, 1, perms)
		}
		if b.tlb != nil {
			b.tlbNote(address, address-uint32(offset), data, perms)
		}
		return nil
	}
	mapped, offset, err := b.findRegion(address, permission)
	if err != nil {
		return err
	}
	b.cacheData(mapped, address, permission)
	mapped.data[offset] = value
	if b.jitBlocks != nil || b.nativeBlocks != nil {
		b.smcInvalidate(address, 1, mapped.permissions)
	}
	if b.tlb != nil {
		b.tlbNote(address, mapped.address, mapped.data, mapped.permissions)
	}
	return nil
}

func (b *Backend) copyOut(address uint32, destination []byte, permission cpu.Permissions) error {
	if len(destination) == 0 {
		return nil
	}
	if b.systemBus != nil {
		if data, offset, _, ok := b.directData(address, len(destination), permission); ok {
			copy(destination, data[offset:offset+len(destination)])
			return nil
		}
		if b.blockBus != nil {
			done, err := b.blockBus.ReadBlock(address, destination, permission)
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
		current := address
		remaining := destination
		for len(remaining) > 0 {
			count := physicalTransferWidth(current, len(remaining))
			if err := b.readSystemBus(current, remaining[:count], permission); err != nil {
				return err
			}
			current += uint32(count)
			remaining = remaining[count:]
		}
		return nil
	}
	current := address
	remaining := destination
	for len(remaining) > 0 {
		mapped, offset, err := b.findRegion(current, permission)
		if err != nil {
			return err
		}
		count := min(len(remaining), len(mapped.data)-offset)
		copy(remaining[:count], mapped.data[offset:offset+count])
		remaining = remaining[count:]
		if len(remaining) == 0 {
			break
		}
		if uint64(current)+uint64(count) > uint64(^uint32(0)) {
			return cpu.ErrInvalidAddress
		}
		current += uint32(count)
	}
	return nil
}

func (b *Backend) copyIn(address uint32, source []byte, permission cpu.Permissions) error {
	if len(source) == 0 {
		return nil
	}
	if b.systemBus != nil {
		if data, offset, _, ok := b.directData(address, len(source), permission); ok {
			copy(data[offset:offset+len(source)], source)
			return nil
		}
		if b.blockBus != nil {
			done, err := b.blockBus.WriteBlock(address, source, permission)
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
		current := address
		remaining := source
		for len(remaining) > 0 {
			count := physicalTransferWidth(current, len(remaining))
			if err := b.writeSystemBus(current, remaining[:count], permission); err != nil {
				return err
			}
			current += uint32(count)
			remaining = remaining[count:]
		}
		return nil
	}
	current := address
	remaining := source
	for len(remaining) > 0 {
		mapped, offset, err := b.findRegion(current, permission)
		if err != nil {
			return err
		}
		count := min(len(remaining), len(mapped.data)-offset)
		copy(mapped.data[offset:offset+count], remaining[:count])
		if b.jitBlocks != nil || b.nativeBlocks != nil {
			b.smcInvalidate(current, uint32(count), mapped.permissions)
		}
		remaining = remaining[count:]
		if len(remaining) == 0 {
			break
		}
		if uint64(current)+uint64(count) > uint64(^uint32(0)) {
			return cpu.ErrInvalidAddress
		}
		current += uint32(count)
	}
	return nil
}

func physicalTransferWidth(address uint32, remaining int) int {
	if address&3 == 0 && remaining >= 4 {
		return 4
	}
	if address&1 == 0 && remaining >= 2 {
		return 2
	}
	return 1
}
