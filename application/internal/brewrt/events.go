package brewrt

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
)

// ISHELL_SendEvent and ISHELL_PostEvent share one IShell method. The post
// macros set EVTFLG_ASYNC; without it the applet handles the event before the
// call returns, so a sender may reuse the buffer named by dwParam afterwards.
const (
	brewEventAsync       = uint32(0x0001)
	maxSentEventNesting  = 8
	sentEventStackMargin = uint32(8)
)

func (r *Runtime) shellEvent() error {
	flags, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW event flags: %w", err)
	}
	classID, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return fmt.Errorf("read BREW event ClassID: %w", err)
	}
	if flags&brewEventAsync != 0 || r.appletObject == 0 || (classID != 0 && classID != r.activeClassID) {
		return r.postShellEvent()
	}
	return r.sendShellEvent()
}

// sendShellEvent runs the applet's HandleEvent on the caller's stack and
// returns its boolean result to the caller.
func (r *Runtime) sendShellEvent() error {
	var saved [cpu.RegisterCPSR + 1]uint32
	for register := range saved {
		value, err := r.cpu.ReadRegister(uint32(register))
		if err != nil {
			return fmt.Errorf("read BREW sender register %d: %w", register, err)
		}
		saved[register] = value
	}
	sp := saved[cpu.RegisterSP]
	var encoded [8]byte
	if err := r.cpu.ReadMemory(sp, encoded[:]); err != nil {
		return fmt.Errorf("read BREW sent-event parameters: %w", err)
	}
	if r.sentEventDepth >= maxSentEventNesting {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	ctx := r.guestContext
	if ctx == nil {
		ctx = context.Background()
	}
	r.sentEventDepth++
	handled, err := r.handleEvent(ctx, saved[cpu.RegisterR3],
		binary.LittleEndian.Uint32(encoded[0:4]), binary.LittleEndian.Uint32(encoded[4:8]),
		(sp-sentEventStackMargin)&^7)
	r.sentEventDepth--
	if err != nil {
		return fmt.Errorf("send BREW event 0x%03x: %w", saved[cpu.RegisterR3], err)
	}
	for register := cpu.RegisterR1; register <= cpu.RegisterCPSR; register++ {
		if register == cpu.RegisterPC {
			continue
		}
		if err := r.cpu.WriteRegister(register, saved[register]); err != nil {
			return fmt.Errorf("restore BREW sender register %d: %w", register, err)
		}
	}
	result := uint32(0)
	if handled {
		result = 1
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, result)
}
