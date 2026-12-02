package system

import (
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
)

func testQualcommGPIOKeypadProfile() QualcommGPIOKeypadProfile {
	return QualcommGPIOKeypadProfile{
		Columns: []uint8{0, 1, 3},
		Rows: []QualcommGPIOKeypadRowProfile{
			{OutputOffset: 0x08, OutputMask: 0x00000400},
			{OutputOffset: 0x08, OutputMask: 0x00000800},
			{OutputOffset: 0x10, OutputMask: 0x00200000},
		},
		Keys: []QualcommGPIOKeyProfile{
			{ID: "digit-1", Row: 1, Column: 1},
			{ID: "power", Row: 2, Column: 2},
		},
	}
}

func testInterruptingQualcommGPIOKeypadProfile() QualcommGPIOKeypadProfile {
	return QualcommGPIOKeypadProfile{
		Columns: []uint8{0},
		Rows: []QualcommGPIOKeypadRowProfile{{
			OutputOffset: 0x08,
			OutputMask:   1,
		}},
		Keys: []QualcommGPIOKeyProfile{{ID: "hold", Row: 0, Column: 0}},
		InterruptGroups: []QualcommGPIOInterruptGroupProfile{{
			ClearOffset: 0x0594, EnableOffset: 0x05a8,
			DetectOffset: 0x05bc, PolarityOffset: 0x05d0, StatusOffset: 0x05e4,
			InterruptSource: 5, UseVectoredController: true,
		}},
		ColumnInterrupts: []QualcommGPIOKeypadColumnInterruptProfile{{
			Column: 0, Group: 0, Mask: 1 << 7,
		}},
	}
}

func TestQualcommGPIOKeypadFollowsFirmwareRowSelection(t *testing.T) {
	keypad, err := NewQualcommGPIOKeypad(testQualcommGPIOKeypadProfile())
	check(t, err)
	if got := keypad.InputStatus(0x1f); got != 0x1f {
		t.Fatalf("idle keypad status = %#x", got)
	}
	check(t, keypad.SetKey("digit-1", true))

	// The firmware's pre-scan drives every row high. A pressed key therefore
	// pulls its column input low before the row-by-row scan begins.
	keypad.ObserveGPIOWrite(0x08, 0x00000c00)
	keypad.ObserveGPIOWrite(0x10, 0x00200000)
	if got := keypad.InputStatus(0x1f); got != 0x1d {
		t.Fatalf("pre-scan keypad status = %#x, want column 1 low", got)
	}

	// Row 0 selected: the row-1 key must disappear.
	keypad.ObserveGPIOWrite(0x08, 0x00000400)
	keypad.ObserveGPIOWrite(0x10, 0)
	if got := keypad.InputStatus(0x1f); got != 0x1f {
		t.Fatalf("unselected row keypad status = %#x", got)
	}

	// Row 1 selected: the same host key now drives column 1 low.
	keypad.ObserveGPIOWrite(0x08, 0x00000800)
	if got := keypad.InputStatus(0x1f); got != 0x1d {
		t.Fatalf("selected row keypad status = %#x", got)
	}
	check(t, keypad.SetKey("digit-1", false))
	if got := keypad.InputStatus(0x1f); got != 0x1f {
		t.Fatalf("released keypad status = %#x", got)
	}
	if err := keypad.SetKey("missing", true); !errors.Is(err, ErrQualcommGPIOKeypad) {
		t.Fatalf("unknown key error = %v", err)
	}
}

