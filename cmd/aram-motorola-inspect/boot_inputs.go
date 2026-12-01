package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola"
	"github.com/mirusu400/aram-core/loader/motorola/f3"
)

func readBoardFile(path, label string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("could not open %s", label)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, fmt.Errorf("invalid %s size or file type", label)
	}
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, fmt.Errorf("could not read %s", label)
	}
	return data, nil
}

func readPack(path, label string) (firmwareset.Set, error) {
	if path == "" {
		return firmwareset.Set{}, nil
	}
	// Both supported service S-records are smaller than 4 MiB when encoded.
	data, err := readBoardFile(path, label, 4<<20)
	if err != nil {
		return firmwareset.Set{}, err
	}
	return firmwareset.NewSet([]firmwareset.Source{{ReaderAt: bytes.NewReader(data), Size: int64(len(data))}})
}

func bootCompal(set firmwareset.Set, pkg motorola.Package, opts options, inputs map[string]string) (motorola.BoardResult, error) {
	var empty motorola.BoardResult
	language, err := readPack(opts.language, "C155 language pack")
	if err != nil {
		return empty, err
	}
	flex, err := readPack(opts.flex, "C155 flex file")
	if err != nil {
		return empty, err
	}
	ctx := context.Background()
	b, err := motorola.NewBoardWithPacks(ctx, set, pkg, motorola.BoardPacks{Language: language, Flex: flex})
	if err != nil {
		return empty, errors.New("could not initialize the Compal board with these firmware files")
	}
	defer b.Close()
	if language.Len() == 1 {
		inputs["language_pack"] = language.Manifest().Pieces[0].SHA256
	}
	if flex.Len() == 1 {
		inputs["flex"] = flex.Manifest().Pieces[0].SHA256
	}
	result, err := b.Run(ctx, opts.budget)
	if err != nil {
		return empty, errors.New("could not run the Compal board")
	}
	return result, nil
}

func bootF3(set firmwareset.Set, pkg f3.Package, opts options, inputs map[string]string) (f3.BoardResult, error) {
	var result f3.BoardResult
	var err error
	if opts.bootROM == "" {
		result, err = f3.BootBoard(context.Background(), set, pkg, opts.budget)
	} else {
		data, readErr := readBoardFile(opts.bootROM, "F3 boot ROM", f3.BootROMSize)
		if readErr != nil {
			return result, readErr
		}
		result, err = f3.BootBoardWithBootROM(context.Background(), set, pkg, opts.budget, data)
		inputs["locosto_boot_rom"] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	if err != nil {
		return f3.BoardResult{}, errors.New("could not initialize the F3 board with these firmware files")
	}
	return result, nil
}
