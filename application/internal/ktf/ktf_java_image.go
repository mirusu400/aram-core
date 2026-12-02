package ktf

import (
	"errors"
	"fmt"
	"github.com/mirusu400/aram-core/application/internal/guest"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"path"
	"sort"
	"strings"

	shared "github.com/mirusu400/aram-core/runtime"
)

func (r *Runtime) handleFontMethod(name, descriptor string) (uint32, error) {
	switch name + descriptor {
	case "getDefaultFont()Lorg/kwis/msp/lcdui/Font;":
		return r.ensureDefaultFont()
	case "getFont(III)Lorg/kwis/msp/lcdui/Font;":
		face, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		style, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		size, err := r.parameter(3)
		if err != nil {
			return 0, err
		}
		font := JavaFont{
			Face: face, Style: style, Size: size,
		}
		if !font.valid() {
			return r.raiseJavaException(
				"java/lang/IllegalArgumentException",
				0,
			)
		}
		return r.EnsureKTFFont(font)
	case "getHeight()I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		fontID, err := r.ensureKTFFontService(instance)
		if err != nil {
			return 0, err
		}
		metrics, err := r.Services.Text.Metrics(r.ServiceOwner, fontID)
		return uint32(metrics.Height), err
	case "getBaselinePosition()I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		fontID, err := r.ensureKTFFontService(instance)
		if err != nil {
			return 0, err
		}
		metrics, err := r.Services.Text.Metrics(r.ServiceOwner, fontID)
		return uint32(metrics.Ascent), err
	case "getFace()I", "getSize()I", "getStyle()I",
		"isBold()Z", "isItalic()Z", "isPlain()Z", "isUnderlined()Z":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		font, err := r.ktfFont(instance)
		if err != nil {
			return 0, err
		}
		switch name {
		case "getFace":
			return font.Face, nil
		case "getSize":
			return font.Size, nil
		case "getStyle":
			return font.Style, nil
		case "isBold":
			return boolWord(font.Style&1 != 0), nil
		case "isItalic":
			return boolWord(font.Style&2 != 0), nil
		case "isPlain":
			return boolWord(font.Style == 0), nil
		default:
			return boolWord(font.Style&4 != 0), nil
		}
	case "charWidth(C)I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		character, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		fontID, err := r.ensureKTFFontService(instance)
		if err != nil {
			return 0, err
		}
		glyph, err := r.Services.Text.Glyph(
			r.ServiceOwner,
			fontID,
			rune(character),
		)
		return uint32(glyph.Advance), err
	case "charsWidth([CII)I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		array, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		offset, err := r.parameter(3)
		if err != nil {
			return 0, err
		}
		count, err := r.parameter(4)
		if err != nil {
			return 0, err
		}
		text, err := r.javaCharArrayArgument(
			array, offset, count,
			"java/lang/ArrayIndexOutOfBoundsException",
		)
		if err != nil {
			return 0, err
		}
		fontID, err := r.ensureKTFFontService(instance)
		if err != nil {
			return 0, err
		}
		width, err := r.Services.Text.Measure(
			r.ServiceOwner,
			fontID,
			text,
		)
		return uint32(width), err
	case "stringWidth(Ljava/lang/String;)I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		value, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		fontID, err := r.ensureKTFFontService(instance)
		if err != nil {
			return 0, err
		}
		width, err := r.Services.Text.Measure(
			r.ServiceOwner,
			fontID,
			r.javaStringValue(value),
		)
		return uint32(width), err
	case "substringWidth(Ljava/lang/String;II)I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		value, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		offset, err := r.parameter(3)
		if err != nil {
			return 0, err
		}
		count, err := r.parameter(4)
		if err != nil {
			return 0, err
		}
		runes := []rune(r.javaStringValue(value))
		if offset > uint32(len(runes)) ||
			count > uint32(len(runes))-offset {
			return 0, nil
		}
		fontID, err := r.ensureKTFFontService(instance)
		if err != nil {
			return 0, err
		}
		width, err := r.Services.Text.Measure(
			r.ServiceOwner,
			fontID,
			string(runes[offset:offset+count]),
		)
		return uint32(width), err
	default:
		return 0, nil
	}
}

func (r *Runtime) ensureDefaultFont() (uint32, error) {
	if r.defaultFont != 0 {
		return r.defaultFont, nil
	}
	var err error
	r.defaultFont, err = r.newJavaInstance(
		"org/kwis/msp/lcdui/Font",
		12,
	)
	if err != nil {
		return 0, err
	}
	fontID, err := r.Services.Text.CreateFont(
		r.ServiceOwner,
		shared.FontDescriptor{
			Family: "aram-fallback",
			Size:   12,
		},
	)
	if err != nil {
		return 0, err
	}
	r.FontServices[r.defaultFont] = fontID
	return r.defaultFont, nil
}