func TestQualcommGPIOKeypadIntegratesWithGPIOWritesAndPrimaryInputs(t *testing.T) {
	keypad, err := NewQualcommGPIOKeypad(testQualcommGPIOKeypadProfile())
	check(t, err)
	primary, err := NewQualcommPrimaryClockControl(QualcommPrimaryClockConfig{
		Status: 0x1f, InputMask: 0x1f,
	})
	check(t, err)
	interrupt := NewQualcommInterruptController(nil)
	check(t, primary.AttachGPIOKeypad(keypad))
	check(t, interrupt.AttachGPIOWriteObserver(keypad))
	check(t, keypad.SetMatrixKey(2, 2, true))
	check(t, interrupt.Write(qualcommGPIOInterruptClear4Offset, Width32, 0x00200000))
	value, err := primary.Read(qualcommPrimaryGPIOInputOffset, Width32)
	if err != nil || value != 0x17 {
		t.Fatalf("wired primary input status = %#x error %v", value, err)
	}

	state, err := primary.SaveState()
	check(t, err)
	restoredKeypad, _ := NewQualcommGPIOKeypad(testQualcommGPIOKeypadProfile())
	restoredPrimary, _ := NewQualcommPrimaryClockControl(QualcommPrimaryClockConfig{
		Status: 0x1f, InputMask: 0x1f,
	})
	check(t, restoredPrimary.AttachGPIOKeypad(restoredKeypad))
	check(t, restoredPrimary.LoadState(state))
	if got := restoredPrimary.InputStatus(); got != 0x17 {
		t.Fatalf("restored keypad input status = %#x", got)
	}
	check(t, restoredPrimary.Reset())
	if got := restoredPrimary.InputStatus(); got != 0x1f {
		t.Fatalf("reset keypad input status = %#x", got)
	}
}

func TestQualcommGPIOKeypadPulsesHeldLevelAgainOnlyWhenFirmwareReenablesIt(t *testing.T) {
	keypad, err := NewQualcommGPIOKeypad(testInterruptingQualcommGPIOKeypadProfile())
	check(t, err)
	vectored, err := NewQualcommVectoredInterruptController(QualcommVectoredInterruptConfig{
		SourceCount: 8, Bank0Sources: 4,
	}, nil)
	check(t, err)
	check(t, keypad.AttachInterruptControllers(nil, vectored))
	check(t, vectored.Write(qualcommVICEnable1Offset, Width32, 1<<1))
	if handled, err := keypad.writePrimaryGPIORegister(0x05a8, 1<<7); err != nil || !handled {
		t.Fatalf("enable GPIO level interrupt: handled=%t error=%v", handled, err)
	}
	check(t, keypad.SetKey("hold", true))
	if got := vectored.PendingStatusBanks(); got != [2]uint32{0, 1 << 1} {
		t.Fatalf("initial GPIO aggregate pulse = %#v", got)
	}
	if status, handled := keypad.readPrimaryGPIORegister(0x05e4); !handled || status != 1<<7 {
		t.Fatalf("initial GPIO group status = %#x, handled=%t", status, handled)
	}

	// The ISR clears the subinterrupt and the VIC pulse. A held low-level line
	// must not immediately reassert while it remains enabled.
	if handled, err := keypad.writePrimaryGPIORegister(0x0594, 1<<7); err != nil || !handled {
		t.Fatalf("clear GPIO group: handled=%t error=%v", handled, err)
	}
	check(t, vectored.Write(qualcommVICAcknowledge1Offset, Width32, 1<<1))
	if got := vectored.PendingStatusBanks(); got != [2]uint32{} {
		t.Fatalf("cleared aggregate pulse = %#v", got)
	}
	if handled, err := keypad.writePrimaryGPIORegister(0x05a8, 1<<7); err != nil || !handled {
		t.Fatalf("rewrite enabled GPIO level: handled=%t error=%v", handled, err)
	}
	if status, _ := keypad.readPrimaryGPIORegister(0x05e4); status != 0 {
		t.Fatalf("enabled held level relatched without mask transition: %#x", status)
	}

	// W770 masks its keypad GPIOs during the debounce timer. Re-enabling the
	// still-held level creates exactly one new wakeup for the next scan.
	_, _ = keypad.writePrimaryGPIORegister(0x05a8, 0)
	if handled, err := keypad.writePrimaryGPIORegister(0x05a8, 1<<7); err != nil || !handled {
		t.Fatalf("re-enable held GPIO level: handled=%t error=%v", handled, err)
	}
	if status, _ := keypad.readPrimaryGPIORegister(0x05e4); status != 1<<7 {
		t.Fatalf("re-enabled held GPIO status = %#x", status)
	}
	if got := vectored.PendingStatusBanks(); got != [2]uint32{0, 1 << 1} {
		t.Fatalf("re-enabled GPIO aggregate pulse = %#v", got)
	}

	// Edge-configured lines do not synthesize another transition merely from
	// masking and unmasking while the electrical level is unchanged.
	_, _ = keypad.writePrimaryGPIORegister(0x0594, 1<<7)
	_ = vectored.Write(qualcommVICAcknowledge1Offset, Width32, 1<<1)
	_, _ = keypad.writePrimaryGPIORegister(0x05a8, 0)
	_, _ = keypad.writePrimaryGPIORegister(0x05bc, 1<<7)
	_, _ = keypad.writePrimaryGPIORegister(0x05a8, 1<<7)
	if status, _ := keypad.readPrimaryGPIORegister(0x05e4); status != 0 {
		t.Fatalf("edge-configured held GPIO relatched = %#x", status)
	}
}

