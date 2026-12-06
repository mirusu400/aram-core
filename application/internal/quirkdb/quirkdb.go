// Package quirkdb is the per-title compatibility database. Every entry is
// keyed by exact content digests (and, where available, package metadata),
// so a title that is not listed here can never match one. Generic runtime
// code consults this package through small lookup helpers; the mechanisms
// that act on a match stay in the runtimes, but the knowledge of *which*
// titles need them lives only here. New per-title behavior belongs in this
// database, not inline in runtime code.
package quirkdb

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// TitleKey identifies one shipped KTF package build exactly.
type TitleKey struct {
	AID          string
	MainClass    string
	ClientSHA256 [sha256.Size]byte
}

func (k TitleKey) Matches(
	aid, mainClass string,
	clientSHA256 [sha256.Size]byte,
) bool {
	return aid == k.AID &&
		mainClass == k.MainClass &&
		clientSHA256 == k.ClientSHA256
}

// KTFBareJARProfile restores descriptor fields for a known distribution JAR
// that was supplied without its carrier __adf__ wrapper. A KTF JAR has no
// self-describing AID or main class, so every recovery is pinned to the digest
// of the complete input rather than its filename or archive contents alone.
type KTFBareJARProfile struct {
	PackageSHA256 string
	AID           string
	PID           string
	MainClass     string
	DisplayWidth  int
	DisplayHeight int
}

var ktfBareJARProfiles = []KTFBareJARProfile{
	{
		// Survival Diary's issue #534 attachment is byte-for-byte the JAR
		// from its KTF distribution, with only the outer descriptor omitted.
		PackageSHA256: "45ed5e7ad00607fe13894b26dc9a5e0657befa811304899f052f84e1b65dc9ef",
		AID:           "010100D2",
		PID:           "PD003813",
		MainClass:     "DeathGame",
		DisplayWidth:  240,
		DisplayHeight: 320,
	},
}

func LookupKTFBareJARProfile(packageSHA256 string) (KTFBareJARProfile, bool) {
	for _, profile := range ktfBareJARProfiles {
		if profile.PackageSHA256 == packageSHA256 {
			return profile, true
		}
	}
	return KTFBareJARProfile{}, false
}

// DisplayOverride corrects handset display metadata for a package whose
// descriptor carries a size from a different build while its client uses a
// larger fixed coordinate system.
type DisplayOverride struct {
	Key            TitleKey
	DeclaredWidth  int
	DeclaredHeight int
	Width          int
	Height         int
}

var DisplayOverrides = []DisplayOverride{
	{
		Key: TitleKey{
			AID:       "01035ACD",
			MainClass: "Clet",
			ClientSHA256: MustHash(
				"1ac810f1af96676e337817e8ddec400508924047ae652a6d34fbd3b2c94ffe96",
			),
		},
		DeclaredWidth:  176,
		DeclaredHeight: 220,
		Width:          240,
		Height:         320,
	},
	{
		// 만귀토벌전's descriptor records only the 176x220 client area. The
		// client creates a 220-row Card before showing the 20-row annunciator
		// and keeps that Card size, so its dialogue reaches physical row 239.
		Key: TitleKey{
			AID:       "0102A356",
			MainClass: "man",
			ClientSHA256: MustHash(
				"d5e1b0c9440ef2338ea5298a2f36e34b1a38cfbc0de29f524c0351c24513e0df",
			),
		},
		DeclaredWidth:  176,
		DeclaredHeight: 220,
		Width:          176,
		Height:         240,
	},
}

// KTFPresentationLimit caps the number of guest presents carried by one host
// video quantum for a title that advances gameplay on every present. Most KTF
// titles retain the wider quantum needed by incremental repaint loops.
type KTFPresentationLimit struct {
	Key           TitleKey
	MaxPerQuantum int
}

var KTFPresentationLimits = []KTFPresentationLimit{
	{
		// 거상(벚꽃단의음모) submits a complete game frame on every repaint.
		// Letting one 60 Hz host quantum carry four presents runs it at 240 fps.
		Key: TitleKey{
			AID:       "01034428",
			MainClass: "GerSang",
			ClientSHA256: MustHash(
				"10ed0d398b567c2c7544962e9fc6b2bd34538c6d846df3cb6165615446a19670",
			),
		},
		MaxPerQuantum: 1,
	},
}

// KTFMainThreadLivenessOverrides contains clients whose rendering worker waits
// for the startup thread to end while that thread remains in a sleep loop.
var KTFMainThreadLivenessOverrides = []TitleKey{
	{
		AID:       "010100D4",
		MainClass: "MapleStory",
		ClientSHA256: MustHash(
			"7857d4851ddb34e1eab47f00af573e01c217349425f3f57fd1437fe123b280f3",
		),
	},
}

// KTFDataInputStreamJavaABIs identifies clients whose AOT calls use the Java
// method entry for DataInputStream. The default native flag changes the call
// convention for these clients and leaves their read receivers null.
var KTFDataInputStreamJavaABIs = []TitleKey{
	{
		AID:       "010356DB",
		MainClass: "ED3",
		ClientSHA256: MustHash(
			"a3854ef61a5e81364d9ff8b170c768dd3d5e15c0f684e12475316fc9728ddf8e",
		),
	},
}

// KTFInitialPhoneNumberOverrides supplies a deterministic offline handset
// identity on the first launch of exact authentication-bypass clients. A
// packaged certification file remains authoritative and takes precedence.
type KTFInitialPhoneNumberOverride struct {
	Key         TitleKey
	PhoneNumber string
}

