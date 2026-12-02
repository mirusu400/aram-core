// Command aram-motorola-inspect identifies local firmware pieces by exact build.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"strconv"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola"
	"github.com/mirusu400/aram-core/loader/motorola/c215"
	"github.com/mirusu400/aram-core/loader/motorola/f3"
	"github.com/mirusu400/aram-core/loader/motorola/p2k"
	"github.com/mirusu400/aram-core/loader/motorola/v60s"
)

const usage = "usage: aram-motorola-inspect [--startup N | --boot N] [--screen output.png] [--language-pack LP.mot] [--flex FLEX.mot] [--f3-boot-rom ROM] <firmware-piece> [second-f3-piece]"
const screenBudget = 220_000_000
const c155ServiceScreenBudget = 340_000_000

var errUnknown = errors.New("no exact built-in Motorola profile matches this firmware")

type report struct {
	Model      string                      `json:"model"`
	Build      string                      `json:"build"`
	ProfileID  string                      `json:"profile_id"`
	Family     string                      `json:"family"`
	Pieces     []firmwareset.PieceManifest `json:"pieces"`
	Records    int                         `json:"record_count,omitempty"`
	Sections   int                         `json:"section_count,omitempty"`
	DataBytes  uint64                      `json:"record_data_bytes,omitempty"`
	Entry      string                      `json:"entry_address,omitempty"`
	Reset      string                      `json:"reset_address,omitempty"`
	Target     string                      `json:"reset_branch_target,omitempty"`
	CodePiece  *int                        `json:"code_piece_index,omitempty"`
	Startup    *startupReport              `json:"startup,omitempty"`
	Board      *boardReport                `json:"board,omitempty"`
	BootInputs map[string]string           `json:"boot_input_sha256,omitempty"`
	screen     *image.RGBA
}

type boardReport struct {
	startupReport
	Elapsed      uint64     `json:"elapsed_ticks"`
	PixelWrites  uint64     `json:"pixel_writes"`
	Width        int        `json:"screen_width,omitempty"`
	Height       int        `json:"screen_height,omitempty"`
	Resets       uint64     `json:"watchdog_resets,omitempty"`
	EPDRefreshes *uint64    `json:"epd_refreshes,omitempty"`
	DSP          *dspReport `json:"dsp,omitempty"`
	EPDBanks     *[8]uint32 `json:"epd_banks,omitempty"`
	Unplaced     *[8]uint32 `json:"unplaced_electrodes,omitempty"`
}

type dspReport struct {
	Blocks          uint32 `json:"downloaded_blocks"`
	Words           uint32 `json:"downloaded_words"`
	WordPC          string `json:"word_pc,omitempty"`
	NeedsProgramROM bool   `json:"needs_program_rom"`
}

type options struct {
	budget                  uint64
	board                   bool
	language, flex, bootROM string
}

type startupReport struct {
	Budget  uint64        `json:"budget"`
	Retired uint64        `json:"retired"`
	Stop    string        `json:"stop"`
	PC      string        `json:"pc"`
	Fault   *startupFault `json:"fault,omitempty"`
}

