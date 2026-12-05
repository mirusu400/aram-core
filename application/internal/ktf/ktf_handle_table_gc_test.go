package ktf

import (
	"testing"

	shared "github.com/mirusu400/aram-core/runtime"
)

// A socket, file or clip the title dropped without closing must give its
// runtime service back when the object is collected, and a database handle
// its entry (issue #661).
func TestKTFAbandonedHandlesReleaseTheirServices(t *testing.T) {
	r := newTestRuntime(t)
	object := func(class string) uint32 {
		instance, err := r.NewHostJavaObject(class)
		check(t, err)
		return instance
	}
	socket, input := object("java/lang/Object"), object("java/io/InputStream")
	socketID, err := r.Services.Network.OpenSocket(r.ServiceOwner, 2, 1)
	check(t, err)
	r.socketServices[socket], r.socketServices[input] = socketID, socketID

	file := object("java/lang/Object")
	fileID, err := r.Services.Storage.Open(r.ServiceOwner, shared.NamespacePrivate, "abandoned.dat", shared.OpenCreate|shared.OpenWrite)
	check(t, err)
	r.files[file], r.fileServices[file] = &ktfFile{namespace: shared.NamespacePrivate, name: "abandoned.dat"}, fileID

	silent, sounding := object("java/lang/Object"), object("java/lang/Object")
	silentID, err := r.Services.Media.CreateClip(r.ServiceOwner, "audio/x-smaf", 4096)
	check(t, err)
	soundingID, err := r.Services.Media.CreateClip(r.ServiceOwner, "audio/x-smaf", 4096)
	check(t, err)
	r.clips[silent], r.clipServices[silent] = &ktfClip{}, silentID
	r.clips[sounding], r.clipServices[sounding] = &ktfClip{playing: true}, soundingID

	database := object("org/kwis/msp/db/DataBase")
	r.databases[database] = &Database{Name: "abandoned"}

	thread, runnable, idle := object("java/lang/Thread"), object("java/lang/Object"), object("java/lang/Thread")
	r.ThreadTargets[thread], r.ThreadTargets[idle] = runnable, 0

	holdStream, holdRunnable := true, true
	r.AddGCRootWalker(func(mark func(uint32)) {
		if holdStream {
			mark(input)
		}
		if holdRunnable {
			mark(runnable)
		}
	})
	r.collectJavaHeap()

	// The socket object is gone but a stream on it is live: the service stays.
	if _, err := r.Services.Registry.Kind(socketID); err != nil {
		t.Fatalf("socket service closed while a stream on it is live: %v", err)
	}
	if _, kept := r.socketServices[socket]; kept {
		t.Fatal("dead socket object kept its entry")
	}
	if _, err := r.Services.Registry.Kind(fileID); err == nil {
		t.Fatal("abandoned file kept its storage handle")
	}
	if len(r.files) != 0 || len(r.fileServices) != 0 {
		t.Fatal("abandoned file kept its entries")
	}
	if _, err := r.Services.Registry.Kind(silentID); err == nil {
		t.Fatal("abandoned silent clip kept its media service")
	}
	if _, err := r.Services.Registry.Kind(soundingID); err != nil || r.clips[sounding] == nil {
		t.Fatal("a clip that is still playing was collected")
	}
	if len(r.databases) != 0 {
		t.Fatal("abandoned database handle kept its entry")
	}
	if r.ThreadTargets[thread] != runnable {
		t.Fatal("a thread whose Runnable is alive lost its entry")
	}
	if _, kept := r.ThreadTargets[idle]; kept {
		t.Fatal("an unreachable thread kept its entry")
	}

	holdStream, holdRunnable = false, false
	r.collectJavaHeap()
	if _, err := r.Services.Registry.Kind(socketID); err == nil {
		t.Fatal("socket service outlived every object that used it")
	}
	if len(r.socketServices) != 0 || len(r.ThreadTargets) != 0 {
		t.Fatalf("dead objects left %d socket and %d thread entries", len(r.socketServices), len(r.ThreadTargets))
	}
}
