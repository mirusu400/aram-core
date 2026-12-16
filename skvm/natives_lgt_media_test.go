package skvm

import (
	"bytes"
	"context"
	shared "github.com/mirusu400/aram-core/runtime"
	"strings"
	"testing"
	"time"
)

const mmppClass = "mmpp/media/MediaPlayer"

func mmppVM(t *testing.T, policy NativePolicy) *VM {
	t.Helper()
	s, e := shared.NewServices(shared.Config{})
	check(t, e)
	v, e := NewWithNativePolicy(nil, s, 1, policy)
	check(t, e)
	return v
}
func mmppNew(t *testing.T, v *VM) uint32 {
	t.Helper()
	r := v.NewObject(mmppClass, nil)
	invokeTestNative(t, v, mmppClass, "<init>", "()V", r)
	return r
}
func mmppCall(t *testing.T, v *VM, r uint32, n string) {
	t.Helper()
	invokeTestNative(t, v, mmppClass, n, "()V", r)
}
func mmppSource(t *testing.T, v *VM, r uint32) {
	t.Helper()
	data := synthesizeToneWAV(69, 100, 80)
	vals := make([]Value, len(data))
	for i, b := range data {
		vals[i] = IntValue(int32(int8(b)))
	}
	a := v.newArray("[B", vals)
	invokeTestNative(t, v, mmppClass, "setMediaSource", "([B)V", r, ReferenceValue(a))
}
func mmppInfo(t *testing.T, v *VM, r uint32) shared.ClipInfo {
	t.Helper()
	o, _ := v.Object(r)
	c, ok := o.Native.(*audioClipState)
	if !ok {
		t.Fatal("missing shared clip")
	}
	i, e := v.services.Media.Info(v.serviceOwner, c.clip)
	check(t, e)
	return i
}

func TestMMPPReclaimsUnreachablePlayersAtClipCapacity(t *testing.T) {
	v := mmppVM(t, NativePolicyLGT)
	var first, last uint32
	for i := 0; i < 257; i++ {
		player := mmppNew(t, v)
		if i == 0 {
			first = player
		}
		mmppSource(t, v, player)
		last = player
	}
	if _, exists := v.Object(first); exists {
		t.Fatal("unreachable first player survived collection")
	}
	if _, exists := v.Object(last); !exists {
		t.Fatal("new player's receiver was collected during source allocation")
	}
	if got := len(v.services.Media.Snapshot().Clips); got != 1 {
		t.Fatalf("media clips after collection = %d, want 1", got)
	}
	if info := mmppInfo(t, v, last); info.State != shared.ClipStopped {
		t.Fatalf("new player clip state = %v, want stopped", info.State)
	}
}

func TestMMPPCollectsPlayingUnreachablePlayer(t *testing.T) {
	v := mmppVM(t, NativePolicyLGT)
	player := mmppNew(t, v)
	mmppSource(t, v, player)
	mmppCall(t, v, player, "start")
	if state := mmppInfo(t, v, player).State; state != shared.ClipPlaying {
		t.Fatalf("clip before collection = %v, want playing", state)
	}
	check(t, v.collectGarbage())
	if got := len(v.services.Media.Snapshot().Clips); got != 0 {
		t.Fatalf("playing clip retained %d service slots after collection", got)
	}
}

func TestMMPPRepeatedStartPreservesPlayback(t *testing.T) {
	v := mmppVM(t, NativePolicyLGT)
	r := mmppNew(t, v)
	mmppSource(t, v, r)
	mmppCall(t, v, r, "start")
	check(t, v.Advance(context.Background(), 20*time.Millisecond, nil))
	before := mmppInfo(t, v, r)
	if before.State != shared.ClipPlaying || before.Position != 20*time.Millisecond {
		t.Fatalf("initial playback = %+v", before)
	}
	snapshot, err := v.MarshalBinary()
	check(t, err)
	revision := v.services.Media.OutputRevision()
	for i := 0; i < 3; i++ {
		mmppCall(t, v, r, "start")
		if got := mmppInfo(t, v, r); got != before {
			t.Fatalf("repeated start changed playback: %+v -> %+v", before, got)
		}
		if v.services.Media.OutputRevision() != revision {
			t.Fatal("repeated start invalidated queued audio")
		}
		state, err := v.MarshalBinary()
		check(t, err)
		if !bytes.Equal(state, snapshot) {
			t.Fatal("repeated start changed serialized state")
		}
	}
	check(t, v.Advance(context.Background(), 20*time.Millisecond, nil))
	if got := mmppInfo(t, v, r).Position; got != 40*time.Millisecond {
		t.Fatalf("playback position after repeated start = %s", got)
	}
}

