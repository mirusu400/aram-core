package runtime

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
)

const (
	servicesStateMagic       = "ARAMSVC\x00"
	servicesContainerVersion = uint32(1)
	MaxServicesStateBytes    = uint64(768 << 20)
	maxComponentIDBytes      = 64
)

type stateComponent struct {
	id    string
	value any
}

type serviceComponentSpec struct {
	id     string
	schema uint32
}

// Component schemas are intentionally listed independently even when their
// current versions match. A future component can evolve without forcing an
// unrelated service-state schema change.
var requiredServiceComponents = []serviceComponentSpec{
	{"config", 2},
	{"registry", 2},
	{"clock", 2},
	{"random", 2},
	{"events", 2},
	// input 3 retains future transitions without changing the present held state.
	{"input", 3},
	{"timers", 2},
	{"graphics", 2},
	{"assets", 2},
	{"storage", 2},
	// media 4 preserves the stopped-loop policy and the detached voice's mute.
	{"media", 4},
	{"device", 2},
	// Network 4 also stores machine-local scoreboard records. Network 5 keeps
	// only the unconsumed tail of a local endpoint's written bytes.
	{"network", 5},
	{"replay", 2},
	{"coordinator", 2},
	{"text", 2},
}

// MarshalBinary emits a portable, checksummed component container. Trace is
// deliberately absent because it is observational rather than semantic state.
func (s *Services) MarshalBinary() ([]byte, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: services are nil", ErrInvalidArgument)
	}
	state := s.snapshot(reusePackageData)
	if err := validateServicesState(state); err != nil {
		return nil, fmt.Errorf("validate service state before encoding: %w", err)
	}
	components := []stateComponent{
		{"config", state.Config},
		{"registry", state.Registry},
		{"clock", state.Clock},
		{"random", state.Random},
		{"events", state.Events},
		{"input", state.Input},
		{"timers", state.Timers},
		{"graphics", state.Graphics},
		{"assets", state.Assets},
		{"storage", state.Storage},
		{"media", state.Media},
		{"device", state.Device},
		{"network", state.Network},
		{"replay", state.Replay},
		{"coordinator", state.Coordinator},
		{"text", state.Text},
	}
	var encoder typedStateEncoder
	output := &encoder.output
	output.WriteString(servicesStateMagic)
	writeBinaryU32(output, servicesContainerVersion)
	writeBinaryU32(output, ServicesSchemaVersion)
	writeBinaryU32(output, uint32(len(components)))
	for index, component := range components {
		spec := requiredServiceComponents[index]
		if component.id != spec.id {
			return nil, fmt.Errorf(
				"%w: internal service component order mismatch",
				ErrInvalidState,
			)
		}
		if len(component.id) > maxComponentIDBytes {
			return nil, fmt.Errorf("%w: service component ID exceeds byte limit", ErrLimitExceeded)
		}
		start := output.Len()
		writeBinaryU16(output, uint16(len(component.id)))
		output.WriteString(component.id)
		writeBinaryU32(output, spec.schema)
		// Reserve the size field and fill it after encoding. A package resource
		// can make a single storage component several MiB.
		sizeOffset := output.Len()
		writeBinaryU64(output, 0)
		payload, err := encoder.appendValue(component.value)
		if err != nil {
			return nil, fmt.Errorf("encode service component %q: %w", component.id, err)
		}
		payloadSize := uint64(len(payload))
		if payloadSize > MaxServicesStateBytes-64 || uint64(start) > MaxServicesStateBytes-payloadSize-64 {
			return nil, fmt.Errorf("%w: service state exceeds byte limit", ErrLimitExceeded)
		}
		binary.LittleEndian.PutUint64(output.Bytes()[sizeOffset:], payloadSize)
		digest := sha256.Sum256(payload)
		output.Write(digest[:])
	}
	digest := sha256.Sum256(output.Bytes())
	output.Write(digest[:])
	if uint64(output.Len()) > MaxServicesStateBytes {
		return nil, fmt.Errorf("%w: service state exceeds byte limit", ErrLimitExceeded)
	}
	return output.Bytes(), nil
}

// UnmarshalBinary decodes and validates every required component on an
// isolated candidate before mutating the receiver.
func (s *Services) UnmarshalBinary(data []byte) error {
	_, err := s.UnmarshalBinaryWithNetworkSchema(data)
	return err
}

