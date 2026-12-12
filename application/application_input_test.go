package application

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader"
)

type countingApplicationReader struct {
	*bytes.Reader
	read int
}

func (r *countingApplicationReader) ReadAt(dst []byte, offset int64) (int, error) {
	n, err := r.Reader.ReadAt(dst, offset)
	r.read += n
	return n, err
}

func TestFactorySharesOneSourceReadAcrossProbes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		data   []byte
		format loader.Kind
	}{
		{"J2ME", syntheticSKVMZIP(t, syntheticJ2MEFiles(t)), loader.KindJava},
		{"SKVM", syntheticSKVMPackage(t), loader.KindJava},
		{"EADS", syntheticEADS(), loader.KindEADS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &countingApplicationReader{Reader: bytes.NewReader(tc.data)}
			hash := sha256.Sum256(tc.data)
			source := machinecore.Source{Name: tc.name, ReaderAt: reader, Size: int64(len(tc.data)), Format: string(tc.format), SHA256: strings.ToUpper(hex.EncodeToString(hash[:]))}
			machine, err := NewFactory().Create(t.Context(), source)
			check(t, err)
			check(t, machine.Close())
			if reader.read != len(tc.data) {
				t.Fatalf("read %d bytes from a %d-byte source", reader.read, len(tc.data))
			}
			source.SHA256 = strings.Repeat("0", 64)
			if _, err := NewFactory().Create(t.Context(), source); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
				t.Fatalf("hash mismatch error = %v", err)
			}
		})
	}
}

func TestApplicationInputBounds(t *testing.T) {
	factory := NewFactory()
	source := machinecore.Source{Name: "oversized", ReaderAt: panicReaderAt{}, Size: maxApplicationSize + 1}
	if _, err := factory.Create(t.Context(), source); err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("oversized input = %v", err)
	}
	source = machinecore.Source{Name: "short", ReaderAt: bytes.NewReader([]byte{1, 2, 3}), Size: 4}
	if _, err := factory.Create(t.Context(), source); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short input = %v", err)
	}
}