var KTFInitialPhoneNumberOverrides = []KTFInitialPhoneNumberOverride{
	{
		// Hero's Lore 5's KTF authentication-bypass build needs a subscriber
		// number to create its first-run data. Relaunch then consumes that data
		// with the property unavailable; exposing it again selects the retired
		// carrier path and ends at error 300.
		Key: TitleKey{
			AID:       "01042B12",
			MainClass: "Clet",
			ClientSHA256: MustHash(
				"303872f7e970a63cd694e2d67e1662615504fa4e0f9695d14c72e3bfe24e3bbb",
			),
		},
		PhoneNumber: "01000000000",
	},
}

// MenuForegroundOverlay describes a title that draws its menu labels before
// a full-menu overlay image and expects the labels to stay visible: the
// runtime defers recognized label draws and replays them above the overlay.
// Currently 다이어트 타이쿤 (Diet Tycoon).
type MenuForegroundOverlay struct {
	Key            TitleKey
	LabelHashes    [][sha256.Size]byte
	LabelMaxWidth  int
	LabelMaxHeight int
	OverlayHash    [sha256.Size]byte
	OverlayX       int
	OverlayY       int
	OverlayAnchor  uint32
	OverlayWidth   int
	OverlayHeight  int
}

var MenuForegroundOverlays = []MenuForegroundOverlay{
	{
		Key: TitleKey{
			AID:       "01034DCD",
			MainClass: "Diet",
			ClientSHA256: MustHash(
				"fb86d238b6ac2a3c38277ba0bc42670cfdb67ed64352d44d908864847cd36083",
			),
		},
		LabelHashes: [][sha256.Size]byte{
			MustHash("58f6aea343436ad866a77e94001fd0934a7bb18b70b113e9d36b637f054b95ad"),
			MustHash("8f9980866ceea846f1b583847625c81a4bcb985c27b47f15f9122641bf91c537"),
			MustHash("ba8004f816d161dff94759f694d016577bf9e4b734c36e21c52e6ab401679551"),
			MustHash("ca7ce962d1948d7324c65977e9a2f4ecd66d399a8c14e66b3984f307239983e0"),
			MustHash("5090a8aadebc9399d3420aad83eba1caba5b747d2c1508f493ef7bf8ff1087b7"),
			MustHash("953e2a4018d4f045680772fcbb3f85efadc82daf0c6de4b0b1f5b8553b1e4faa"),
			MustHash("aa5713be67f1b520e610d7ba1776a2a62652507781dd3c60050d62906c597298"),
		},
		LabelMaxWidth:  64,
		LabelMaxHeight: 16,
		OverlayHash: MustHash(
			"bcd3334f9a0ffe548975d8a38676e9d2104c798d5633a2efa8abc5921ddaba40",
		),
		OverlayX:      23,
		OverlayY:      145,
		OverlayAnchor: 0,
		OverlayWidth:  195,
		OverlayHeight: 107,
	},
}

// KTFJavaImageOrigin shifts screen-image blits for a client whose image
// coordinates are relative to the centre of its card. Clears and text remain
// in ordinary card coordinates, so this offset must not affect other Graphics
// operations or images drawn into an offscreen canvas.
type KTFJavaImageOrigin struct {
	Key  TitleKey
	X, Y int
}

var KTFJavaImageOrigins = []KTFJavaImageOrigin{
	{
		// 수호지무쌍전 paints its 176x200 title around (-88,-102): its
		// lightning, character and menu sprites are clipped to the top-left
		// corner unless screen-image blits restore that centre origin (#347).
		Key: TitleKey{
			AID:       "01031A53",
			MainClass: "SuhoziJlet",
			ClientSHA256: MustHash(
				"797c8843f08f4a2f375467713d6b474c1d0114a512b1979ed03a5e23dac5b8cb",
			),
		},
		X: 88,
		Y: 102,
	},
}

// SKVMTitleKey identifies one shipped SKT MIDlet package build exactly. The
// digest is the lowercase hex SHA-256 of the whole distributed package, which
// is what the SKVM host already carries for the loaded input.
type SKVMTitleKey struct {
	PackageSHA256 string
	MainClass     string
	ProgramName   string
}

// SKVMNoticeErrorText identifies the XSpeed Snowboard build whose offline
// notice branch fills notice[] while DrawNotice reads m_strHelpText[].
// Only that exact package may borrow the error text for the notice screen.
func SKVMNoticeErrorText(packageSHA256 string) bool {
	return packageSHA256 == "0262a4fe3389fc957b2597e92f71a1c17db91e0728b656042b8a14f7f345c2af"
}

func (k SKVMTitleKey) Matches(packageSHA256, mainClass, programName string) bool {
	return packageSHA256 == k.PackageSHA256 &&
		mainClass == k.MainClass &&
		programName == k.ProgramName
}

// RaptorTitleKey identifies one exact LGT Raptor package. The package digest
// pins every resource and descriptor byte while AID and main class make the
// intended WIPI-C application identity explicit; neither is a display-profile
// or title-name heuristic.
type RaptorTitleKey struct {
	PackageSHA256 string
	AID           string
	MainClass     string
}

func (k RaptorTitleKey) Matches(packageSHA256, aid, mainClass string) bool {
	return packageSHA256 == k.PackageSHA256 &&
		aid == k.AID &&
		mainClass == k.MainClass
}

// RaptorJavaCallFallbacks covers Java exceptions that the Raptor AOT bridge
// cannot unwind into guest catch blocks. Each fallback is limited to one
// observed call shape in an exact package.
type RaptorJavaCallFallbacks struct {
	Key                       RaptorTitleKey
	NullParseIntZero          bool
	NegativeVectorElementNull bool
}