func TestSCHW340KeySenseUsesOneLineAcrossMatrixColumns(t *testing.T) {
	board := SCHW340DC18BoardProfile()
	keypad, err := NewQualcommGPIOKeypad(*board.Keypad)
	check(t, err)
	vic, err := NewQualcommVectoredInterruptController(*board.VectoredInterrupt, nil)
	check(t, err)
	check(t, keypad.AttachInterruptControllers(nil, vic))
	write := func(offset, value uint32) {
		t.Helper()
		handled, err := keypad.writePrimaryGPIORegister(offset, value)
		check(t, err)
		if !handled {
			t.Fatalf("key-sense register %#x was not handled", offset)
		}
	}
	expectStatus := func(want uint32) {
		t.Helper()
		if got, handled := keypad.readPrimaryGPIORegister(0x584); !handled || got != want {
			t.Fatalf("key-sense status %#x, want %#x", got, want)
		}
	}
	write(0x580, 2) // High polarity.
	write(0x57c, 2) // Edge detection.
	write(0x578, 2)
	check(t, keypad.SetKey("digit-1", true))
	expectStatus(2)
	saved, err := keypad.SaveState()
	check(t, err)
	write(0x574, 2)
	check(t, keypad.SetKey("digit-2", true))
	check(t, keypad.SetKey("digit-1", false))
	expectStatus(0)
	keypad.ObserveGPIOBankWrite(QualcommGPIOOutputSecondaryClock, 0x400, 0x400)
	if got := keypad.InputStatus(0x1f); got != 0x1d {
		t.Fatalf("sensed columns %#x with only digit-2 held, want %#x", got, 0x1d)
	}
	check(t, keypad.SetKey("digit-2", false))
	expectStatus(0)
	check(t, keypad.SetKey("digit-3", true))
	expectStatus(2)
	check(t, keypad.LoadState(saved))
	expectStatus(2)
	write(0x574, 2)
	check(t, keypad.SetKey("digit-2", true))
	expectStatus(0) // Digit-1 was restored held.
}

