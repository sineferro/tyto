// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"bytes"
	"compress/gzip"
	"context"
	"debug/buildinfo"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

// stubFile writes a minimal PE image of the x86-64 kind: one section at 0x1000 of 0x2800 bytes, an image base of
// 0x10000 and sections aligned to 0x1000.
func stubFile(t *testing.T, dir string) string {
	t.Helper()
	le := binary.LittleEndian
	b := make([]byte, 0x200)
	copy(b, "MZ")
	le.PutUint32(b[0x3c:], 0x40)
	copy(b[0x40:], "PE\x00\x00")
	le.PutUint16(b[0x44:], 0x8664) // machine
	le.PutUint16(b[0x46:], 1)      // sections
	le.PutUint16(b[0x54:], 240)    // optional header size
	opt := b[0x58:]
	le.PutUint16(opt, 0x20b)
	le.PutUint64(opt[24:], 0x10000)
	le.PutUint32(opt[32:], 0x1000) // section alignment
	le.PutUint32(opt[36:], 0x200)  // file alignment
	le.PutUint32(opt[108:], 16)
	sec := b[0x58+240:]
	copy(sec, ".text")
	le.PutUint32(sec[8:], 0x2800)  // virtual size
	le.PutUint32(sec[12:], 0x1000) // virtual address
	p := filepath.Join(dir, "stub.efi")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestObjcopyArgs(t *testing.T) {
	stub := stubFile(t, t.TempDir())
	args, err := objcopyArgs(stub, []section{{".cmdline", "c", 0x10}, {".linux", "l", 0x1001}, {".initrd", "i", 5}})
	if err != nil {
		t.Fatal(err)
	}
	// 0x10000 + 0x4000 is the first free aligned address; each section's end is rounded up for the next.
	want := []string{
		"--add-section", ".cmdline=c", "--change-section-vma", ".cmdline=0x14000",
		"--add-section", ".linux=l", "--change-section-vma", ".linux=0x15000",
		"--add-section", ".initrd=i", "--change-section-vma", ".initrd=0x17000",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("got %q\nwant %q", args, want)
	}
	for name, content := range map[string][]byte{"not a PE": []byte("hello"), "a 32-bit PE": func() []byte {
		b, _ := os.ReadFile(stub)
		binary.LittleEndian.PutUint16(b[0x58:], 0x10b)
		return b
	}()} {
		p := filepath.Join(t.TempDir(), "x")
		os.WriteFile(p, content, 0o600)
		if _, err := objcopyArgs(p, nil); !errors.Is(err, errNotStub) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestParseDepends(t *testing.T) {
	got := parseDepends("insmod /a/hkdf.ko.zst \nbuiltin virtio_net\ninsmod /a/nvme.ko.zst opt=1\ninstall /bin/true\n\ninsmod\n")
	if want := []string{"/a/hkdf.ko.zst", "/a/nvme.ko.zst"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// fakeModprobe puts a modprobe on PATH that logs its arguments and answers from a table.
func fakeModprobe(t *testing.T, answers string) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$@\" >> " + log + "\nfor last; do :; done\ncase $last in\n" + answers + "esac\n"
	if err := os.WriteFile(filepath.Join(dir, "modprobe"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return log
}

func TestModulePaths(t *testing.T) {
	const answers = `virtio_net) echo "builtin virtio_net";;
e1000e) echo "insmod /m/e1000e.ko.zst";;
nvme) echo "insmod /m/hkdf.ko.zst"; echo "insmod /m/nvme.ko.zst";;
xhci_pci) echo "insmod /m/xhci.ko.zst";;
usb_storage) echo "insmod /m/hkdf.ko.zst"; echo "insmod /m/usb.ko.xz";;
sd_mod) echo "builtin sd_mod";;
sr_mod) echo "builtin sr_mod";;
button) echo "insmod /m/button.ko";;
*) exit 1;;
`
	log := fakeModprobe(t, answers)
	tl := &tools{ctx: context.Background(), log: &bytes.Buffer{}}
	got, err := modulePaths(tl, "/root", "7.3.5-x")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/m/e1000e.ko.zst", "/m/hkdf.ko.zst", "/m/nvme.ko.zst", "/m/xhci.ko.zst", "/m/usb.ko.xz",
		"/m/button.ko"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	calls, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	for i, name := range append(slices.Clone(required), optional...) {
		if l := lines[i]; !strings.HasPrefix(l, "-d /root -C ") || !strings.HasSuffix(l, " -S 7.3.5-x --show-depends "+name) {
			t.Fatalf("modprobe was not asked for %s by the kernel's release and root: %q", name, l)
		}
	}
	t.Run("a required module nothing provides is missing", func(t *testing.T) {
		fakeModprobe(t, strings.Replace(answers, "sr_mod)", "xx)", 1))
		_, err := modulePaths(tl, "", "7.3.5-x")
		if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "sr_mod") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no modprobe is named", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, err := modulePaths(tl, "", "7.3.5-x")
		if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "modprobe") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no root, no -d", func(t *testing.T) {
		log := fakeModprobe(t, answers)
		if _, err := modulePaths(tl, "", "7.3.5-x"); err != nil {
			t.Fatal(err)
		}
		if calls, _ := os.ReadFile(log); strings.HasPrefix(string(calls), "-d ") {
			t.Fatalf("-d without a root:\n%s", calls)
		}
	})
}

func TestDigest(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	prog, stub, mod := write("prog", "p"), write("stub", "s"), write("mod", "m")
	src := fstest.MapFS{"a.go": {Data: []byte("a")}}
	k := &kernel{version: "1", image: []byte("k")}
	base, err := digest(src, prog, k, stub, "c", []string{mod})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := digest(src, prog, k, stub, "c", []string{mod}); again != base {
		t.Fatal("the same inputs gave another digest")
	}
	mod2 := write("mod2", "m")
	for name, change := range map[string]func() (string, error){
		"the builder": func() (string, error) {
			return digest(fstest.MapFS{"a.go": {Data: []byte("b")}}, prog, k, stub, "c", []string{mod})
		},
		"the builder's file": func() (string, error) {
			return digest(fstest.MapFS{"b.go": {Data: []byte("a")}}, prog, k, stub, "c", []string{mod})
		},
		"the program": func() (string, error) { return digest(src, write("prog", "q"), k, stub, "c", []string{mod}) },
		"the kernel version": func() (string, error) {
			return digest(src, prog, &kernel{version: "2", image: k.image}, stub, "c", []string{mod})
		},
		"the kernel": func() (string, error) {
			return digest(src, prog, &kernel{version: "1", image: []byte("l")}, stub, "c", []string{mod})
		},
		"the stub":         func() (string, error) { return digest(src, prog, k, write("stub", "t"), "c", []string{mod}) },
		"the command line": func() (string, error) { return digest(src, prog, k, stub, "d", []string{mod}) },
		"a module":         func() (string, error) { return digest(src, prog, k, stub, "c", []string{write("mod", "n")}) },
		"a module's name":  func() (string, error) { return digest(src, prog, k, stub, "c", []string{mod2}) },
		"the module set":   func() (string, error) { return digest(src, prog, k, stub, "c", []string{mod, mod2}) },
	} {
		got, err := change()
		if err != nil || got == base {
			t.Errorf("a change of %s left the digest (err %v)", name, err)
		}
		write("prog", "p")
		write("stub", "s")
		write("mod", "m")
	}
}

func TestInstall(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	const d = "abc"
	t.Run("two makers at once leave one whole image, and both get it", func(t *testing.T) {
		var wg sync.WaitGroup
		paths := make([]string, 8)
		for i := range paths {
			wg.Go(func() {
				p, err := install(cache, d, func(out string) error { return os.WriteFile(out, []byte("image"), 0o444) })
				if err != nil {
					t.Error(err)
				}
				paths[i] = p
			})
		}
		wg.Wait()
		for _, p := range paths {
			if b, _ := os.ReadFile(p); p != filepath.Join(cache, d, "disk.img") || string(b) != "image" {
				t.Fatalf("got %q holding %q", p, b)
			}
		}
		if ents, _ := os.ReadDir(cache); len(ents) != 1 {
			t.Fatalf("%d entries in the cache, want only the image's", len(ents))
		}
	})
	t.Run("a maker that loses the race to another takes the winner's image", func(t *testing.T) {
		p, err := install(cache, "raced", func(out string) error {
			winner := func(out string) error { return os.WriteFile(out, []byte("first"), 0o444) }
			if _, err := install(cache, "raced", winner); err != nil {
				return err
			}
			return os.WriteFile(out, []byte("second"), 0o444)
		})
		if b, _ := os.ReadFile(p); err != nil || string(b) != "first" {
			t.Fatalf("got %q, %v", b, err)
		}
	})
	t.Run("a cached image is not made again", func(t *testing.T) {
		if _, err := install(cache, d, func(string) error { t.Error("made again"); return nil }); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a failed make leaves nothing", func(t *testing.T) {
		boom := errors.New("boom")
		if _, err := install(cache, "other", func(string) error { return boom }); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		if ents, _ := os.ReadDir(cache); len(ents) != 2 { // the image and the one that raced
			t.Fatalf("%d entries in the cache after a failure", len(ents))
		}
	})
}

func TestInitrd(t *testing.T) {
	dir := t.TempDir()
	write := func(t *testing.T, name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("gzipped"))
	zw.Close()
	prog := write(t, "prog", []byte("program"))
	base := []string{write(t, "a.ko", []byte("plain")), write(t, "b.ko.gz", gz.Bytes())}
	expect := func(t *testing.T, mods []string, want map[string]string) {
		t.Helper()
		rd, err := makeInitrd(&tools{ctx: context.Background(), log: &bytes.Buffer{}}, prog, mods)
		if err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(bytes.NewReader(rd))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(zr)
		got := map[string]string{}
		for _, e := range readCpio(t, raw) {
			got[e.name] = string(e.data)
		}
		delete(got, "mod") // the directory
		if !maps.Equal(got, want) {
			t.Fatalf("archive holds %q, want %q", got, want)
		}
	}
	t.Run("plain and gzip", func(t *testing.T) {
		expect(t, base, map[string]string{"init": "program", "mod/00-a": "plain", "mod/01-b": "gzipped",
			"mod/order": "00-a\n01-b\n"})
	})
	for _, c := range []struct{ tool, ext string }{{"zstd", ".zst"}, {"xz", ".xz"}} {
		t.Run(c.tool, func(t *testing.T) {
			if _, err := exec.LookPath(c.tool); err != nil {
				t.Skipf("PENDING: no %s, its modules are not tried", c.tool)
			}
			plain := write(t, "m"+c.tool+".ko", []byte(c.tool+" packed"))
			if err := exec.Command(c.tool, "-q", "-f", plain).Run(); err != nil {
				t.Fatal(err)
			}
			name := "02-m" + c.tool
			expect(t, append(slices.Clone(base), plain+c.ext), map[string]string{"init": "program", "mod/00-a": "plain",
				"mod/01-b": "gzipped", "mod/" + name: c.tool + " packed", "mod/order": "00-a\n01-b\n" + name + "\n"})
		})
	}
}

func TestInputs(t *testing.T) {
	t.Run("an absent stub is missing, by name", func(t *testing.T) {
		kern := filepath.Join(t.TempDir(), "vmlinuz")
		os.WriteFile(kern, image("7.0.0-1-x (b)", 0x100), 0o600)
		t.Setenv("TYTO_TEST_KERNEL", kern)
		t.Setenv("TYTO_TEST_STUB", "/nonexistent/stub.efi")
		_, _, _, err := inputs()
		if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "/nonexistent/stub.efi") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an absent kernel is missing, by name", func(t *testing.T) {
		t.Setenv("TYTO_TEST_KERNEL", "/nonexistent/vmlinuz")
		_, _, _, err := inputs()
		if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "/nonexistent/vmlinuz") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the named files and root are the ones used", func(t *testing.T) {
		dir := t.TempDir()
		kern := filepath.Join(dir, "vmlinuz")
		os.WriteFile(kern, image("7.0.0-1-x (b)", 0x100), 0o600)
		stub := stubFile(t, dir)
		t.Setenv("TYTO_TEST_KERNEL", kern)
		t.Setenv("TYTO_TEST_STUB", stub)
		t.Setenv("TYTO_TEST_MODULES", "/some/root")
		k, s, root, err := inputs()
		if err != nil || k.version != "7.0.0-1-x" || s != stub || root != "/some/root" {
			t.Fatalf("got %v %q %q %v", k, s, root, err)
		}
	})
}

func TestBuildNamesWhatIsMissing(t *testing.T) {
	dir := t.TempDir()
	kern := filepath.Join(dir, "vmlinuz")
	os.WriteFile(kern, image("7.0.0-1-x (b)", 0x100), 0o600)
	t.Setenv("TYTO_TEST_KERNEL", kern)
	t.Setenv("TYTO_TEST_STUB", stubFile(t, dir))
	t.Setenv("PATH", t.TempDir())
	_, err := Build(context.Background(), "ttyS0", nil)
	if !errors.Is(err, ErrMissing) || !strings.HasSuffix(err.Error(), ": go") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuilderSources(t *testing.T) {
	all, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	all = slices.DeleteFunc(all, func(f string) bool { return strings.HasSuffix(f, "_test.go") })
	var held []string
	entries, err := builderSources.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		held = append(held, e.Name())
	}
	if !slices.Equal(held, all) {
		t.Errorf("the digest covers %v, want every source but the tests, %v", held, all)
	}
}

func TestProgramNamesNoCommit(t *testing.T) {
	out := filepath.Join(t.TempDir(), "init")
	if err := compile(&tools{ctx: t.Context(), log: t.Output()}, out); err != nil {
		t.Fatal(err)
	}
	info, err := buildinfo.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range info.Settings {
		if strings.HasPrefix(s.Key, "vcs") {
			t.Errorf("the guest's program is stamped with %s: each commit would make another guest", s.Key)
		}
	}
}

// What the environment says of how Go builds is of other programs, and would make another guest.
func TestProgramIsBuiltAlikeInAnyEnvironment(t *testing.T) {
	built := func(t *testing.T) []byte {
		out := filepath.Join(t.TempDir(), "init")
		if err := compile(&tools{ctx: t.Context(), log: t.Output()}, out); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	want := built(t)
	for name, value := range map[string]string{"GOFLAGS": "-tags=testhooks", "GOAMD64": "v3", "GOEXPERIMENT": "nodwarf5",
		"GOFIPS140": "latest", "GOWORK": "/nonexistent/go.work"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if !bytes.Equal(built(t), want) {
				t.Errorf("with %s=%s the guest's program is another", name, value)
			}
		})
	}
}

func TestProgramIsBuiltByTheModulesToolchain(t *testing.T) {
	t.Run("the toolchain is the one the module names, whatever go is installed", func(t *testing.T) {
		gomod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		want, err := toolchainOf(gomod)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "init")
		if err := compile(&tools{ctx: t.Context(), log: t.Output()}, out); err != nil {
			t.Fatal(err)
		}
		info, err := buildinfo.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if info.GoVersion != want {
			t.Errorf("the guest's program is built by %s, want %s: another build of Go makes another guest", info.GoVersion, want)
		}
	})
	t.Run("a module that names no toolchain is refused", func(t *testing.T) {
		if got, err := toolchainOf([]byte("module m\n\ngo 1.27\n")); !errors.Is(err, ErrMissing) {
			t.Errorf("toolchainOf: %q, %v", got, err)
		}
		if got, err := toolchainOf([]byte("module m\n\ngo 1.27\n\ntoolchain go1.27.4\n")); err != nil || got != "go1.27.4" {
			t.Errorf("toolchainOf: %q, %v", got, err)
		}
	})
}