var RaptorJavaCallCompatibilities = []RaptorJavaCallFallbacks{
	{
		Key: RaptorTitleKey{
			PackageSHA256: "517ed32c92d60a0c26a14ea913160901bfd5e6da68464b6a12c9c13e2d8f08d2",
			AID:           "0002AC6E",
			MainClass:     "SAttack",
		},
		NullParseIntZero: true,
	},
	{
		Key: RaptorTitleKey{
			PackageSHA256: "cc459b651088e7657808bacf65c48bebea1f259d377657d913822db1f6515d56",
			AID:           "00012640",
			MainClass:     "ft2Jlet",
		},
		NegativeVectorElementNull: true,
	},
}

func LookupRaptorJavaCallFallbacks(packageSHA256, aid, mainClass string) RaptorJavaCallFallbacks {
	for _, entry := range RaptorJavaCallCompatibilities {
		if entry.Key.Matches(packageSHA256, aid, mainClass) {
			return entry
		}
	}
	return RaptorJavaCallFallbacks{}
}

// RaptorInvalidDrawCall identifies a title's optional draw dispatch that may
// encounter an empty or invalid sprite slot. ReturnLR is the Thumb return
// address of the virtual call, not a general permission to run code at address
// zero. Object is the exact bad receiver observed at that callsite.
type RaptorInvalidDrawCall struct {
	Key            RaptorTitleKey
	ReturnLR       uint32
	MethodRegister uint32
	ObjectRegister uint32
	Object         uint32
}

var raptorInvalidDrawCalls = []RaptorInvalidDrawCall{
	{
		// Hybrid's 0x31bb0 draw dispatcher selects an empty object from its
		// resource table. The virtual target at 0x31c16 is then zero. The
		// surrounding drawing continues when that single empty item is skipped.
		Key: RaptorTitleKey{
			PackageSHA256: "e68b1c8aef85c584dc6e5e225f0c226641b23f6c523bf0f59eb662151f9cf954",
			AID:           "0002996E",
			MainClass:     "Clet",
		},
		ReturnLR:       0x00031c1b,
		MethodRegister: 4,
		ObjectRegister: 5,
		Object:         0,
	},
	{
		// Zenonia 2's ice-boss scene can leave sprite ID 105 in a draw
		// record whose virtual method slot is empty. The dispatcher calls
		// through address zero at 0x70eea; skipping that one absent sprite
		// lets the remainder of the frame continue (#535).
		Key: RaptorTitleKey{
			PackageSHA256: "601556233e719a97860d38f6d413673c2996b1a7010438504663c98b86ec776c",
			AID:           "0002C004",
			MainClass:     "Clet",
		},
		ReturnLR:       0x00070eef,
		MethodRegister: 4,
		ObjectRegister: 5,
		Object:         105,
	},
	{
		// Real Soccer Manager 2009 leaves one optional transition object empty
		// after dismissing its usage notice. The following draw/update helpers
		// call two adjacent virtual slots on that same nil entry; skipping only
		// these exact calls lets the resource load and title screen continue.
		Key: RaptorTitleKey{
			PackageSHA256: "b7699c10dfd1992814d26294e32c1376820802532eb5f70ba959a71ebd31ea45",
			AID:           "00028DE8",
			MainClass:     "Clet",
		},
		ReturnLR:       0x0011516f,
		MethodRegister: 3,
		ObjectRegister: 0,
		Object:         0,
	},
	{
		Key: RaptorTitleKey{
			PackageSHA256: "b7699c10dfd1992814d26294e32c1376820802532eb5f70ba959a71ebd31ea45",
			AID:           "00028DE8",
			MainClass:     "Clet",
		},
		ReturnLR:       0x0011a46b,
		MethodRegister: 3,
		ObjectRegister: 1,
		Object:         0,
	},
	{
		Key: RaptorTitleKey{
			PackageSHA256: "b7699c10dfd1992814d26294e32c1376820802532eb5f70ba959a71ebd31ea45",
			AID:           "00028DE8",
			MainClass:     "Clet",
		},
		ReturnLR:       0x0011a477,
		MethodRegister: 3,
		ObjectRegister: 4,
		Object:         0,
	},
}

// LookupRaptorInvalidDrawCall accepts only a verified package and its observed
// invalid virtual-call return address. It returns the registers and receiver
// value that must also match before the call may be skipped.
func LookupRaptorInvalidDrawCall(
	packageSHA256, aid, mainClass string,
	returnLR uint32,
) (methodRegister, objectRegister, object uint32, ok bool) {
	for _, entry := range raptorInvalidDrawCalls {
		if entry.Key.Matches(packageSHA256, aid, mainClass) &&
			entry.ReturnLR == returnLR {
			return entry.MethodRegister, entry.ObjectRegister, entry.Object, true
		}
	}
	return 0, 0, 0, false
}

// RaptorSystemProperty supplies handset identity values for a package which
// ships an explicit supported-model table. Generic titles keep the runtime's
// ordinary LGT-era defaults.
type RaptorSystemProperty struct {
	Key        RaptorTitleKey
	Properties map[string]string
}

var RaptorSystemProperties = []RaptorSystemProperty{
	{
		// RhythmStar 1's res/Init/Init.txt contains timing rows only for
		// CANU801EX and IM-U160L. Its distribution metadata identifies CANU801EX;
		// an unrelated model falls through to the carrier download-only flow.
		Key: RaptorTitleKey{
			PackageSHA256: "5dc5d7091c017d3801e32d62814706ccdf4a9f6e4e9cc92bd00ea525da7202a4",
			AID:           "00025DAF",
			MainClass:     "startClet",
		},
		Properties: map[string]string{
			"PHONEMODEL": "CANU801EX",
		},
	},
}