func TestQualcommGPIOKeypadInterruptStateRoundTripsAndLegacyStateStaysV1(t *testing.T) {
	profile := testInterruptingQualcommGPIOKeypadProfile()
	keypad, err := NewQualcommGPIOKeypad(profile)
	check(t, err)
	vectored, _ := NewQualcommVectoredInterruptController(QualcommVectoredInterruptConfig{
		SourceCount: 8, Bank0Sources: 4,
	}, nil)
	check(t, keypad.AttachInterruptControllers(nil, vectored))
	_, _ = keypad.writePrimaryGPIORegister(0x05bc, 0x55)
	_, _ = keypad.writePrimaryGPIORegister(0x05d0, 0x20)
	_, _ = keypad.writePrimaryGPIORegister(0x05a8, 1<<7)
	keypad.ObserveGPIOWrite(0x08, 1)
	check(t, keypad.SetKey("hold", true))
	state, err := keypad.SaveState()
	check(t, err)
	if version := binary.LittleEndian.Uint32(state[4:8]); version != 2 {
		t.Fatalf("interrupting keypad state version = %d", version)
	}

	restored, _ := NewQualcommGPIOKeypad(profile)
	check(t, restored.LoadState(state))
	for offset, want := range map[uint32]uint32{
		0x05a8: 1 << 7,
		0x05bc: 0x55,
		0x05d0: 0x20,
		0x05e4: 1 << 7,
	} {
		if got, handled := restored.readPrimaryGPIORegister(offset); !handled || got != want {
			t.Fatalf("restored GPIO register 0x%x = %#x, handled=%t, want %#x", offset, got, handled, want)
		}
	}
	if got := restored.InputStatus(1); got != 0 {
		t.Fatalf("restored held matrix input = %#x", got)
	}
	restoredState, _ := restored.SaveState()
	if !reflect.DeepEqual(restoredState, state) {
		t.Fatal("restored interrupting keypad state changed on re-save")
	}
	invalidStatus := append([]byte(nil), state...)
	binary.LittleEndian.PutUint32(invalidStatus[len(invalidStatus)-4:], 1)
	if err := restored.LoadState(invalidStatus); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("accepted unprofiled GPIO pending bit: %v", err)
	}

	legacy, _ := NewQualcommGPIOKeypad(testQualcommGPIOKeypadProfile())
	legacyState, _ := legacy.SaveState()
	if version := binary.LittleEndian.Uint32(legacyState[4:8]); version != 1 {
		t.Fatalf("non-interrupting keypad state version = %d", version)
	}
}

func TestQualcommGPIOKeypadInterruptControllerAttachmentIsAtomic(t *testing.T) {
	profile := testInterruptingQualcommGPIOKeypadProfile()
	profile.InterruptGroups[0].UseVectoredController = false
	profile.InterruptGroups = append(profile.InterruptGroups, QualcommGPIOInterruptGroupProfile{
		ClearOffset: 0x0598, EnableOffset: 0x05ac,
		DetectOffset: 0x05c0, PolarityOffset: 0x05d4, StatusOffset: 0x05e8,
		InterruptSource: 5, UseVectoredController: true,
	})
	keypad, err := NewQualcommGPIOKeypad(profile)
	check(t, err)
	legacy := NewQualcommInterruptController(nil)
	if err := keypad.AttachInterruptControllers(legacy, nil); !errors.Is(err, ErrQualcommGPIOKeypad) {
		t.Fatalf("missing controller attachment error = %v", err)
	}
	vectored, _ := NewQualcommVectoredInterruptController(QualcommVectoredInterruptConfig{
		SourceCount: 8, Bank0Sources: 4,
	}, nil)
	if err := keypad.AttachInterruptControllers(legacy, vectored); err != nil {
		t.Fatalf("retry after failed attachment: %v", err)
	}
}

func TestQualcommGPIOKeypadRejectsInvalidProfilesAndState(t *testing.T) {
	for _, profile := range []QualcommGPIOKeypadProfile{
		{},
		{Columns: []uint8{0, 0}, Rows: []QualcommGPIOKeypadRowProfile{{OutputOffset: 8, OutputMask: 1}}},
		{Columns: []uint8{32}, Rows: []QualcommGPIOKeypadRowProfile{{OutputOffset: 8, OutputMask: 1}}},
		{Columns: []uint8{0}, Rows: []QualcommGPIOKeypadRowProfile{{OutputOffset: 3, OutputMask: 1}}},
		{Columns: []uint8{0}, Rows: []QualcommGPIOKeypadRowProfile{{OutputOffset: 8}}},
		{
			Columns: []uint8{0},
			Rows:    []QualcommGPIOKeypadRowProfile{{OutputOffset: 8, OutputMask: 1}},
			Keys:    []QualcommGPIOKeyProfile{{ID: "bad-row", Row: 1, Column: 0}},
		},
		{
			Columns: []uint8{0},
			Rows:    []QualcommGPIOKeypadRowProfile{{OutputOffset: 8, OutputMask: 1}},
			Keys: []QualcommGPIOKeyProfile{
				{ID: "same", Row: 0, Column: 0},
				{ID: "same", Row: 0, Column: 0},
			},
		},
	} {
		if _, err := NewQualcommGPIOKeypad(profile); err == nil {
			t.Fatalf("accepted invalid keypad profile %#v", profile)
		}
	}

	keypad, _ := NewQualcommGPIOKeypad(testQualcommGPIOKeypadProfile())
	state, _ := keypad.SaveState()
	if err := keypad.LoadState(state[:len(state)-1]); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("truncated keypad state error = %v", err)
	}
	mismatchProfile := testQualcommGPIOKeypadProfile()
	mismatchProfile.Rows[0].OutputMask = 0x4000
	mismatch, _ := NewQualcommGPIOKeypad(mismatchProfile)
	if err := mismatch.LoadState(state); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("mismatched keypad state error = %v", err)
	}
}

