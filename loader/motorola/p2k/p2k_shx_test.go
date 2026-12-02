package p2k

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/firmwareset"
)

func TestP2KSHXInspectNormalizeAndMatch(t *testing.T) {
	source := syntheticSHX(t, [][]syntheticRecord{
		{{typ: '3', address: 0x1000, data: []byte{1, 2, 3, 4}}},
		{{typ: '3', address: 0x1002, data: []byte{3, 4, 5, 6}}},
	})
	set := newTestSet(t, source)
	pkg, err := Inspect(set)
	check(t, err)
	if pkg.Family != FamilyP2KSHX || pkg.HeaderSize != 32 || pkg.RecordCount != 6 ||
		pkg.DataRecordCount != 2 || pkg.DataBytes != 8 || pkg.StartAddress != 0x1000 ||
		pkg.EndAddress != 0x1006 || len(pkg.Sections) != 2 {
		t.Fatalf("package = %+v", pkg)
	}
	image, err := Normalize(set, pkg)
	check(t, err)
	if image.DataBytes != 6 || len(image.Segments) != 1 || image.Segments[0].Address != 0x1000 ||
		!bytes.Equal(image.Segments[0].Bytes, []byte{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("image = %+v", image)
	}
	registry, err := NewRegistry(BuildProfile{
		ID: "motorola.synthetic", Family: FamilyP2KSHX, Manufacturer: "Motorola",
		Model: "Synthetic", Build: "TEST", SourceSize: pkg.SourceSize,
		SourceSHA256: pkg.SourceSHA256, HeaderSize: pkg.HeaderSize, SectionCount: len(pkg.Sections),
	})
	check(t, err)
	profile, err := registry.Match(pkg)
	check(t, err)
	if profile.ID != "motorola.synthetic" {
		t.Fatalf("profile = %+v", profile)
	}
}

func TestP2KSHXRejectsMalformedInputs(t *testing.T) {
	valid := syntheticSHX(t, [][]syntheticRecord{{
		{typ: '3', address: 0x1000, data: []byte{1, 2, 3, 4}},
	}})
	badChecksum := append([]byte(nil), valid...)
	dataLine := bytes.Index(badChecksum, []byte("S3"))
	lineEnd := dataLine + bytes.IndexByte(badChecksum[dataLine:], '\r')
	if dataLine < 0 || lineEnd <= dataLine {
		t.Fatal("synthetic data record is missing")
	}
	if badChecksum[lineEnd-1] == '0' {
		badChecksum[lineEnd-1] = '1'
	} else {
		badChecksum[lineEnd-1] = '0'
	}
	conflict := syntheticSHX(t, [][]syntheticRecord{
		{{typ: '3', address: 0x1000, data: []byte{1, 2, 3, 4}}},
		{{typ: '3', address: 0x1002, data: []byte{9, 9, 5, 6}}},
	})
	gapped := syntheticSHX(t, [][]syntheticRecord{{
		{typ: '3', address: 0x1000, data: []byte{1, 2}},
		{typ: '3', address: 0x1004, data: []byte{3, 4}},
	}})
	tests := map[string][]byte{
		"bad-magic":           append([]byte("not a superfile"), valid[15:]...),
		"bad-checksum":        badChecksum,
		"missing-termination": valid[:bytes.LastIndex(valid, []byte("S7"))],
		"gapped-section":      gapped,
	}
	for name, source := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Inspect(newTestSet(t, source))
			if err == nil {
				t.Fatal("Inspect accepted malformed SHX")
			}
		})
	}
	pkg, err := Inspect(newTestSet(t, conflict))
	check(t, err)
	if _, err := Normalize(newTestSet(t, conflict), pkg); !errors.Is(err, ErrMalformedP2KSHX) {
		t.Fatalf("Normalize conflicting overlap error = %v", err)
	}
}

func TestP2KSHXLimitsAndMetadataBinding(t *testing.T) {
	source := syntheticSHX(t, [][]syntheticRecord{{
		{typ: '3', address: 0x1000, data: []byte{1, 2, 3, 4}},
	}})
	set := newTestSet(t, source)
	limits := DefaultLimits
	limits.MaxRecords = 2
	if _, err := InspectWithLimits(set, limits); !errors.Is(err, ErrMalformedP2KSHX) {
		t.Fatalf("record limit error = %v", err)
	}
	pkg, err := Inspect(set)
	check(t, err)
	pkg.HeaderSize++
	if _, err := Normalize(set, pkg); err == nil {
		t.Fatal("Normalize accepted changed package metadata")
	}
}