// UnmarshalBinaryWithNetworkSchema also returns the wire version of the
// network component. KTF uses it to distinguish two historical save layouts.
func (s *Services) UnmarshalBinaryWithNetworkSchema(data []byte) (uint32, error) {
	return s.unmarshalBinary(data, nil)
}

// UnmarshalBinaryChecked runs check against the fully restored candidate
// before committing any services. A VM can validate its references and adjust
// runtime settings through service methods in this transaction. The callback
// must not retain the candidate or its component pointers.
func (s *Services) UnmarshalBinaryChecked(data []byte, check func(*Services) error) error {
	_, err := s.unmarshalBinary(data, check)
	return err
}

func (s *Services) unmarshalBinary(data []byte, check func(*Services) error) (uint32, error) {
	if s == nil {
		return 0, fmt.Errorf("%w: services are nil", ErrInvalidArgument)
	}
	var networkSchema uint32
	state, err := decodeServicesState(data, &networkSchema)
	if err != nil {
		return 0, err
	}
	// The decoder has already detached every byte slice from data. No
	// caller retains state, so the candidate can take its package files.
	if err := s.restore(state, reusePackageData, check); err != nil {
		return 0, err
	}
	return networkSchema, nil
}

func DecodeServicesState(data []byte) (ServicesState, error) {
	state, err := decodeServicesState(data, nil)
	if err != nil {
		return ServicesState{}, err
	}
	if err := validateServicesState(state); err != nil {
		return ServicesState{}, err
	}
	return state, nil
}

// decodeServicesState checks the envelope and decodes components. Callers
// must build the service graph once to validate limits and cross-references.
func decodeServicesState(data []byte, networkSchema *uint32) (ServicesState, error) {
	if uint64(len(data)) > MaxServicesStateBytes {
		return ServicesState{}, fmt.Errorf("%w: service state exceeds byte limit", ErrLimitExceeded)
	}
	minimum := len(servicesStateMagic) + 4 + 4 + 4 + sha256.Size
	if len(data) < minimum {
		return ServicesState{}, fmt.Errorf("%w: truncated service state", ErrInvalidState)
	}
	payload := data[:len(data)-sha256.Size]
	expected := data[len(payload):]
	actual := sha256.Sum256(payload)
	if subtle.ConstantTimeCompare(expected, actual[:]) != 1 {
		return ServicesState{}, fmt.Errorf("%w: service state checksum mismatch", ErrInvalidState)
	}
	decoder := binaryStateDecoder{reader: bytes.NewBuffer(payload)}
	if magic := decoder.bytes(len(servicesStateMagic)); string(magic) != servicesStateMagic {
		return ServicesState{}, decoder.fail("magic mismatch")
	}
	if version := decoder.u32(); version != servicesContainerVersion {
		return ServicesState{}, decoder.fail(
			fmt.Sprintf("unsupported container version %d", version),
		)
	}
	schema := decoder.u32()
	if schema != ServicesSchemaVersion {
		return ServicesState{}, decoder.fail(
			fmt.Sprintf("unsupported services schema %d", schema),
		)
	}
	count := decoder.u32()
	if count != uint32(len(requiredServiceComponents)) {
		return ServicesState{}, decoder.fail(
			fmt.Sprintf("component count %d", count),
		)
	}
	state := ServicesState{Schema: schema}
	for index, expected := range requiredServiceComponents {
		idLength := decoder.u16()
		if idLength == 0 || idLength > maxComponentIDBytes {
			return ServicesState{}, decoder.fail(
				fmt.Sprintf("invalid component ID length at %d", index),
			)
		}
		id := string(decoder.bytes(int(idLength)))
		version := decoder.u32()
		size := decoder.u64()
		if decoder.err != nil {
			return ServicesState{}, decoder.err
		}
		if id != expected.id {
			return ServicesState{}, decoder.fail(
				fmt.Sprintf("component %d is %q, want %q", index, id, expected.id),
			)
		}
		legacyNetwork := id == "network" && version >= 2 && version <= 4
		legacyMedia := id == "media" && version == 3
		legacyInput := id == "input" && version == 2
		if version != expected.schema && !legacyNetwork && !legacyMedia && !legacyInput {
			return ServicesState{}, decoder.fail(
				fmt.Sprintf("component %q schema %d", id, version),
			)
		}
		if size > MaxServicesStateBytes || size > uint64(decoder.reader.Len()) ||
			size > uint64(maxIntValue()) {
			return ServicesState{}, decoder.fail(
				fmt.Sprintf("component %q has invalid size %d", id, size),
			)
		}
		componentPayload := decoder.bytes(int(size))
		componentDigest := decoder.bytes(sha256.Size)
		if decoder.err != nil {
			return ServicesState{}, decoder.err
		}
		digest := sha256.Sum256(componentPayload)
		if subtle.ConstantTimeCompare(componentDigest, digest[:]) != 1 {
			return ServicesState{}, decoder.fail(
				fmt.Sprintf("component %q checksum mismatch", id),
			)
		}
		var target any
		switch id {
		case "config":
			target = &state.Config
		case "registry":
			target = &state.Registry
		case "clock":
			target = &state.Clock
		case "random":
			target = &state.Random
		case "events":
			target = &state.Events
		case "input":
			if legacyInput {
				var err error
				state.Input, err = decodeLegacyInputState(componentPayload)
				if err != nil {
					return ServicesState{}, decoder.fail(fmt.Sprintf("decode legacy input: %v", err))
				}
				continue
			}
			target = &state.Input
		case "timers":
			target = &state.Timers
		case "graphics":
			target = &state.Graphics
		case "assets":
			target = &state.Assets
		case "storage":
			target = &state.Storage
		case "media":
			if legacyMedia {
				var err error
				state.Media, err = decodeLegacyMediaState(componentPayload)
				if err != nil {
					return ServicesState{}, decoder.fail(fmt.Sprintf("decode legacy media: %v", err))
				}
				continue
			}
			target = &state.Media
		case "device":
			target = &state.Device
		case "network":
			if networkSchema != nil {
				*networkSchema = version
			}
			if legacyNetwork {
				var err error
				state.Network, err = decodeLegacyNetworkState(version, componentPayload)
				if err != nil {
					return ServicesState{}, decoder.fail(fmt.Sprintf("decode legacy network: %v", err))
				}
				continue
			}
			target = &state.Network
		case "replay":
			target = &state.Replay
		case "coordinator":
			target = &state.Coordinator
		case "text":
			target = &state.Text
		default:
			return ServicesState{}, decoder.fail("unknown required component")
		}
		if err := decodeStateValue(componentPayload, target); err != nil {
			return ServicesState{}, decoder.fail(
				fmt.Sprintf("decode component %q: %v", id, err),
			)
		}
	}
	if decoder.err != nil {
		return ServicesState{}, decoder.err
	}
	if decoder.reader.Len() != 0 {
		return ServicesState{}, decoder.fail(
			fmt.Sprintf("%d trailing payload bytes", decoder.reader.Len()),
		)
	}
	return state, nil
}

