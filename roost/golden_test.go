// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/roost"
)

// naming is a roost whose one scenario holds a client's output to the golden g, with the goldens given by name.
func naming(t testing.TB, goldens map[string]string) string {
	t.Helper()
	files := map[string]string{"scenarios/s.yaml": scClient("{auth: basic, args: [root], expect: {golden: g}}")}
	for name, body := range goldens {
		files["goldens/"+name] = body
	}
	return made(t, files)
}

func TestGoldensChecked(t *testing.T) {
	t.Run("a golden the scenario names is taken, and so is one no scenario names", func(t *testing.T) {
		if err := checks(naming(t, map[string]string{"g": "a\n", "other.1": ""})); err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("a golden a scenario names that the roost lacks is refused, whether or not it has goldens", func(t *testing.T) {
		for name, goldens := range map[string]map[string]string{"no goldens directory": nil, "other goldens": {"h": "a"}} {
			err := checks(naming(t, goldens))
			if want := "roost: scenarios/s.yaml names a golden the roost does not have"; !errors.Is(err, roost.ErrNoGolden) ||
				err.Error() != want {
				t.Errorf("%s: Check = %v, want %q", name, err, want)
			}
		}
	})
	t.Run("a golden over the bytes allowed is refused, and one of exactly them is not", func(t *testing.T) {
		defer roost.SetGoldenLimits(8, 4, 64)()
		if err := checks(naming(t, map[string]string{"g": strings.Repeat("a", 8)})); err != nil {
			t.Errorf("Check of a golden of 8 bytes = %v", err)
		}
		err := checks(naming(t, map[string]string{"g": "a", "big": strings.Repeat("a", 9)}))
		if want := "roost: goldens/big is a golden over the bytes allowed"; !errors.Is(err, roost.ErrGoldenSize) ||
			err.Error() != want {
			t.Errorf("Check of a golden of 9 bytes = %v, want %q", err, want)
		}
	})
	t.Run("more goldens than allowed are refused, and exactly so many are not", func(t *testing.T) {
		defer roost.SetGoldenLimits(8, 3, 64)()
		if err := checks(naming(t, map[string]string{"g": "", "h": "", "i": "", ".DS_Store": ""})); err != nil {
			t.Errorf("Check of 3 goldens = %v", err)
		}
		if err := checks(naming(t, map[string]string{"g": "", "h": "", "i": "", "j": ""})); !errors.Is(err, roost.ErrTooMany) {
			t.Errorf("Check of 4 goldens = %v, want %v", err, roost.ErrTooMany)
		}
	})
	t.Run("goldens over the bytes allowed in all are refused, and exactly so many are not", func(t *testing.T) {
		defer roost.SetGoldenLimits(8, 4, 12)()
		if err := checks(naming(t, map[string]string{"g": "aaaaaaaa", "h": "aaaa"})); err != nil {
			t.Errorf("Check of 12 bytes of goldens = %v", err)
		}
		if err := checks(naming(t, map[string]string{"g": "aaaaaaaa", "h": "aaaaa"})); !errors.Is(err, roost.ErrBytes) {
			t.Errorf("Check of 13 bytes of goldens = %v, want %v", err, roost.ErrBytes)
		}
	})
	t.Run("an entry that is no regular file of a name of the layout is refused", func(t *testing.T) {
		for name, plant := range map[string]func(dir string) error{
			"a directory": func(dir string) error { return os.Mkdir(filepath.Join(dir, "goldens", "d"), 0o755) },
			"a link": func(dir string) error {
				return os.Symlink(filepath.Join(dir, "goldens", "g"), filepath.Join(dir, "goldens", "l"))
			},
			"a hard link": func(dir string) error {
				return os.Link(filepath.Join(dir, "goldens", "g"), filepath.Join(dir, "goldens", "h"))
			},
			"a FIFO": func(dir string) error { return syscall.Mkfifo(filepath.Join(dir, "goldens", "p"), 0o600) },
			"a name outside the layout": func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "goldens", "a b"), nil, 0o644)
			},
		} {
			dir := naming(t, map[string]string{"g": "a"})
			if err := plant(dir); err != nil {
				t.Fatal(err)
			}
			if err := checks(dir); !errors.Is(err, roost.ErrLayout) {
				t.Errorf("%s: Check = %v, want %v", name, err, roost.ErrLayout)
			}
		}
	})
	t.Run("goldens are no directory", func(t *testing.T) {
		dir := made(t, map[string]string{"scenarios/s.yaml": scClient("{auth: basic, args: [root]}"), "goldens": "x"})
		if err := checks(dir); !errors.Is(err, roost.ErrLayout) {
			t.Errorf("Check = %v, want %v", err, roost.ErrLayout)
		}
	})
}

