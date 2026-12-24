// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/marker"
)

// An input exchanged for a marked one while it is read is never imported as the marked one: the marker is looked for
// through the handle the input is read through.
func TestSwappedInput(t *testing.T) {
	recs := func(name string) []rec {
		return []rec{native(root, `{"Name": "`+name+`"}`), native(root+"/Systems", `{}`)}
	}
	crawlIn := func(t *testing.T, dir, name string) {
		if err := os.Rename(crawlOf(t, "", markedFamily, recs(name)...), dir); err != nil {
			t.Fatal(err)
		}
	}
	// below places an input one directory down, so the directory exchanged is its parent.
	below := func(place func(t *testing.T, dir, name string)) func(t *testing.T, dir, name string) {
		return func(t *testing.T, dir, name string) {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			place(t, filepath.Join(dir, "in"), name)
		}
	}
	itself := func(dir string) string { return dir }
	within := func(dir string) string { return filepath.Join(dir, marker.Name) }
	for _, c := range []struct {
		name  string
		place func(t *testing.T, dir, name string) // writes the input named name into the new directory dir
		input func(dir string) string
		at    func(dir string) string // where the marked one's marker stands
		read  importing
	}{
		{"a capture directory", crawlIn, itself, within, importer.Import},
		{"a capture directory, its parent marked", below(crawlIn), func(dir string) string { return filepath.Join(dir, "in") },
			within, importer.Import},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent := t.TempDir()
			clean, marked := filepath.Join(parent, "clean"), filepath.Join(parent, "marked")
			c.place(t, clean, "clean")
			c.place(t, marked, "marked")
			writeMarker(t, c.at(marked), []byte(markerLine))
			exchange := func() error { return unix.Renameat2(unix.AT_FDCWD, clean, unix.AT_FDCWD, marked, unix.RENAME_EXCHANGE) }
			if err := exchange(); errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
				t.Skip("this kernel or file system cannot exchange two names")
			} else if err != nil {
				t.Fatal(err)
			}
			exchanges := 1
			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
						if err := exchange(); err != nil {
							t.Error(err)
							return
						}
						exchanges++
					}
				}
			})
			// Under load the exchanges can win every round, so the imports go on past their thousand until both
			// outcomes are seen, within a far larger bound; a run that sees only one is still sound.
			imported, refusedN := 0, 0
			for tries := 0; tries < 1000 || (imported == 0 || refusedN == 0) && tries < 50000; tries++ {
				s, _, err := c.read(c.input(clean), byMarked())
				if err != nil {
					refusedN++
					continue
				}
				imported++
				if r, _ := s.Resource(root); strings.Contains(string(r.Body), "marked") {
					close(stop)
					wg.Wait()
					t.Fatalf("the marked input was imported, after %d imports and %d refusals", imported, refusedN)
				}
			}
			close(stop)
			wg.Wait()
			t.Logf("%d imports and %d refusals under %d exchanges", imported, refusedN, exchanges)
			// With the names back in place, the clean input imports and the marked one is refused, so the check
			// that refused under the exchanges is the one that holds when nothing moves.
			if exchanges%2 == 1 {
				if err := exchange(); err != nil {
					t.Fatal(err)
				}
			}
			if s, _, err := c.read(c.input(clean), byMarked()); err != nil {
				t.Errorf("at rest, the clean input was refused: %v", err)
			} else if r, _ := s.Resource(root); !strings.Contains(string(r.Body), "clean") {
				t.Errorf("at rest, the clean input imported %q", r.Body)
			}
			if _, _, err := c.read(c.input(marked), byMarked()); !errors.Is(err, importer.ErrUnsanitized) {
				t.Errorf("at rest, the marked input: %v, want refused as marked", err)
			}
		})
	}
}