func LookupRaptorSystemProperties(
	packageSHA256, aid, mainClass string,
) (map[string]string, bool) {
	for _, entry := range RaptorSystemProperties {
		if entry.Key.Matches(packageSHA256, aid, mainClass) {
			properties := make(map[string]string, len(entry.Properties))
			for name, value := range entry.Properties {
				properties[name] = value
			}
			return properties, true
		}
	}
	return nil, false
}

// RaptorLegacyFullSurfaceTitle names a package that ran on the whole 240x320
// primary surface while other Raptor Clets still drew below a 24-row handset
// strip. Every Clet has the whole surface now, so the list no longer changes
// how a title runs. It is kept, and must not grow, because a save state from
// that period does not record which of the two geometries the Clet had cached.
type RaptorLegacyFullSurfaceTitle struct {
	Key RaptorTitleKey
	// AllowWiderWidth extends the entry to the guest framebuffers widened by
	// the widescreen setting. The other entries applied at 240 columns only.
	AllowWiderWidth bool
}

var RaptorLegacyFullSurfaceTitles = []RaptorLegacyFullSurfaceTitle{
	{Key: RaptorTitleKey{ // Anima
		PackageSHA256: "3ff5948e235e86e9e6f490666b0389c05a5171aefd36729b73639be138875206",
		AID:           "0003266D",
		MainClass:     "Clet",
	}},
	{Key: RaptorTitleKey{ // MapleStory Thief
		PackageSHA256: "1eaa92092bee50e2dc2d7649f9d9e60812f22a67371fdec905215bf7e5d38f20",
		AID:           "0002787C",
		MainClass:     "Clet",
	}, AllowWiderWidth: true},
	{Key: RaptorTitleKey{ // Zenonia 1
		PackageSHA256: "3cc7a9b4cb15818cdd5a66f7e520c7b9b36f1df8d2df096aafa961b1cb2b682c",
		AID:           "00027BAA",
		MainClass:     "Clet",
	}},
	{Key: RaptorTitleKey{ // Zenonia 2
		PackageSHA256: "601556233e719a97860d38f6d413673c2996b1a7010438504663c98b86ec776c",
		AID:           "0002C004",
		MainClass:     "Clet",
	}, AllowWiderWidth: true},
	{Key: RaptorTitleKey{ // 아이뮤지션2
		PackageSHA256: "3ceae1d40ab7c935e7f57d3851c5516dd7295799d202c7d61196566ce30d56bb",
		AID:           "00032548",
		MainClass:     "Clet",
	}},
	{Key: RaptorTitleKey{ // 하이브리드2
		PackageSHA256: "320a5360a0f314d096a9ad3f219114b47d2e4e5a36a30f07c36841f797fbf20a",
		AID:           "0002E18D",
		MainClass:     "Clet",
	}},
	{Key: RaptorTitleKey{ // 액션퍼즐패밀리4 (issue #587)
		PackageSHA256: "0b8c8f62e5b6364eca377468087adfdcfe580ea479c373c3e48bbae34bac5888",
		AID:           "000315C6",
		MainClass:     "Clet",
	}},
}

// RaptorLegacyFullSurface reports whether a save state of this exact package,
// written before Raptor states recorded their screen origin, used the whole
// primary surface at the given framebuffer size.
func RaptorLegacyFullSurface(
	packageSHA256, aid, mainClass string,
	framebufferWidth, framebufferHeight int,
) bool {
	if framebufferHeight != 320 {
		return false
	}
	for _, entry := range RaptorLegacyFullSurfaceTitles {
		if entry.Key.Matches(packageSHA256, aid, mainClass) &&
			(framebufferWidth == 240 || entry.AllowWiderWidth && framebufferWidth > 240) {
			return true
		}
	}
	return false
}

// WidescreenLimit is a title whose renderer cannot fill an arbitrarily wide
// guest framebuffer. MaxWidth is the widest guest width the experimental
// widescreen setting may give it; zero keeps the native width. The output keeps
// the requested width with the guest frame centred in it, so a limited title
// shows margins instead of the black columns, holes, or stranded HUD its own
// renderer would leave.
//
// ImageSHA256 names the title by its loaded image (the identity the cheat
// catalog and the Compatibility Report use), which survives repacking into
// another archive; PackageSHA256 names one exact archive. Set one of them.
type WidescreenLimit struct {
	ImageSHA256   string
	PackageSHA256 string
	MaxWidth      int
}

var WidescreenLimits = []WidescreenLimit{
	// A KTF baseball title whose 240-pixel field renderer leaves holes in a
	// wider frame (issue #478).
	{PackageSHA256: "dc0d66e4b30063449eff465e2b2f453a4c81892835b5660754cf6c1ae71e4d14"},
	// 이노티아 연대기 2 (KTF) draws its field into a 384-pixel window but
	// anchors its HUD and dialogue to the screen edges, which strands them on
	// black beyond the field in a wider frame.
	{ImageSHA256: "575673d2032932da46a8d04f73892b695649c96ce86d8051e5da125439f31de5", MaxWidth: 384},
	// 영웅서기 3 (KTF) fills a 480-pixel field and leaves black columns beyond.
	{ImageSHA256: "98d6ab827602ce5cd9fddcb20004dd956ce6cd9cf9e869b43cfdcd003b3bd96f", MaxWidth: 480},
	// Titles that lay their screen out in the left native columns but place
	// some elements by the width they are given. Those elements land past the
	// native columns, so the presentation cannot centre the rest, and a centred
	// picture would cut them off. At their native width both line up again.
	//
	// 금광을 찾아서 (KTF): a status badge near the right edge.
	{ImageSHA256: "958a523669d67a9c3c83360a17fa4d91b50ef0bdb8bc676e9c31ae0c347d7ed7"},
	// 창세기전 CROW2 (KTF): pop-up text centred in the whole frame.
	{ImageSHA256: "71d48a4cb2d088ac0be32a60fe43dc0a67f7bd7e7473e6e17f622d05acffb1d0"},
}

