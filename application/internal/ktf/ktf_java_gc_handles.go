package ktf

import (
	"slices"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

// markSoundingClips keeps a clip that is still playing. A title may start a
// background track on a clip it does not hold on to; the handset goes on
// playing it, so collecting the object must not stop the sound.
func (r *Runtime) markSoundingClips(mark func(uint32)) {
	for instance, clip := range r.clips {
		if clip != nil && clip.playing {
			mark(instance)
		}
	}
	if r.Services == nil || r.Services.Media == nil {
		return
	}
	for instance, serviceID := range r.clipServices {
		info, err := r.Services.Media.Info(r.ServiceOwner, serviceID)
		if err == nil && info.State != shared.ClipStopped {
			mark(instance)
		}
	}
}

// releaseUnreachableJavaHandles closes the runtime services of objects the
// collection found unreachable, before their table entries are dropped. A
// socket, file or clip the title abandoned without closing held its service
// for the rest of the session, and the service tables are small: 128 sockets,
// 1,024 files, 256 clips (issue #661).
func (r *Runtime) releaseUnreachableJavaHandles(dead func(uint32) bool) {
	if r.Services == nil {
		return
	}
	// A socket and the streams opened on it share one service. It closes only
	// when none of them is left.
	abandoned := make(map[shared.ServiceID]bool)
	held := make(map[shared.ServiceID]bool)
	for object, id := range r.socketServices {
		if id == 0 {
			continue
		}
		if dead(object) {
			abandoned[id] = true
		} else {
			held[id] = true
		}
	}
	ids := make([]shared.ServiceID, 0, len(abandoned))
	for id := range abandoned {
		if !held[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		kind, err := r.Services.Registry.Kind(id)
		if err != nil {
			continue
		}
		if kind == shared.KindHTTP {
			_ = r.Services.Network.CloseHTTP(r.ServiceOwner, id, r.Services.Events)
		} else {
			_ = r.Services.Network.CloseSocket(r.ServiceOwner, id, r.Services.Events)
		}
	}
	for _, instance := range guest.SortedUint32Keys(r.fileServices) {
		if serviceID := r.fileServices[instance]; serviceID != 0 && dead(instance) {
			_ = r.Services.Storage.Close(r.ServiceOwner, serviceID)
		}
	}
	for _, instance := range guest.SortedUint32Keys(r.clipServices) {
		if !dead(instance) {
			continue
		}
		// markSoundingClips kept every clip that was playing, so this one is
		// silent already.
		_ = r.Services.Media.DestroyClip(r.ServiceOwner, r.clipServices[instance], r.Services.Events)
	}
}
