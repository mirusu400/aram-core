package skvm

import (
	"context"
	"encoding/binary"
	"math"
	"slices"
	"testing"
	"time"

	shared "github.com/mirusu400/aram-core/runtime"
)

func TestMIDPPlayerLifecycleUsesSharedMedia(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	data := synthesizeToneWAV(69, 100, 80)
	stream := vm.NewObject("java/io/ByteArrayInputStream", &inputStreamState{data: data})
	value := invokeTestNative(t, vm, "javax/microedition/media/Manager", "createPlayer", "(Ljava/io/InputStream;Ljava/lang/String;)Ljavax/microedition/media/Player;", 0,
		ReferenceValue(stream), ReferenceValue(vm.NewString("audio/wav")))
	player, err := value.Reference()
	check(t, err)
	if got := mustInt(t, invokeTestNative(t, vm, "javax/microedition/media/Player", "getState", "()I", player)); got != playerUnrealized {
		t.Fatalf("initial player state = %d", got)
	}
	invokeTestNative(t, vm, "javax/microedition/media/Player", "prefetch", "()V", player)
	invokeTestNative(t, vm, "javax/microedition/media/Player", "start", "()V", player)
	object, clip, err := vm.player(player)
	check(t, err)
	info, err := vm.services.Media.Info(vm.serviceOwner, clip.clip)
	check(t, err)
	if info.State != shared.ClipPlaying {
		t.Fatalf("shared clip state = %v", info.State)
	}
	if state, _ := object.Fields[playerStateField].Int(); state != playerStarted {
		t.Fatalf("Player state = %d", state)
	}
	check(t, vm.Advance(context.Background(), 200*time.Millisecond, nil))
	if got := mustInt(t, invokeTestNative(t, vm, "javax/microedition/media/Player", "getState", "()I", player)); got != playerPrefetched {
		t.Fatalf("completed player state = %d", got)
	}
	invokeTestNative(t, vm, "javax/microedition/media/Player", "close", "()V", player)
	if got := mustInt(t, invokeTestNative(t, vm, "javax/microedition/media/Player", "getState", "()I", player)); got != playerClosed {
		t.Fatalf("closed player state = %d", got)
	}
}

func TestMIDPVolumeControlChangesClipGain(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	value, _, err := vm.newMIDPPlayer("audio/wav", synthesizeToneWAV(60, 20, 100))
	check(t, err)
	player, err := value.Reference()
	check(t, err)
	controlValue := invokeTestNative(t, vm, "javax/microedition/media/Player", "getControl", "(Ljava/lang/String;)Ljavax/microedition/media/Control;", player, ReferenceValue(vm.NewString("VolumeControl")))
	control, err := controlValue.Reference()
	check(t, err)
	if got := mustInt(t, invokeTestNative(t, vm, "javax/microedition/media/control/VolumeControl", "setLevel", "(I)I", control, IntValue(37))); got != 37 {
		t.Fatalf("setLevel returned %d", got)
	}
	invokeTestNative(t, vm, "javax/microedition/media/control/VolumeControl", "setMute", "(Z)V", control, IntValue(1))
	_, clip, err := vm.player(player)
	check(t, err)
	info, err := vm.services.Media.Info(vm.serviceOwner, clip.clip)
	check(t, err)
	if info.Volume != 37 || !info.Muted {
		t.Fatalf("clip gain = volume %d muted %v", info.Volume, info.Muted)
	}
}

func TestMIDPManagerPlayToneCreatesDecodableClip(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	invokeTestNative(t, vm, "javax/microedition/media/Manager", "playTone", "(III)V", 0, IntValue(69), IntValue(50), IntValue(75))
	value := vm.hostStatic[fieldStorageKey("javax/microedition/media/Manager", "$media.managerTone", "Ljavax/microedition/media/Player;")]
	player, err := value.Reference()
	check(t, err)
	_, clip, err := vm.player(player)
	check(t, err)
	info, err := vm.services.Media.Info(vm.serviceOwner, clip.clip)
	check(t, err)
	if !info.Decoded || info.State != shared.ClipPlaying {
		t.Fatalf("tone clip decoded=%v state=%v", info.Decoded, info.State)
	}
}