// start on a paused player resumes it from the paused position instead of
// failing or restarting the clip from zero.
func TestMMPPStartWhilePausedResumes(t *testing.T) {
	v := mmppVM(t, NativePolicyLGT)
	r := mmppNew(t, v)
	mmppSource(t, v, r)
	mmppCall(t, v, r, "start")
	check(t, v.Advance(context.Background(), 20*time.Millisecond, nil))
	mmppCall(t, v, r, "pause")
	paused := mmppInfo(t, v, r)
	if paused.State != shared.ClipPaused || paused.Position != 20*time.Millisecond {
		t.Fatalf("paused playback = %+v", paused)
	}
	mmppCall(t, v, r, "start")
	if got := mmppInfo(t, v, r); got.State != shared.ClipPlaying || got.Position != paused.Position {
		t.Fatalf("start while paused = %+v, want playing from %s", got, paused.Position)
	}
	check(t, v.Advance(context.Background(), 20*time.Millisecond, nil))
	if got := mmppInfo(t, v, r).Position; got != 40*time.Millisecond {
		t.Fatalf("playback position after resuming start = %s", got)
	}
}

func TestMMPPPCMContinuityLoopReplay(t *testing.T) {
	v := mmppVM(t, NativePolicyLGT)
	r := mmppNew(t, v)
	mmppSource(t, v, r)
	if got := mustInt(t, invokeTestNative(t, v, mmppClass, "isPlayBackLoop", "()Z", r)); got != 0 {
		t.Fatal("default loop")
	}
	mmppCall(t, v, r, "start")
	check(t, v.Advance(context.Background(), 20*time.Millisecond, nil))
	out := v.services.Media.Drain()
	nonzero := false
	for _, s := range out.PCM16 {
		if s != 0 {
			nonzero = true
		}
	}
	if !nonzero {
		t.Fatal("no actual PCM")
	}
	before := mmppInfo(t, v, r).Position
	if before <= 0 {
		t.Fatal("no progress")
	}
	mmppCall(t, v, r, "pause")
	check(t, v.Advance(context.Background(), 30*time.Millisecond, nil))
	if mmppInfo(t, v, r).Position != before {
		t.Fatal("pause progressed")
	}
	v.services.Media.Drain()
	state, e := v.MarshalBinary()
	check(t, e)
	run := func() []byte {
		mmppCall(t, v, r, "resume")
		check(t, v.Advance(context.Background(), 20*time.Millisecond, nil))
		if mmppInfo(t, v, r).Position != before+20*time.Millisecond {
			t.Fatal("resume did not continue from exact paused position")
		}
		b, e := v.MarshalBinary()
		check(t, e)
		return b
	}
	first := run()
	check(t, v.UnmarshalBinary(state))
	second := run()
	if !bytes.Equal(first, second) {
		t.Fatal("replay differs")
	}
	mmppCall(t, v, r, "stop")
	invokeTestNative(t, v, mmppClass, "setPlayBackLoop", "(Z)V", r, IntValue(1))
	mmppCall(t, v, r, "start")
	check(t, v.Advance(context.Background(), 250*time.Millisecond, nil))
	if mmppInfo(t, v, r).State != shared.ClipPlaying {
		t.Fatal("loop ended")
	}
	loopState, e := v.MarshalBinary()
	check(t, e)
	check(t, v.Advance(context.Background(), 125*time.Millisecond, nil))
	loopAfter, e := v.MarshalBinary()
	check(t, e)
	check(t, v.UnmarshalBinary(loopState))
	if mustInt(t, invokeTestNative(t, v, mmppClass, "isPlayBackLoop", "()Z", r)) != 1 {
		t.Fatal("state lost loop setting")
	}
	check(t, v.Advance(context.Background(), 125*time.Millisecond, nil))
	loopReplay, e := v.MarshalBinary()
	check(t, e)
	if !bytes.Equal(loopAfter, loopReplay) {
		t.Fatal("loop replay differs")
	}
	mmppCall(t, v, r, "stop")
	if mmppInfo(t, v, r).Position != 0 {
		t.Fatal("stop did not rewind emulator position")
	}
	invokeTestNative(t, v, mmppClass, "setPlayBackLoop", "(Z)V", r, IntValue(0))
	mmppCall(t, v, r, "start")
	check(t, v.Advance(context.Background(), 150*time.Millisecond, nil))
	if mmppInfo(t, v, r).State != shared.ClipStopped {
		t.Fatal("once kept playing")
	}
}