// WidescreenMaxWidth reports the widest guest width a title supports, and
// whether it has a limit at all. Digests compare case-insensitively; an empty
// digest matches nothing.
func WidescreenMaxWidth(packageSHA256, imageSHA256 string) (int, bool) {
	for _, limit := range WidescreenLimits {
		if limit.ImageSHA256 != "" && strings.EqualFold(limit.ImageSHA256, imageSHA256) ||
			limit.PackageSHA256 != "" && strings.EqualFold(limit.PackageSHA256, packageSHA256) {
			return limit.MaxWidth, true
		}
	}
	return 0, false
}

// This Clet stores resource names in packed fields without a terminating NUL.
// MC_knlGetResourceID otherwise reads bytes from the following binary field and
// misses resources that are present in the exact package.
var RaptorUnterminatedResourceNameTitles = []RaptorTitleKey{{
	PackageSHA256: "1eaa92092bee50e2dc2d7649f9d9e60812f22a67371fdec905215bf7e5d38f20",
	AID:           "0002787C",
	MainClass:     "Clet",
}}

func HasRaptorUnterminatedResourceNames(packageSHA256, aid, mainClass string) bool {
	for _, key := range RaptorUnterminatedResourceNameTitles {
		if key.Matches(packageSHA256, aid, mainClass) {
			return true
		}
	}
	return false
}

// RaptorScreenStripTitle names a Clet that adds the handset's status strip to
// the screen's raw pixel pointer itself: it draws through that pointer at
// "pixels + Rows lines" and expects to land where MC_grpPutPixel(0, 0) does.
// Other Clets take the strip from the difference between the two heights the
// runtime reports, which is zero here, so only a hard-coded strip needs naming.
type RaptorScreenStripTitle struct {
	RaptorTitleKey
	Rows int
}

var RaptorScreenStripTitles = []RaptorScreenStripTitle{{
	RaptorTitleKey: RaptorTitleKey{
		PackageSHA256: "6bc7f65e30221d9fed18723929a89ba765e83079f6e8f5ef6546a89b35544f99",
		AID:           "0002732B",
		MainClass:     "Clet",
	},
	Rows: 24,
}}

// LookupRaptorScreenStripRows returns how many lines above the drawing origin
// the exact package expects the screen's raw pixel pointer to start.
func LookupRaptorScreenStripRows(packageSHA256, aid, mainClass string) int {
	for _, entry := range RaptorScreenStripTitles {
		if entry.Matches(packageSHA256, aid, mainClass) {
			return entry.Rows
		}
	}
	return 0
}

// RaptorResourceBytesHelper identifies a title-local static helper that takes
// a java/lang/String resource name and returns the JAR entry as a byte array.
// Some LGT runtimes implement this helper through carrier-private filesystem
// imports which are unavailable outside the handset firmware.
type RaptorResourceBytesHelper struct {
	Key     RaptorTitleKey
	Address uint32
}

var RaptorResourceBytesHelpers = []RaptorResourceBytesHelper{
	{
		// 놈3 routes every packaged image through a compiler-emitted helper whose
		// carrier-private lookup returns null without the original LGT firmware.
		Key: RaptorTitleKey{
			PackageSHA256: "b475b63996844c2b4108224ec6ddb15f31ba8ac336dffcbebc4985d29009e930",
			AID:           "00015E3D",
			MainClass:     "Clet",
		},
		Address: 0x00032338,
	},
}

func LookupRaptorResourceBytesHelper(
	packageSHA256, aid, mainClass string,
) (RaptorResourceBytesHelper, bool) {
	for _, entry := range RaptorResourceBytesHelpers {
		if entry.Key.Matches(packageSHA256, aid, mainClass) {
			return entry, true
		}
	}
	return RaptorResourceBytesHelper{}, false
}

// RaptorImagePatch repairs one exact word in a known modified package. The
// expected value is part of the entry so a different build can never be
// silently rewritten even if package metadata is reused.
type RaptorImagePatch struct {
	Key         RaptorTitleKey
	Address     uint32
	Expected    uint32
	Replacement uint32
}

