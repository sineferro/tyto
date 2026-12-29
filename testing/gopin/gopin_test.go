// SPDX-License-Identifier: BSD-3-Clause

package gopin_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/gopin"
)

const (
	fixtureMod = "module example.test/fixture\n\ngo 1.27\n\nrequire github.com/spf13/pflag v1.0.9\n"
	fixtureSrc = "package main\n\nimport _ \"github.com/spf13/pflag\"\n\nfunc main() {}\n"
)

// fixture is a pin of pflag, which the module cache holds, with a driver of its own.
func fixture(t *testing.T) gopin.Pin {
	t.Helper()
	sums, err := os.ReadFile("../../go.sum")
	if err != nil {
		t.Fatal(err)
	}
	var sum strings.Builder
	for _, l := range strings.Split(string(sums), "\n") {
		if strings.HasPrefix(l, "github.com/spf13/pflag v1.0.9") {
			sum.WriteString(l + "\n")
		}
	}
	dir := t.TempDir()
	for name, body := range map[string]string{"go.mod": fixtureMod, "go.sum": sum.String(), "main.go": fixtureSrc} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return gopin.Pin{Dir: dir, Module: "github.com/spf13/pflag", Version: "v1.0.9", Command: ".", Name: "fixture",
		Sources: []string{"main.go"}, Mod: "mod"}
}

