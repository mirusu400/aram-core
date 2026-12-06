package guestgeom

import (
	"image"
	"testing"
)

func TestAspectWidthRoundsToNearestEvenPixel(t *testing.T) {
	for _, test := range []struct {
		height int
		aspect image.Point
		want   int
	}{
		{height: 320, aspect: image.Pt(4, 3), want: 426},   // 426.67
		{height: 320, aspect: image.Pt(3, 2), want: 480},   // exact
		{height: 320, aspect: image.Pt(16, 10), want: 512}, // exact
		{height: 320, aspect: image.Pt(16, 9), want: 568},  // 568.89
		{height: 220, aspect: image.Pt(16, 9), want: 392},  // 391.11
		{height: 160, aspect: image.Pt(16, 9), want: 284},  // 284.44
		{height: 0, aspect: image.Pt(16, 9), want: 0},
		{height: 320, aspect: image.Pt(0, 9), want: 0},
		{height: 320, aspect: image.Pt(16, 0), want: 0},
		{height: 320, aspect: image.Pt(-16, 9), want: 0},
	} {
		if got := AspectWidth(test.height, test.aspect); got != test.want {
			t.Errorf("AspectWidth(%d, %v) = %d, want %d", test.height, test.aspect, got, test.want)
		}
	}
}

func TestApplyOnlyWidensAndCaps(t *testing.T) {
	for _, test := range []struct {
		name          string
		widening      Widening
		width, height int
		want          int
	}{
		{name: "off", width: 240, height: 320, want: 240},
		{name: "pixel width", widening: Widening{Width: 480}, width: 240, height: 320, want: 480},
		{name: "pixel width never narrows", widening: Widening{Width: 200}, width: 240, height: 320, want: 240},
		{name: "aspect follows height", widening: Widening{Aspect: image.Pt(16, 9)}, width: 176, height: 220, want: 392},
		{name: "aspect on portrait 240", widening: Widening{Aspect: image.Pt(16, 9)}, width: 240, height: 320, want: 568},
		{name: "aspect never narrows landscape", widening: Widening{Aspect: image.Pt(4, 3)}, width: 400, height: 240, want: 400},
		{name: "wider request wins", widening: Widening{Width: 640, Aspect: image.Pt(4, 3)}, width: 240, height: 320, want: 640},
		{name: "cap", widening: Widening{Width: 5000}, width: 240, height: 320, want: MaxEdge},
		{name: "native beyond cap kept", widening: Widening{Width: 5000}, width: 4100, height: 320, want: 4100},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.widening.Apply(test.width, test.height); got != test.want {
				t.Fatalf("Apply(%d, %d) = %d, want %d", test.width, test.height, got, test.want)
			}
		})
	}
}

func TestEnabled(t *testing.T) {
	if (Widening{}).Enabled() {
		t.Fatal("zero widening reports enabled")
	}
	if (Widening{Aspect: image.Pt(16, 0)}).Enabled() {
		t.Fatal("unusable aspect reports enabled")
	}
	if !(Widening{Width: 320}).Enabled() || !(Widening{Aspect: image.Pt(4, 3)}).Enabled() {
		t.Fatal("usable widening reports disabled")
	}
}
