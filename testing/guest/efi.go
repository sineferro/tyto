// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"debug/pe"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// section is a file to add to the stub as a named section.
type section struct {
	name, file string
	size       int64
}

// objcopyArgs places the sections after the last one of the stub, each at the stub's own alignment, in the order
// given, so that the stub finds the kernel, its command line and its initrd by name.
func objcopyArgs(stub string, add []section) ([]string, error) {
	f, err := pe.Open(stub)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", errNotStub, stub)
	}
	defer f.Close()
	opt, ok := f.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || opt.SectionAlignment == 0 {
		return nil, fmt.Errorf("%w: %s", errNotStub, stub)
	}
	align := func(n uint64) uint64 { a := uint64(opt.SectionAlignment); return (n + a - 1) / a * a }
	var end uint64
	for _, s := range f.Sections {
		end = max(end, uint64(s.VirtualAddress)+uint64(max(s.VirtualSize, s.Size)))
	}
	at := opt.ImageBase + align(end)
	var args []string
	for _, s := range add {
		args = append(args, "--add-section", s.name+"="+s.file, "--change-section-vma", s.name+"=0x"+strconv.FormatUint(at, 16))
		at = align(at + uint64(s.size))
	}
	return args, nil
}

// unified makes the one EFI file that a firmware boots, out, from the stub with the kernel, its command line and its
// initrd added as sections; work holds the section files.
func unified(t *tools, work, stub, out string, kernel, cmdline, initrd []byte) error {
	var add []section
	for _, s := range []struct {
		name string
		data []byte
	}{{".cmdline", cmdline}, {".linux", kernel}, {".initrd", initrd}} {
		file := filepath.Join(work, s.name[1:])
		if err := os.WriteFile(file, s.data, 0o600); err != nil {
			return err
		}
		add = append(add, section{s.name, file, int64(len(s.data))})
	}
	args, err := objcopyArgs(stub, add)
	if err != nil {
		return err
	}
	_, err = t.run("objcopy", append(args, stub, out)...)
	return err
}
