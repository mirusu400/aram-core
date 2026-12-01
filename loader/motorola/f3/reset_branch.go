package f3

import (
	"context"
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
)

// The LoCosto boot ROM starts with ARM B _SecureBoot. Its target follows
// the vector table and lies inside the 64 KiB boot ROM (SWPU092J table 30-8).
// At PC=0, ARM's branch base is 8, so every possible low halfword lies in
// 1..(0xfffc-8)/4. Use this superset without choosing a reset entry point.
var resetBranchDomain = romprobe.HalfwordDomain{Address: 0, Min: 1, Max: 0x3ffd}

func runF3Board(ctx context.Context, board boardBus, entry uint32, budget uint64, haveROM bool, clock romprobe.BoardClock) (romprobe.Result, error) {
	s, err := romprobe.NewSession(ctx, board, entry, clock)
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
	var retired, elapsed uint64
	for {
		limit := budget
		if clock != nil {
			// Preserve the device clock's quantum boundary across a recovered
			// fault, including the short remainder after its proof.
			limit = min(limit, elapsed-elapsed%system.DefaultClockedRunnerQuantum+system.DefaultClockedRunnerQuantum)
		}
		result, err := s.Run(ctx, limit-elapsed)
		retired += result.CPU.Instructions
		elapsed += result.Elapsed
		result.CPU.Instructions, result.Elapsed = retired, elapsed
		if err != nil || elapsed == budget {
			return result, err
		}
		if result.CPU.Reason == cpu.StopBudget && elapsed == limit {
			continue
		}
		if haveROM || result.Fault == nil {
			return result, nil
		}
		const window = 5
		proof, err := s.ResolveRead(ctx, result.Fault, resetBranchDomain, window, limit-elapsed, pureRead)
		if err != nil || proof == nil {
			return result, err
		}
		retired += proof.Instructions
		elapsed += proof.Instructions
		if elapsed == budget || proof.Err != nil {
			proof.Instructions = retired
			return romprobe.Result{CPU: *proof, Elapsed: elapsed}, nil
		}
	}
}