func TestRegistryRejectsInvalidDigest(t *testing.T) {
	_, err := NewRegistry(BuildProfile{
		ID: "motorola.invalid", Family: FamilyP2KSHX, Manufacturer: "Motorola",
		Model: "Synthetic", Build: "TEST", SourceSize: 1, HeaderSize: 1, SectionCount: 1,
		SourceSHA256: "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
	})
	if err == nil {
		t.Fatal("NewRegistry accepted a non-hexadecimal digest")
	}
}

func TestC350PrivateReference(t *testing.T) {
	path := os.Getenv("ARAM_MOTOROLA_C350_REFERENCE")
	if path == "" {
		t.Skip("ARAM_MOTOROLA_C350_REFERENCE is not configured")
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
	if profile.ID != C350G090474RProfileID || profile.Build != "C350_G_09.04.74R" || profile.Model != "C350" {
		t.Fatalf("C350 profile = %+v", profile)
	}
	image, err := Normalize(set, pkg)
	check(t, err)
	wantSections := []Section{
		{RecordCount: 1_266, DataRecordCount: 1_264, DataBytes: 1_264 * 64, StartAddress: 0x11060000, EndAddress: 0x11073c00},
		{RecordCount: 83_497, DataRecordCount: 83_495, DataBytes: 83_495 * 64, StartAddress: 0x00060000, EndAddress: 0x005789c0},
		{RecordCount: 857, DataRecordCount: 855, DataBytes: 855 * 64, StartAddress: 0x00040000, EndAddress: 0x0004d5c0},
		{RecordCount: 8_451, DataRecordCount: 8_449, DataBytes: 8_449 * 64, StartAddress: 0x00578980, EndAddress: 0x005fc9c0, Terminator: 0x4353b968},
	}
	if pkg.HeaderSize != 8_172 || pkg.RecordCount != 94_071 || pkg.DataRecordCount != 94_063 ||
		pkg.DataBytes != 94_063*64 || pkg.StartAddress != 0x00040000 || pkg.EndAddress != 0x11073c00 ||
		!sectionsEqual(pkg.Sections, wantSections) {
		t.Fatalf("C350 package = %+v", pkg)
	}
	if image.DataBytes != 0x5bdb80 || len(image.Segments) != 3 ||
		image.SHA256 != "55da98f6d5e0e0790574ada64b94e5d66705264e1570c58d726bf6cf57c7a695" {
		t.Fatalf("C350 image = %+v", image)
	}
	t.Logf("C350 %s: records=%d data-records=%d bytes=%#x unique=%#x span=%#x..%#x sections=%d segments=%d image-sha256=%s",
		profile.Build, pkg.RecordCount, pkg.DataRecordCount, pkg.DataBytes, image.DataBytes,
		pkg.StartAddress, pkg.EndAddress, len(pkg.Sections), len(image.Segments), image.SHA256)
}

type syntheticRecord struct {
	typ     byte
	address uint32
	data    []byte
}

func syntheticSHX(t *testing.T, sections [][]syntheticRecord) []byte {
	t.Helper()
	header := append([]byte(p2kMagic), make([]byte, 32-len(p2kMagic))...)
	var output bytes.Buffer
	_, _ = output.Write(header)
	for _, section := range sections {
		writeRecord(t, &output, syntheticRecord{typ: '0', data: []byte("HDR")})
		for _, record := range section {
			writeRecord(t, &output, record)
		}
		writeRecord(t, &output, syntheticRecord{typ: '7'})
	}
	return output.Bytes()
}

func writeRecord(t *testing.T, output *bytes.Buffer, record syntheticRecord) {
	t.Helper()
	addressBytes := 0
	switch record.typ {
	case '0':
		addressBytes = 2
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
	_, _ = fmt.Fprintf(output, "S%c%s\r\n", record.typ, bytes.ToUpper([]byte(hex.EncodeToString(payload))))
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
