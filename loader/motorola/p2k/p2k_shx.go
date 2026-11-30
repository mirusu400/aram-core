// Package p2k parses bounded Motorola P2K feature-phone firmware containers.
// Container recognition alone does not select or emulate a handset.
package p2k

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"github.com/mirusu400/aram-core/firmwareset"
)

const (
	FamilyP2KSHX = "motorola-p2k-shx-v1"
	p2kMagic     = "P2K Superfile"
)

var (
	ErrNotP2KSHX       = errors.New("not a Motorola P2K SHX firmware image")
	ErrMalformedP2KSHX = errors.New("malformed Motorola P2K SHX firmware image")
)

var DefaultLimits = Limits{
	MaxHeaderBytes:  64 << 10,
	MaxRecords:      1_000_000,
	MaxLineBytes:    1024,
	MaxDecodedBytes: 256 << 20,
	MaxAddressSpan:  512 << 20,
}

type Limits struct {
	MaxHeaderBytes  int64
	MaxRecords      int
	MaxLineBytes    int
	MaxDecodedBytes uint64
	MaxAddressSpan  uint64
}

func (l Limits) validate() error {
	if l.MaxHeaderBytes <= int64(len(p2kMagic)) || l.MaxRecords <= 0 || l.MaxLineBytes < 10 ||
		l.MaxDecodedBytes == 0 || l.MaxAddressSpan == 0 {
		return fmt.Errorf("Motorola P2K SHX limits must be positive")
	}
	return nil
}

type ParseError struct {
	Line   int
	Offset int64
	Err    error
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("Motorola P2K SHX line %d at offset 0x%x: %v", e.Line, e.Offset, e.Err)
}

func (e *ParseError) Unwrap() error { return e.Err }

type Section struct {
	RecordCount     int
	DataRecordCount int
	DataBytes       uint64
	StartAddress    uint32
	EndAddress      uint64
	Terminator      uint32
}

// Package is path-free metadata for one structurally validated SHX source.
type Package struct {
	Family          string
	PieceIndex      int
	SourceSize      int64
	SourceSHA256    string
	HeaderSize      int64
	RecordCount     int
	DataRecordCount int
	DataBytes       uint64
	StartAddress    uint32
	EndAddress      uint64
	Sections        []Section
}

type Segment struct {
	Address uint32
	Bytes   []byte
}

func (s Segment) End() uint64 { return uint64(s.Address) + uint64(len(s.Bytes)) }

// Image is the canonical sparse address map encoded by all SHX sections.
// Identical overlap is folded; conflicting overlap is rejected.
type Image struct {
	DataBytes uint64
	SHA256    string
	Segments  []Segment
}

func Inspect(set firmwareset.Set) (Package, error) {
	return InspectWithLimits(set, DefaultLimits)
}

func InspectWithLimits(set firmwareset.Set, limits Limits) (Package, error) {
	if err := limits.validate(); err != nil {
		return Package{}, err
	}
	if set.Len() != 1 {
		return Package{}, fmt.Errorf("%w: SHX package has %d pieces, want 1", ErrNotP2KSHX, set.Len())
	}
	piece, err := set.Piece(0)
	if err != nil {
		return Package{}, err
	}
	headerSize, err := findRecordStart(piece, limits)
	if err != nil {
		return Package{}, err
	}
	summary, _, err := parsePiece(piece, headerSize, limits)
	if err != nil {
		return Package{}, err
	}
	return Package{
		Family:          FamilyP2KSHX,
		PieceIndex:      piece.Index(),
		SourceSize:      piece.Size(),
		SourceSHA256:    piece.SHA256(),
		HeaderSize:      headerSize,
		RecordCount:     summary.records,
		DataRecordCount: summary.dataRecords,
		DataBytes:       summary.dataBytes,
		StartAddress:    summary.start,
		EndAddress:      summary.end,
		Sections:        append([]Section(nil), summary.sections...),
	}, nil
}

func Normalize(set firmwareset.Set, pkg Package) (Image, error) {
	return NormalizeWithLimits(set, pkg, DefaultLimits)
}