var RaptorImagePatches = []RaptorImagePatch{
	{
		// The 배틀몬스터1 "0코인+포획률" repack replaced the literal call
		// target at 0x000cfc98 with the first push instruction from the
		// intended callee. The call at 0x000cf8ec consequently branches to
		// 0xe92dd810 during battle. The unmodified 00025C2B module pins the
		// intended target as 0x000d8640, and the fault report records zero
		// executable-memory invalidations, so the bad word came from the repack.
		Key: RaptorTitleKey{
			PackageSHA256: "b15f57f7aa597159a8495c04de2b987c2bdf72d9e5ae067c714360e2fec973f5",
			AID:           "00025C2B",
			MainClass:     "Jp",
		},
		Address:     0x000cfc98,
		Expected:    0xe92dd810,
		Replacement: 0x000d8640,
	},
	{
		// SD Korean War's effect-table accessor calls the Raptor
		// ArrayIndexOutOfBoundsException helper, which never returns on a
		// handset. ARAM cannot decode this SDK's catch tables, so it resumes at
		// the guarded load and treats an adjacent heap word as a byte-array
		// reference. The enemy-attack report reached effect index 165735 while
		// turning that bogus array into /img/effect_###.png names. Return null
		// from this exact accessor after the failed check instead of executing
		// the invalid load. The companion patch below handles that null at the
		// boundary of the caller which would have propagated the exception.
		Key: RaptorTitleKey{
			PackageSHA256: "61ed69520fd34679be0a72029d4bbee25d10799e6c7dfeb9cefd8960a24bcb80",
			AID:           "0002046B",
			MainClass:     "Clet",
		},
		Address:     0x00032f68,
		Expected:    0x00ab68a2, // ldr r2,[r4,#8]; lsls r3,r5,#2
		Replacement: 0xe0012000, // movs r0,#0; b 0x00032f70
	},
	{
		// o.a(I)V receives the null returned by the repaired accessor above.
		// Its own null check raises another undeliverable exception before a
		// dereference. End the void method at that check, matching the
		// observable result of the exception escaping this effect loader.
		Key: RaptorTitleKey{
			PackageSHA256: "61ed69520fd34679be0a72029d4bbee25d10799e6c7dfeb9cefd8960a24bcb80",
			AID:           "0002046B",
			MainClass:     "Clet",
		},
		Address:     0x000150c6,
		Expected:    0x4b732000, // movs r0,#0; ldr r3,=throw
		Replacement: 0x46c0e0d7, // b 0x00015278; nop
	},
}

func LookupRaptorImagePatches(
	packageSHA256, aid, mainClass string,
) []RaptorImagePatch {
	var matches []RaptorImagePatch
	for _, entry := range RaptorImagePatches {
		if entry.Key.Matches(packageSHA256, aid, mainClass) {
			matches = append(matches, entry)
		}
	}
	return matches
}

// RaptorAudioCompatibility records an audio lifetime correction for one exact
// package. PreserveStoppedLoops is reserved for titles which reuse their only
// registered clip for effects after explicitly stopping an infinite BGM loop.
type RaptorAudioCompatibility struct {
	Key                  RaptorTitleKey
	PreserveStoppedLoops bool
}

var RaptorAudioCompatibilities = []RaptorAudioCompatibility{
	{
		// MapleStory Pirate stops its looping track, clears the same clip, and
		// loads a one-shot effect when both in-game sound categories are on.
		// Preserve that loop as the title's combined-sound option expects.
		Key: RaptorTitleKey{
			PackageSHA256: "7f2c396bced5abba51e93cd1509eb06102ba9fec33d8ec96f79258c2ee3b039c",
			AID:           "0002A4F0",
			MainClass:     "Clet",
		},
		PreserveStoppedLoops: true,
	},
}

func LookupRaptorAudioCompatibility(
	packageSHA256, aid, mainClass string,
) (RaptorAudioCompatibility, bool) {
	for _, entry := range RaptorAudioCompatibilities {
		if entry.Key.Matches(packageSHA256, aid, mainClass) {
			return entry, true
		}
	}
	return RaptorAudioCompatibility{}, false
}

// LGTCanvas records a handset size when an LGT MIDlet has no display metadata
// and packs its screen art inside a resource format that image inference cannot
// inspect. The exact package digest prevents unrelated MIDlets from matching.
type LGTCanvas struct {
	PackageSHA256  string
	MainClass      string
	InferredWidth  int
	InferredHeight int
	Width          int
	Height         int
}

var LGTCanvases = []LGTCanvas{
	{
		// World Tennis packs 120-pixel-wide title and menu PNGs in .msr
		// containers. Its missing MIDletX-LCD-Size left a 240x320 canvas,
		// making the game occupy only the top-left quarter (#342).
		PackageSHA256:  "c065052a8ea712cbe970ee42e591c1f65189bde57521a24879a0bce8d2ff0837",
		MainClass:      "WT",
		InferredWidth:  240,
		InferredHeight: 320,
		Width:          120,
		Height:         160,
	},
	{
		// Dark Wind's small build uses 120-pixel-wide screen art, while its
		// status strip follows Canvas.getHeight and lands at y=300 on 240x320.
		PackageSHA256:  "553faf5abdea80d63a069e30944b09227a1bad0677fb52ad8b9c4d6f06632580",
		MainClass:      "DarkWind",
		InferredWidth:  240,
		InferredHeight: 320,
		Width:          120,
		Height:         160,
	},
	{
		// Dark Wind's large build includes a 176x220 title background.
		PackageSHA256:  "c1716326874965bf0eec3f9226b0827235b1952559182c46ac7054fd5cd35f82",
		MainClass:      "DarkWind",
		InferredWidth:  240,
		InferredHeight: 320,
		Width:          176,
		Height:         220,
	},
	{
		// Do's JAD declares a 176x200 game area and its menu assets are
		// 176 pixels wide; the handset adds a 20-pixel command strip.
		PackageSHA256:  "b7b2e9579545bf8e0ae06c48b57ad05187dcbcb423a4838ef811edf51df58b52",
		MainClass:      "Do",
		InferredWidth:  240,
		InferredHeight: 320,
		Width:          176,
		Height:         220,
	},
	{
		// GgoGgoDak's menus and game scenes use 120-pixel-wide images.
		PackageSHA256:  "5e87f5b649860a6c3e80f794882e5dc2e57a96c268b1e479af7af101d17e0160",
		MainClass:      "MyMIDlet",
		InferredWidth:  240,
		InferredHeight: 320,
		Width:          120,
		Height:         160,
	},
	{
		// Churining declares a 176x200 game area and uses 176-pixel-wide
		// artwork. At 240x320, its falling-block loop computes row 9 for an
		// eight-row board and throws ArrayIndexOutOfBoundsException.
		PackageSHA256:  "cd18ad615cbf2bd2f14c3e711002019582a2512247f2ce10b7b8eef2abb387c3",
		MainClass:      "Churining",
		InferredWidth:  240,
		InferredHeight: 320,
		Width:          176,
		Height:         200,
	},
}

