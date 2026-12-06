package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/quirkdb"
	"github.com/mirusu400/aram-core/application/internal/skvmhost"
	machinecore "github.com/mirusu400/aram-core/core"
)

// The aspect request widens each title from its own native height, so a short
// 176x220 handset title and a 240x320 one come out at the same shape instead of
// one fixed pixel width.
func TestFactoryWidensKTFFramebufferByGuestAspect(t *testing.T) {
	build := func(displaySize string, widen func(*Factory)) *Machine {
		t.Helper()
		jar := testZIP(t, map[string][]byte{
			"client.bin4096": syntheticKTFClient(),
		})
		descriptor := "PID:PD000001\nAID:01020304\nMClass:GameMain\n" + displaySize
		archive := testZIP(t, map[string][]byte{
			"01020304.jar": jar,
			"__adf__":      []byte(descriptor),
		})
		factory := NewFactory()
		widen(&factory)
		created, err := factory.Create(context.Background(), machinecore.Source{
			Name:     "aspect.zip",
			ReaderAt: bytes.NewReader(archive),
			Size:     int64(len(archive)),
		})
		check(t, err)
		t.Cleanup(func() { _ = created.Close() })
		return created.(*Machine)
	}
	sixteenNine := func(f *Factory) { f.GuestAspect = image.Pt(16, 9) }

	for _, test := range []struct {
		name          string
		displaySize   string
		widen         func(*Factory)
		width, height int
	}{
		{name: "short handset", displaySize: "DisplaySize:176*220\n", widen: sixteenNine, width: 392, height: 220},
		{name: "portrait 240", displaySize: "DisplaySize:240*320\n", widen: sixteenNine, width: 568, height: 320},
		{name: "factory default", widen: sixteenNine, width: 568, height: 320},
		{name: "pixel width still honoured", displaySize: "DisplaySize:176*220\n",
			widen: func(f *Factory) { f.GuestWidthOverride = 480 }, width: 480, height: 220},
		{name: "wider of both", displaySize: "DisplaySize:176*220\n",
			widen: func(f *Factory) { f.GuestWidthOverride = 300; f.GuestAspect = image.Pt(16, 9) }, width: 392, height: 220},
	} {
		t.Run(test.name, func(t *testing.T) {
			machine := build(test.displaySize, test.widen)
			if got := machine.Framebuffer().Bounds(); got != image.Rect(0, 0, test.width, test.height) {
				t.Fatalf("framebuffer = %v, want %dx%d", got, test.width, test.height)
			}
			if got := machine.ktf.DisplayWidth(); got != uint32(test.width) {
				t.Fatalf("runtime display width = %d, want %d", got, test.width)
			}
		})
	}
}