func TestQualcommGPIOKeypadStateIgnoresHostAliasesAndSafelyMigratesLegacyFingerprint(t *testing.T) {
	profile := testQualcommGPIOKeypadProfile()
	keypad, err := NewQualcommGPIOKeypad(profile)
	check(t, err)
	state, err := keypad.SaveState()
	check(t, err)

	aliasedProfile := profile
	aliasedProfile.Keys = append(
		append([]QualcommGPIOKeyProfile(nil), profile.Keys...),
		QualcommGPIOKeyProfile{ID: "alias", Row: 1, Column: 0},
	)
	aliased, err := NewQualcommGPIOKeypad(aliasedProfile)
	check(t, err)
	if err := aliased.LoadState(state); err != nil {
		t.Fatalf("host alias changed electrical state contract: %v", err)
	}

	legacyState := append([]byte(nil), state...)
	legacyState[8] ^= 0xff
	if err := aliased.LoadState(legacyState); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("strict load accepted legacy fingerprint: %v", err)
	}
	if err := aliased.LoadStateSubset(legacyState); err != nil {
		t.Fatalf("subset load rejected released legacy keypad state: %v", err)
	}

	heldLegacyState := append([]byte(nil), legacyState...)
	heldLegacyState[len(heldLegacyState)-1] = 1
	if err := aliased.LoadStateSubset(heldLegacyState); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("subset load accepted held key under legacy fingerprint: %v", err)
	}
}

func TestBoardProfileAttachesProfileSelectedKeypad(t *testing.T) {
	keypadProfile := testQualcommGPIOKeypadProfile()
	profile := BoardProfile{
		ID: "test.board", PlatformID: "test.platform", FirmwareBuildID: "test.firmware",
		PrimaryClockStatus: 0x1f, PrimaryClockInputMask: 0x1f,
		Keypad: &keypadProfile,
	}
	primary, err := NewQualcommPrimaryClockControl(QualcommPrimaryClockConfig{
		Status: 0x1f, InputMask: 0x1f,
	})
	check(t, err)
	interrupt := NewQualcommInterruptController(nil)
	keypad, err := profile.AttachKeypad(primary, nil, interrupt)
	check(t, err)
	if keypad == nil {
		t.Fatal("profile did not attach its keypad")
	}
	check(t, keypad.SetKey("digit-1", true))
	check(t, interrupt.Write(qualcommGPIOInterruptClear0Offset, Width32, 0x00000800))
	if got := primary.InputStatus(); got != 0x1d {
		t.Fatalf("profile-wired keypad input status = %#x", got)
	}

	withoutKeypad := profile
	withoutKeypad.Keypad = nil
	keypad, err = withoutKeypad.AttachKeypad(nil, nil, nil)
	if err != nil || keypad != nil {
		t.Fatalf("profile without keypad returned keypad %p error %v", keypad, err)
	}

	invalid := profile
	invalid.PrimaryClockInputMask = 1
	if err := invalid.Validate(); err == nil {
		t.Fatal("accepted keypad columns outside primary-clock input mask")
	}
}

func TestSCHW830ProfileMapsKnownKeypadControls(t *testing.T) {
	profile := SCHW830DL21BoardProfile()
	if profile.Keypad == nil {
		t.Fatal("SCH-W830 profile has no keypad")
	}
	primary, err := NewQualcommPrimaryClockControl(QualcommPrimaryClockConfig{
		Status: profile.PrimaryClockStatus, InputMask: profile.PrimaryClockInputMask,
	})
	check(t, err)
	secondary, err := NewQualcommSecondaryClockControlWithWritableOffsets(profile.SecondaryClockWritableOffsets)
	check(t, err)
	interrupt := NewQualcommInterruptController(nil)
	keypad, err := profile.AttachKeypad(primary, secondary, interrupt)
	check(t, err)
	for _, id := range []string{
		"soft-left", "soft-right", "up", "down", "left", "right", "ok", "back", "send",
		"volume-up", "volume-down",
		"digit-0", "digit-1", "digit-2", "digit-3", "digit-4",
		"digit-5", "digit-6", "digit-7", "digit-8", "digit-9", "star", "pound",
	} {
		if err := keypad.SetKey(id, true); err != nil {
			t.Fatalf("profiled key %q: %v", id, err)
		}
		check(t, keypad.SetKey(id, false))
	}
	check(t, keypad.SetKey("digit-1", true))
	check(t, secondary.Write(0x0400, Width32, 0x00002000))
	if got := primary.InputStatus(); got != 0x1d {
		t.Fatalf("SCH-W830 digit-1 selected input = %#x", got)
	}
	check(t, keypad.SetKey("digit-1", false))
	check(t, keypad.SetKey("soft-left", true))
	check(t, secondary.Write(0x0400, Width32, 0x00000400))
	if got := primary.InputStatus(); got != 0x1e {
		t.Fatalf("SCH-W830 left soft key selected input = %#x", got)
	}
	check(t, keypad.SetKey("soft-left", false))
	check(t, keypad.SetKey("soft-right", true))
	check(t, secondary.Write(0x0400, Width32, 0x00000800))
	if got := primary.InputStatus(); got != 0x1e {
		t.Fatalf("SCH-W830 right soft key selected input = %#x", got)
	}
	check(t, keypad.SetKey("soft-right", false))
	check(t, keypad.SetKey("volume-up", true))
	check(t, interrupt.Write(qualcommGPIOInterruptClear4Offset, Width32, 0x00200000))
	if got := primary.InputStatus(); got != 0x1e {
		t.Fatalf("SCH-W830 volume-up selected input = %#x", got)
	}
	check(t, keypad.SetKey("volume-up", false))
	// The four ring directions share row 4 and occupy columns 0..3 in
	// up/down/left/right order, so each pulls a distinct column input low
	// (base 0x1f minus the column bit). This pins the direction-to-column
	// mapping the firmware decodes; a reversed assignment rotated on-screen
	// navigation relative to the pressed direction.
	for _, direction := range []struct {
		id    string
		input uint32
	}{
		{"up", 0x1e},
		{"down", 0x1d},
		{"left", 0x1b},
		{"right", 0x17},
	} {
		check(t, keypad.SetKey(direction.id, true))
		check(t, secondary.Write(0x0400, Width32, 0x00004000))
		if got := primary.InputStatus(); got != direction.input {
			t.Fatalf("SCH-W830 %s selected input = %#x, want %#x", direction.id, got, direction.input)
		}
		check(t, keypad.SetKey(direction.id, false))
	}
}

func testAuxiliaryQualcommGPIOKeypadProfile() QualcommGPIOKeypadProfile {
	return QualcommGPIOKeypadProfile{
		Columns:          []uint8{0, 1},
		AuxiliaryColumns: []QualcommGPIOKeypadAuxiliaryColumnProfile{{Offset: 0x40, Bit: 5}},
		Rows: []QualcommGPIOKeypadRowProfile{
			{OutputBank: QualcommGPIOOutputSecondaryClock, OutputOffset: 0x0400, OutputMask: 0x00000400},
			{OutputBank: QualcommGPIOOutputSecondaryClock, OutputOffset: 0x0400, OutputMask: 0x00000800},
		},
		Keys: []QualcommGPIOKeyProfile{
			{ID: "end", Row: 0, Column: 1},
			{ID: "send", Row: 0, Column: 2},
		},
	}
}

func TestQualcommGPIOKeypadAuxiliaryColumnFollowsRowSelection(t *testing.T) {
	keypad, err := NewQualcommGPIOKeypad(testAuxiliaryQualcommGPIOKeypadProfile())
	check(t, err)
	inputs, err := NewQualcommInterruptControllerWithConfig(QualcommInterruptControllerConfig{
		GPIOInputs: []QualcommGPIOInputRegister{{Offset: 0x3c, Value: 0x40000000}, {Offset: 0x40, Value: 0x00000021}},
	}, nil)
	check(t, err)
	check(t, inputs.AttachGPIOReadObserver(keypad))
	if err := inputs.AttachGPIOReadObserver(keypad); !errors.Is(err, ErrQualcommInterruptControllerMMIO) {
		t.Fatalf("second GPIO read observer error = %v", err)
	}
	read := func(offset uint32) uint32 {
		t.Helper()
		value, err := inputs.Read(offset, Width32)
		check(t, err)
		return value
	}
	selectRows := func(value uint32) {
		keypad.ObserveGPIOBankWrite(QualcommGPIOOutputSecondaryClock, 0x0400, value)
	}

	check(t, keypad.SetKey("send", true))
	selectRows(0x00000c00)
	if got := read(0x40); got != 0x00000001 {
		t.Fatalf("pre-scan auxiliary word = %#x, want sense bit low", got)
	}
	// The auxiliary key is no primary-clock column and no bit of another word.
	if got := keypad.InputStatus(0x1f); got != 0x1f {
		t.Fatalf("primary status with auxiliary key = %#x", got)
	}
	if got := read(0x3c); got != 0x40000000 {
		t.Fatalf("unrelated GPIO input word = %#x", got)
	}
	selectRows(0x00000800)
	if got := read(0x40); got != 0x00000021 {
		t.Fatalf("auxiliary word with the other row selected = %#x", got)
	}
	selectRows(0x00000400)
	if got := read(0x40); got != 0x00000001 {
		t.Fatalf("auxiliary word with its row selected = %#x", got)
	}
	check(t, keypad.SetKey("send", false))
	check(t, keypad.SetKey("end", true))
	if got, status := read(0x40), keypad.InputStatus(0x1f); got != 0x00000021 || status != 0x1d {
		t.Fatalf("primary key: auxiliary word %#x status %#x", got, status)
	}

	state, err := keypad.SaveState()
	check(t, err)
	restored, err := NewQualcommGPIOKeypad(testAuxiliaryQualcommGPIOKeypadProfile())
	check(t, err)
	check(t, restored.LoadState(state))
	if got := restored.InputStatus(0x1f); got != 0x1d {
		t.Fatalf("restored status = %#x", got)
	}
	// A matrix of another width is a different device.
	narrower := testAuxiliaryQualcommGPIOKeypadProfile()
	narrower.AuxiliaryColumns = nil
	narrower.Keys = narrower.Keys[:1]
	other, err := NewQualcommGPIOKeypad(narrower)
	check(t, err)
	if err := other.LoadState(state); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("auxiliary state in a narrower matrix error = %v", err)
	}

	for _, column := range []QualcommGPIOKeypadAuxiliaryColumnProfile{
		{Offset: 0x42, Bit: 5}, {Offset: 0x40, Bit: 32},
	} {
		invalid := testAuxiliaryQualcommGPIOKeypadProfile()
		invalid.AuxiliaryColumns = []QualcommGPIOKeypadAuxiliaryColumnProfile{column}
		if _, err := NewQualcommGPIOKeypad(invalid); !errors.Is(err, ErrQualcommGPIOKeypad) {
			t.Fatalf("auxiliary column %+v error = %v", column, err)
		}
	}
	duplicate := testAuxiliaryQualcommGPIOKeypadProfile()
	duplicate.AuxiliaryColumns = append(duplicate.AuxiliaryColumns, duplicate.AuxiliaryColumns[0])
	if _, err := NewQualcommGPIOKeypad(duplicate); !errors.Is(err, ErrQualcommGPIOKeypad) {
		t.Fatalf("duplicate auxiliary column error = %v", err)
	}
}

