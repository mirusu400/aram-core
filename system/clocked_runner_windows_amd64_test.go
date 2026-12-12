//go:build windows && amd64

package system

import (
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"testing"
)

func TestHybridClockGateStopsBeforeSuccessor(t *testing.T) {
	checkClockGate(t, interpreter.NewHybridJIT)
}