// loaded is the fixture as Load reads it, skipped where the module cannot be fetched.
func loaded(t *testing.T, edit func(*gopin.Pin)) gopin.Pin {
	t.Helper()
	p := fixture(t)
	if edit != nil {
		edit(&p)
	}
	got, err := p.Load(t.Context())
	if err != nil && gopin.Unreachable(err) {
		t.Skipf("the fixture's module cannot be fetched: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A pin's key names what its build depends on: its modules, checksums, version and sources.
func TestKey(t *testing.T) {
	key := func(t *testing.T, edit func(dir string, p *gopin.Pin)) string {
		t.Helper()
		p := fixture(t)
		if edit != nil {
			edit(p.Dir, &p)
		}
		k, err := p.Key()
		if err != nil || len(k) < 8 {
			t.Fatalf("key %q, %v", k, err)
		}
		return k
	}
	base := key(t, nil)
	for name, other := range map[string]string{
		"the same files again": key(t, nil),
		"another go.sum":       key(t, func(d string, _ *gopin.Pin) { write(t, d, "go.sum", "a h1:x\n") }),
		"another go.mod":       key(t, func(d string, _ *gopin.Pin) { write(t, d, "go.mod", "module q\n") }),
		"another version":      key(t, func(_ string, p *gopin.Pin) { p.Version = "v2" }),
		"another command":      key(t, func(_ string, p *gopin.Pin) { p.Command = "./x" }),
		"another mode":         key(t, func(_ string, p *gopin.Pin) { p.Mod = "readonly" }),
		"another source":       key(t, func(d string, _ *gopin.Pin) { write(t, d, "main.go", fixtureSrc+"\n") }),
		"a source added": key(t, func(d string, p *gopin.Pin) {
			write(t, d, "more.go", "package main\n")
			p.Sources = append(p.Sources, "more.go")
		}),
		"a source moved across": key(t, func(d string, p *gopin.Pin) {
			write(t, d, "b.go", "x")
			write(t, d, "a.go", "")
			p.Sources = []string{"a.go", "b.go"}
		}),
	} {
		if same := other == base; same != (name == "the same files again") {
			t.Errorf("%s: keys equal is %v", name, same)
		}
	}
	t.Run("a pin with no go.mod has no key", func(t *testing.T) {
		if _, err := (gopin.Pin{Dir: t.TempDir(), Version: "v1"}).Key(); err == nil {
			t.Error("a pin with no go.mod has a key")
		}
	})
	t.Run("a source that is missing has no key", func(t *testing.T) {
		p := fixture(t)
		p.Sources = append(p.Sources, "absent.go")
		if _, err := p.Key(); err == nil {
			t.Error("a pin with a source missing has a key")
		}
	})
	t.Run("a source outside the pin's directory has no key", func(t *testing.T) {
		p := fixture(t)
		p.Sources = []string{"../go.mod"}
		if _, err := p.Key(); err == nil {
			t.Error("a source outside the directory has a key")
		}
	})
}

func TestLoad(t *testing.T) {
	p := loaded(t, nil)
	if p.Source == "" || !strings.Contains(p.Source, "pflag@v1.0.9") {
		t.Errorf("source %q", p.Source)
	}
	t.Run("another version than the pin's is refused", func(t *testing.T) {
		q := fixture(t)
		q.Version = "v1.0.8"
		if _, err := q.Load(t.Context()); err == nil || gopin.Unreachable(err) {
			t.Errorf("a pin of another version loaded: %v", err)
		}
	})
	t.Run("a replaced module is refused", func(t *testing.T) {
		q := fixture(t)
		stand := t.TempDir()
		write(t, stand, "go.mod", "module github.com/spf13/pflag\n\ngo 1.27\n")
		write(t, q.Dir, "go.mod", fixtureMod+"\nreplace github.com/spf13/pflag => "+stand+"\n")
		if _, err := q.Load(t.Context()); err == nil || gopin.Unreachable(err) {
			t.Errorf("a replaced module loaded: %v", err)
		}
	})
}

func TestBuild(t *testing.T) {
	p := loaded(t, nil)
	out := filepath.Join(t.TempDir(), "bin")
	if err := p.Build(t.Context(), out); err != nil {
		t.Fatalf("build: %v", err)
	}
	if err := p.Verify(out); err != nil {
		t.Errorf("a build does not verify: %v", err)
	}
	t.Run("the caller's flags change nothing", func(t *testing.T) {
		t.Setenv("GOFLAGS", "-mod=vendor")
		if err := p.Build(t.Context(), filepath.Join(t.TempDir(), "bin")); err != nil {
			t.Errorf("build under -mod=vendor: %v", err)
		}
	})
	t.Run("the pin's own files are left as they were", func(t *testing.T) {
		before, _ := os.ReadFile(filepath.Join(p.Dir, "go.sum"))
		if err := p.Build(t.Context(), filepath.Join(t.TempDir(), "bin")); err != nil {
			t.Fatal(err)
		}
		after, _ := os.ReadFile(filepath.Join(p.Dir, "go.sum"))
		if string(before) != string(after) {
			t.Error("a build rewrote the pin's go.sum")
		}
	})
	t.Run("a pin missing a checksum is refused as incomplete", func(t *testing.T) {
		q := loaded(t, nil)
		write(t, q.Dir, "go.sum", strings.Join(strings.Split(readSum(t, q.Dir), "\n")[:1], "\n")+"\n")
		err := q.Build(t.Context(), filepath.Join(t.TempDir(), "bin"))
		if err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Errorf("a pin with a missing checksum built: %v", err)
		}
	})
	t.Run("a pin whose go.mod go would rewrite, and nothing else, is refused as incomplete", func(t *testing.T) {
		q := loaded(t, nil)
		write(t, q.Dir, "go.mod", strings.Replace(fixtureMod, "v1.0.9\n", "v1.0.9 // indirect\n", 1))
		err := q.Build(t.Context(), filepath.Join(t.TempDir(), "bin"))
		if err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Errorf("a pin with a go.mod go would rewrite built: %v", err)
		}
	})
	t.Run("a read-only pin builds as it is, and an incomplete one is refused by go", func(t *testing.T) {
		q := loaded(t, nil)
		q.Mod = "readonly"
		if err := q.Build(t.Context(), filepath.Join(t.TempDir(), "bin")); err != nil {
			t.Errorf("a complete read-only pin: %v", err)
		}
		write(t, q.Dir, "go.mod", "module example.test/fixture\n\ngo 1.27\n")
		if err := q.Build(t.Context(), filepath.Join(t.TempDir(), "bin")); err == nil {
			t.Error("an incomplete read-only pin built")
		}
	})
	t.Run("a pin with no mode of go's is refused", func(t *testing.T) {
		for _, mod := range []string{"", "vendor", "mod -x"} {
			q := p
			q.Mod = mod
			if err := q.Build(t.Context(), filepath.Join(t.TempDir(), "bin")); err == nil {
				t.Errorf("mode %q built", mod)
			}
			if _, err := q.Key(); err == nil {
				t.Errorf("mode %q has a key", mod)
			}
		}
	})
	t.Run("a build of another module's program is refused", func(t *testing.T) {
		q := p
		q.Dir = t.TempDir()
		write(t, q.Dir, "go.mod", "module example.test/other\n\ngo 1.27\n")
		write(t, q.Dir, "go.sum", readSum(t, p.Dir))
		if err := q.Verify(out); err == nil {
			t.Error("a program of another module, with no checksum, verified")
		}
	})
	t.Run("the copy go builds is the cache directory's own, and is gone after", func(t *testing.T) {
		real, err := exec.LookPath("go")
		if err != nil {
			t.Fatal(err)
		}
		bin, log := t.TempDir(), filepath.Join(t.TempDir(), "dirs")
		script := "#!/bin/sh\npwd >> " + log + "\nexec " + real + " \"$@\"\n"
		//nolint:gosec // the test's own wrapper of go
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		dir := t.TempDir()
		if err := p.Build(t.Context(), filepath.Join(dir, "bin")); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(log)
		resolved, err := filepath.EvalSymlinks(dir) // as the shell has it, whose temporary directory may be a link
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(resolved, "src") + "\n"; string(got) != want {
			t.Errorf("go ran in %q, want %q", got, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "src")); !os.IsNotExist(err) {
			t.Errorf("the copy outlived the build: %v", err)
		}
	})
	t.Run("a copy left by a build that was killed is replaced", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "src"), "left.go", "package main\n\nfunc main() {}\n")
		if err := p.Build(t.Context(), filepath.Join(dir, "bin")); err != nil {
			t.Errorf("a build over a copy left behind: %v", err)
		}
	})
	t.Run("a build of another version is refused", func(t *testing.T) {
		q := p
		q.Version = "v1.0.8"
		if err := q.Verify(out); err == nil {
			t.Error("a build verified against another version")
		}
	})
	t.Run("a file with no build information is refused", func(t *testing.T) {
		junk := filepath.Join(t.TempDir(), "junk")
		write(t, filepath.Dir(junk), "junk", "not a binary")
		if err := p.Verify(junk); err == nil {
			t.Error("a file with no build information verified")
		}
	})
	t.Run("a build with a checksum the pin lacks is refused", func(t *testing.T) {
		q := p
		q.Dir = t.TempDir()
		write(t, q.Dir, "go.mod", fixtureMod)
		write(t, q.Dir, "go.sum", "example.test/other v1.0.0 h1:x\n")
		if err := q.Verify(out); err == nil {
			t.Error("a build verified against a go.sum that does not pin its modules")
		}
	})
	t.Run("a build with a module replaced is refused", func(t *testing.T) {
		q := fixture(t)
		stand := t.TempDir()
		write(t, stand, "go.mod", "module github.com/spf13/pflag\n\ngo 1.27\n")
		write(t, stand, "p.go", "package pflag\n")
		write(t, q.Dir, "go.mod", fixtureMod+"\nreplace github.com/spf13/pflag => "+stand+"\n")
		other := filepath.Join(t.TempDir(), "bin")
		if err := q.Build(t.Context(), other); err == nil {
			t.Error("a build with a module replaced passed Build")
		}
	})
}

