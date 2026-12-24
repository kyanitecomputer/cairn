package main

import (
	"bytes"
	"debug/elf"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// cmdCheckPayload fails unless the image holds every loadable segment of the
// ELF, byte for byte, as an fstart image does. It catches an image that was
// built with another payload than the ELF that is shipped next to it.
func cmdCheckPayload(args []string) error {
	fs := flag.NewFlagSet("check-payload", flag.ExitOnError)
	elfPath := fs.String("elf", "", "payload ELF")
	imagePath := fs.String("image", "", "flash image")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *elfPath == "" || *imagePath == "" {
		return errors.New("usage: imgtools check-payload --elf <elf> --image <image>")
	}
	f, err := elf.Open(*elfPath)
	if err != nil {
		return fmt.Errorf("open --elf: %w", err)
	}
	defer f.Close()
	image, err := os.ReadFile(*imagePath)
	if err != nil {
		return fmt.Errorf("read --image: %w", err)
	}
	n, err := checkPayload(f, image)
	if err != nil {
		return fmt.Errorf("%s is not the payload of %s: %w", *elfPath, *imagePath, err)
	}
	fmt.Printf("check-payload: %s holds the %d segments of %s\n", *imagePath, n, *elfPath)
	return nil
}

// checkPayload returns how many segments of f it found in image.
func checkPayload(f *elf.File, image []byte) (int, error) {
	n := 0
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD || p.Filesz == 0 {
			continue
		}
		data, err := io.ReadAll(p.Open())
		if err != nil {
			return n, fmt.Errorf("read the segment at 0x%x: %w", p.Vaddr, err)
		}
		if uint64(len(data)) != p.Filesz {
			return n, fmt.Errorf("the ELF ends within the segment at 0x%x: %d of %d bytes", p.Vaddr, len(data), p.Filesz)
		}
		if !bytes.Contains(image, data) {
			return n, fmt.Errorf("the image lacks the segment at 0x%x (%d bytes)", p.Vaddr, len(data))
		}
		n++
	}
	if n == 0 {
		return 0, errors.New("the ELF has no loadable segment")
	}
	return n, nil
}
