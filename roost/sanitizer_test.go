// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/roost"
)

const ruleHead = "apiVersion: tyto/v1\nkind: SanitizerRules\nrevision: 1\n"

// acme is a rule file of a roost that base does not make dead.
const acme = ruleHead + "properties:\n  - {property: BoardSN, action: replace, class: serial}\n" +
	"credentialHeaders: [X-Acme-Session]\n"

func TestSanitizerDirectory(t *testing.T) {
	t.Run("the directory is read through the roost, its dotfile skipped, and a roost without one holds none", func(t *testing.T) {
		dir := made(t, map[string]string{"sanitizer/acme.yaml": acme, "sanitizer/.keep": ""})
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		fsys, err := r.Sanitizer()
		if err != nil {
			t.Fatalf("Sanitizer = %v", err)
		}
		if got, err := fs.ReadFile(fsys, "acme.yaml"); err != nil || string(got) != acme {
			t.Errorf("acme.yaml reads %q (%v), want the file's bytes", got, err)
		}
		if err := checks(dir); err != nil {
			t.Errorf("a roost with a rule file and a dotfile: Check = %v", err)
		}
		bare := made(t, nil)
		rb, err := roost.Open(bare)
		if err != nil {
			t.Fatal(err)
		}
		defer rb.Close()
		fsys, err = rb.Sanitizer()
		if err != nil {
			t.Fatalf("a roost with no sanitizer directory: Sanitizer = %v", err)
		}
		if es, err := fs.ReadDir(fsys, "."); err != nil || len(es) != 0 {
			t.Errorf("a roost with no sanitizer directory lists %v (%v), want none", es, err)
		}
	})
	t.Run("the directory is opened only when asked for: a plain file there opens, and Sanitizer refuses it", func(t *testing.T) {
		dir := made(t, map[string]string{"sanitizer": "not a directory"})
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatalf("Open with a plain file named sanitizer = %v, want it opened", err)
		}
		defer r.Close()
		if _, err := r.Sanitizer(); !errors.Is(err, roost.ErrLayout) || !strings.Contains(err.Error(), "sanitizer") {
			t.Errorf("Sanitizer = %v, want a layout refusal naming sanitizer", err)
		}
		if err := checks(dir); !errors.Is(err, roost.ErrLayout) {
			t.Errorf("Check = %v, want a layout refusal", err)
		}
	})
	t.Run("a link where the directory belongs is refused, not followed", func(t *testing.T) {
		dir := made(t, nil)
		elsewhere := filepath.Join(t.TempDir(), "rules")
		write(t, filepath.Join(elsewhere, "acme.yaml"), acme)
		if err := os.Symlink(elsewhere, filepath.Join(dir, "sanitizer")); err != nil {
			t.Fatal(err)
		}
		if err := checks(dir); !errors.Is(err, roost.ErrLayout) {
			t.Errorf("Check = %v, want a layout refusal", err)
		}
	})
	layout := map[string]struct {
		prepare func(t *testing.T, dir string)
		want    error
		names   string
	}{
		"a stray name": {func(t *testing.T, dir string) { write(t, filepath.Join(dir, "sanitizer", "notes.txt"), "x") },
			roost.ErrLayout, "notes.txt"},
		"a name in capitals": {func(t *testing.T, dir string) { write(t, filepath.Join(dir, "sanitizer", "Acme.yaml"), acme) },
			roost.ErrLayout, "Acme.yaml"},
		"a subdirectory": {func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "sanitizer", "sub", "x.yaml"), acme)
		}, roost.ErrLayout, "sub"},
		"a link to a rule file": {func(t *testing.T, dir string) {
			if err := os.Symlink("acme.yaml", filepath.Join(dir, "sanitizer", "link.yaml")); err != nil {
				t.Fatal(err)
			}
		}, roost.ErrLayout, "link.yaml"},
		"a fifo": {func(t *testing.T, dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, "sanitizer", "pipe.yaml"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, roost.ErrLayout, "pipe.yaml"},
		"more than 64 files": {func(t *testing.T, dir string) {
			for i := range 64 {
				write(t, filepath.Join(dir, "sanitizer", fmt.Sprintf("more%02d.yaml", i)), acme)
			}
		}, roost.ErrTooMany, ""},
		"more than 64 files among many dotfiles": {func(t *testing.T, dir string) {
			for i := range 64 {
				write(t, filepath.Join(dir, "sanitizer", fmt.Sprintf("more%02d.yaml", i)), acme)
			}
			for i := range 256 {
				write(t, filepath.Join(dir, "sanitizer", fmt.Sprintf(".keep%03d", i)), "")
			}
		}, roost.ErrTooMany, ""},
	}
	for name, c := range layout {
		t.Run(name+" is refused by Sanitizer and Check in words that name it", func(t *testing.T) {
			dir := made(t, map[string]string{"sanitizer/acme.yaml": acme})
			c.prepare(t, dir)
			r, err := roost.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			_, err = r.Sanitizer()
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), "sanitizer") || !strings.Contains(err.Error(), c.names) {
				t.Errorf("Sanitizer = %v, want %v naming sanitizer and %q", err, c.want, c.names)
			}
			if err := checks(dir); !errors.Is(err, c.want) {
				t.Errorf("Check = %v, want %v", err, c.want)
			}
		})
	}
	t.Run("64 files are taken, a dotfile beside them not counted", func(t *testing.T) {
		files := map[string]string{"sanitizer/.keep": ""}
		for i := range 64 {
			files[fmt.Sprintf("sanitizer/f%02d.yaml", i)] = acme
		}
		dir := made(t, files)
		if err := checks(dir); err != nil {
			t.Errorf("Check of 64 rule files = %v, want none", err)
		}
	})
}