func NormalizeWithLimits(set firmwareset.Set, pkg Package, limits Limits) (Image, error) {
	if err := limits.validate(); err != nil {
		return Image{}, err
	}
	if pkg.Family != FamilyP2KSHX || set.Len() != 1 {
		return Image{}, fmt.Errorf("Motorola P2K SHX package metadata does not match firmware set")
	}
	piece, err := set.Piece(pkg.PieceIndex)
	if err != nil || piece.Size() != pkg.SourceSize || piece.SHA256() != pkg.SourceSHA256 {
		return Image{}, fmt.Errorf("Motorola P2K SHX package metadata does not match firmware set")
	}
	headerSize, err := findRecordStart(piece, limits)
	if err != nil {
		return Image{}, err
	}
	summary, records, err := parsePiece(piece, headerSize, limits)
	if err != nil {
		return Image{}, err
	}
	if headerSize != pkg.HeaderSize || summary.records != pkg.RecordCount ||
		summary.dataRecords != pkg.DataRecordCount || summary.dataBytes != pkg.DataBytes ||
		summary.start != pkg.StartAddress || summary.end != pkg.EndAddress ||
		!sectionsEqual(summary.sections, pkg.Sections) {
		return Image{}, fmt.Errorf("Motorola P2K SHX package structure changed after inspection")
	}

	sort.SliceStable(records, func(i, j int) bool { return records[i].address < records[j].address })
	segments := make([]Segment, 0, len(summary.sections))
	for _, record := range records {
		if len(segments) == 0 || uint64(record.address) > segments[len(segments)-1].End() {
			segments = append(segments, Segment{Address: record.address, Bytes: append([]byte(nil), record.data...)})
			continue
		}
		segment := &segments[len(segments)-1]
		offset := uint64(record.address) - uint64(segment.Address)
		overlap := min(uint64(len(record.data)), segment.End()-uint64(record.address))
		if !bytes.Equal(segment.Bytes[int(offset):int(offset+overlap)], record.data[:int(overlap)]) {
			return Image{}, malformed(record.line, record.offset, "SHX sections contain conflicting overlap")
		}
		segment.Bytes = append(segment.Bytes, record.data[int(overlap):]...)
	}

	hash := sha256.New()
	var encoded [8]byte
	var dataBytes uint64
	for _, segment := range segments {
		binary.BigEndian.PutUint32(encoded[:4], segment.Address)
		binary.BigEndian.PutUint32(encoded[4:], uint32(len(segment.Bytes)))
		_, _ = hash.Write(encoded[:])
		_, _ = hash.Write(segment.Bytes)
		dataBytes += uint64(len(segment.Bytes))
	}
	return Image{DataBytes: dataBytes, SHA256: hex.EncodeToString(hash.Sum(nil)), Segments: segments}, nil
}

func sectionsEqual(left, right []Section) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

type parsedRecord struct {
	typ     byte
	address uint32
	data    []byte
	line    int
	offset  int64
}

type parseSummary struct {
	records     int
	dataRecords int
	dataBytes   uint64
	start       uint32
	end         uint64
	hasData     bool
	sections    []Section
}

func findRecordStart(piece firmwareset.Piece, limits Limits) (int64, error) {
	if piece.Size() < int64(len(p2kMagic)) {
		return 0, ErrNotP2KSHX
	}
	size := min(piece.Size(), limits.MaxHeaderBytes)
	prefix := make([]byte, int(size))
	if _, err := piece.ReadAt(prefix, 0); err != nil {
		return 0, err
	}
	if !bytes.HasPrefix(prefix, []byte(p2kMagic)) {
		return 0, ErrNotP2KSHX
	}
	for position := len(p2kMagic); position+10 <= len(prefix); position++ {
		if prefix[position] != 'S' || prefix[position+1] != '0' {
			continue
		}
		lineEnd := bytes.IndexByte(prefix[position:], '\n')
		if lineEnd < 0 {
			continue
		}
		line := bytes.TrimSuffix(prefix[position:position+lineEnd], []byte{'\r'})
		record, err := parseRecord(line, 1, int64(position))
		if err == nil && record.typ == '0' && record.address == 0 && bytes.Equal(record.data, []byte("HDR")) {
			return int64(position), nil
		}
	}
	return 0, fmt.Errorf("%w: no bounded HDR S-record follows the superfile header", ErrMalformedP2KSHX)
}

