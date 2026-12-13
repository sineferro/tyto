// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// probedKill is a capture killed after its third probe, on smallTree.
func probedKill(t *testing.T, b *bmc) string {
	t.Helper()
	r := killable(t, b)
	r.Probes = true
	before, _ := smallRun()
	return killRun(t, r, "journal", len(before)+3)
}

// moveAside puts a symlink at name in dir to a copy of what was there.
func moveAside(t *testing.T, dir, name string) {
	t.Helper()
	p := filepath.Join(dir, name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), filepath.Base(name))
	if err := os.WriteFile(elsewhere, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, p); err != nil {
		t.Fatal(err)
	}
}

func TestResumeConsistency(t *testing.T) {
	t.Run("T-CAP-251", func(t *testing.T) {
		setting := func(name, value string) func(*testing.T, string) {
			return func(t *testing.T, dir string) {
				editJournal(t, dir, func(j map[string]any) { j["settings"].(map[string]any)[name] = value })
			}
		}
		for _, c := range []struct {
			name  string
			alter func(*testing.T, string)
		}{
			{"the journal's target", setting("target", "https://bmc.example")},
			{"a crawl line's URL", func(t *testing.T, dir string) {
				replaceIn(t, dir, "requests.jsonl", `"url":"/redfish/v1/odata"`, `"url":"/redfish/v1/odatx"`)
			}},
			{"a line's phase not one the format has", func(t *testing.T, dir string) {
				replaceIn(t, dir, "requests.jsonl", `"phase":"crawl"`, `"phase":"pass3"`)
			}},
			{"a body's bytes", func(t *testing.T, dir string) {
				p := filepath.Join(dir, "bodies", "1.json")
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				data[len(data)-1] ^= 1
				if err := os.WriteFile(p, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}},
			{"a seq repeated", func(t *testing.T, dir string) {
				replaceIn(t, dir, "requests.jsonl", `{"seq":3,`, `{"seq":2,`)
			}},
			{"two lines out of order", func(t *testing.T, dir string) {
				p := filepath.Join(dir, "requests.jsonl")
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.SplitAfter(string(data), "\n")
				lines[2], lines[3] = lines[3], lines[2]
				if err := os.WriteFile(p, []byte(strings.Join(lines, "")), 0o600); err != nil {
					t.Fatal(err)
				}
			}},
			{"the journal a symlink", func(t *testing.T, dir string) { moveAside(t, dir, "journal") }},
			{"a body a symlink", func(t *testing.T, dir string) { moveAside(t, dir, filepath.Join("bodies", "1.json")) }},
			{"requests.jsonl a symlink", func(t *testing.T, dir string) { moveAside(t, dir, "requests.jsonl") }},
			{"links.jsonl hard-linked to a file outside", func(t *testing.T, dir string) {
				outside := filepath.Join(t.TempDir(), "outside")
				if err := os.WriteFile(outside, []byte("outside\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if data, err := os.ReadFile(outside); err != nil || string(data) != "outside\n" {
						t.Errorf("the file outside reads %q (%v), want it unchanged", data, err)
					}
				})
				if err := os.Remove(filepath.Join(dir, "links.jsonl")); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(outside, filepath.Join(dir, "links.jsonl")); err != nil {
					t.Fatal(err)
				}
			}},
			{"a body file no line names, below the next seq", func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "bodies", "3.txt"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			t.Run(c.name, inBubble(func(t *testing.T) {
				b := smallTree(t)
				dir := probedKill(t, b)
				c.alter(t, dir)
				refusedResume(t, b, dir, nil)
			}))
		}

		t.Run("an unterminated last line over 1 MiB, read in bounded memory", inBubble(func(t *testing.T) {
			b := smallTree(t)
			dir := probedKill(t, b)
			f, err := os.OpenFile(filepath.Join(dir, "requests.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			tail := strings.Repeat("x", 1<<20)
			for range 64 {
				if _, err := f.WriteString(tail); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			n, tree := len(b.Log()), treeOf(t, dir)
			var before, grownTo runtime.MemStats
			runtime.ReadMemStats(&before)
			res := resumeIn(t, b, dir, nil)
			runtime.ReadMemStats(&grownTo)
			if res.sum.Exit != 2 || len(b.Log()) != n {
				t.Errorf("the resume = %v, sent %v; want refused, exit 2, nothing sent", res, targets(after(b, n)))
			}
			sameTree(t, dir, tree)
			if grown := grownTo.TotalAlloc - before.TotalAlloc; grown > 16<<20 {
				t.Errorf("refusing a 64 MiB last line took %d MiB, want it read in bounded memory", grown>>20)
			}
		}))

		t.Run("a dot-file the writer did not make is kept; its own half-written file is removed",
			inBubble(func(t *testing.T) {
				b := smallTree(t)
				dir := probedKill(t, b)
				for _, name := range []string{".notes", ".capture.json.tmp"} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				clean(t, resumedSends(t, b, dir, nil))
				if _, err := os.Lstat(filepath.Join(dir, ".notes")); err != nil {
					t.Errorf("the resume removed .notes (%v)", err)
				}
				if _, err := os.Lstat(filepath.Join(dir, ".capture.json.tmp")); err == nil {
					t.Error("the half-written capture.json is still there")
				}
			}))

		t.Run("unaltered, it is resumed", inBubble(func(t *testing.T) {
			b := smallTree(t)
			clean(t, resumedSends(t, b, probedKill(t, b), nil))
		}))
	})
}