func TestJ2MEFactoryAppliesGuestAspectToRuntime(t *testing.T) {
	archive := syntheticSKVMZIP(t, syntheticJ2MEFiles(t))
	for _, test := range []struct {
		name   string
		aspect image.Point
		want   int
	}{
		{name: "off", want: 240},
		{name: "4:3", aspect: image.Pt(4, 3), want: 426},
		{name: "16:9", aspect: image.Pt(16, 9), want: 568},
		{name: "narrower than native", aspect: image.Pt(1, 2), want: 240},
	} {
		t.Run(test.name, func(t *testing.T) {
			factory := NewFactory()
			factory.GuestAspect = test.aspect
			created, err := factory.Create(context.Background(), machinecore.Source{
				Name: "synthetic.jar", ReaderAt: bytes.NewReader(archive), Size: int64(len(archive)),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer created.Close()
			assertJavaGuestWidth(t, created.(*skvmhost.Machine), test.want, 320)
		})
	}
}

// A title whose renderer only fills part of a wide frame keeps a narrower guest
// screen, and the output is padded back to the requested width so the shape the
// person chose is kept.
func TestKTFWidescreenLimitNarrowsGuestAndPadsOutput(t *testing.T) {
	archiveFor := func(aid string) []byte {
		jar := testZIP(t, map[string][]byte{"client.bin4096": syntheticKTFClient()})
		return testZIP(t, map[string][]byte{
			aid + ".jar": jar,
			"__adf__":    []byte("PID:PD000001\nAID:" + aid + "\nMClass:GameMain\nDisplaySize:240*320\n"),
		})
	}
	archive := archiveFor("01020304")
	// The same client delivered under another carrier AID, as the corpus
	// carries several titles: a different archive, the same loaded image.
	repacked := archiveFor("01020399")
	digest := sha256.Sum256(archive)
	previous := quirkdb.WidescreenLimits
	t.Cleanup(func() { quirkdb.WidescreenLimits = previous })
	create := func(t *testing.T, data []byte, aspect image.Point) *Machine {
		t.Helper()
		factory := NewFactory()
		factory.GuestAspect = aspect
		created, err := factory.Create(context.Background(), machinecore.Source{
			Name: "limited.zip", ReaderAt: bytes.NewReader(data), Size: int64(len(data)),
		})
		check(t, err)
		machine := created.(*Machine)
		t.Cleanup(func() { _ = machine.Close() })
		return machine
	}
	quirkdb.WidescreenLimits = previous
	imageDigest := create(t, archive, image.Point{}).ImageInfo().ImageSHA256
	if imageDigest == "" || imageDigest != create(t, repacked, image.Point{}).ImageInfo().ImageSHA256 {
		t.Fatal("repacked archive does not share the loaded image identity")
	}
	byPackage := func(width int) []quirkdb.WidescreenLimit {
		return []quirkdb.WidescreenLimit{{PackageSHA256: hex.EncodeToString(digest[:]), MaxWidth: width}}
	}

	for _, test := range []struct {
		name        string
		archive     []byte
		limit       []quirkdb.WidescreenLimit
		aspect      image.Point
		guest, want int
	}{
		{name: "no limit", aspect: image.Pt(16, 9), guest: 568, want: 568},
		{name: "capped", limit: byPackage(480), aspect: image.Pt(16, 9), guest: 480, want: 568},
		{name: "cap above request", limit: byPackage(480), aspect: image.Pt(4, 3), guest: 426, want: 426},
		{name: "native only", limit: byPackage(0), aspect: image.Pt(16, 9), guest: 240, want: 568},
		{name: "native only without widening", limit: byPackage(0), guest: 240, want: 240},
		{name: "package key misses a repack", archive: repacked, limit: byPackage(320),
			aspect: image.Pt(16, 9), guest: 568, want: 568},
		{name: "image key survives repacking", archive: repacked,
			limit:  []quirkdb.WidescreenLimit{{ImageSHA256: imageDigest, MaxWidth: 320}},
			aspect: image.Pt(16, 9), guest: 320, want: 568},
	} {
		t.Run(test.name, func(t *testing.T) {
			quirkdb.WidescreenLimits = append(append([]quirkdb.WidescreenLimit(nil), previous...), test.limit...)
			data := test.archive
			if data == nil {
				data = archive
			}
			machine := create(t, data, test.aspect)
			if got := machine.frame.Bounds(); got != image.Rect(0, 0, test.guest, 320) {
				t.Fatalf("guest frame = %v, want %dx320", got, test.guest)
			}
			if got := machine.ktf.DisplayWidth(); got != uint32(test.guest) {
				t.Fatalf("runtime display width = %d, want %d", got, test.guest)
			}
			if got := machine.Framebuffer().Bounds(); got != image.Rect(0, 0, test.want, 320) {
				t.Fatalf("output = %v, want %dx320", got, test.want)
			}
		})
	}
}

// A non-KTF title narrowed by a limit is centred in the requested output, and
// an unchanged guest frame is republished rather than copied again.
func TestNarrowedGuestFrameIsCentredInPresentation(t *testing.T) {
	machine := &Machine{frame: image.NewRGBA(image.Rect(0, 0, 4, 2)), presentationWidth: 8}
	for i := range machine.frame.Pix {
		machine.frame.Pix[i] = 0xff
	}
	output, sequence := machine.framePresentationLocked()
	rgba := output.(*image.RGBA)
	if rgba.Bounds() != image.Rect(0, 0, 8, 2) {
		t.Fatalf("output bounds = %v", rgba.Bounds())
	}
	for x := 0; x < 8; x++ {
		r, _, _, _ := rgba.At(x, 1).RGBA()
		if want := x >= 2 && x < 6; (r != 0) != want {
			t.Fatalf("column %d painted=%v, want %v", x, r != 0, want)
		}
	}
	if again, next := machine.framePresentationLocked(); again != output || next != sequence {
		t.Fatal("unchanged guest frame was republished as a new frame")
	}
	machine.frame.Pix[0] = 0
	if _, next := machine.framePresentationLocked(); next == sequence {
		t.Fatal("changed guest frame kept the old presentation")
	}
}