func TestSanitizerCheck(t *testing.T) {
	const m = "MKRQ7X"
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"a rule an action of a roost may not take": {
			ruleHead + "properties:\n  - {property: " + m + ", action: keep}\n", rules.ErrAction},
		"a field a roost file does not hold": {
			ruleHead + "properties:\n  - {property: " + m + ", action: replace, class: name, prefix: " + m + "}\n",
			yamlread.ErrUnknownField},
		"two rules of one key that differ": {
			ruleHead + "properties:\n  - {property: " + m + ", action: replace, class: name}\n" +
				"  - {property: " + m + ", action: replace, class: serial}\n", rules.ErrConflict},
	} {
		t.Run(name+" refuses the roost, naming the file and quoting nothing of it", func(t *testing.T) {
			dir := made(t, map[string]string{"sanitizer/acme.yaml": c.body, "sanitizer/other.yaml": acme})
			err := checks(dir)
			switch {
			case err == nil:
				t.Fatal("Check = nil, want the file refused")
			case c.want != nil && !errors.Is(err, c.want):
				t.Errorf("Check = %v, want %v", err, c.want)
			case !strings.Contains(err.Error(), "sanitizer") || !strings.Contains(err.Error(), "acme"):
				t.Errorf("Check = %v, want it to name sanitizer and acme", err)
			case strings.Contains(err.Error(), m) || strings.Contains(err.Error(), "other"):
				t.Errorf("Check = %v, want it to quote nothing of the file and to name no other", err)
			}
		})
	}
	t.Run("a rule base also gives is a notice naming the file, and no refusal", func(t *testing.T) {
		covered := ruleHead + "properties:\n  - {property: SerialNumber, action: replace, class: name}\n"
		ch, err := check(made(t, map[string]string{"sanitizer/acme.yaml": covered, "sanitizer/other.yaml": acme}))
		if err != nil {
			t.Fatalf("Check = %v, want the roost taken", err)
		}
		want := []string{"sanitizer/acme.yaml holds a rule that base also gives"}
		if got := ch.Notices(); !slices.Equal(got, want) {
			t.Errorf("Notices = %q, want %q", got, want)
		}
		ch, err = check(made(t, map[string]string{"sanitizer/other.yaml": acme}))
		if err != nil || len(ch.Notices()) != 0 {
			t.Errorf("a file base covers nowhere: Check = %v, notices %q; want none", err, ch.Notices())
		}
	})
	family := func(names string) string {
		return "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\nsanitizerRules: [" + names + "]\n"
	}
	t.Run("a family may name only rule files the roost holds", func(t *testing.T) {
		held := map[string]string{"families/fam.yaml": family("acme"), "sanitizer/acme.yaml": acme}
		if err := checks(made(t, held)); err != nil {
			t.Errorf("a family naming a file the roost holds: Check = %v, want none", err)
		}
		for name, c := range map[string]map[string]string{
			"a file the roost lacks":    {"families/fam.yaml": family("acme"), "sanitizer/other.yaml": acme},
			"a roost with no sanitizer": {"families/fam.yaml": family("acme")},
		} {
			err := checks(made(t, c))
			if !errors.Is(err, roost.ErrNoRuleFile) || !strings.Contains(err.Error(), "families/fam.yaml") {
				t.Errorf("%s: Check = %v, want it refused naming the family's file", name, err)
			}
		}
	})
	t.Run("a family's files are held to load together, as a capture of it applies them", func(t *testing.T) {
		zed := ruleHead + "properties:\n  - {property: BoardSN, action: replace, class: name}\n"
		files := map[string]string{"families/fam.yaml": family("acme, zed"), "sanitizer/acme.yaml": acme,
			"sanitizer/zed.yaml": zed}
		if err := checks(made(t, files)); !errors.Is(err, rules.ErrDead) || !strings.Contains(err.Error(), "families/fam.yaml") ||
			!strings.Contains(err.Error(), "zed") {
			t.Errorf("acme then zed: Check = %v, want zed refused as dead, naming the family's file", err)
		}
		files["families/fam.yaml"] = family("acme")
		if err := checks(made(t, files)); err != nil {
			t.Errorf("each file alone over base: Check = %v, want none", err)
		}
	})
	t.Run("a good file passes beside the roost's other kinds", func(t *testing.T) {
		if err := checks(made(t, map[string]string{"sanitizer/acme.yaml": acme})); err != nil {
			t.Errorf("Check = %v, want none", err)
		}
	})
}
