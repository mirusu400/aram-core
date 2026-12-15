//go:build (windows && amd64) || ((android || linux) && arm64) || (darwin && arm64 && cgo)

package system

import (
	"testing"

	"github.com/mirusu400/aram-core/cpu/interpreter"
)

func TestNativeClockGateStopsBeforeSuccessor(t *testing.T) {
	checkClockGate(t, interpreter.NewNativeJIT)
}

func TestNativeGuestWriteReplacesTranslatedCode(t *testing.T) {
	checkGuestCodeWrite(t, interpreter.NewNativeJIT)
}
