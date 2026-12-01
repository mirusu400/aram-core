// Package motorola parses bounded Motorola feature-phone firmware containers.
// It does not select or emulate a handset merely because a container is valid.
package motorola

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/mirusu400/aram-core/firmwareset"
)

const FamilySRecord = "motorola-s-record-v1"

var (
	ErrNotSRecord       = errors.New("not a Motorola S-record firmware image")
	ErrMalformedSRecord = errors.New("malformed Motorola S-record firmware image")
)

var DefaultLimits = Limits{
	MaxRecords:      1_000_000,
	MaxLineBytes:    520,
	MaxDecodedBytes: 256 << 20,
	MaxAddressSpan:  512 << 20,
}

type Limits struct {
	MaxRecords      int
	MaxLineBytes    int
	MaxDecodedBytes uint64
	MaxAddressSpan  uint64
}

func (l Limits) validate() error {
	if l.MaxRecords <= 0 || l.MaxLineBytes < 10 || l.MaxDecodedBytes == 0 || l.MaxAddressSpan == 0 {
		return fmt.Errorf("Motorola S-record limits must be positive")
	}
	return nil
}

type ParseError struct {
	Line   int
	Offset int64
	Err    error
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("Motorola S-record line %d at offset 0x%x: %v", e.Line, e.Offset, e.Err)
}

func (e *ParseError) Unwrap() error { return e.Err }

// Package describes one structurally validated S-record source. It contains no
// host path or source bytes.
type Package struct {
	Family          string
	PieceIndex      int
	SourceSize      int64
	SourceSHA256    string
	RecordCount     int
	DataRecordCount int
	DataBytes       uint64
	StartAddress    uint32
	EndAddress      uint64
	EntryAddress    uint32
}

type Segment struct {
	Address uint32
	Bytes   []byte
}

func (s Segment) End() uint64 { return uint64(s.Address) + uint64(len(s.Bytes)) }

// Image is the normalized sparse address map carried by an S-record source.
// SHA256 binds segment addresses, lengths, and bytes rather than filling gaps.
type Image struct {
	EntryAddress uint32
	DataBytes    uint64
	SHA256       string
	Segments     []Segment
}

func Inspect(set firmwareset.Set) (Package, error) {
	return InspectWithLimits(set, DefaultLimits)
}

func InspectWithLimits(set firmwareset.Set, limits Limits) (Package, error) {
	if err := limits.validate(); err != nil {
		return Package{}, err
	}
	if set.Len() != 1 {
		return Package{}, fmt.Errorf("%w: S-record package has %d pieces, want 1", ErrNotSRecord, set.Len())
	}
	piece, err := set.Piece(0)
	if err != nil {
		return Package{}, err
	}
	summary, _, err := parsePiece(piece, limits, false)
	if err != nil {
		return Package{}, err
	}
	return Package{
		Family:          FamilySRecord,
		PieceIndex:      piece.Index(),
		SourceSize:      piece.Size(),
		SourceSHA256:    piece.SHA256(),
		RecordCount:     summary.records,
		DataRecordCount: summary.dataRecords,
		DataBytes:       summary.dataBytes,
		StartAddress:    summary.start,
		EndAddress:      summary.end,
		EntryAddress:    summary.entry,
	}, nil
}

func Normalize(set firmwareset.Set, pkg Package) (Image, error) {
	return NormalizeWithLimits(set, pkg, DefaultLimits)
}

func NormalizeWithLimits(set firmwareset.Set, pkg Package, limits Limits) (Image, error) {
	if err := limits.validate(); err != nil {
		return Image{}, err
	}
	if pkg.Family != FamilySRecord || set.Len() != 1 {
		return Image{}, fmt.Errorf("Motorola package metadata does not match firmware set")
	}
	piece, err := set.Piece(pkg.PieceIndex)
	if err != nil {
		return Image{}, fmt.Errorf("Motorola package metadata does not match firmware set")
	}
	if piece.Size() != pkg.SourceSize || piece.SHA256() != pkg.SourceSHA256 {
		return Image{}, fmt.Errorf("Motorola package metadata does not match firmware set")
	}
	summary, records, err := parsePiece(piece, limits, true)
	if err != nil {
		return Image{}, err
	}
	if summary.records != pkg.RecordCount || summary.dataRecords != pkg.DataRecordCount ||
		summary.dataBytes != pkg.DataBytes || summary.start != pkg.StartAddress ||
		summary.end != pkg.EndAddress || summary.entry != pkg.EntryAddress {
		return Image{}, fmt.Errorf("Motorola package structure changed after inspection")
	}

	sort.Slice(records, func(i, j int) bool { return records[i].address < records[j].address })
	segments := make([]Segment, 0, len(records))
	for _, record := range records {
		if len(segments) != 0 && segments[len(segments)-1].End() == uint64(record.address) {
			segments[len(segments)-1].Bytes = append(segments[len(segments)-1].Bytes, record.data...)
			continue
		}
		segments = append(segments, Segment{Address: record.address, Bytes: append([]byte(nil), record.data...)})
	}

	hash := sha256.New()
	var encoded [8]byte
	for _, segment := range segments {
		binary.BigEndian.PutUint32(encoded[:4], segment.Address)
		binary.BigEndian.PutUint32(encoded[4:], uint32(len(segment.Bytes)))
		_, _ = hash.Write(encoded[:])
		_, _ = hash.Write(segment.Bytes)
	}
	return Image{
		EntryAddress: summary.entry,
		DataBytes:    summary.dataBytes,
		SHA256:       hex.EncodeToString(hash.Sum(nil)),
		Segments:     segments,
	}, nil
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
	entry       uint32
	hasData     bool
	hasHeader   bool
	terminated  bool
	countRecord *uint32
	spans       []addressSpan
}