type startupFault struct {
	InstructionPC string `json:"instruction_pc"`
	Address       string `json:"address"`
	WidthBytes    int    `json:"width_bytes"`
	Access        string `json:"access"`
	Value         string `json:"value,omitempty"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	flags := flag.NewFlagSet("aram-motorola-inspect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	startup := flags.String("startup", "", "startup instruction budget")
	boot := flags.String("boot", "", "board virtual tick budget")
	screen := flags.String("screen", "", "save the displayed frame as a PNG")
	language := flags.String("language-pack", "", "C155 language pack")
	flex := flags.String("flex", "", "C155 carrier configuration")
	bootROM := flags.String("f3-boot-rom", "", "F3 LoCosto boot ROM or vector table")
	if err := flags.Parse(args); err != nil || flags.NArg() < 1 || flags.NArg() > 2 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	provided := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	opts := options{board: provided["boot"] || provided["screen"], language: *language, flex: *flex, bootROM: *bootROM}
	hasPacks := provided["language-pack"] || provided["flex"]
	if (hasPacks || provided["f3-boot-rom"]) && !opts.board || hasPacks && provided["f3-boot-rom"] ||
		provided["language-pack"] && *language == "" || provided["flex"] && *flex == "" || provided["f3-boot-rom"] && *bootROM == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if provided["startup"] && opts.board || provided["screen"] && *screen == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if provided["startup"] || provided["boot"] {
		value, limit, name := *startup, uint64(motorola.MaxStartupInstructions), "startup"
		if opts.board {
			value, limit, name = *boot, motorola.MaxBoardInstructions, "board"
		}
		var err error
		opts.budget, err = strconv.ParseUint(value, 10, 64)
		if err != nil || opts.budget == 0 || opts.budget > limit {
			fmt.Fprintf(stderr, "%s budget must be an integer in 1..%d\n", name, limit)
			return 2
		}
	} else if opts.board {
		opts.budget = screenBudget
		if opts.language != "" && opts.flex != "" {
			opts.budget = c155ServiceScreenBudget
		}
	}
	result, err := inspectFiles(flags.Args(), opts)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		fmt.Fprintln(stderr, "could not write inspection report")
		return 1
	}
	if provided["screen"] {
		if err := saveScreen(*screen, result.screen); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	return 0
}

func saveScreen(path string, frame *image.RGBA) error {
	if frame == nil {
		return errors.New("the board has not produced a display frame")
	}
	var data bytes.Buffer
	if err := png.Encode(&data, frame); err != nil {
		return errors.New("could not encode the display frame")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if err != nil {
		return errors.New("could not create a new screen file")
	}
	_, err = data.WriteTo(f)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		os.Remove(path)
		return errors.New("could not write the screen file")
	}
	return nil
}

func inspectFiles(paths []string, opts options) (report, error) {
	var sources []firmwareset.Source
	for i, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return report{}, fmt.Errorf("piece %d must be a readable regular file", i)
		}
		file, err := os.Open(path)
		if err != nil {
			return report{}, fmt.Errorf("could not open piece %d", i)
		}
		defer file.Close()
		info, err = file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > firmwareset.DefaultLimits.MaxPieceBytes {
			return report{}, fmt.Errorf("invalid piece %d type or size", i)
		}
		sources = append(sources, firmwareset.Source{ReaderAt: file, Size: info.Size()})
	}
	family, err := detect(sources)
	if err != nil {
		return report{}, err
	}
	set, err := firmwareset.NewSet(sources)
	if err != nil {
		return report{}, errors.New("could not read complete firmware set")
	}
	result, err := inspect(family, set, opts)
	if err != nil {
		return report{}, err
	}
	result.Pieces = set.Manifest().Pieces
	return result, nil
}

func detect(sources []firmwareset.Source) (string, error) {
	if len(sources) == 2 {
		a, b := sources[0].Size, sources[1].Size
		if (a == f3.CodeSize && b == f3.ResourceSize) || (b == f3.CodeSize && a == f3.ResourceSize) {
			return f3.Family, nil
		}
		return "", errors.New("two-piece input requires an F3 code and resource pair")
	}
	src := sources[0]
	var header [36]byte
	prefix := header[:min(int64(len(header)), src.Size)]
	if n, _ := src.ReaderAt.ReadAt(prefix, 0); n != len(prefix) {
		return "", errors.New("could not read firmware header")
	}
	switch {
	case bytes.HasPrefix(prefix, []byte("P2K Superfile")):
		return p2k.FamilyP2KSHX, nil
	case bytes.HasPrefix(prefix, []byte("S0")):
		return motorola.FamilySRecord, nil
	case len(prefix) == len(header) && string(prefix[32:]) == "QCOM":
		return c215.FamilyFlatARMQCOM, nil
	case src.Size == f3.CodeSize || src.Size == f3.ResourceSize:
		return "", errors.New("unrecognized single piece of F3 size; supply both pieces for F3")
	case len(prefix) >= 4 && prefix[3] == 0xea:
		return v60s.FamilyFlatJTAG, nil
	default:
		return "", errors.New("unsupported firmware format")
	}
}

func address(n uint32) string { return fmt.Sprintf("0x%08x", n) }

func inspect(family string, set firmwareset.Set, opts options) (report, error) {
	budget := opts.budget
	r := report{Family: family, BootInputs: make(map[string]string)}
	var probeErr error
	// Loader errors can wrap host I/O errors or describe input bytes. Only
	// return format-level diagnostics at the command boundary.
	bad := fmt.Errorf("could not validate %s structure", family)
	if (opts.language != "" || opts.flex != "") && family != motorola.FamilySRecord {
		return report{}, errors.New("language and flex files require C155")
	}
	if opts.bootROM != "" && family != f3.Family {
		return report{}, errors.New("the LoCosto boot ROM requires an F3 code and resource pair")
	}
	switch family {
	case motorola.FamilySRecord:
		pkg, err := motorola.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := motorola.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Records, r.DataBytes, r.Entry = pkg.RecordCount, pkg.DataBytes, address(pkg.EntryAddress)
		if opts.board {
			if profile.Model != "C155" && (opts.language != "" || opts.flex != "") {
				return report{}, errors.New("language and flex files require C155")
			}
			b, err := bootCompal(set, pkg, opts, r.BootInputs)
			if err != nil {
				return report{}, err
			}
			r.screen = b.Screen
			r.Board, probeErr = describeBoard(b.StartupTrace, b.PixelWrites, b.Screen, budget, err)
			if probeErr == nil {
				r.Board.Resets = b.Resets
			}
		} else if budget > 0 {
			r.Startup, probeErr = describeStartup(motorola.ProbeStartup(context.Background(), set, pkg, budget))
		}
	case p2k.FamilyP2KSHX:
		pkg, err := p2k.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := p2k.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Records, r.DataBytes, r.Sections = pkg.RecordCount, pkg.DataBytes, len(pkg.Sections)
	case c215.FamilyFlatARMQCOM:
		pkg, err := c215.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := c215.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Reset = address(profile.LoadAddress + pkg.ResetVectorOffset)
		r.Target = address(profile.LoadAddress + pkg.EntryOffset)
		if opts.board {
			ctx := context.Background()
			board, err := c215.NewBoard(ctx, set, c215.EmulatedRevision)
			if err != nil {
				return report{}, errors.New("could not initialize the C215 board")
			}
			defer board.Close()
			trace, err := board.Run(ctx, budget)
			r.screen = board.Screen()
			r.Board, probeErr = describeBoard(trace, board.PixelWrites(), r.screen, budget, err)
		}
	case v60s.FamilyFlatJTAG:
		pkg, err := v60s.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := v60s.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Reset, r.Target = address(profile.ResetAddress), address(profile.ResetTarget)
	case f3.Family:
		pkg, err := f3.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := f3.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Reset, r.Target = address(pkg.Reset.ResetAddress), address(pkg.Reset.BranchTarget)
		codeIndex := pkg.Pieces[f3.RoleCode].Index
		r.CodePiece = &codeIndex
		if opts.board {
			b, err := bootF3(set, pkg, opts, r.BootInputs)
			if err != nil {
				return report{}, err
			}
			r.screen = b.Screen
			r.Board, probeErr = describeBoard(b.StartupTrace, b.PixelWrites, b.Screen, budget, err)
			if probeErr == nil {
				r.Board.EPDRefreshes = &b.EPDRefreshes
				r.Board.DSP = &dspReport{Blocks: b.DSP.Blocks, Words: b.DSP.DownloadedWords, NeedsProgramROM: b.DSP.NeedsProgramROM}
				if b.DSP.PC != 0 {
					r.Board.DSP.WordPC = fmt.Sprintf("0x%04x", b.DSP.PC)
				}
			}
			if probeErr == nil && b.EPDRefreshes > 0 {
				r.Board.EPDBanks = &b.EPDBanks
				if b.UnplacedElectrodes != [8]uint32{} {
					r.Board.Unplaced = &b.UnplacedElectrodes
				}
			}
		} else if budget > 0 {
			r.Startup, probeErr = describeStartup(f3.ProbeStartup(context.Background(), set, pkg, budget))
		}
	default:
		return report{}, errors.New("unsupported firmware format")
	}
	if probeErr != nil {
		return report{}, probeErr
	}
	if opts.board {
		if r.Board == nil {
			return report{}, fmt.Errorf("board execution is unavailable for %s", r.Model)
		}
	} else if budget > 0 {
		if r.Startup == nil {
			return report{}, fmt.Errorf("startup probe is unavailable for %s", r.Model)
		}
		r.Startup.Budget = budget
	}
	return r, nil
}

func describeBoard(trace motorola.StartupTrace, writes uint64, frame *image.RGBA, budget uint64, err error) (*boardReport, error) {
	if err != nil {
		return nil, errors.New("could not initialize firmware board")
	}
	s, err := describeStartup(trace, nil)
	if err != nil {
		switch trace.CPU.Reason {
		case cpu.StopFault:
			s = &startupReport{Stop: "cpu_fault"}
		case cpu.StopRequested:
			s = &startupReport{Stop: "requested"}
		default:
			return nil, err
		}
		s.Retired, s.PC = trace.CPU.Instructions, address(trace.CPU.PC)
	}
	s.Budget = budget
	r := &boardReport{startupReport: *s, Elapsed: trace.Elapsed, PixelWrites: writes}
	if frame != nil {
		r.Width, r.Height = frame.Bounds().Dx(), frame.Bounds().Dy()
	}
	return r, nil
}

func describeStartup(trace motorola.StartupTrace, err error) (*startupReport, error) {
	if err != nil {
		return nil, errors.New("could not initialize startup probe")
	}
	s := &startupReport{Retired: trace.CPU.Instructions, PC: address(trace.CPU.PC)}
	if trace.CPU.Reason == cpu.StopBudget && trace.CPU.Err == nil {
		s.Stop = "budget"
		return s, nil
	}
	f := trace.Fault
	if trace.CPU.Reason != cpu.StopFault || f == nil {
		return nil, errors.New("unexpected CPU stop during startup probe")
	}
	s.Stop = "memory_fault"
	s.Fault = &startupFault{InstructionPC: address(f.PC), Address: address(f.Address), WidthBytes: f.Width}
	switch f.Permission {
	case cpu.PermissionRead:
		s.Fault.Access = "read"
	case cpu.PermissionWrite:
		s.Fault.Access = "write"
		s.Fault.Value = fmt.Sprintf("%#x", f.Value)
	case cpu.PermissionExecute:
		s.Fault.Access = "fetch"
	default:
		return nil, errors.New("unknown startup probe access type")
	}
	return s, nil
}
