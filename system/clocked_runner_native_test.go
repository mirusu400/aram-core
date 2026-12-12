//go:build (windows && amd64) || ((android || linux) && arm64) || (darwin && arm64 && cgo)

package system

import (
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"testing"
)

func TestNativeClockGateStopsBeforeSuccessor(t *testing.T) {
	checkClockGate(t, interpreter.NewNativeJIT)
}