func TestGoldenRead(t *testing.T) {
	open := func(t *testing.T, goldens map[string]string) *roost.Roost {
		t.Helper()
		r, err := roost.Open(naming(t, goldens))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	t.Run("a golden is read whole, its white space kept", func(t *testing.T) {
		got, err := open(t, map[string]string{"g": " a\n\nb \n"}).Golden("g")
		if err != nil || string(got) != " a\n\nb \n" {
			t.Errorf("Golden = %q, %v", got, err)
		}
	})
	t.Run("a golden the roost lacks, or of a name outside the layout, is refused", func(t *testing.T) {
		r := open(t, map[string]string{"g": "a"})
		for _, name := range []string{"h", "", "../roost.yaml", "g/", "."} {
			if got, err := r.Golden(name); !errors.Is(err, roost.ErrNoGolden) || got != nil {
				t.Errorf("Golden(%q) = %q, %v; want %v", name, got, err, roost.ErrNoGolden)
			}
		}
	})
	t.Run("a golden over the bytes allowed is refused, and one of exactly them is read", func(t *testing.T) {
		defer roost.SetGoldenLimits(8, 4, 64)()
		r := open(t, map[string]string{"g": "aaaaaaaa", "big": "aaaaaaaaa"})
		if got, err := r.Golden("g"); err != nil || len(got) != 8 {
			t.Errorf("Golden of 8 bytes = %d bytes, %v", len(got), err)
		}
		if got, err := r.Golden("big"); !errors.Is(err, roost.ErrGoldenSize) || got != nil {
			t.Errorf("Golden of 9 bytes = %d bytes, %v; want %v", len(got), err, roost.ErrGoldenSize)
		}
	})
	t.Run("a FIFO or a hard link is no golden, and a FIFO is never waited on", func(t *testing.T) {
		dir := naming(t, map[string]string{"g": "a"})
		if err := syscall.Mkfifo(filepath.Join(dir, "goldens", "p"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(dir, "goldens", "g"), filepath.Join(dir, "goldens", "h")); err != nil {
			t.Fatal(err)
		}
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for _, name := range []string{"p", "g", "h"} {
			read := make(chan error, 1)
			go func() { _, err := r.Golden(name); read <- err }()
			if err := <-read; !errors.Is(err, roost.ErrNoGolden) {
				t.Errorf("Golden(%q) = %v, want %v", name, err, roost.ErrNoGolden)
			}
		}
	})
	t.Run("a golden that cannot be read is refused as unread, naming nothing of it", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("a superuser reads any file")
		}
		dir := naming(t, map[string]string{"g": "a"})
		if err := os.Chmod(filepath.Join(dir, "goldens", "g"), 0); err != nil {
			t.Fatal(err)
		}
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if got, err := r.Golden("g"); !errors.Is(err, yamlread.ErrRead) || got != nil {
			t.Errorf("Golden of a file nobody may read = %q, %v; want %v", got, err, yamlread.ErrRead)
		}
	})
	t.Run("a link is no golden", func(t *testing.T) {
		dir := naming(t, map[string]string{"g": "a"})
		if err := os.Symlink("g", filepath.Join(dir, "goldens", "l")); err != nil {
			t.Fatal(err)
		}
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if got, err := r.Golden("l"); !errors.Is(err, roost.ErrNoGolden) || got != nil {
			t.Errorf("Golden of a link = %q, %v; want %v", got, err, roost.ErrNoGolden)
		}
	})
}

// FuzzGoldenName reads goldens by any name: only a name the roost holds a golden of gives one, whatever else is a file of
// it, and a refusal is the one word that quotes nothing.
func FuzzGoldenName(f *testing.F) {
	for _, name := range []string{"g", "g.1", "h", "", ".", "..", "../roost.yaml", "g/", "/g", "g\x00", "a b", ".hidden",
		"scenarios/s.yaml", strings.Repeat("g", 129), "G"} {
		f.Add(name)
	}
	r, err := roost.Open(naming(f, map[string]string{"g": "a", "g.1": "b", ".hidden": "c"}))
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { r.Close() })
	f.Fuzz(func(t *testing.T, name string) {
		got, err := r.Golden(name)
		held := name == "g" || name == "g.1"
		switch {
		case held && (err != nil || len(got) != 1):
			t.Fatalf("Golden of a golden of the roost = %q, %v", got, err)
		case !held && (!errors.Is(err, roost.ErrNoGolden) || got != nil):
			t.Fatalf("Golden of a name the roost holds none of = %q, %v", got, err)
		case err != nil && strings.Contains(err.Error(), "\x00"):
			t.Fatalf("the refusal quotes the name: %q", err)
		}
	})
}