func LookupLGTCanvas(packageSHA256, mainClass string, inferredWidth, inferredHeight int) (LGTCanvas, bool) {
	for _, entry := range LGTCanvases {
		if entry.PackageSHA256 == packageSHA256 && entry.MainClass == mainClass &&
			entry.InferredWidth == inferredWidth && entry.InferredHeight == inferredHeight {
			return entry, true
		}
	}
	return LGTCanvas{}, false
}

// LGTWallEpoch keeps a packaged save's elapsed-time simulation near its
// original handset date. The package digest confines the adjustment to that
// exact shipped archive.
type LGTWallEpoch struct {
	PackageSHA256 string
	MainClass     string
	Millis        int64
}

var LGTWallEpochs = []LGTWallEpoch{
	{
		// Mini Gochi's bundled save starts on 2006-07-01 04:05:27 UTC. The
		// default 2007 clock makes its startup replay roughly 264,000 minutes.
		PackageSHA256: "54fce8ed446d8a68affee15ba328c3ecdac5dc367e54828e251c35074cdf6501",
		MainClass:     "Feel",
		Millis:        1151726727590,
	},
}

func LookupLGTWallEpoch(packageSHA256, mainClass string) (int64, bool) {
	for _, entry := range LGTWallEpochs {
		if entry.PackageSHA256 == packageSHA256 && entry.MainClass == mainClass {
			return entry.Millis, true
		}
	}
	return 0, false
}

// SKVMCanvas records the handset canvas one SKT MIDlet build was authored for.
// An SKT descriptor never declares a display size, and a title that packs its
// art into opaque resource blobs offers nothing to infer one from, so a build
// whose layout only closes up on a particular handset is recorded here rather
// than guessed.
type SKVMCanvas struct {
	Key SKVMTitleKey
	// InferredWidth and InferredHeight, when non-zero, additionally require
	// the geometry the host inferred from the package assets.
	InferredWidth  int
	InferredHeight int
	// Width and Height, when non-zero, replace the inferred geometry.
	Width  int
	Height int
	// CanvasHeightInset16 reports Canvas.getHeight() 16 pixels short of the
	// framebuffer, matching an SKT handset that reserved a system strip while
	// drawing still covered the complete display. The host also enables it,
	// without an entry, for any package whose bytecode computes
	// `getHeight() + 16` (aram-core #573).
	CanvasHeightInset16 bool
	// InclusiveSetClip interprets nonnegative setClip extents as inclusive
	// offsets, matching selected pre-MIDP-2 handset implementations.
	InclusiveSetClip bool
}

var SKVMCanvases = []SKVMCanvas{
	{
		// Magical Princess adds the 16-pixel system strip to Canvas.getHeight().
		// Its 20-row tile map is 320 pixels high; reporting the full framebuffer
		// as the Canvas height makes the title scroll to -16 and index row -1.
		Key: SKVMTitleKey{
			PackageSHA256: "9a2cf5ffc9d30641bb482f952b03cb7e9daf46d7012a69a2ad83db62599a53ac",
			MainClass:     "Game",
			ProgramName:   "0048926642",
		},
		InferredWidth:       240,
		InferredHeight:      320,
		CanvasHeightInset16: true,
	},
	{
		// Monster Boy's clip wrapper passes tile extents 15,15 for a 16x16
		// tile. Its alternate handset branch adds one to each extent, but
		// this shipped build selects the inclusive handset branch (#296).
		// Do not change standard MIDP clipping for any unlisted package.
		Key: SKVMTitleKey{
			PackageSHA256: "c6cadf75c454638e2c14f7549a2062e7c37680c1eaf9536ec0d4bfb20acfe3c2",
			MainClass:     "Game",
			ProgramName:   "0052335225",
		},
		InferredWidth:    240,
		InferredHeight:   320,
		InclusiveSetClip: true,
		// Game adds 16 to Canvas.getHeight() before sharing the layout
		// height with its renderers. Report the handset's 304-pixel client
		// height so this compensation yields the real 320-pixel framebuffer,
		// not 336 with the last dialogue line below the display (#298).
		CanvasHeightInset16: true,
	},
	{
		// 드래곤나이트EX (Dragon Knight EX) targets an SKT handset where
		// Canvas.getHeight() excluded a 16-pixel system strip while drawing
		// still covered the complete 120x160 framebuffer.
		Key: SKVMTitleKey{
			PackageSHA256: "fa1fc7826e4f2dbd10a4793177d9aed3282e5b9812d47863edc2f64761850cc2",
			MainClass:     "PNJDKEx",
			ProgramName:   "0053597505",
		},
		InferredWidth:       120,
		InferredHeight:      160,
		CanvasHeightInset16: true,
	},
	{
		// This archival ZIP has byte-identical application members to the
		// Dragon Knight EX package above and differs only in ZIP metadata.
		Key: SKVMTitleKey{
			PackageSHA256: "78bd51675574314c33f6bf6202752f6fd65df14fc69f94cfef417b4d8045a172",
			MainClass:     "PNJDKEx",
			ProgramName:   "0053597505",
		},
		InferredWidth:       120,
		InferredHeight:      160,
		CanvasHeightInset16: true,
	},
	{
		// 고래사냥2 (Whale Hunting 2) keeps every image it ships inside an
		// opaque resource blob, so no package asset reveals the handset. Its
		// title screen draws a 128-pixel column flush against the right edge
		// (x = getWidth()-128) next to the 48-pixel column that completes the
		// picture at x = 0, and those two only meet on a 176-pixel-wide
		// canvas. The 205-pixel-tall picture then centers on a 220-pixel
		// display once Canvas.getHeight() reports the same 16-pixel system
		// strip inset the title already compensates for (aram-core #116).
		Key: SKVMTitleKey{
			PackageSHA256: "1367261bc3ee3b7f0afa102a52a7559204d94da60c543969773d47a09c051e79",
			MainClass:     "w",
			ProgramName:   "3523930101",
		},
		Width:               176,
		Height:              220,
		CanvasHeightInset16: true,
	},
	{
		// 엑스맨 (X-Men) names its own canvas in its assets: the title picture
		// is x_men_176_204_title.png and the prompt beside it is
		// pressanykey_176_204.png, both 176x204 - a 176x220 handset with the
		// 16-pixel system strip taken off. Every one of those assets fits the
		// 176x208 candidate as well as the 176x220 one, so the inference
		// scored the two the same and kept the first. On a 208-row
		// framebuffer the title's soft-key labels, which it draws below the
		// 204-row canvas, ran off the bottom edge (aram-core #118).
		Key: SKVMTitleKey{
			PackageSHA256: "f483ba078c14a2ea0e19a0cbe28ce36ffe7e16b6afc6847aa67f4a54f66feb72",
			MainClass:     "XMen",
			ProgramName:   "0053594173",
		},
		InferredWidth:       176,
		InferredHeight:      208,
		Width:               176,
		Height:              220,
		CanvasHeightInset16: true,
	},
	{
		// 물가에돌튕기기IQ builds every image at run time from resource blobs,
		// so no package asset reveals the handset. It centres each scene on
		// (getWidth()/2, (getHeight()+16)/2) and then paints the bars over
		// the scene's top and bottom rows with fillRect(0, 0, 176, 16) and
		// fillRect(0, getHeight(), 176, 16): fixed at 176 columns from x = 0,
		// which only lands on the centred scene when the canvas is 176 wide.
		// The 224-row scenes overhang a 220-row display by the two rows those
		// bars hide. On the 240x320 fallback the scenes sat 32 columns right
		// of the bars and menus drawn at fixed positions, and the centred
		// column probe rightly refused a screen that reaches x = 0
		// (aram-core #589).
		Key: SKVMTitleKey{
			PackageSHA256: "4b44b31e81075ed4acf3fc52620ae9898b9715f4fe3942ce4c16c6b773ff873c",
			MainClass:     "MyMidlet",
			ProgramName:   "0053630031",
		},
		Width:               176,
		Height:              220,
		CanvasHeightInset16: true,
	},
}