func TestMIDPToneSequenceRendersBlocksRepeatsAndSilence(t *testing.T) {
	sequence := []byte{
		0xfe, 1,
		0xfd, 30,
		0xfc, 64,
		0xfb, 1,
		60, 64,
		0xfa, 1,
		0xf9, 1,
		0xf7, 2, 62, 32,
		0xff, 64,
	}
	wav, err := renderToneSequence(sequence)
	check(t, err)
	const expectedSamples = 8000 * 3 / 2
	if len(wav) != 44+expectedSamples*2 {
		t.Fatalf("tone WAV length = %d, want %d", len(wav), 44+expectedSamples*2)
	}
	for _, sample := range wav[len(wav)-8000:] {
		if sample != 0 {
			t.Fatal("SILENCE event produced non-zero PCM")
		}
	}
}

func TestMIDPPlayerSeekClampsToDecodedDuration(t *testing.T) {
	vm, err := New(nil)
	check(t, err)
	wav := synthesizeToneWAV(69, 100, 80)
	// Use a duration ending between two whole microseconds.
	binary.LittleEndian.PutUint32(wav[24:28], 11025)
	binary.LittleEndian.PutUint32(wav[28:32], 11025*2)
	value, _, err := vm.newMIDPPlayer("audio/wav", wav)
	check(t, err)
	player := mustReference(t, value)
	const class = "javax/microedition/media/Player"
	invokeTestNative(t, vm, class, "prefetch", "()V", player)
	duration, err := invokeTestNative(t, vm, class, "getDuration", "()J", player).Long()
	check(t, err)
	if duration <= 0 {
		t.Fatalf("WAV duration = %d", duration)
	}
	for _, requested := range []int64{-1, duration / 2, duration + 1000, math.MaxInt64} {
		want := min(max(requested, 0), duration)
		got, err := invokeTestNative(t, vm, class, "setMediaTime", "(J)J", player, LongValue(requested)).Long()
		check(t, err)
		position, err := invokeTestNative(t, vm, class, "getMediaTime", "()J", player).Long()
		check(t, err)
		if got != want || position != want {
			t.Fatalf("seek(%d) = %d, cursor %d, want %d", requested, got, position, want)
		}
	}
	invokeTestNative(t, vm, class, "start", "()V", player)
	restarted, err := invokeTestNative(t, vm, class, "getMediaTime", "()J", player).Long()
	check(t, err)
	if restarted != 0 {
		t.Fatalf("starting at the end resumed at %d instead of rewinding", restarted)
	}
}

func TestMIDPCollectingPlayerPreservesMixedAudio(t *testing.T) {
	vm, err := New(nil)
	check(t, err)
	const class = "javax/microedition/media/Player"
	makePlayer := func() uint32 {
		p, _, err := vm.newMIDPPlayer("audio/wav", synthesizeToneWAV(69, 250, 45))
		check(t, err)
		ref := mustReference(t, p)
		invokeTestNative(t, vm, class, "start", "()V", ref)
		return ref
	}
	bgm := makePlayer()
	vm.RegisterStaticField("javax/microedition/media/Manager", "rootBGM", "Ljavax/microedition/media/Player;", ReferenceValue(bgm))
	effect := makePlayer()
	check(t, vm.Advance(context.Background(), 20*time.Millisecond, nil))
	before := vm.services.Media.Snapshot().QueuedPCM16
	rev := vm.services.Media.OutputRevision()
	invokeTestNative(t, vm, "java/lang/System", "gc", "()V", 0)
	if _, ok := vm.Object(effect); ok {
		t.Error("dead effect not collected")
	}
	_, c, err := vm.player(bgm)
	check(t, err)
	info, err := vm.services.Media.Info(vm.serviceOwner, c.clip)
	check(t, err)
	after, _ := vm.services.Media.DrainTimed()
	if len(before) == 0 || !slices.Equal(after.PCM16, before) || rev != vm.services.Media.OutputRevision() || info.State != shared.ClipPlaying {
		t.Errorf("live player state=%v, queued samples=%d -> %d, revision=%d -> %d", info.State, len(before), len(after.PCM16), rev, vm.services.Media.OutputRevision())
	}
}

