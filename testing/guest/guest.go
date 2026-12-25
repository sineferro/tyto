// SPDX-License-Identifier: BSD-3-Clause

// Package guest builds the guest that tests boot in a virtual machine: a small Linux system whose one program, in
// package guestinit, reports on the machine it runs on and obeys a few commands typed on its serial console (package
// agent holds the protocol). Build makes a raw disk image of it, with one boot file in a FAT volume, that UEFI firmware
// boots by itself; attach it read-only, or copy it to write.
//
// The console is on the serial port that Build is given, which the kernel's command line names and the program opens as
// /dev/console.
//
// The boot file is the systemd EFI stub joined to a kernel, a command line and an initrd, which holds the program and
// the kernel modules it loads. The kernel and the stub are the system's own, found where its packages put them, or
// named by environment variables of the tests alone:
//
//	TYTO_TEST_KERNEL    a kernel image; its release, read from the image, selects the modules (default: the newest
//	                    readable of /usr/lib/modules/*/vmlinuz and /boot/vmlinuz-*)
//	TYTO_TEST_MODULES   the root under which lib/modules/RELEASE holds that kernel's modules, with the files depmod
//	                    makes (default: the system's)
//	TYTO_TEST_STUB      the EFI stub (default: /usr/lib/systemd/boot/efi/linuxx64.efi.stub)
//
// A tree unpacked from a package has no modules.dep until depmod -b has run on it.
//
// Build calls go, modprobe, objcopy, and zstd or xz for modules packed with them. What it lacks it says, naming it,
// in an error that wraps ErrMissing; the caller decides whether that skips a test. Images are cached by digest in the
// user's cache directory.
package guest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

var (
	// ErrMissing is a tool, file or module that the build needs and the system does not have.
	ErrMissing = errors.New("guest: missing")
	// ErrBuild is a step of the build that failed.
	ErrBuild = errors.New("guest: build step failed")

	errNotStub = errors.New("guest: not an EFI stub")
)

// Image is a built guest.
type Image struct {
	// Path is the raw disk image. It is read-only and shared: copy it to write to it.
	Path string
	// Boot is the boot file alone, as a network boot is given it, in a directory that holds the image and nothing else.
	Boot string
	// Digest names what the image was made from: the program, the kernel and its modules, the stub and the builder.
	Digest string
}

const (
	bootFile       = "boot.efi"
	programPackage = "github.com/sineferro/tyto/testing/guest/guestinit"
	defaultStub    = "/usr/lib/systemd/boot/efi/linuxx64.efi.stub"
)

// What the guest loads now, or soon; a name that is built into the kernel needs no file. Those it must have are
// refused when absent; the others are for what the program watches, and a kernel without them still serves.
var (
	required = []string{"virtio_net", "e1000e", "nvme", "xhci_pci", "usb_storage", "sd_mod", "sr_mod"}
	optional = []string{"button", "evdev", "pci-pf-stub"}
)

// The builder's own sources are part of the digest, so a change to how an image is made makes another image;
// its tests are not, so that an edit of one leaves what was recorded of an image true.
//
//go:embed cpio.go efi.go esp.go guest.go kernel.go
var builderSources embed.FS

// Build makes the guest image, or finds it in the cache. Port is the serial port of the guest's console, as ttyS0.
// A tool's own words go to log, which may be nil.
func Build(ctx context.Context, port string, log io.Writer) (Image, error) {
	if log == nil {
		log = io.Discard
	}
	t := &tools{ctx: ctx, log: log}
	k, stub, root, err := inputs()
	if err != nil {
		return Image{}, err
	}
	work, err := os.MkdirTemp("", "guest-build-")
	if err != nil {
		return Image{}, err
	}
	defer os.RemoveAll(work)

	program := filepath.Join(work, "init")
	if err := compile(t, program); err != nil {
		return Image{}, err
	}
	mods, err := modulePaths(t, root, k.version)
	if err != nil {
		return Image{}, err
	}
	cmdline := "console=" + port + " panic=-1 quiet"
	d, err := digest(builderSources, program, k, stub, cmdline, mods)
	if err != nil {
		return Image{}, err
	}
	cache, err := cacheDir()
	if err != nil {
		return Image{}, err
	}
	path, err := install(cache, d, func(out string) error { return assemble(t, work, out, program, k, stub, cmdline, mods) })
	return Image{Path: path, Boot: filepath.Join(filepath.Dir(path), bootFile), Digest: d}, err
}