// LookupSKVMCanvas answers with the recorded canvas for one shipped SKT MIDlet
// package, given the geometry the host inferred from its assets.
func LookupSKVMCanvas(
	packageSHA256, mainClass, programName string,
	inferredWidth, inferredHeight int,
) (SKVMCanvas, bool) {
	for _, entry := range SKVMCanvases {
		if !entry.Key.Matches(packageSHA256, mainClass, programName) {
			continue
		}
		if entry.InferredWidth != 0 && entry.InferredWidth != inferredWidth {
			continue
		}
		if entry.InferredHeight != 0 && entry.InferredHeight != inferredHeight {
			continue
		}
		return entry, true
	}
	return SKVMCanvas{}, false
}

// EADSTitleRuntime pins a dedicated EADS host runtime to one exact shipped
// binary or unchanged carved record. The verified Samsung minigame and Bomb
// Link OEM native service ABIs are modeled by internal/minigame.
type EADSTitleRuntime struct {
	ImageName    string
	DatSHA256    string
	RecordSHA256 string
}

// Matches preserves the source integrity identity while allowing an unchanged,
// fully bounded EADS record to select the same runtime after extraction or
// repackaging. The record digest includes its original header and address map.
func (key EADSTitleRuntime) Matches(imageName, sourceSHA256, recordSHA256 string) bool {
	return imageName == key.ImageName &&
		((key.DatSHA256 != "" && sourceSHA256 == key.DatSHA256) ||
			(key.RecordSHA256 != "" && recordSHA256 == key.RecordSHA256))
}

var MinigameQVGAOEM = EADSTitleRuntime{
	ImageName:    "MinigameQVGAOEM",
	DatSHA256:    "955a39b3c09d6228224234dab18b3b38fe89da518c0b614a7cba47e6f9f96900",
	RecordSHA256: "c83d4f4ee9cbf6ba4280b17f8f8a3dd26157ce9f07849583c04a60ebf9c00429",
}

var MinigameQVGAOEMW860 = EADSTitleRuntime{
	ImageName:    "MinigameQVGAOEM",
	RecordSHA256: "6b48455bc86e151967d75ec1b596cdd7a09838e495d3a8a1717bd5d67158ee71",
}

var MinigameWQVGA = EADSTitleRuntime{
	ImageName:    "Minigame WQVGA",
	RecordSHA256: "16f0ccdf370069e2342aee29c05e22fa64577b7ca5e9d7cc87a98d87b50d391f",
}

// BombLink's original generic image label is shared by unrelated titles.
// Only the recovered full record selects its direct event ABI.
var BombLink = EADSTitleRuntime{
	ImageName:    "Title(Main)",
	RecordSHA256: "a8c47d3045639b12afd0de213a1c2ef1467f0495c8edad1bb5483a3ab74dc629",
}

func MustHash(value string) [sha256.Size]byte {
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != sha256.Size {
		panic("invalid built-in quirkdb hash")
	}
	var result [sha256.Size]byte
	copy(result[:], decoded)
	return result
}