func parsePiece(piece firmwareset.Piece, recordStart int64, limits Limits) (parseSummary, []parsedRecord, error) {
	var summary parseSummary
	var records []parsedRecord
	var current *Section
	err := walkLines(piece, recordStart, limits.MaxLineBytes, func(line []byte, lineNumber int, offset int64) error {
		record, err := parseRecord(line, lineNumber, offset)
		if err != nil {
			return err
		}
		summary.records++
		if summary.records > limits.MaxRecords {
			return malformed(lineNumber, offset, "record count exceeds limit")
		}
		switch record.typ {
		case '0':
			if current != nil || record.address != 0 || !bytes.Equal(record.data, []byte("HDR")) {
				return malformed(lineNumber, offset, "invalid or out-of-order section header")
			}
			summary.sections = append(summary.sections, Section{RecordCount: 1})
			current = &summary.sections[len(summary.sections)-1]
		case '3':
			if current == nil || len(record.data) == 0 {
				return malformed(lineNumber, offset, "data record appears outside a section")
			}
			end := uint64(record.address) + uint64(len(record.data))
			if end > 1<<32 {
				return malformed(lineNumber, offset, "data record address overflows 32 bits")
			}
			if current.DataRecordCount != 0 && uint64(record.address) != current.EndAddress {
				return malformed(lineNumber, offset, "data records inside a section are not contiguous")
			}
			if current.DataRecordCount == 0 {
				current.StartAddress = record.address
			}
			current.RecordCount++
			current.DataRecordCount++
			current.DataBytes += uint64(len(record.data))
			current.EndAddress = end
			summary.dataRecords++
			summary.dataBytes += uint64(len(record.data))
			if summary.dataBytes > limits.MaxDecodedBytes {
				return malformed(lineNumber, offset, "decoded data exceeds limit")
			}
			if !summary.hasData || record.address < summary.start {
				summary.start = record.address
			}
			if end > summary.end {
				summary.end = end
			}
			summary.hasData = true
			records = append(records, record)
		case '7':
			if current == nil || current.DataRecordCount == 0 || len(record.data) != 0 {
				return malformed(lineNumber, offset, "invalid or out-of-order section terminator")
			}
			current.RecordCount++
			current.Terminator = record.address
			current = nil
		default:
			return malformed(lineNumber, offset, fmt.Sprintf("unsupported record type S%c", record.typ))
		}
		return nil
	})
	if err != nil {
		return parseSummary{}, nil, err
	}
	if current != nil || len(summary.sections) == 0 || !summary.hasData {
		return parseSummary{}, nil, fmt.Errorf("%w: unterminated or empty SHX section", ErrMalformedP2KSHX)
	}
	if summary.end-uint64(summary.start) > limits.MaxAddressSpan {
		return parseSummary{}, nil, fmt.Errorf("%w: address span exceeds limit", ErrMalformedP2KSHX)
	}
	return summary, records, nil
}

func walkLines(piece firmwareset.Piece, start int64, maxLineBytes int, visit func([]byte, int, int64) error) error {
	buffer := make([]byte, 64*1024)
	line := make([]byte, 0, maxLineBytes)
	lineNumber := 1
	lineOffset := start
	for offset := start; offset < piece.Size(); {
		want := min(int64(len(buffer)), piece.Size()-offset)
		count, err := piece.ReadAt(buffer[:int(want)], offset)
		if err != nil {
			return err
		}
		for index, value := range buffer[:count] {
			absolute := offset + int64(index)
			if value == '\n' {
				current := bytes.TrimSuffix(line, []byte{'\r'})
				if len(current) == 0 {
					return malformed(lineNumber, lineOffset, "empty line")
				}
				if err := visit(current, lineNumber, lineOffset); err != nil {
					return err
				}
				line = line[:0]
				lineNumber++
				lineOffset = absolute + 1
				continue
			}
			line = append(line, value)
			if len(line) > maxLineBytes {
				return malformed(lineNumber, lineOffset, "line exceeds limit")
			}
		}
		offset += int64(count)
	}
	if len(line) != 0 {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) == 0 {
			return malformed(lineNumber, lineOffset, "empty final line")
		}
		return visit(line, lineNumber, lineOffset)
	}
	return nil
}

func parseRecord(line []byte, lineNumber int, offset int64) (parsedRecord, error) {
	if len(line) < 10 || line[0] != 'S' || len(line[2:])%2 != 0 {
		return parsedRecord{}, malformed(lineNumber, offset, "invalid record envelope")
	}
	decoded := make([]byte, hex.DecodedLen(len(line[2:])))
	if _, err := hex.Decode(decoded, line[2:]); err != nil {
		return parsedRecord{}, malformed(lineNumber, offset, "record is not hexadecimal")
	}
	count := int(decoded[0])
	if count == 0 || len(decoded) != count+1 {
		return parsedRecord{}, malformed(lineNumber, offset, "byte count does not match record length")
	}
	var sum byte
	for _, value := range decoded {
		sum += value
	}
	if sum != 0xff {
		return parsedRecord{}, malformed(lineNumber, offset, "checksum mismatch")
	}
	addressBytes := 0
	switch line[1] {
	case '0':
		addressBytes = 2
	case '3', '7':
		addressBytes = 4
	default:
		return parsedRecord{}, malformed(lineNumber, offset, fmt.Sprintf("unsupported record type S%c", line[1]))
	}
	if count < addressBytes+1 {
		return parsedRecord{}, malformed(lineNumber, offset, "record is shorter than its address and checksum")
	}
	var address uint32
	for _, value := range decoded[1 : 1+addressBytes] {
		address = address<<8 | uint32(value)
	}
	data := append([]byte(nil), decoded[1+addressBytes:len(decoded)-1]...)
	return parsedRecord{typ: line[1], address: address, data: data, line: lineNumber, offset: offset}, nil
}

func malformed(line int, offset int64, message string) error {
	return &ParseError{Line: line, Offset: offset, Err: fmt.Errorf("%w: %s", ErrMalformedP2KSHX, message)}
}
