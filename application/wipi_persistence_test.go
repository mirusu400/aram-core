package application

import (
	"bytes"
	"context"
	"encoding/gob"
	"testing"
	"time"

	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
	shared "github.com/mirusu400/aram-core/runtime"
)

func wipiTestData(t *testing.T, m *Machine, data []byte) uint32 {
	t.Helper()
	address := dispatchPublicAPI(t, m.wipi, "MC_knlCalloc", uint32(len(data))).Low
	check(t, m.wipi.CPU.WriteMemory(address, data))
	return address
}

func TestWIPIEmptyDatabaseAcrossLaunches(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "current"
		if legacy {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			source := newSyntheticMachine(t)
			dbName := wipiTestData(t, source, []byte("scores\x00"))
			handle := dispatchPublicAPI(t, source.wipi, "MC_dbOpenDataBase", dbName, 8, 1, 0).Low
			id := dispatchPublicAPI(t, source.wipi, "MC_dbInsertRecord", handle, dbName, 4).Low
			if id != 1 || dispatchPublicAPI(t, source.wipi, "MC_dbDeleteRecord", handle, id).Low != 0 {
				t.Fatal("failed to remove the last record")
			}
			saved, err := source.ExportSaveData()
			check(t, err)
			reopenSize := uint32(0)
			if legacy {
				// Earlier releases persisted only the shared storage payload.
				var old bytes.Buffer
				check(t, gob.NewEncoder(&old).Encode(struct {
					Magic   string
					Storage shared.StoragePersistenceState
				}{saveDataMagic, source.wipi.Services.Storage.ExportPersistence()}))
				saved = old.Bytes()
				reopenSize = 8
			}
			target := newSyntheticMachine(t)
			check(t, target.ImportSaveData(saved))
			check(t, target.Reset(context.Background()))
			var state bytes.Buffer
			check(t, target.SaveState(&state))
			check(t, target.LoadState(&state))
			dbName = wipiTestData(t, target, []byte("scores\x00"))
			handle = dispatchPublicAPI(t, target.wipi, "MC_dbOpenDataBase", dbName, reopenSize, 0, 0).Low
			if size := dispatchPublicAPI(t, target.wipi, "MC_dbGetRecordSize", handle).Low; size != 8 {
				t.Fatalf("restored record size = %d, want 8", size)
			}
			data := wipiTestData(t, target, []byte("12345678"))
			if id := dispatchPublicAPI(t, target.wipi, "MC_dbInsertRecord", handle, data, 8).Low; id != 2 {
				t.Fatalf("next record ID = %d, want 2", int32(id))
			}
		})
	}
}

func TestWIPIRepaintAfterDestroy(t *testing.T) {
	m := newSyntheticMachine(t)
	call := func(name string, args ...uint32) uint32 {
		t.Helper()
		return dispatchPublicAPI(t, m.wipi, name, args...).Low
	}
	context := call("MC_uicCreateApplicationContext")
	class := call("MC_uicGetClass", wipiTestData(t, m, []byte("TextField\x00")))
	gone, live := call("MC_uicCreate", context, class), call("MC_uicCreate", context, class)
	for _, widget := range []uint32{gone, live, gone} {
		call("MC_uicRepaint", widget, 0, 0, 1, 1)
	}
	call("MC_uicDestroy", gone)
	if len(m.wipi.UicRepaints) != 1 || m.wipi.UicRepaints[0].Component != live {
		t.Fatalf("pending repaints after destroy = %+v", m.wipi.UicRepaints)
	}
	// Older versions also serialized the destroyed widget's repaint.
	m.wipi.UicRepaints = append(m.wipi.UicRepaints, wipirt.UICRepaint{Component: gone})
	var state bytes.Buffer
	check(t, m.SaveState(&state))
	check(t, m.LoadState(&state))
	if len(m.wipi.UicRepaints) != 1 || m.wipi.UicRepaints[0].Component != live {
		t.Fatalf("restored repaints = %+v", m.wipi.UicRepaints)
	}
}

