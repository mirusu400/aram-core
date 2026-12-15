//go:build windows && amd64

package system

import (
	"testing"

	"github.com/mirusu400/aram-core/cpu/interpreter"
)

func TestHybridClockGateStopsBeforeSuccessor(t *testing.T) {
	checkClockGate(t, interpreter.NewHybridJIT)
}

func TestHybridGuestWriteReplacesTranslatedCode(t *testing.T) {
	checkGuestCodeWrite(t, interpreter.NewHybridJIT)
}