func (r *Runtime) EnsureKTFFont(font JavaFont) (uint32, error) {
	if !font.valid() {
		return 0, fmt.Errorf(
			"invalid KTF font face=%d style=%d size=%d",
			font.Face,
			font.Style,
			font.Size,
		)
	}
	if font == (JavaFont{}) {
		return r.ensureDefaultFont()
	}
	for _, instance := range guest.SortedUint32Keys(r.FontServices) {
		if instance >= ktfWIPICFontServiceKey {
			continue
		}
		current, err := r.ktfFont(instance)
		if err == nil && current == font {
			return instance, nil
		}
	}
	instance, err := r.newJavaInstance("org/kwis/msp/lcdui/Font", 12)
	if err != nil {
		return 0, err
	}
	for offset, value := range []uint32{font.Face, font.Style, font.Size} {
		if err := r.WriteJavaFieldWord(
			instance,
			uint32(offset)*4,
			value,
		); err != nil {
			return 0, err
		}
	}
	if _, err := r.ensureKTFFontService(instance); err != nil {
		return 0, err
	}
	return instance, nil
}

func (r *Runtime) ktfFont(instance uint32) (JavaFont, error) {
	if instance == 0 {
		return JavaFont{}, errors.New("KTF Font instance is null")
	}
	if instance == r.defaultFont {
		return JavaFont{}, nil
	}
	var font JavaFont
	values := []*uint32{&font.Face, &font.Style, &font.Size}
	for offset, target := range values {
		value, err := r.readJavaFieldWord(instance, uint32(offset)*4)
		if err != nil {
			return JavaFont{}, err
		}
		*target = value
	}
	if !font.valid() {
		return JavaFont{}, fmt.Errorf(
			"invalid KTF Font object 0x%08x",
			instance,
		)
	}
	return font, nil
}

func (r *Runtime) ensureKTFFontService(
	instance uint32,
) (shared.ServiceID, error) {
	if serviceID := r.FontServices[instance]; serviceID != 0 {
		return serviceID, nil
	}
	font, err := r.ktfFont(instance)
	if err != nil {
		return 0, err
	}
	serviceID, err := r.Services.Text.CreateFont(
		r.ServiceOwner,
		font.descriptor(),
	)
	if err != nil {
		return 0, err
	}
	r.FontServices[instance] = serviceID
	return serviceID, nil
}

func (r *Runtime) handleImageMethod(name, descriptor string) (uint32, error) {
	switch name + descriptor {
	case "createImage(II)Lorg/kwis/msp/lcdui/Image;":
		width, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		height, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		if width == 0 || height == 0 || width > 4096 || height > 4096 {
			return 0, fmt.Errorf("invalid KTF image size %dx%d", width, height)
		}
		return r.newJavaImage(image.NewRGBA(image.Rect(
			0,
			0,
			int(width),
			int(height),
		)))
	case "createImage(Lorg/kwis/msp/lcdui/Image;)Lorg/kwis/msp/lcdui/Image;":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		source := r.images[instance]
		if source == nil {
			return r.raiseJavaException("java/lang/NullPointerException", 0)
		}
		bounds := source.Bounds()
		clone := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
		draw.Draw(clone, clone.Bounds(), source, bounds.Min, draw.Src)
		return r.newJavaImage(clone)
	case "createImage(Ljava/lang/String;)Lorg/kwis/msp/lcdui/Image;":
		nameAddress, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		return r.newJavaImageResource(nameAddress)
	case "createImage([BII)Lorg/kwis/msp/lcdui/Image;":
		array, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		offset, err := r.parameter(2)
		if err != nil {
			return 0, err
		}
		count, err := r.parameter(3)
		if err != nil {
			return 0, err
		}
		data, err := r.readJavaByteArrayRange(array, offset, count)
		if err != nil {
			return 0, err
		}
		instance, decodeErr := r.newJavaEncodedImage(data)
		if decodeErr != nil {
			return r.newJavaImage(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		}
		return instance, nil
	case "getWidth()I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		if source := r.images[instance]; source != nil {
			return uint32(source.Bounds().Dx()), nil
		}
		return 0, nil
	case "getHeight()I":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		if source := r.images[instance]; source != nil {
			return uint32(source.Bounds().Dy()), nil
		}
		return 0, nil
	case "getGraphics()Lorg/kwis/msp/lcdui/Graphics;":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		target, ok := r.images[instance].(draw.Image)
		if !ok {
			return 0, nil
		}
		graphics, err := r.newJavaInstance(
			"org/kwis/msp/lcdui/Graphics",
			4,
		)
		if err != nil {
			return 0, err
		}
		r.Graphics[graphics] = &ktfGraphics{
			Target: target,
			image:  instance,
			clip:   target.Bounds(),
			color:  color.RGBA{A: 0xff},
		}
		// The mirror waits for a draw that actually needs one. Most Graphics
		// obtained from an Image only ever run the Go drawing paths, and a
		// title that asks for one per sprite per frame filled the surface
		// table with mirrors nothing read (issue #149).
		return graphics, nil
	case "loadImage(Ljava/lang/String;Lorg/kwis/msp/lcdui/ImageObserver;)Lorg/kwis/msp/lcdui/Image;":
		// The observer never fires: the host decodes synchronously, so the
		// image is complete before the reference is returned.
		return r.handleImageMethod(
			"createImage",
			"(Ljava/lang/String;)Lorg/kwis/msp/lcdui/Image;",
		)
	case "isMutable()Z":
		instance, err := r.parameter(1)
		if err != nil {
			return 0, err
		}
		if _, mutable := r.images[instance].(draw.Image); mutable {
			return 1, nil
		}
		return 0, nil
	case "isAnimated()Z":
		// Animated sources decode to their first frame on this host.
		return 0, nil
	case "play(Lorg/kwis/msp/lcdui/ImageObserver;)V", "stop()V",
		"stopImage(Lorg/kwis/msp/lcdui/ImageObserver;)V":
		return 0, nil
	default:
		return 0, nil
	}
}