func TestQualcommPolledGPIOKeypadSharesPrimaryClockWithTouchscreen(t *testing.T) {
	build := func() (*QualcommPrimaryClockControl, *QualcommGPIOKeypad, *QualcommTSC2007) {
		t.Helper()
		touchProfile := testQualcommTSC2007Profile()
		primary, err := NewQualcommPrimaryClockControl(QualcommPrimaryClockConfig{
			Status: 0x1f, InputMask: 0x1f,
			WritableOffsets: []uint32{
				touchProfile.InterruptGroup.ClearOffset, touchProfile.InterruptGroup.EnableOffset,
				touchProfile.InterruptGroup.DetectOffset, touchProfile.InterruptGroup.PolarityOffset,
			},
		})
		check(t, err)
		touchscreen, err := NewQualcommTSC2007(touchProfile)
		check(t, err)
		keypad, err := NewQualcommGPIOKeypad(testAuxiliaryQualcommGPIOKeypadProfile())
		check(t, err)
		check(t, primary.AttachTouchscreen(touchscreen))
		check(t, primary.AttachGPIOKeypad(keypad))
		return primary, keypad, touchscreen
	}
	primary, keypad, touchscreen := build()
	check(t, keypad.SetKey("end", true))
	keypad.ObserveGPIOBankWrite(QualcommGPIOOutputSecondaryClock, 0x0400, 0x00000400)
	check(t, touchscreen.SetTouch(10, 20, true))
	if got := primary.InputStatus(); got != 0x1d {
		t.Fatalf("shared aperture input status = %#x", got)
	}

	state, err := primary.SaveState()
	check(t, err)
	restoredPrimary, _, restoredTouchscreen := build()
	check(t, restoredPrimary.LoadState(state))
	if got := restoredPrimary.InputStatus(); got != 0x1d {
		t.Fatalf("restored shared input status = %#x", got)
	}
	wantTouch, err := touchscreen.SaveState()
	check(t, err)
	gotTouch, err := restoredTouchscreen.SaveState()
	check(t, err)
	if !reflect.DeepEqual(gotTouch, wantTouch) {
		t.Fatal("touchscreen state did not round-trip beside the keypad")
	}
	if err := restoredPrimary.LoadState(state[:len(state)-1]); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("truncated shared state error = %v", err)
	}

	// A checkpoint made with the touchscreen alone is not this device's
	// state; only the explicit migration path may accept it.
	touchOnly, err := NewQualcommPrimaryClockControl(QualcommPrimaryClockConfig{
		Status: 0x1f, InputMask: 0x1f,
		WritableOffsets: []uint32{0x0594, 0x05a8, 0x05bc, 0x05d0},
	})
	check(t, err)
	loneTouchscreen, err := NewQualcommTSC2007(testQualcommTSC2007Profile())
	check(t, err)
	check(t, touchOnly.AttachTouchscreen(loneTouchscreen))
	oldState, err := touchOnly.SaveState()
	check(t, err)
	if err := restoredPrimary.LoadState(oldState); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("touchscreen-only state error = %v", err)
	}
	check(t, restoredPrimary.LoadStateSubset(oldState))
	if got := restoredPrimary.InputStatus(); got != 0x1f {
		t.Fatalf("migrated shared input status = %#x", got)
	}
	if err := touchOnly.LoadState(state); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("shared state in a touchscreen-only aperture error = %v", err)
	}

	// An interrupt-driven matrix would claim the touchscreen's group registers.
	interrupting, err := NewQualcommGPIOKeypad(testInterruptingQualcommGPIOKeypadProfile())
	check(t, err)
	if err := touchOnly.AttachGPIOKeypad(interrupting); !errors.Is(err, ErrQualcommPrimaryClockMMIO) {
		t.Fatalf("interrupting keypad beside touchscreen error = %v", err)
	}
}