// inputs finds the kernel, the stub and the modules' root, from the environment or the system.
func inputs() (k *kernel, stub, root string, err error) {
	if p := os.Getenv("TYTO_TEST_KERNEL"); p != "" {
		k, err = readKernel(p)
	} else {
		k, err = newestKernel()
	}
	if err != nil {
		return nil, "", "", err
	}
	if stub = os.Getenv("TYTO_TEST_STUB"); stub == "" {
		stub = defaultStub
	}
	if _, err := os.Stat(stub); err != nil {
		return nil, "", "", fmt.Errorf("%w: %s", ErrMissing, stub)
	}
	return k, stub, os.Getenv("TYTO_TEST_MODULES"), nil
}

// tools runs the programs the build needs.
type tools struct {
	ctx context.Context
	log io.Writer
}

// run runs a tool and returns what it printed; what it said of itself goes to the log.
func (t *tools) run(name string, args ...string) ([]byte, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMissing, name)
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(t.ctx, path, args...)
	cmd.Stdout, cmd.Stderr = &out, t.log
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%w: %s", ErrBuild, name)
	}
	return out.Bytes(), nil
}

// compile builds the guest's program, static, for the guest's own system and processor.
func compile(t *tools, out string) error {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return fmt.Errorf("%w: the guest's sources", ErrMissing)
	}
	path, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("%w: go", ErrMissing)
	}
	gomod, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "go.mod"))
	if err != nil {
		return fmt.Errorf("%w: the module's go.mod", ErrMissing)
	}
	toolchain, err := toolchainOf(gomod)
	if err != nil {
		return err
	}
	// Not stamped with the commit, or every commit would make another guest and leave what was recorded of one stale.
	cmd := exec.CommandContext(t.ctx, path, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", out,
		programPackage)
	cmd.Dir = filepath.Dir(file)
	// The module's own toolchain, fetched where the go installed is another, which may be the same release built otherwise:
	// its program would differ in its bytes, and so make another guest than the recordings were made of. So would what the
	// environment says of how other programs are built.
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64", "GOTOOLCHAIN="+toolchain,
		"GOAMD64=v1", "GOEXPERIMENT=", "GOFIPS140=off", "GOFLAGS=", "GOWORK=off")
	cmd.Stdout, cmd.Stderr = t.log, t.log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: go build", ErrBuild)
	}
	return nil
}

