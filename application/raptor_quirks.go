package application

import (
	"image"

	"github.com/mirusu400/aram-core/application/internal/quirkdb"
	raptorrt "github.com/mirusu400/aram-core/application/internal/raptor"
	machinecore "github.com/mirusu400/aram-core/core"
	raptorloader "github.com/mirusu400/aram-core/loader/raptor"
)

// raptorRuntimeOptions derives immutable runtime behavior from a fully
// verified source package. It deliberately does not inspect descriptor names.
func raptorRuntimeOptions(
	source machinecore.Source,
	pkg raptorloader.Package,
	framebufferSize image.Point,
) raptorrt.Options {
	options := raptorrt.Options{}
	javaCalls := quirkdb.LookupRaptorJavaCallFallbacks(
		source.SHA256, pkg.Descriptor.AID, pkg.Descriptor.MainClass,
	)
	options.NullParseIntZero = javaCalls.NullParseIntZero
	options.NegativeVectorElementNull = javaCalls.NegativeVectorElementNull
	options.AllowUnterminatedResourceNames = quirkdb.HasRaptorUnterminatedResourceNames(
		source.SHA256, pkg.Descriptor.AID, pkg.Descriptor.MainClass,
	)
	if properties, ok := quirkdb.LookupRaptorSystemProperties(
		source.SHA256,
		pkg.Descriptor.AID,
		pkg.Descriptor.MainClass,
	); ok {
		options.SystemProperties = properties
	}
	options.LegacyFullSurface = quirkdb.RaptorLegacyFullSurface(
		source.SHA256,
		pkg.Descriptor.AID,
		pkg.Descriptor.MainClass,
		framebufferSize.X,
		framebufferSize.Y,
	)
	options.ScreenStripRows = quirkdb.LookupRaptorScreenStripRows(
		source.SHA256, pkg.Descriptor.AID, pkg.Descriptor.MainClass,
	)
	if helper, found := quirkdb.LookupRaptorResourceBytesHelper(
		source.SHA256,
		pkg.Descriptor.AID,
		pkg.Descriptor.MainClass,
	); found {
		options.ResourceBytesHelper = helper.Address
	}
	for _, patch := range quirkdb.LookupRaptorImagePatches(
		source.SHA256,
		pkg.Descriptor.AID,
		pkg.Descriptor.MainClass,
	) {
		options.ImagePatches = append(options.ImagePatches, raptorrt.ImagePatch{
			Address:     patch.Address,
			Expected:    patch.Expected,
			Replacement: patch.Replacement,
		})
	}
	if audio, found := quirkdb.LookupRaptorAudioCompatibility(
		source.SHA256,
		pkg.Descriptor.AID,
		pkg.Descriptor.MainClass,
	); found {
		options.PreserveStoppedLoops = audio.PreserveStoppedLoops
	}
	return options
}
