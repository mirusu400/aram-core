package wipi

import (
	"encoding/binary"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	wipicatalog "github.com/mirusu400/aram-core/wipi"
)

func (r *Runtime) breakDownTime(pointer uint32) (guest.WIPIReturn, bool, error) {
	seconds := uint64(r.Services.Clock.WallMillis() / 1000)
	if pointer != 0 {
		low, err := r.ReadU32(pointer)
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		high, err := r.ReadU32(pointer + 4)
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		seconds = uint64(low) | uint64(high)<<32
	}
	fields := timeFields(seconds)
	return guest.WIPIReturn{Low: wipicatalog.BrokenDownTimeAddress}, true,
		r.CPU.WriteMemory(wipicatalog.BrokenDownTimeAddress, fields[:])
}

func timeFields(seconds uint64) [36]byte {
	value := time.Unix(int64(seconds), 0).UTC()
	yearDay := value.YearDay() - 1
	weekDay := int(value.Weekday())
	fields := [...]int32{
		int32(value.Second()),
		int32(value.Minute()),
		int32(value.Hour()),
		int32(value.Day()),
		int32(value.Month() - 1),
		int32(value.Year() - 1900),
		int32(weekDay),
		int32(yearDay),
		0,
	}
	var encoded [9 * 4]byte
	for index, field := range fields {
		binary.LittleEndian.PutUint32(encoded[index*4:], uint32(field))
	}
	return encoded
}

func (r *Runtime) mktime(pointer uint32) (guest.WIPIReturn, bool, error) {
	var encoded [9 * 4]byte
	if err := r.CPU.ReadMemory(pointer, encoded[:]); err != nil {
		return guest.WIPIReturn{}, true, err
	}
	field := func(index int) int {
		return int(int32(binary.LittleEndian.Uint32(encoded[index*4:])))
	}
	value := time.Date(
		field(5)+1900,
		time.Month(field(4)+1),
		field(3),
		field(2),
		field(1),
		field(0),
		0,
		time.UTC,
	).Unix()
	return wipiU64(uint64(value)), true, nil
}