// modulePaths lists the module files to load, dependencies first, in the order modprobe gives them, each once.
func modulePaths(t *tools, root, version string) ([]string, error) {
	empty, err := os.MkdirTemp("", "guest-modprobe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(empty)
	var paths []string
	seen := map[string]bool{}
	for _, name := range append(append([]string{}, required...), optional...) {
		// An empty configuration, so that the host's blacklists and install rules do not pick the modules.
		args := []string{"-C", empty, "-S", version, "--show-depends", name}
		if root != "" {
			args = append([]string{"-d", root}, args...)
		}
		out, err := t.run("modprobe", args...)
		switch {
		case errors.Is(err, ErrMissing):
			return nil, err
		case err != nil && slices.Contains(required, name):
			return nil, fmt.Errorf("%w: module %s of kernel %s", ErrMissing, name, version)
		case err != nil:
			continue
		}
		for _, p := range parseDepends(string(out)) {
			if !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	return paths, nil
}

// parseDepends is the files of the insmod lines of modprobe --show-depends. Lines for modules built into the kernel,
// and any other, name no file.
func parseDepends(out string) []string {
	var paths []string
	for l := range strings.Lines(out) {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "insmod" {
			paths = append(paths, f[1])
		}
	}
	return paths
}

// digest hashes everything an image is made from, each part with its name and length so that parts cannot run into
// one another.
func digest(builder fs.FS, program string, k *kernel, stub, cmdline string, mods []string) (string, error) {
	h := sha256.New()
	part := func(name string, data []byte) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(len(data)))
		sum := sha256.Sum256(data)
		h.Write([]byte(name))
		h.Write(n[:])
		h.Write(sum[:])
	}
	srcs, err := fs.Glob(builder, "*.go")
	if err != nil {
		return "", err
	}
	for _, s := range srcs {
		b, err := fs.ReadFile(builder, s)
		if err != nil {
			return "", err
		}
		part("builder "+s, b)
	}
	for _, f := range [][2]string{{"program", program}, {"stub", stub}} {
		b, err := os.ReadFile(f[1])
		if err != nil {
			return "", err
		}
		part(f[0], b)
	}
	part("kernel version", []byte(k.version))
	part("kernel", k.image)
	part("command line", []byte(cmdline))
	for _, m := range mods {
		b, err := os.ReadFile(m)
		if err != nil {
			return "", fmt.Errorf("%w: %s", ErrMissing, m)
		}
		part("module "+filepath.Base(m), b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// assemble makes the disk image out, and the boot file beside it: the initrd, the boot file, the volume.
func assemble(t *tools, work, out, program string, k *kernel, stub, cmdline string, mods []string) error {
	initrd, err := makeInitrd(t, program, mods)
	if err != nil {
		return err
	}
	efi := filepath.Join(work, bootFile)
	if err := unified(t, work, stub, efi, k.image, []byte(cmdline), initrd); err != nil {
		return err
	}
	b, err := os.ReadFile(efi)
	if err != nil {
		return err
	}
	img, err := writeESP(b)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(out), bootFile), b, 0o444); err != nil {
		return err
	}
	return os.WriteFile(out, img, 0o444)
}

// makeInitrd packs the program as /init and the modules, decompressed, as /mod/NN-name with the list /mod/order.
func makeInitrd(t *tools, program string, mods []string) ([]byte, error) {
	prog, err := os.ReadFile(program)
	if err != nil {
		return nil, err
	}
	entries := []entry{{"init", modeFile, prog}, {"mod", modeDir, nil}}
	var order strings.Builder
	for i, m := range mods {
		b, err := decompress(t, m)
		if err != nil {
			return nil, err
		}
		name := fmt.Sprintf("%02d-%s", i, strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(
			strings.TrimSuffix(filepath.Base(m), ".zst"), ".xz"), ".gz"), ".ko"))
		entries = append(entries, entry{"mod/" + name, modeFile, b})
		order.WriteString(name + "\n")
	}
	entries = append(entries, entry{"mod/order", modeFile, []byte(order.String())})
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err := writeCpio(zw, entries); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decompress reads a module file whatever it is compressed with; the kernel takes a plain one.
func decompress(t *tools, path string) ([]byte, error) {
	switch filepath.Ext(path) {
	case ".zst":
		return t.run("zstd", "-dc", path)
	case ".xz":
		return t.run("xz", "-dc", path)
	case ".gz":
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		zr, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("%w: gunzip", ErrBuild)
		}
		return io.ReadAll(zr)
	}
	return os.ReadFile(path)
}

// cacheDir is where images are kept.
func cacheDir() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("%w: a cache directory", ErrMissing)
	}
	return filepath.Join(d, "tyto", "guest"), nil
}

// install returns the image of digest in cache, making it by make into a place of its own and moving it in when it is
// not there. Two processes that make it at once each move a whole file, and whichever is second finds the first's.
func install(cache, digest string, produce func(out string) error) (string, error) {
	final := filepath.Join(cache, digest, "disk.img")
	if _, err := os.Stat(final); err == nil {
		return final, nil
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(cache, "build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := produce(filepath.Join(tmp, "disk.img")); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, filepath.Join(cache, digest)); err != nil {
		if _, serr := os.Stat(final); serr == nil {
			return final, nil
		}
		return "", err
	}
	return final, nil
}

// toolchainOf is the toolchain a go.mod names.
func toolchainOf(gomod []byte) (string, error) {
	for l := range strings.Lines(string(gomod)) {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "toolchain" {
			return f[1], nil
		}
	}
	return "", fmt.Errorf("%w: the module's toolchain", ErrMissing)
}
