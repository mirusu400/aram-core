package skvm

import "testing"

// A title that creates players or clips and drops them without closing fills
// the media clip table with ones only a collection can release. Creation must
// collect and retry rather than fail for the rest of the session (issue #672).
func TestMediaCreationCollectsDroppedClips(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	check(t, vm.SetResourcesChecked(map[string][]byte{"tone.wav": synthesizeToneWAV(69, 20, 80)}))
	limit := int(vm.services.Config.Limits.Media.MaxClips)
	for index := 0; index < limit*2+8; index++ {
		invokeTestNative(t, vm, "javax/microedition/media/Manager", "createPlayer",
			"(Ljava/lang/String;)Ljavax/microedition/media/Player;", 0,
			ReferenceValue(vm.NewString("resource:/tone.wav")))
	}
	for index := 0; index < limit*2+8; index++ {
		invokeTestNative(t, vm, "com/skt/m/AudioSystem", "getAudioClip",
			"(Ljava/lang/String;)Lcom/skt/m/AudioClip;", 0,
			ReferenceValue(vm.NewString("tone.wav")))
	}
	// A clip object that survives must be able to open after the table filled.
	held := vm.NewObject("com/skt/m/AudioClip", &audioClipState{})
	vm.SetApplicationReference(held)
	for index := 0; index < limit+8; index++ {
		invokeTestNative(t, vm, "com/skt/m/AudioSystem", "getAudioClip",
			"(Ljava/lang/String;)Lcom/skt/m/AudioClip;", 0,
			ReferenceValue(vm.NewString("tone.wav")))
	}
	invokeTestNative(t, vm, "com/skt/m/AudioClip", "open", "([BII)V", held,
		ReferenceValue(0), IntValue(0), IntValue(0))
	if state, err := vm.audioClip(held); err != nil || state.clip == 0 {
		t.Fatalf("open on a full clip table: state=%+v err=%v", state, err)
	}
}