func TestStage(t *testing.T) {
	p := fixture(t)
	write(t, p.Dir, "extra_test.go", "package main\n")
	write(t, p.Dir, "other.go", "package main\n")
	dir := filepath.Join(t.TempDir(), "stage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "left.go", "x")
	if err := p.Stage(dir, "extra_test.go"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.mod", "go.sum", "main.go", "extra_test.go"} {
		want, _ := os.ReadFile(filepath.Join(p.Dir, name))
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != string(want) {
			t.Errorf("%s staged as %q, %v; want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"other.go", "left.go"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s, which nobody named, is in the copy", name)
		}
	}
	for _, bad := range []string{"../go.sum", "/etc/passwd", "absent.go"} {
		if err := p.Stage(filepath.Join(t.TempDir(), "stage"), bad); err == nil {
			t.Errorf("%q was staged", bad)
		}
	}
}

func TestPackageDir(t *testing.T) {
	dir, err := gopin.PackageDir(t.Context(), "github.com/sineferro/tyto/testing/gopin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gopin.go")); err != nil {
		t.Errorf("the package is in %q: %v", dir, err)
	}
	if _, err := gopin.PackageDir(t.Context(), "example.test/none"); err == nil {
		t.Error("a package that does not exist has a directory")
	}
}

func readSum(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func modTime(t *testing.T, name string) time.Time {
	t.Helper()
	fi, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

// A pin is built once into a cache that outlives the run, and the next run reuses the build or replaces one that no
// longer verifies.
func TestCached(t *testing.T) {
	p := loaded(t, nil)
	root := t.TempDir()
	bin, err := p.Cached(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(bin); err != nil {
		t.Fatalf("the build does not verify: %v", err)
	}
	built := modTime(t, bin)
	dir, err := p.CacheDir(root)
	if err != nil || filepath.Dir(bin) != dir || filepath.Dir(dir) != root {
		t.Fatalf("the build is in %q, want a directory of %q under the root: %v", bin, dir, err)
	}
	t.Run("a pin with other sources has a directory of its own", func(t *testing.T) {
		q := p
		q.Dir = t.TempDir()
		for _, name := range []string{"go.mod", "go.sum", "main.go"} {
			b, _ := os.ReadFile(filepath.Join(p.Dir, name))
			write(t, q.Dir, name, string(b))
		}
		write(t, q.Dir, "main.go", fixtureSrc+"// changed\n")
		other, err := q.CacheDir(root)
		if err != nil || other == dir {
			t.Errorf("a pin with another source is kept in %q, %v; the first is in %q", other, err, dir)
		}
	})
	t.Run("a verified build is reused", func(t *testing.T) {
		again, err := p.Cached(t.Context(), root)
		if err != nil || again != bin {
			t.Fatalf("second build: %q, %v; want %q", again, err, bin)
		}
		if !modTime(t, bin).Equal(built) {
			t.Error("a verified build was built again")
		}
	})
	t.Run("a build that does not verify is replaced, and a build left half done is cleared", func(t *testing.T) {
		write(t, filepath.Dir(bin), filepath.Base(bin), "not a build")
		write(t, filepath.Dir(bin), filepath.Base(bin)+".new", "half")
		again, err := p.Cached(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Verify(again); err != nil {
			t.Errorf("the replacement does not verify: %v", err)
		}
		if _, err := os.Stat(bin + ".new"); !os.IsNotExist(err) {
			t.Errorf("the half-done build was left: %v", err)
		}
	})
	t.Run("a build that does not verify against its pin is refused and not kept", func(t *testing.T) {
		other := p
		other.Version += "-other"
		if _, err := other.Cached(t.Context(), root); err == nil {
			t.Fatal("a build that does not verify against its pin was accepted")
		}
		d, err := other.CacheDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if left, _ := filepath.Glob(filepath.Join(d, p.Name+"*")); len(left) != 0 {
			t.Errorf("a refused build was left: %q", left)
		}
	})
}

// Builds are kept in the user's cache where it can be written, and in a directory of the run's own where it cannot.
func TestRoot(t *testing.T) {
	t.Run("a cache that can be written holds them", func(t *testing.T) {
		cache := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cache)
		root, own, err := gopin.Root("build")
		if err != nil || own != "" || root != filepath.Join(cache, "tyto", "test-build") {
			t.Errorf("root %q, own directory %q, %v; want one under %q", root, own, err, cache)
		}
	})
	t.Run("a cache that is no directory is left for the run's own", func(t *testing.T) {
		blocked := filepath.Join(t.TempDir(), "file")
		write(t, filepath.Dir(blocked), "file", "")
		t.Setenv("XDG_CACHE_HOME", blocked)
		root, own, err := gopin.Root("build")
		if err != nil || own == "" || root != own {
			t.Fatalf("root %q, own directory %q, %v", root, own, err)
		}
		t.Cleanup(func() { os.RemoveAll(own) })
	})
}

func TestUnreachable(t *testing.T) {
	for msg, want := range map[string]bool{
		"dial tcp 1.2.3.4:443: connect: refused": true, "module lookup disabled by GOPROXY=off": true,
		"SECURITY ERROR": false, "checksum mismatch": false, "open go.sum: no such file or directory": false,
	} {
		if got := gopin.Unreachable(errString(msg)); got != want {
			t.Errorf("%q: %v, want %v", msg, got, want)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }
