package loader

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const MarkerLimit = 64

type Kind string

const (
	KindUnknown  Kind = "unknown"
	KindDAT      Kind = "wipi-dat"
	KindABHS     Kind = "abhs"
	KindEADS     Kind = "eads"
	KindELF      Kind = "elf"
	KindJava     Kind = "java-archive"
	KindKTF      Kind = "ktf-wipi"
	KindRaptor   Kind = "raptor-wipi-c"
	KindDAF      Kind = "skt-wipi-c"
	KindGNEX     Kind = "gnex-sgs"
	KindBREW     Kind = "brew-package"
	KindWBIN     Kind = "samsung-wbin"
	KindWBT      Kind = "samsung-wbt"
	KindFont     Kind = "samsung-font"
	KindPXO      Kind = "lg-pxo1"
	KindSRecord  Kind = "motorola-s-record"
	KindSHX      Kind = "motorola-p2k-shx"
	KindFirmware Kind = "firmware-image"
)

type Marker struct {
	Magic  string `json:"magic"`
	Offset int64  `json:"offset"`
}

type OffsetError struct {
	Offset int64
	Op     string
	Err    error
}

func (e *OffsetError) Error() string {
	return fmt.Sprintf("%s at offset 0x%x: %v", e.Op, e.Offset, e.Err)
}

func (e *OffsetError) Unwrap() error {
	return e.Err
}

type Report struct {
	Path    string   `json:"path"`
	Size    int64    `json:"size"`
	SHA256  string   `json:"sha256"`
	Kind    Kind     `json:"kind"`
	Markers []Marker `json:"markers,omitempty"`
}

func (r Report) JSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func InspectFile(path string) (Report, error) {
	file, err := os.Open(path)
	if err != nil {
		return Report{}, fmt.Errorf("open %q: %w", path, err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return Report{}, fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Report{}, fmt.Errorf("%q is not a regular file", path)
	}

	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	report, err := Inspect(absolute, file, info.Size())
	if err != nil {
		return Report{}, fmt.Errorf("inspect %q: %w", path, err)
	}
	return report, nil
}

func InspectBytes(name string, data []byte) (Report, error) {
	return Inspect(name, bytes.NewReader(data), int64(len(data)))
}

// Inspect identifies and hashes a bounded byte source without assuming that it
// is backed by a normal filesystem path. It reads exactly size bytes.
func Inspect(name string, reader io.ReaderAt, size int64) (Report, error) {
	if reader == nil {
		return Report{}, fmt.Errorf("inspect: reader is nil")
	}
	if size < 0 {
		return Report{}, fmt.Errorf("inspect: negative size %d", size)
	}

	hash := sha256.New()
	var (
		first   []byte
		carry   int
		offset  int64
		markers []Marker
	)
	// Preserve the last three bytes in front of each new read to recognize
	// split four-byte markers. Only new bytes contribute to the digest.
	block := min(size, 1024*1024)
	buffer := make([]byte, int(block)+3)
	for offset < size {
		want := min(block, size-offset)
		payload := buffer[carry : carry+int(want)]
		count, readErr := reader.ReadAt(payload, offset)
		if count > 0 {
			chunk := buffer[:carry+count]
			if _, err := hash.Write(payload[:count]); err != nil {
				return Report{}, &OffsetError{Offset: offset, Op: "hash", Err: err}
			}
			if len(first) < 64 {
				needed := min(64-len(first), count)
				first = append(first, payload[:needed]...)
			}
			base := offset - int64(carry)
			markers = appendMarkers(markers, chunk, base)
			carry = min(3, len(chunk))
			copy(buffer[:carry], chunk[len(chunk)-carry:])
			offset += int64(count)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) && offset == size {
				break
			}
			if errors.Is(readErr, io.EOF) {
				readErr = io.ErrUnexpectedEOF
			}
			return Report{}, &OffsetError{Offset: offset, Op: "read", Err: readErr}
		}
		if count == 0 {
			return Report{}, &OffsetError{Offset: offset, Op: "read", Err: io.ErrNoProgress}
		}
	}

	return Report{
		Path:    name,
		Size:    size,
		SHA256:  hex.EncodeToString(hash.Sum(nil)),
		Kind:    detectKind(name, first, markers),
		Markers: markers,
	}, nil
}

func appendMarkers(markers []Marker, data []byte, base int64) []Marker {
	if len(markers) >= MarkerLimit {
		return markers
	}
	for position := 0; position+4 <= len(data) && len(markers) < MarkerLimit; position++ {
		var magic string
		switch string(data[position : position+4]) {
		case "ABHS":
			magic = "ABHS"
		case "EADS":
			magic = "EADS"
		default:
			continue
		}
		absolute := base + int64(position)
		if absolute >= 0 && !hasMarker(markers, magic, absolute) {
			markers = append(markers, Marker{Magic: magic, Offset: absolute})
		}
	}
	return markers
}

func hasMarker(markers []Marker, magic string, offset int64) bool {
	for _, marker := range markers {
		if marker.Magic == magic && marker.Offset == offset {
			return true
		}
	}
	return false
}

func detectKind(path string, first []byte, markers []Marker) Kind {
	switch {
	case bytes.HasPrefix(first, []byte("ABHS")):
		return KindABHS
	case bytes.HasPrefix(first, []byte("EADS")):
		return KindEADS
	case bytes.HasPrefix(first, []byte{0x7f, 'E', 'L', 'F'}):
		return KindELF
	case bytes.HasPrefix(first, []byte("PXO1")):
		return KindPXO
	case bytes.HasPrefix(first, []byte("P2K Superfile")):
		return KindSHX
	case looksLikeSRecord(first):
		return KindSRecord
	case bytes.HasPrefix(first, []byte{'P', 'K', 3, 4}):
		return KindJava
	}

	switch strings.ToLower(filepath.Ext(path)) {
	case ".dat":
		return KindDAT
	case ".wbin":
		return KindWBIN
	case ".wbt":
		return KindWBT
	case ".fnt":
		return KindFont
	case ".jar":
		return KindJava
	case ".sgs":
		return KindGNEX
	case ".s19", ".s28", ".s37", ".srec", ".mot", ".m0":
		return KindSRecord
	case ".shx":
		return KindSHX
	case ".bin", ".rom", ".img", ".mbn":
		return KindFirmware
	}
	for _, marker := range markers {
		switch marker.Magic {
		case "ABHS":
			return KindABHS
		case "EADS":
			return KindEADS
		}
	}
	return KindUnknown
}

func looksLikeSRecord(first []byte) bool {
	if len(first) < 4 || first[0] != 'S' || first[1] < '0' || first[1] > '9' {
		return false
	}
	for _, value := range first[2:4] {
		if !('0' <= value && value <= '9') && !('A' <= value && value <= 'F') &&
			!('a' <= value && value <= 'f') {
			return false
		}
	}
	return true
}