type binaryStateDecoder struct {
	reader *bytes.Buffer
	offset uint64
	err    error
}

// bytes borrows the input during decoding. Copy any retained byte slices
// when building the decoded value.
func (d *binaryStateDecoder) bytes(size int) []byte {
	if d.err != nil || size < 0 || size > d.reader.Len() {
		if d.err == nil {
			d.err = d.fail("truncated data")
		}
		return nil
	}
	d.offset += uint64(size)
	return d.reader.Next(size)[:size:size]
}

func (d *binaryStateDecoder) u16() uint16 {
	data := d.bytes(2)
	if len(data) != 2 {
		return 0
	}
	return binary.LittleEndian.Uint16(data)
}

func (d *binaryStateDecoder) u32() uint32 {
	data := d.bytes(4)
	if len(data) != 4 {
		return 0
	}
	return binary.LittleEndian.Uint32(data)
}

func (d *binaryStateDecoder) u64() uint64 {
	data := d.bytes(8)
	if len(data) != 8 {
		return 0
	}
	return binary.LittleEndian.Uint64(data)
}

func (d *binaryStateDecoder) fail(reason string) error {
	return fmt.Errorf(
		"%w: service state at offset 0x%x: %s",
		ErrInvalidState,
		d.offset,
		reason,
	)
}

func writeBinaryU16(output *bytes.Buffer, value uint16) {
	var encoded [2]byte
	binary.LittleEndian.PutUint16(encoded[:], value)
	output.Write(encoded[:])
}

func writeBinaryU32(output *bytes.Buffer, value uint32) {
	var encoded [4]byte
	binary.LittleEndian.PutUint32(encoded[:], value)
	output.Write(encoded[:])
}

func writeBinaryU64(output *bytes.Buffer, value uint64) {
	var encoded [8]byte
	binary.LittleEndian.PutUint64(encoded[:], value)
	output.Write(encoded[:])
}

func maxIntValue() int {
	return int(^uint(0) >> 1)
}
