package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader"
	"github.com/mirusu400/aram-core/loader/gnex"
	"github.com/mirusu400/aram-core/loader/ktf"
	"github.com/mirusu400/aram-core/loader/raptor"
)

// applicationInput belongs to one Create or Load. All probes see the same
// bounded bytes and digest. Machines keep the original Source reader, so this
// buffer and any rejected packages can be collected after dispatch.
type applicationInput struct {
	source    machinecore.Source
	data      []byte
	ktf       packageProbe[ktf.Package]
	raptor    packageProbe[raptor.Package]
	container packageProbe[loader.Container]
	gnex      packageProbe[gnex.Package]
}

func (in *applicationInput) read(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if in.data != nil {
		return nil
	}
	source := in.source
	if err := source.Validate(); err != nil {
		return fmt.Errorf("load application: %w", err)
	}
	if source.Size > maxApplicationSize {
		return fmt.Errorf("load %q: source size %d exceeds limit", source.Name, source.Size)
	}
	data := make([]byte, int(source.Size))
	n, err := source.ReaderAt.ReadAt(data, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read application at offset 0x%x: %w", n, err)
	}
	if n != len(data) {
		return fmt.Errorf("read application at offset 0x%x: %w", n, io.ErrUnexpectedEOF)
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if source.SHA256 != "" && !strings.EqualFold(source.SHA256, actual) {
		return fmt.Errorf("load %q: SHA-256 mismatch: expected %s, got %s", source.Name, source.SHA256, actual)
	}
	in.source.SHA256 = actual
	in.data = data
	return nil
}

// A format can be probed first for precedence and later for loading. Retain
// the result (including a diagnostic) only for this synchronous dispatch.
type packageProbe[T any] struct {
	checked bool
	value   T
	err     error
}

func (p *packageProbe[T]) inspect(data []byte, inspect func([]byte) (T, error)) (T, error) {
	if !p.checked {
		p.value, p.err = inspect(data)
		p.checked = true
	}
	return p.value, p.err
}
