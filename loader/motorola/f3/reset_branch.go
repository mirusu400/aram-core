package f3

import (
	"context"
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
)

// The LoCosto boot ROM starts with ARM B _SecureBoot. Its target follows
// the vector table and lies inside the 64 KiB boot ROM (SWPU092J table 30-8).
// At PC=0, ARM's branch base is 8, so every possible low halfword lies in
// 1..(0xfffc-8)/4. Use this superset without choosing a reset entry point.
var resetBranchDomain = romprobe.HalfwordDomain{Address: 0, Min: 1, Max: 0x3ffd}

func runF3Board(ctx context.Context, board boardBus, entry uint32, budget uint64, haveROM bool) (romprobe.Result, error) {
	if haveROM {
		return romprobe.RunBus(ctx, board, entry, budget)
	}
	s, err := romprobe.NewSession(ctx, board, entry, nil)
	if err != nil {
		return romprobe.Result{}, err
	}
	defer s.Close()
	// SRAM and the XIP NOR both support passive reads on this board. Any
	// peripheral access or write during proof must retain the original stop.
	pureRead := func(addr uint32, p []byte, perm cpu.Permissions) error {
		end := uint64(addr) + uint64(len(p))
		if !(addr >= 0x08000000 && end <= 0x08050000 || addr >= f3FlashBase && end <= f3FlashBase+f3FlashSize) {
			return fmt.Errorf("F3 speculative read outside flash/SRAM at %#x", addr)
		}
		return board.Read(addr, p, perm)
	}
	var retired uint64
	for {
		result, err := s.Run(ctx, budget-retired)
		retired += result.CPU.Instructions
		result.CPU.Instructions, result.Elapsed = retired, retired
		if err != nil || result.Fault == nil {
			return result, err
		}
		const window = 5
		proof, err := s.ResolveRead(ctx, result.Fault, resetBranchDomain, window, budget-retired, pureRead)
		if err != nil || proof == nil {
			return result, err
		}
		retired += proof.Instructions
		if retired == budget {
			// The common context was reached on the caller's last instruction.
			proof.Instructions = retired
			return romprobe.Result{CPU: *proof, Elapsed: retired}, nil
		}
	}
}