type addressSpan struct {
	start uint32
	end   uint64
	line  int
}

func parsePiece(piece firmwareset.Piece, limits Limits, retainData bool) (parseSummary, []parsedRecord, error) {
	var summary parseSummary
	var retained []parsedRecord
	err := walkLines(piece, limits.MaxLineBytes, func(line []byte, lineNumber int, offset int64) error {
		if summary.terminated {
			return malformed(lineNumber, offset, "record appears after termination")
		}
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
			if summary.hasHeader || summary.hasData {
				return malformed(lineNumber, offset, "header record is duplicated or out of order")
			}
			summary.hasHeader = true
		case '1', '2', '3':
			if len(record.data) == 0 {
				return malformed(lineNumber, offset, "data record is empty")
			}
			end := uint64(record.address) + uint64(len(record.data))
			if end > 1<<32 {
				return malformed(lineNumber, offset, "data record address overflows 32 bits")
			}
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
			summary.spans = append(summary.spans, addressSpan{start: record.address, end: end, line: lineNumber})
			if retainData {
				retained = append(retained, record)
			}
		case '5', '6':
			if len(record.data) != 0 || summary.countRecord != nil {
				return malformed(lineNumber, offset, "invalid or duplicate count record")
			}
			count := record.address
			summary.countRecord = &count
		case '7', '8', '9':
			if len(record.data) != 0 {
				return malformed(lineNumber, offset, "termination record contains data")
			}
			summary.entry = record.address
			summary.terminated = true
		default:
			return malformed(lineNumber, offset, fmt.Sprintf("unsupported record type S%c", record.typ))
		}
		return nil
	})
	if err != nil {
		return parseSummary{}, nil, err
	}
	if !summary.hasHeader || !summary.hasData || !summary.terminated {
		return parseSummary{}, nil, fmt.Errorf("%w: header, data, or termination record is missing", ErrMalformedSRecord)
	}
	if summary.countRecord != nil && uint64(*summary.countRecord) != uint64(summary.dataRecords) {
		return parseSummary{}, nil, fmt.Errorf("%w: count record says %d data records, decoded %d", ErrMalformedSRecord, *summary.countRecord, summary.dataRecords)
	}
	if summary.end-uint64(summary.start) > limits.MaxAddressSpan {
		return parseSummary{}, nil, fmt.Errorf("%w: address span exceeds limit", ErrMalformedSRecord)
	}
	sort.Slice(summary.spans, func(i, j int) bool { return summary.spans[i].start < summary.spans[j].start })
	for index := 1; index < len(summary.spans); index++ {
		if uint64(summary.spans[index].start) < summary.spans[index-1].end {
			return parseSummary{}, nil, fmt.Errorf(
				"%w: data records on lines %d and %d overlap",
				ErrMalformedSRecord, summary.spans[index-1].line, summary.spans[index].line,
			)
		}
	}
	return summary, retained, nil
}

func walkLines(piece firmwareset.Piece, maxLineBytes int, visit func([]byte, int, int64) error) error {
	digest := sha256.New()
	buffer := make([]byte, 64*1024)
	line := make([]byte, 0, maxLineBytes)
	lineNumber := 1
	lineOffset := int64(0)
	for offset := int64(0); offset < piece.Size(); {
		want := min(int64(len(buffer)), piece.Size()-offset)
		count, err := piece.ReadAt(buffer[:int(want)], offset)
		if err != nil {
			return err
		}
		_, _ = digest.Write(buffer[:count])
		for index, value := range buffer[:count] {
			absolute := offset + int64(index)
			if value == '\n' {
				current := line
				if len(current) != 0 && current[len(current)-1] == '\r' {
					current = current[:len(current)-1]
				}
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
		if line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if len(line) == 0 {
			return malformed(lineNumber, lineOffset, "empty final line")
		}
		if err := visit(line, lineNumber, lineOffset); err != nil {
			return err
		}
	}
	if hex.EncodeToString(digest.Sum(nil)) != piece.SHA256() {
		return fmt.Errorf("Motorola S-record source changed after firmware set creation")
	}
	return nil
}

func parseRecord(line []byte, lineNumber int, offset int64) (parsedRecord, error) {
	if len(line) < 10 || line[0] != 'S' || line[1] < '0' || line[1] > '9' || len(line[2:])%2 != 0 {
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
	case '0', '1', '5', '9':
		addressBytes = 2
	case '2', '6', '8':
		addressBytes = 3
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
	return &ParseError{Line: line, Offset: offset, Err: fmt.Errorf("%w: %s", ErrMalformedSRecord, message)}
}

var _ io.ReaderAt = firmwareset.Piece{}