func (r *Runtime) newJavaImageResource(nameAddress uint32) (uint32, error) {
	resourceName := strings.TrimPrefix(
		strings.ReplaceAll(r.javaStringValue(nameAddress), `\`, "/"),
		"/",
	)
	resourceName = path.Clean(resourceName)
	data, ok := r.findKTFResource(resourceName)
	if !ok {
		r.trace("java_image_missing:" + resourceName)
		return r.newJavaImage(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	}
	instance, err := r.newJavaEncodedImage(data)
	if err != nil {
		return r.newJavaImage(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	}
	return instance, nil
}

// Image pixels live on the host while the guest only allocates a small object.
// Give their growth a separate collection trigger before the guest heap fills.
const ktfJavaImageCollectionBytes = 32 << 20

func (r *Runtime) newJavaImage(source image.Image) (uint32, error) {
	if r.javaImageBytesSinceGC >= ktfJavaImageCollectionBytes {
		r.collectJavaHeap()
	}
	instance, err := r.newJavaInstance("org/kwis/msp/lcdui/Image", 8)
	if err != nil {
		return 0, err
	}
	r.images[instance] = source
	bounds := source.Bounds()
	r.javaImageBytesSinceGC += uint64(bounds.Dx()) * uint64(bounds.Dy()) * 4
	return instance, nil
}

func (r *Runtime) releaseUnreachableJavaImageServices(dead func(uint32) bool) {
	for instance := range r.imageServices {
		if dead(instance) {
			r.dropJavaImageSurface(instance)
		}
	}
	for instance, asset := range r.javaAssetServices {
		if dead(instance) {
			_ = r.Services.Assets.Release(r.ServiceOwner, asset)
		}
	}
}

// ktfJavaImageSurfaceBudget is how many Image mirrors this runtime keeps. The
// surface table holds 1024 for the whole title, and the WIPI-C screen, the
// fonts and the Java frame all draw from the same table, so the Java mirrors
// take a fraction of it and give back the ones nothing has drawn through
// lately. A frame needs one mirror per Image it draws *text* into or encodes;
// everything else runs on the Go image, so a budget this size is never reached
// by a title doing ordinary work.
const ktfJavaImageSurfaceBudget = 192

// ensureJavaImageSurface materialises the service surface an Image needs only
// once something asks to draw through it. Drawing itself runs on the Go image
// in r.images; the surface is a mirror the sync path uploads to. Creating one
// per Image eagerly meant a title that decodes sprites in a loop climbed to
// the 1024-surface cap with mirrors nothing ever read.
//
// The mirror is a cache and nothing else: every pixel in it came from the Go
// image, and every host draw that writes one reads its result straight back.
// So a mirror can be dropped at any point between draws and made again from
// the Image the next time one is asked for, which is what keeps a long session
// inside the surface table however many Images the title works through
// (issue #149: 에스테반루크 reached 1024 mirrors after 4451 frames of play).
func (r *Runtime) ensureJavaImageSurface(instance uint32) (shared.ServiceID, error) {
	if surface, ok := r.imageServices[instance]; ok {
		r.touchJavaImageSurface(instance)
		return surface, nil
	}
	source := r.images[instance]
	if source == nil {
		return 0, fmt.Errorf("KTF Java image 0x%08x has no pixels", instance)
	}
	r.evictJavaImageSurfaces(instance)
	bounds := source.Bounds()
	surface, err := r.Services.Graphics.CreateSurface(
		r.ServiceOwner,
		shared.SurfaceDescriptor{
			Width:  int32(bounds.Dx()),
			Height: int32(bounds.Dy()),
			Format: shared.PixelRGBA8888,
		},
	)
	if err != nil {
		return 0, err
	}
	if err := r.Services.Graphics.ReplacePixels(
		r.ServiceOwner,
		surface,
		ktfRGBABytes(source),
	); err != nil {
		_ = r.Services.Graphics.DestroySurface(r.ServiceOwner, surface)
		return 0, err
	}
	r.imageServices[instance] = surface
	r.touchJavaImageSurface(instance)
	return surface, nil
}

// touchJavaImageSurface records that a mirror was just used, so eviction takes
// the ones a title has moved on from first.
func (r *Runtime) touchJavaImageSurface(instance uint32) {
	if r.imageSurfaceUse == nil {
		r.imageSurfaceUse = make(map[uint32]uint64, len(r.imageServices))
	}
	r.imageSurfaceTick++
	r.imageSurfaceUse[instance] = r.imageSurfaceTick
}

// evictJavaImageSurfaces drops least-recently-drawn Image mirrors until one
// more fits in the budget. keep is the Image about to be mirrored, which is
// never a victim. A Graphics that named an evicted surface loses the mapping
// too, so the next draw through it materialises the mirror again rather than
// reading a destroyed surface.
func (r *Runtime) evictJavaImageSurfaces(keep uint32) {
	if len(r.imageServices) < ktfJavaImageSurfaceBudget {
		return
	}
	candidates := make([]uint32, 0, len(r.imageServices))
	for instance := range r.imageServices {
		if instance == keep {
			continue
		}
		candidates = append(candidates, instance)
	}
	sort.Slice(candidates, func(first, second int) bool {
		left, right := candidates[first], candidates[second]
		if r.imageSurfaceUse[left] != r.imageSurfaceUse[right] {
			return r.imageSurfaceUse[left] < r.imageSurfaceUse[right]
		}
		return left < right
	})
	// Dropping a quarter of the budget at once keeps a title that works
	// through more Images than fit from paying a scan on every single draw.
	drop := len(r.imageServices) - ktfJavaImageSurfaceBudget + 1
	if quarter := ktfJavaImageSurfaceBudget / 4; drop < quarter {
		drop = quarter
	}
	if drop > len(candidates) {
		drop = len(candidates)
	}
	evicted := make(map[shared.ServiceID]bool, drop)
	for _, instance := range candidates[:drop] {
		if surface := r.dropJavaImageSurface(instance); surface != 0 {
			evicted[surface] = true
		}
	}
	if len(evicted) == 0 {
		return
	}
	for graphics, surface := range r.GraphicsServices {
		if evicted[surface] {
			delete(r.GraphicsServices, graphics)
		}
	}
	r.tracef("java_image_surface_evict:dropped=%d:live=%d",
		drop, len(r.imageServices))
}

func (r *Runtime) dropJavaImageSurface(instance uint32) shared.ServiceID {
	surface := r.imageServices[instance]
	delete(r.imageServices, instance)
	delete(r.imageSurfaceUse, instance)
	if surface == 0 {
		return 0
	}
	// Older save states can use a shared asset's frame as the mirror. That
	// surface lives until the asset's last owner releases it.
	if asset := r.javaAssetServices[instance]; asset != 0 {
		if info, err := r.Services.Assets.Info(r.ServiceOwner, asset); err == nil {
			for _, frame := range info.Frames {
				if frame.Surface == surface {
					return 0
				}
			}
		}
	}
	_ = r.Services.Graphics.DestroySurface(r.ServiceOwner, surface)
	return surface
}

// keyOutMagentaCorner drops the transparency a decoded Java Image asset
// cannot otherwise carry: some KTF titles ship org.kwis.msp.lcdui.Image
// sources as a color-keyed sprite with no real alpha at all, reusing the
// same bright-magenta convention KTF's WIPI-C native image path already
// honors (ktfIsColorKeyMagenta565) instead of an alpha channel or PNG tRNS
// chunk. 요구르팅 (issues #197, #198) ships one such icon as a paletted PNG
// whose sole palette entry is 0xff00ff with no tRNS chunk, so a
// standards-compliant decoder — correctly — returns it fully opaque, and it
// painted as a solid magenta block instead of vanishing. This only fires
// when nothing else decoded any transparency at all: an asset that already
// carries real alpha (even partial) is left alone, matching the guard the
// WIPI-C path uses before falling back to the same corner heuristic.
func keyOutMagentaCorner(source *image.NRGBA) {
	bounds := source.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return
	}
	for p := 3; p < len(source.Pix); p += 4 {
		if source.Pix[p] != 0xff {
			return
		}
	}
	red, green, blue := source.Pix[0], source.Pix[1], source.Pix[2]
	if !ktfIsColorKeyMagenta565(ktfWIPICRGB565(uint32(red), uint32(green), uint32(blue))) {
		return
	}
	for p := 0; p+3 < len(source.Pix); p += 4 {
		if source.Pix[p] == red && source.Pix[p+1] == green && source.Pix[p+2] == blue {
			source.Pix[p+3] = 0
		}
	}
}

func (r *Runtime) newJavaEncodedImage(data []byte) (uint32, error) {
	asset, err := r.Services.Assets.Decode(
		r.ServiceOwner,
		data,
		shared.DecodeOptions{},
	)
	if err != nil {
		return 0, err
	}
	info, err := r.Services.Assets.Info(r.ServiceOwner, asset)
	if err != nil || len(info.Frames) == 0 {
		_ = r.Services.Assets.Release(r.ServiceOwner, asset)
		if err == nil {
			err = fmt.Errorf("decoded KTF image has no frames")
		}
		return 0, err
	}
	pixels, err := r.Services.Graphics.RGBA(
		r.ServiceOwner,
		info.Frames[0].Surface,
	)
	if err != nil {
		_ = r.Services.Assets.Release(r.ServiceOwner, asset)
		return 0, err
	}
	// Assets exposes straight-alpha RGBA bytes. Keep them in NRGBA form:
	// image.RGBA expects premultiplied channels, and storing transparent
	// magenta there makes draw.Over leak the RGB color through alpha zero.
	source := image.NewNRGBA(image.Rect(
		0,
		0,
		int(info.Width),
		int(info.Height),
	))
	copy(source.Pix, pixels)
	keyOutMagentaCorner(source)
	instance, err := r.newJavaImage(source)
	if err != nil {
		_ = r.Services.Assets.Release(r.ServiceOwner, asset)
		return 0, err
	}
	// The decoded pixels are copied out above, so the asset and the surface it
	// owns have no further reader. Holding them was one surface and one asset
	// per decoded image, for the lifetime of the title.
	if err := r.Services.Assets.Release(r.ServiceOwner, asset); err != nil {
		return 0, err
	}
	return instance, nil
}

func ktfRGBABytes(source image.Image) []byte {
	bounds := source.Bounds()
	pixels := make([]byte, bounds.Dx()*bounds.Dy()*4)
	if rgba, ok := source.(*image.RGBA); ok {
		// An image.RGBA already holds exactly these premultiplied bytes, so
		// the rows copy straight out. The generic path below reaches every
		// pixel through color.Color, which boxes an interface value per pixel
		// and was 5% of a frame on a title that decodes sprites while it runs.
		stride := bounds.Dx() * 4
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			start := rgba.PixOffset(bounds.Min.X, y)
			row := (y - bounds.Min.Y) * stride
			copy(pixels[row:row+stride], rgba.Pix[start:start+stride])
		}
		return pixels
	}
	offset := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			red, green, blue, alpha := source.At(x, y).RGBA()
			pixels[offset+0] = uint8(red >> 8)
			pixels[offset+1] = uint8(green >> 8)
			pixels[offset+2] = uint8(blue >> 8)
			pixels[offset+3] = uint8(alpha >> 8)
			offset += 4
		}
	}
	return pixels
}

func (r *Runtime) findKTFResource(name string) ([]byte, bool) {
	_, data, ok := r.lookupKTFResource(name)
	return data, ok
}

func (r *Runtime) lookupKTFResource(name string) (string, []byte, bool) {
	if name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return "", nil, false
	}
	if data, err := r.Services.Storage.ReadFile(shared.NamespacePackage, name); err == nil {
		return name, data, true
	}
	if data, ok := r.Pkg.Resources[name]; ok {
		return name, data, true
	}
	// Prefer the complete path before trying a basename. Break ties by
	// package path so the same request always selects the same resource.
	var fullMatch, baseMatch string
	requestedPath := strings.TrimPrefix(normalizeKTFFileName(name), "/")
	base := path.Base(requestedPath)
	for candidate := range r.Pkg.Resources {
		if strings.EqualFold(strings.TrimPrefix(candidate, "/"), requestedPath) && (fullMatch == "" || candidate < fullMatch) {
			fullMatch = candidate
		}
		if strings.EqualFold(path.Base(candidate), base) && (baseMatch == "" || candidate < baseMatch) {
			baseMatch = candidate
		}
	}
	match := fullMatch
	if match == "" {
		match = baseMatch
	}
	if match != "" {
		if data, err := r.Services.Storage.ReadFile(shared.NamespacePackage, match); err == nil {
			return match, data, true
		}
		return match, r.Pkg.Resources[match], true
	}
	// A handset exposes a Clet's own written files back through
	// MC_knlGetResource: titles persist a save with MC_fsWrite and then decide
	// on the next launch by looking the same name up as a resource. 에픽크로니클PE
	// writes its speed calibration to gopt.sav, shows the "restart required"
	// notice, and exits; on the relaunch it reloads gopt.sav this way to skip
	// the calibration. Package resources are checked first, so a bundled asset
	// is never shadowed — only names absent from the jar fall through here.
	privateName := normalizeKTFFileName(name)
	if data, err := r.Services.Storage.ReadFile(shared.NamespacePrivate, privateName); err == nil {
		return privateName, data, true
	}
	return "", nil, false
}

type ktfJavaImageDraw struct {
	image  uint32
	x      int
	y      int
	anchor uint32
}

func (r *Runtime) drawKTFJavaImageRaw(
	state *ktfGraphics,
	imageAddress uint32,
	source image.Image,
	x, y int,
	anchor uint32,
) {
	if state == nil || source == nil {
		return
	}
	if anchor&8 != 0 {
		x -= source.Bounds().Dx()
	} else if anchor&1 != 0 {
		x -= source.Bounds().Dx() / 2
	}
	if anchor&32 != 0 {
		y -= source.Bounds().Dy()
	} else if anchor&2 != 0 {
		y -= source.Bounds().Dy() / 2
	}
	point := image.Pt(x+state.offset().X, y+state.offset().Y)
	targetRect := source.Bounds().Add(point.Sub(source.Bounds().Min))
	clippedRect := targetRect.Intersect(state.clip)
	sourcePoint := source.Bounds().Min.Add(
		clippedRect.Min.Sub(targetRect.Min),
	)
	if !r.drawKTFJavaImageFast(
		state,
		imageAddress,
		source,
		clippedRect,
		sourcePoint,
	) {
		draw.Draw(
			state.Target,
			clippedRect,
			source,
			sourcePoint,
			draw.Over,
		)
	}
	r.markKTFGraphicsDirty(state)
}

// ktfBlitCache holds opaque RGBA rows or the 16-bit premultiplied intermediate that
// image/draw.drawNRGBAOver recomputes from an *image.NRGBA source on every
// single blit (issue #217). That conversion - straight alpha to premultiplied
// - depends only on the source pixel, so for a sprite nothing has mutated
// since the last draw it is exactly the same arithmetic on exactly the same
// bytes. Caching it here and running only the destination-dependent half
// (drawKTFBlitOverCached) by hand is the fast path drawKTFJavaImageFast
// takes; anything it does not recognize falls back to draw.Draw unchanged.
//
// pix stores four uint16s per pixel - sr, sg, sb, sa in that order, each the
// exact uint32 drawNRGBAOver would compute before its final ">> 8" (which
// happens after adding the destination term, so it cannot be precomputed).
// Every one of those values is <= 0xffff (sa tops out at 255*0x101, and
// sr/sg/sb are bounded by sa), so uint16 carries them with no truncation:
// the cache is exact, not an approximation. That is 8 bytes/pixel versus the
// 4 the *image.NRGBA source itself already costs. Fully opaque sources only
// need the four-byte representation in opaque, since no composite remains.
type ktfBlitCache struct {
	pix    []uint16
	opaque []byte
	w, h   int
}

// newKTFBlitCache copies opaque sources and otherwise runs step 1 of
// drawNRGBAOver's inner loop once per source pixel (uint32(c)*
// 0x101*a/0xff, in that order, including the intermediate truncation from
// integer division) so the composite that reads the cache back stays bit
// for bit identical to running drawNRGBAOver fresh every frame.
func newKTFBlitCache(source *image.NRGBA) *ktfBlitCache {
	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	cache := &ktfBlitCache{
		w: width,
		h: height,
	}
	// An opaque source's NRGBA bytes are already exactly the RGBA result of
	// draw.Over. Keep that representation to copy rows on every subsequent
	// draw, using half the storage of the intermediate alpha cache.
	if source.Opaque() {
		cache.opaque = make([]byte, width*height*4)
		for row := 0; row < height; row++ {
			start := source.PixOffset(bounds.Min.X, bounds.Min.Y+row)
			copy(cache.opaque[row*width*4:(row+1)*width*4], source.Pix[start:start+width*4])
		}
		return cache
	}
	cache.pix = make([]uint16, width*height*4)
	for row := 0; row < height; row++ {
		srcOffset := source.PixOffset(bounds.Min.X, bounds.Min.Y+row)
		srcRow := source.Pix[srcOffset : srcOffset+width*4]
		dstRow := cache.pix[row*width*4 : (row+1)*width*4]
		for column := 0; column < width; column++ {
			s := srcRow[column*4 : column*4+4 : column*4+4]
			sa := uint32(s[3]) * 0x101
			sr := uint32(s[0]) * sa / 0xff
			sg := uint32(s[1]) * sa / 0xff
			sb := uint32(s[2]) * sa / 0xff
			d := dstRow[column*4 : column*4+4 : column*4+4]
			d[0] = uint16(sr)
			d[1] = uint16(sg)
			d[2] = uint16(sb)
			d[3] = uint16(sa)
		}
	}
	return cache
}

// ktfBlitCompositeM mirrors image/draw's unexported m (1<<16 - 1): the divisor
// drawNRGBAOver's composite step uses when spreading the destination term
// across the source's inverse alpha.
const ktfBlitCompositeM = 1<<16 - 1

// drawKTFBlitOverCached is step 2 of drawNRGBAOver's inner loop, hand-written
// over a known *image.RGBA destination and a cache already holding step 1's
// output. It is the same arithmetic on the same inputs as image/draw would
// compute today, so the result is bit-exact, not an approximation of it.
// cacheOrigin is sourcePoint already translated into the cache's own
// coordinate space (the cache is always addressed from its own image.Point{}
// origin, unlike the *image.NRGBA it was built from).
func drawKTFBlitOverCached(
	dst *image.RGBA,
	rect image.Rectangle,
	cache *ktfBlitCache,
	cacheOrigin image.Point,
) {
	width := rect.Dx()
	if cache.opaque != nil {
		for row := 0; row < rect.Dy(); row++ {
			dstOffset := dst.PixOffset(rect.Min.X, rect.Min.Y+row)
			srcOffset := ((cacheOrigin.Y+row)*cache.w + cacheOrigin.X) * 4
			copy(dst.Pix[dstOffset:dstOffset+width*4], cache.opaque[srcOffset:srcOffset+width*4])
		}
		return
	}
	for row := 0; row < rect.Dy(); row++ {
		dstOffset := dst.PixOffset(rect.Min.X, rect.Min.Y+row)
		dpix := dst.Pix[dstOffset : dstOffset+width*4]
		cacheRowStart := (cacheOrigin.Y+row)*cache.w*4 + cacheOrigin.X*4
		spix := cache.pix[cacheRowStart : cacheRowStart+width*4]
		for column := 0; column < width; column++ {
			s := spix[column*4 : column*4+4 : column*4+4]
			sr, sg, sb, sa := uint32(s[0]), uint32(s[1]), uint32(s[2]), uint32(s[3])
			if sa == 0 {
				continue
			}
			d := dpix[column*4 : column*4+4 : column*4+4]
			if sa == ktfBlitCompositeM {
				d[0], d[1], d[2], d[3] = uint8(sr>>8), uint8(sg>>8), uint8(sb>>8), 255
				continue
			}
			dr := uint32(d[0])
			dg := uint32(d[1])
			db := uint32(d[2])
			da := uint32(d[3])
			// The 0x101 is here for the same reason as in image/draw's own
			// drawRGBA: it is not a typo carried over by mistake.
			a := (ktfBlitCompositeM - sa) * 0x101
			d[0] = uint8((dr*a/ktfBlitCompositeM + sr) >> 8)
			d[1] = uint8((dg*a/ktfBlitCompositeM + sg) >> 8)
			d[2] = uint8((db*a/ktfBlitCompositeM + sb) >> 8)
			d[3] = uint8((da*a/ktfBlitCompositeM + sa) >> 8)
		}
	}
}

// drawKTFRGBAOver keeps mutable RGBA images out of the immutable sprite cache.
// Most pixels in these canvases are opaque or untouched transparent black, so
// they need no Porter-Duff arithmetic. Partial alpha (including non-premultiplied
// raw RGBA bytes) keeps drawCopyOver's exact byte results and traversal.
func drawKTFRGBAOver(dst *image.RGBA, rect image.Rectangle, source *image.RGBA, sourcePoint image.Point) {
	origin := rect.Min
	rect = rect.Intersect(dst.Bounds())
	rect = rect.Intersect(source.Bounds().Add(origin.Sub(sourcePoint)))
	if rect.Empty() {
		return
	}
	sourcePoint = sourcePoint.Add(rect.Min.Sub(origin))
	width, height := rect.Dx(), rect.Dy()
	destinationOffset := dst.PixOffset(rect.Min.X, rect.Min.Y)
	sourceOffset := source.PixOffset(sourcePoint.X, sourcePoint.Y)
	destinationStep, sourceStep := dst.Stride, source.Stride
	first, limit, step := 0, width*4, 4
	if rect.Min.Y > sourcePoint.Y || rect.Min.Y == sourcePoint.Y && rect.Min.X > sourcePoint.X {
		// Match image/draw even for overlapping images or distinct subimages
		// sharing pixels: read and write each pixel in the same direction.
		destinationOffset += (height - 1) * dst.Stride
		sourceOffset += (height - 1) * source.Stride
		destinationStep, sourceStep = -dst.Stride, -source.Stride
		first, limit, step = (width-1)*4, -4, -4
	}
	for row := 0; row < height; row++ {
		dpix := dst.Pix[destinationOffset : destinationOffset+width*4]
		spix := source.Pix[sourceOffset : sourceOffset+width*4]
		for offset := first; offset != limit; offset += step {
			s := spix[offset : offset+4 : offset+4]
			if s[3] == 0xff {
				copy(dpix[offset:offset+4], s)
				continue
			}
			if s[3] == 0 && s[0]|s[1]|s[2] == 0 {
				continue
			}
			// Read all source channels before writing any destination byte:
			// distinct views can alias even at a non-pixel-aligned offset.
			sr, sg, sb, sa := s[0], s[1], s[2], s[3]
			inverse := uint32(255 - sa)
			d := dpix[offset : offset+4 : offset+4]
			d[0] = ktfRGBAOverChannel(d[0], sr, inverse)
			d[1] = ktfRGBAOverChannel(d[1], sg, inverse)
			d[2] = ktfRGBAOverChannel(d[2], sb, inverse)
			d[3] = ktfRGBAOverChannel(d[3], sa, inverse)
		}
		destinationOffset += destinationStep
		sourceOffset += sourceStep
	}
}

func ktfRGBAOverChannel(destination, source byte, inverse uint32) byte {
	// drawCopyOver computes floor((floor(d*inverse*257/255)+s*257)/256).
	// The inner truncation cannot cross an integer boundary of the outer /256,
	// so this is exactly floor((d*inverse+s*255)*257/(255*256)). The numerator
	// is at most 130050*257, fitting uint32 even for invalid premultiplied RGB;
	// the final byte conversion preserves image/draw's wraparound there too.
	return byte((uint32(destination)*inverse + uint32(source)*255) * 257 / (255 * 256))
}

// drawKTFJavaImageFast takes over from draw.Draw exactly when it would have
// reached drawCopyOver or drawNRGBAOver: an RGBA canvas or NRGBA sprite blitted
// draw.Over onto an *image.RGBA destination. Any other pairing (XOR mode's own
// draw.Image wrapper, whatever else drawKTFJavaImageRaw might be asked to draw)
// returns false and drawKTFJavaImageRaw falls back to the original call
// unconditionally, rather than risk a half-handled case.
func (r *Runtime) drawKTFJavaImageFast(
	state *ktfGraphics,
	imageAddress uint32,
	source image.Image,
	clippedRect image.Rectangle,
	sourcePoint image.Point,
) bool {
	if clippedRect.Empty() {
		// draw.Draw is a no-op here too; let it take the (equally trivial)
		// fallback path rather than special-case an empty rect twice.
		return false
	}
	dst, ok := state.Target.(*image.RGBA)
	if !ok {
		return false
	}
	if rgba, ok := source.(*image.RGBA); ok {
		drawKTFRGBAOver(dst, clippedRect, rgba, sourcePoint)
		return true
	}
	nrgba, ok := source.(*image.NRGBA)
	if !ok {
		return false
	}
	cache := r.ensureKTFBlitCache(imageAddress, nrgba)
	if cache == nil {
		return false
	}
	cacheOrigin := sourcePoint.Sub(nrgba.Bounds().Min)
	if cacheOrigin.X < 0 || cacheOrigin.Y < 0 ||
		cacheOrigin.X+clippedRect.Dx() > cache.w ||
		cacheOrigin.Y+clippedRect.Dy() > cache.h {
		// The geometry drawKTFJavaImageRaw computed should never let this
		// happen, but a cache this cheap to refuse is not worth trusting
		// blindly: fall back rather than read outside the cached slice.
		return false
	}
	drawKTFBlitOverCached(dst, clippedRect, cache, cacheOrigin)
	return true
}

// ensureKTFBlitCache answers the cached step-1 output for imageAddress,
// building it if this is the first draw since the image was created or last
// invalidated. imageAddress==0 means the caller has no stable identity for
// the source (only ever true from a test built without going through
// r.images), so there is nothing to key a cache on; every ordinary draw path
// reaches here only after r.images[imageAddress] resolved to source.
//
// The cache is derived entirely from the source's pixels. Collection drops
// it with the image, and invalidateKTFBlitCache drops it when pixels change.
func (r *Runtime) ensureKTFBlitCache(
	imageAddress uint32,
	source *image.NRGBA,
) *ktfBlitCache {
	if imageAddress == 0 {
		return nil
	}
	bounds := source.Bounds()
	if cache := r.blitCaches[imageAddress]; cache != nil &&
		cache.w == bounds.Dx() && cache.h == bounds.Dy() {
		return cache
	}
	cache := newKTFBlitCache(source)
	if r.blitCaches == nil {
		r.blitCaches = make(map[uint32]*ktfBlitCache)
	}
	r.blitCaches[imageAddress] = cache
	return cache
}

// invalidateKTFBlitCache drops imageAddress's cached blit source. Called
// wherever a Graphics writes into the Image it draws for - the same
// relationship ensureGraphicsSurface and touchJavaImageSurface already use
// (ktfGraphics.image) to know which mirror to refresh - so this reuses that
// existing link rather than tracking image mutation a second way.
func (r *Runtime) invalidateKTFBlitCache(imageAddress uint32) {
	if imageAddress == 0 || r.blitCaches == nil {
		return
	}
	delete(r.blitCaches, imageAddress)
}

// markKTFGraphicsDirty records that state.Target's pixels just changed under
// the host's own hand. It is the same PixelsDirty flag ensureGraphicsSurface
// already relies on to know the service mirror is stale; drawing into a
// Graphics whose Target is a Java Image (state.image != 0) means that
// Image's cached blit source (if any) is stale in exactly the same instant,
// so both are recorded together here instead of at two separate call sites
// that could drift apart.
func (r *Runtime) markKTFGraphicsDirty(state *ktfGraphics) {
	if state == nil {
		return
	}
	state.PixelsDirty = true
	r.invalidateKTFBlitCache(state.image)
}
