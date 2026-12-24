package main

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"io"
	"os"
	"testing"
)

// TestCheckPayload takes the test binary as the payload.
func TestCheckPayload(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := elf.Open(exe)
	if err != nil {
		t.Skipf("the test binary is no ELF: %v", err)
	}
	defer f.Close()

	image := bytes.Repeat([]byte{0xff}, 4096)
	var ends []int
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD || p.Filesz == 0 {
			continue
		}
		data, err := io.ReadAll(p.Open())
		if err != nil {
			t.Fatal(err)
		}
		image = append(image, data...)
		ends = append(ends, len(image))
	}
	if n, err := checkPayload(f, image); err != nil || n != len(ends) {
		t.Fatalf("checkPayload = %d, %v, want %d segments", n, err, len(ends))
	}
	for i, end := range ends {
		image[end-1] ^= 1
		if n, err := checkPayload(f, image); err == nil {
			t.Errorf("segment %d differs in its last byte: found %d segments, want an error", i, n)
		}
		image[end-1] ^= 1
	}
}

// TestCheckPayloadTruncated: a segment that the file holds only in part does not
// count as found, whether some of it is there or nothing.
func TestCheckPayloadTruncated(t *testing.T) {
	const filesz = 100
	header := elf.Header64{
		Ident: [elf.EI_NIDENT]byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)},
		Type:  uint16(elf.ET_EXEC), Machine: uint16(elf.EM_AARCH64), Version: uint32(elf.EV_CURRENT),
		Phoff: 64, Ehsize: 64, Phentsize: 56, Phnum: 1,
	}
	prog := elf.Prog64{Type: uint32(elf.PT_LOAD), Off: 64 + 56, Filesz: filesz, Memsz: filesz}
	image := bytes.Repeat([]byte{0xa5}, 2*filesz)
	for _, have := range []int{filesz, filesz - 1, 0} {
		var b bytes.Buffer
		for _, v := range []any{header, prog, image[:have]} {
			if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
				t.Fatal(err)
			}
		}
		f, err := elf.NewFile(bytes.NewReader(b.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		if n, err := checkPayload(f, image); (err == nil) != (have == filesz) {
			t.Errorf("%d of %d bytes in the ELF: checkPayload = %d, %v", have, filesz, n, err)
		}
	}
}
