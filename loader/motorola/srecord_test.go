package motorola

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/firmwareset"
)

func TestSRecordInspectNormalizeAndMatch(t *testing.T) {
	source := syntheticSRecord(t, []syntheticRecord{
		{typ: '0', address: 0, data: []byte("HDR")},
		{typ: '3', address: 0, data: []byte{0x25, 0x02, 0x00, 0xea}},
		{typ: '3', address: 4, data: []byte{1, 2, 3}},
		{typ: '3', address: 0x20, data: []byte{4, 5}},
		{typ: '7', address: 0},
	})
	set := newTestSet(t, source)
	pkg, err := Inspect(set)
	check(t, err)
	if pkg.Family != FamilySRecord || pkg.RecordCount != 5 || pkg.DataRecordCount != 3 ||
		pkg.DataBytes != 9 || pkg.StartAddress != 0 || pkg.EndAddress != 0x22 || pkg.EntryAddress != 0 {
		t.Fatalf("package = %+v", pkg)
	}
	image, err := Normalize(set, pkg)
	check(t, err)
	if len(image.Segments) != 2 || image.Segments[0].Address != 0 || len(image.Segments[0].Bytes) != 7 ||
		image.Segments[1].Address != 0x20 || !bytes.Equal(image.Segments[1].Bytes, []byte{4, 5}) {
		t.Fatalf("image = %+v", image)
	}
	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	check(t, backend.Map(0, uint32(len(image.Segments[0].Bytes)), cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
	check(t, backend.WriteMemory(0, image.Segments[0].Bytes))
	result := backend.Run(context.Background(), image.EntryAddress, cpu.ModeARM, 1)
	if result.Err != nil || result.Reason != cpu.StopBudget || result.Instructions != 1 || result.PC != 0x89c {
		t.Fatalf("synthetic reset branch = %+v", result)
	}
	registry, err := NewRegistry(BuildProfile{
		ID: "motorola.synthetic", Family: FamilySRecord, Manufacturer: "Motorola",
		Model: "Synthetic", Build: "TEST", SourceSize: pkg.SourceSize,
		SourceSHA256: pkg.SourceSHA256, EntryAddress: pkg.EntryAddress,
	})
	check(t, err)
	profile, err := registry.Match(pkg)
	check(t, err)
	if profile.ID != "motorola.synthetic" {
		t.Fatalf("profile = %+v", profile)
	}
}

func TestSRecordRejectsMalformedInputs(t *testing.T) {
	valid := syntheticSRecord(t, []syntheticRecord{
		{typ: '0', data: []byte("HDR")},
		{typ: '3', data: []byte{1, 2, 3, 4}},
		{typ: '7'},
	})
	badChecksum := append([]byte(nil), valid...)
	dataLine := bytes.Index(badChecksum, []byte("S3"))
	if dataLine < 0 {
		t.Fatal("synthetic data record is missing")
	}
	lineEnd := dataLine + bytes.IndexByte(badChecksum[dataLine:], '\r')
	if lineEnd <= dataLine {
		t.Fatal("synthetic data record is missing")
	}
	if badChecksum[lineEnd-1] == '0' {
		badChecksum[lineEnd-1] = '1'
	} else {
		badChecksum[lineEnd-1] = '0'
	}
	tests := map[string][]byte{
		"bad-checksum":        badChecksum,
		"missing-termination": valid[:bytes.LastIndex(valid, []byte("S7"))],
		"overlap": syntheticSRecord(t, []syntheticRecord{
			{typ: '0', data: []byte("HDR")},
			{typ: '3', address: 0, data: []byte{1, 2, 3, 4}},
			{typ: '3', address: 2, data: []byte{5, 6}},
			{typ: '7'},
		}),
	}
	for name, source := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Inspect(newTestSet(t, source))
			if !errors.Is(err, ErrMalformedSRecord) {
				t.Fatalf("Inspect error = %v", err)
			}
		})
	}
}

func TestSRecordLimitsAndMetadataBinding(t *testing.T) {
	source := syntheticSRecord(t, []syntheticRecord{
		{typ: '0', data: []byte("HDR")},
		{typ: '3', data: []byte{1, 2, 3, 4}},
		{typ: '7'},
	})
	set := newTestSet(t, source)
	limits := DefaultLimits
	limits.MaxRecords = 2
	if _, err := InspectWithLimits(set, limits); !errors.Is(err, ErrMalformedSRecord) {
		t.Fatalf("record limit error = %v", err)
	}
	pkg, err := Inspect(set)
	check(t, err)
	pkg.SourceSHA256 = "wrong"
	if _, err := Normalize(set, pkg); err == nil {
		t.Fatal("Normalize accepted changed package metadata")
	}
}

func TestRegistryRejectsInvalidDigest(t *testing.T) {
	_, err := NewRegistry(BuildProfile{
		ID: "motorola.invalid", Family: FamilySRecord, Manufacturer: "Motorola",
		Model: "Synthetic", Build: "TEST", SourceSize: 1,
		SourceSHA256: "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
	})
	if err == nil {
		t.Fatal("NewRegistry accepted a non-hexadecimal digest")
	}
}

func TestSRecordNormalizeRejectsChangedSourceOfSameShape(t *testing.T) {
	source := func(b byte) []byte {
		return syntheticSRecord(t, []syntheticRecord{{typ: '0'}, {typ: '3', data: []byte{b}}, {typ: '7'}})
	}
	data := source(1)
	set := newTestSet(t, data)
	pkg, err := Inspect(set)
	check(t, err)
	copy(data, source(2))
	if _, err := Normalize(set, pkg); err == nil {
		t.Fatal("normalized changed bytes under original source hash")
	}
}

func TestC139PrivateReference(t *testing.T) {
	path := os.Getenv("ARAM_MOTOROLA_C139_REFERENCE")
	if path == "" {
		t.Skip("ARAM_MOTOROLA_C139_REFERENCE is not configured")
	}
	file, err := os.Open(path)
	check(t, err)
	t.Cleanup(func() { _ = file.Close() })
	info, err := file.Stat()
	check(t, err)
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: file, Size: info.Size()}})
	check(t, err)
	pkg, err := Inspect(set)
	check(t, err)
	profile, err := BuiltinRegistry().Match(pkg)
	check(t, err)
	if profile.ID != C139E861001ProfileID {
		t.Fatalf("profile = %q", profile.ID)
	}
	image, err := Normalize(set, pkg)
	check(t, err)
	if pkg.RecordCount != 85_916 || pkg.DataRecordCount != 85_914 || pkg.DataBytes != 0x2602e0 ||
		pkg.StartAddress != 0 || pkg.EndAddress != 0x36d110 {
		t.Fatalf("C139 package = %+v", pkg)
	}
	if image.EntryAddress != 0 || len(image.Segments) != 15 || image.SHA256 != "eccbf00435d9798eb99dfbb865d2b98621b8724bd1a5f2ede21c3aedce4026da" ||
		image.Segments[0].Address != 0 ||
		len(image.Segments[0].Bytes) < 4 || binary.LittleEndian.Uint32(image.Segments[0].Bytes[:4]) != 0xea000225 {
		t.Fatalf("C139 reset image = entry %#x segments %d first %x", image.EntryAddress, len(image.Segments), image.Segments[0].Bytes[:min(4, len(image.Segments[0].Bytes))])
	}
	checkReferenceReset(t, set, pkg, 0x89c)
	trace, err := ProbeStartup(context.Background(), set, pkg, 1024)
	check(t, err)
	checkReferenceStartupRead(t, trace, 0x8a0)
	t.Logf("C139 %s: records=%d data-records=%d bytes=%#x span=%#x..%#x segments=%d image-sha256=%s",
		profile.Build, pkg.RecordCount, pkg.DataRecordCount, pkg.DataBytes, pkg.StartAddress, pkg.EndAddress,
		len(image.Segments), image.SHA256)
}

func TestC155PrivateReference(t *testing.T) {
	path := os.Getenv("ARAM_MOTOROLA_C155_REFERENCE")
	if path == "" {
		t.Skip("ARAM_MOTOROLA_C155_REFERENCE is not configured")
	}
	file, err := os.Open(path)
	check(t, err)
	t.Cleanup(func() { _ = file.Close() })
	info, err := file.Stat()
	check(t, err)
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: file, Size: info.Size()}})
	check(t, err)
	pkg, err := Inspect(set)
	check(t, err)
	profile, err := BuiltinRegistry().Match(pkg)
	check(t, err)
	if profile.ID != C155R0484ProfileID {
		t.Fatalf("profile = %q", profile.ID)
	}
	image, err := Normalize(set, pkg)
	check(t, err)
	if pkg.RecordCount != 207_619 || pkg.DataRecordCount != 207_617 || pkg.DataBytes != 0x5bd1e8 ||
		pkg.StartAddress != 0 || pkg.EndAddress != 0x5dffec {
		t.Fatalf("C155 package = %+v", pkg)
	}
	if image.EntryAddress != 0 || len(image.Segments) != 13 ||
		image.SHA256 != "fbac4f9cee6fed6d97f034e34bdd78932deae082ed6e0f0cfab523fafa5a14c1" ||
		image.Segments[0].Address != 0 ||
		len(image.Segments[0].Bytes) < 4 || binary.LittleEndian.Uint32(image.Segments[0].Bytes[:4]) != 0xea000011 {
		t.Fatalf("C155 reset image = entry %#x segments %d first %x", image.EntryAddress, len(image.Segments), image.Segments[0].Bytes[:min(4, len(image.Segments[0].Bytes))])
	}
	checkReferenceReset(t, set, pkg, 0x4c)
	trace, err := ProbeStartup(context.Background(), set, pkg, 1024)
	check(t, err)
	checkReferenceStartupRead(t, trace, 0x50)
	t.Logf("C155 %s: records=%d data-records=%d bytes=%#x span=%#x..%#x segments=%d image-sha256=%s",
		profile.Build, pkg.RecordCount, pkg.DataRecordCount, pkg.DataBytes, pkg.StartAddress, pkg.EndAddress,
		len(image.Segments), image.SHA256)
}

func checkReferenceReset(t *testing.T, set firmwareset.Set, pkg Package, target uint32) {
	t.Helper()
	trace, err := ProbeStartup(context.Background(), set, pkg, 1)
	check(t, err)
	if trace.CPU.Err != nil || trace.CPU.Reason != cpu.StopBudget || trace.CPU.Instructions != 1 || trace.CPU.PC != target {
		t.Fatalf("reset branch = %+v", trace)
	}
}

func checkReferenceStartupRead(t *testing.T, trace StartupTrace, pc uint32) {
	t.Helper()
	if trace.CPU.Reason != cpu.StopFault || trace.CPU.Instructions != 2 || trace.Fault == nil ||
		trace.Fault.PC != pc || trace.Fault.Address != 0xfffffd02 || trace.Fault.Width != 2 ||
		trace.Fault.Mode != cpu.ModeARM || trace.Fault.Permission != cpu.PermissionRead ||
		!errors.Is(trace.CPU.Err, cpu.ErrInvalidAddress) {
		t.Fatalf("unexpected startup trace = %+v", trace)
	}
}

type syntheticRecord struct {
	typ     byte
	address uint32
	data    []byte
}

func syntheticSRecord(t *testing.T, records []syntheticRecord) []byte {
	t.Helper()
	var output bytes.Buffer
	for _, record := range records {
		addressBytes := 0
		switch record.typ {
		case '0', '1', '5', '9':
			addressBytes = 2
		case '2', '6', '8':
			addressBytes = 3
		case '3', '7':
			addressBytes = 4
		default:
			t.Fatalf("invalid synthetic record type %c", record.typ)
		}
		payload := []byte{byte(addressBytes + len(record.data) + 1)}
		for shift := (addressBytes - 1) * 8; shift >= 0; shift -= 8 {
			payload = append(payload, byte(record.address>>shift))
		}
		payload = append(payload, record.data...)
		var sum byte
		for _, value := range payload {
			sum += value
		}
		payload = append(payload, ^sum)
		_, _ = fmt.Fprintf(&output, "S%c%s\r\n", record.typ, bytes.ToUpper([]byte(hex.EncodeToString(payload))))
	}
	return output.Bytes()
}

func newTestSet(t *testing.T, source []byte) firmwareset.Set {
	t.Helper()
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: bytes.NewReader(source), Size: int64(len(source))}})
	check(t, err)
	return set
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