func TestWIPISavePreservesPlayback(t *testing.T) {
	for _, name := range []string{"one shot", "paused loop"} {
		t.Run(name, func(t *testing.T) {
			m := newSyntheticMachine(t)
			call := func(api string, args ...uint32) uint32 {
				t.Helper()
				return dispatchPublicAPI(t, m.wipi, api, args...).Low
			}
			wave := presentationTestWave()
			clip := call("MC_mdaClipCreate", wipiTestData(t, m, []byte("audio/wav\x00")), uint32(len(wave)), 0)
			if n := call("MC_mdaClipPutData", clip, wipiTestData(t, m, wave), uint32(len(wave))); int(n) != len(wave) {
				t.Fatalf("buffered bytes = %d", n)
			}
			loop := uint32(0)
			if name == "paused loop" {
				loop = 1
			}
			if got := call("MC_mdaPlay", clip, loop); got != 0 {
				t.Fatalf("play = %d", int32(got))
			}
			advance := func(elapsed time.Duration) {
				t.Helper()
				_, _, err := m.pumpWIPICallbacks(context.Background(), elapsed)
				check(t, err)
			}
			info := func() shared.ClipInfo {
				t.Helper()
				i, err := m.wipi.Services.Media.Info(m.wipi.ServiceOwner, m.wipi.MediaServices[clip])
				check(t, err)
				return i
			}
			advance(40 * time.Millisecond)
			if loop != 0 && call("MC_mdaPause", clip) != 0 {
				t.Fatal("pause failed")
			}
			before := info()
			if before.Position != 40*time.Millisecond {
				t.Fatalf("starting playback position = %v", before.Position)
			}
			var state bytes.Buffer
			check(t, m.SaveState(&state))
			if got := info(); got != before {
				t.Fatalf("saving changed playback from %+v to %+v", before, got)
			}
			check(t, m.LoadState(&state))
			if got := info(); got != before {
				t.Fatalf("loading changed playback from %+v to %+v", before, got)
			}
			if loop != 0 && call("MC_mdaResume", clip) != 0 {
				t.Fatal("resume failed")
			}
			advance(115 * time.Millisecond)
			want := shared.ClipStopped
			if loop != 0 {
				want = shared.ClipPlaying
			}
			if got := info().State; got != want {
				t.Fatalf("final playback state = %d, want %d", got, want)
			}
		})
	}
}

func TestWIPIFileTimeAcrossRelaunch(t *testing.T) {
	source := newSyntheticMachine(t)
	path := wipiTestData(t, source, []byte("slot.dat\x00"))
	call := func(name string, args ...uint32) uint32 {
		return dispatchPublicAPI(t, source.wipi, name, args...).Low
	}
	fd := call("MC_fsOpen", path, 8, 0)
	check(t, source.wipi.Services.Clock.Advance(5*time.Second))
	if call("MC_fsWrite", fd, wipiTestData(t, source, []byte("A")), 1) != 1 || call("MC_fsClose", fd) != 0 {
		t.Fatal("writing slot.dat failed")
	}
	modified := func(m *Machine) uint32 {
		t.Helper()
		name := wipiTestData(t, m, []byte("slot.dat\x00"))
		attr := wipiTestData(t, m, make([]byte, 12))
		if dispatchPublicAPI(t, m.wipi, "MC_fsFileAttribute", name, attr, 0).Low != 0 {
			t.Fatal("reading file attributes failed")
		}
		seconds, err := m.wipi.ReadU32(attr + 4)
		check(t, err)
		return seconds
	}
	want := uint32(source.wipi.Services.Clock.WallMillis() / 1000)
	if got := modified(source); got != want {
		t.Fatalf("modification time = %d, want %d", got, want)
	}
	saved, err := source.ExportSaveData()
	check(t, err)
	target := newSyntheticMachine(t)
	check(t, target.wipi.Services.Clock.SetWallEpoch(shared.DefaultWallEpochMillis+86_400_000))
	check(t, target.ImportSaveData(saved))
	if got := modified(target); got != want {
		t.Fatalf("restored modification time = %d, want %d", got, want)
	}
}