func TestMIDPPlayerCompletionBeforeNextMethod(t *testing.T) {
	for _, method := range []string{"stop", "start", "deallocate", "getState", "setMediaTime"} {
		t.Run(method, func(t *testing.T) {
			vm, err := New(nil)
			check(t, err)
			const class = "javax/microedition/media/Player"
			p, _, err := vm.newMIDPPlayer("audio/wav", synthesizeToneWAV(69, 50, 80))
			check(t, err)
			ref := mustReference(t, p)
			var updates []string
			vm.classes["Listener"] = &runtimeClass{class: &Class{
				Name: "Listener", SuperName: "java/lang/Object",
				Methods: []Method{{Name: "playerUpdate", Descriptor: "(Ljavax/microedition/media/Player;Ljava/lang/String;Ljava/lang/Object;)V", MaxLocals: 4, Code: []byte{0xb1}}},
			}}
			listener := vm.NewObject("Listener", nil)
			vm.SetTraceHook(func(trace TraceEvent) error {
				if trace.Method != "playerUpdate" {
					return nil
				}
				frame := vm.frames[len(vm.frames)-1]
				event := mustStringValue(t, vm, frame.locals[2])
				updates = append(updates, event)
				if event == "endOfMedia" {
					got := mustInt(t, invokeTestNative(t, vm, class, "getState", "()I", ref))
					if got != playerPrefetched {
						t.Fatalf("end listener saw state %d", got)
					}
				}
				return nil
			})
			invokeTestNative(t, vm, class, "addPlayerListener", "(Ljavax/microedition/media/PlayerListener;)V", ref, ReferenceValue(listener))
			invokeTestNative(t, vm, class, "start", "()V", ref)
			_, err = vm.services.Events.Enqueue(shared.Event{Kind: shared.EventApplication, Owner: vm.serviceOwner, Name: "unrelated"})
			check(t, err)
			invokeTestNative(t, vm, "java/lang/Thread", "sleep", "(J)V", 0, LongValue(100))
			switch method {
			case "getState":
				if got := mustInt(t, invokeTestNative(t, vm, class, method, "()I", ref)); got != playerPrefetched {
					t.Fatalf("state after sleep=%d", got)
				}
			case "setMediaTime":
				invokeTestNative(t, vm, class, method, "(J)J", ref, LongValue(0))
			case "deallocate", "stop":
				invokeTestNative(t, vm, class, method, "()V", ref)
			}
			invokeTestNative(t, vm, class, "start", "()V", ref)
			if !slices.Equal(updates, []string{"started", "endOfMedia", "started"}) {
				t.Fatalf("callbacks = %v", updates)
			}
			var other []string
			check(t, vm.Advance(context.Background(), time.Millisecond, func(e shared.Event) error { other = append(other, e.Name); return nil }))
			if !slices.Equal(other, []string{"unrelated"}) || len(updates) != 3 {
				t.Fatalf("remaining events %v, callbacks %v", other, updates)
			}
			_, clip, err := vm.player(ref)
			check(t, err)
			info, err := vm.services.Media.Info(vm.serviceOwner, clip.clip)
			check(t, err)
			state := mustInt(t, invokeTestNative(t, vm, class, "getState", "()I", ref))
			if state != playerStarted || info.State != shared.ClipPlaying {
				t.Fatalf("restarted player=%d, clip=%v", state, info.State)
			}
		})
	}
}
