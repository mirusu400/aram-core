package brewrt

import "testing"

// A full status queue loses its oldest entry rather than ending the session
// (issue #674).
func TestSoundNotificationQueueDropsTheOldestWhenFull(t *testing.T) {
	r := newSyntheticRuntime(t)
	r.soundPlayer.callback = 0x1000
	for index := 0; index < maxSoundNotifications+5; index++ {
		if err := r.queueSoundNotification(uint32(index)); err != nil {
			t.Fatalf("status %d: %v", index, err)
		}
	}
	queued := r.soundPlayer.notifications
	if len(queued) != maxSoundNotifications {
		t.Fatalf("queue holds %d statuses", len(queued))
	}
	if queued[0].status != 5 || queued[len(queued)-1].status != maxSoundNotifications+4 {
		t.Fatalf("queue runs from status %d to %d", queued[0].status, queued[len(queued)-1].status)
	}
}