func TestMMPPSetLoopBeforeReplacingPlayingClip(t *testing.T) {
	v := mmppVM(t, NativePolicyLGT)
	r := mmppNew(t, v)
	mmppSource(t, v, r)
	mmppCall(t, v, r, "start")
	check(t, v.Advance(context.Background(), 20*time.Millisecond, nil))
	old := mmppInfo(t, v, r)
	invokeTestNative(t, v, mmppClass, "setPlayBackLoop", "(Z)V", r, IntValue(1))
	if got := mmppInfo(t, v, r); got != old {
		t.Fatalf("setting next loop changed playing clip: before=%+v after=%+v", old, got)
	}
	mmppSource(t, v, r)
	mmppCall(t, v, r, "start")
	check(t, v.Advance(context.Background(), 250*time.Millisecond, nil))
	if got := mmppInfo(t, v, r); got.State != shared.ClipPlaying || got.RemainingPlays != -1 {
		t.Fatalf("replacement did not loop: %+v", got)
	}
}
func TestMMPPBoundsMissingUnsupportedAndPolicy(t *testing.T) {
	v := mmppVM(t, NativePolicyLGT)
	r := mmppNew(t, v)
	_, _, e := v.natives[nativeKey{mmppClass, "setMediaLocation", "(Ljava/lang/String;)V"}](context.Background(), v, r, []Value{ReferenceValue(v.NewString("missing.wav"))})
	if e == nil || !strings.Contains(e.Error(), "IOException") {
		t.Fatalf("missing resource: %v", e)
	}
	a := v.newArray("[B", []Value{IntValue(1)})
	for _, pair := range [][2]int32{{-1, 1}, {0, -1}, {1, 1}, {2147483647, 2147483647}} {
		_, _, e = v.natives[nativeKey{mmppClass, "setMediaSource", "([BII)V"}](context.Background(), v, r, []Value{ReferenceValue(a), IntValue(pair[0]), IntValue(pair[1])})
		if e == nil {
			t.Fatal("bounds succeeded")
		}
	}
	for _, m := range []struct {
		n, d string
		a    []Value
	}{{"setVolumeLevel", "(Ljava/lang/String;)V", []Value{ReferenceValue(v.NewString("101"))}}} {
		_, _, e = v.natives[nativeKey{mmppClass, m.n, m.d}](context.Background(), v, r, m.a)
		if e == nil || !strings.Contains(e.Error(), "unsupported") {
			t.Fatalf("volume guessed: %v", e)
		}
	}
	state, e := v.MarshalBinary()
	check(t, e)
	for _, p := range []NativePolicy{NativePolicySKT, NativePolicyJ2ME} {
		other := mmppVM(t, p)
		if other.natives[nativeKey{mmppClass, "<init>", "()V"}] != nil {
			t.Fatal("mmpp leaked")
		}
		if other.UnmarshalBinary(state) == nil {
			t.Fatal("cross policy restore")
		}
	}
	for k := range v.natives {
		if !standardJavaClass(k.class) && k.class != mmppClass && k.class != "mmpp/media/BackLight" && k.class != lgtVibrationClass && k.class != "mmpp/lang/MathFP" && k.class != "mmpp/microedition/lcdui/GraphicsX" && k.class != lgtPhoneClass && k.class != lgtTextFieldClass {
			t.Fatalf("OEM leaked: %v", k)
		}
	}
	other := mmppVM(t, NativePolicyLGT)
	v.RegisterNative(mmppClass, "start", "()V", nil)
	if other.natives[nativeKey{mmppClass, "start", "()V"}] == nil {
		t.Fatal("shared registry")
	}
}
