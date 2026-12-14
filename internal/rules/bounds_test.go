// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
)

// block is a rule written in flow style, written in block style: one entry to a line, where the count of nodes made
// before a file is parsed is exact.
func block(rule string) string {
	return strings.ReplaceAll(strings.Trim(rule, "{}"), ", ", "\n    ")
}

// ruleLines is n rules, each on its own property of the stem and index, of the form given with %s for the property.
func ruleLines(stem string, from, to int, form string) []string {
	var out []string
	for i := from; i < to; i++ {
		out = append(out, fmt.Sprintf(form, fmt.Sprintf("%s%d", stem, i)))
	}
	return out
}

func TestBounds(t *testing.T) {
	const serial = "{property: %s, action: replace, class: serial}"
	t.Run("T-SAN-269", func(t *testing.T) {
		// capped says a file at the cap loads and one a step past it is refused, with the kind.
		for name, c := range map[string]struct {
			at, over string
			want     error
		}{
			"bytes": {props(keepA) + "#" + strings.Repeat("x", rules.MaxFile-1-len(props(keepA))),
				props(keepA) + "#" + strings.Repeat("x", rules.MaxFile-len(props(keepA))),
				yamlread.ErrBytes},
			"nodes": {nodesAt(0), nodesAt(1), yamlread.ErrNodes},
			"depth": {props("{property: A, action: keep, members: [B]}"), props("{property: A, action: keep, members: [[[B]]]}"),
				yamlread.ErrDepth},
			"rules in a file": {props(ruleLines("P", 0, 2048, block("{property: %s, action: keep}"))...),
				props(ruleLines("P", 0, 2049, block("{property: %s, action: keep}"))...), yamlread.ErrWidth},
			"a property": {props("{property: " + strings.Repeat("a", 128) + ", action: keep}"),
				props("{property: " + strings.Repeat("a", 129) + ", action: keep}"), rules.ErrBound},
			"a type": {props("{property: A, type: " + strings.Repeat("a", 64) + ", action: keep}"),
				props("{property: A, type: " + strings.Repeat("a", 65) + ", action: keep}"), rules.ErrBound},
			"credential headers": {props(keepA) + "credentialHeaders: [" +
				strings.Join(ruleLines("H", 0, 64, "%s"), ", ") + "]\n",
				props(keepA) + "credentialHeaders: [" +
					strings.Join(ruleLines("H", 0, 65, "%s"), ", ") + "]\n", rules.ErrBound},
			"a credential header": {props(keepA) + "credentialHeaders: [" + strings.Repeat("h", 64) + "]\n",
				props(keepA) + "credentialHeaders: [" + strings.Repeat("h", 65) + "]\n", rules.ErrBound},
			"members": {props("{property: A, action: keep, members: [" + strings.Join(ruleLines("M", 0, 64, "%s"), ", ") + "]}"),
				props("{property: A, action: keep, members: [" + strings.Join(ruleLines("M", 0, 65, "%s"), ", ") + "]}"),
				rules.ErrBound},
			"a member": {props("{property: A, action: keep, members: [" + strings.Repeat("m", 128) + "]}"),
				props("{property: A, action: keep, members: [" + strings.Repeat("m", 129) + "]}"), rules.ErrBound},
			"a prefix": {props("{property: A, action: replace, class: serial, prefix: " + strings.Repeat("p", 32) + "}"),
				props("{property: A, action: replace, class: serial, prefix: " + strings.Repeat("p", 33) + "}"), rules.ErrBound},
			"placeholders": {props(keepA) + "placeholders: [" +
				strings.Join(ruleLines("H", 0, 256, "%s"), ", ") + "]\n",
				props(keepA) + "placeholders: [" + strings.Join(ruleLines("H", 0, 257, "%s"), ", ") + "]\n",
				rules.ErrBound},
			"a placeholder": {props(keepA) + "placeholders: [" + strings.Repeat("h", 64) + "]\n",
				props(keepA) + "placeholders: [" + strings.Repeat("h", 65) + "]\n", rules.ErrBound},
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := rules.Parse("v", []byte(c.at), rules.Bundled); err != nil {
					t.Errorf("at the cap: %v", err)
				}
				if _, err := rules.Parse("v", []byte(c.over), rules.Bundled); !errors.Is(err, c.want) {
					t.Errorf("a step over the cap: %v, want %v", err, c.want)
				}
			})
		}
		t.Run("a property or a type of other characters is refused", func(t *testing.T) {
			for _, rule := range []string{"{property: \"a b\", action: keep}", "{property: \"a\\tb\", action: keep}",
				"{property: \"\", action: keep}", "{property: \"\\u00e9\", action: keep}",
				"{property: A, type: \"a b\", action: keep}", "{property: A, type: \"a.b\", action: keep}"} {
				if _, err := rules.Parse("v", []byte(props(rule)), rules.Bundled); !errors.Is(err, rules.ErrValue) {
					t.Errorf("%s: %v", rule, err)
				}
			}
			dotted := props("{property: \"A.1-b_c~\", type: T9, action: keep}")
			if _, err := rules.Parse("v", []byte(dotted), rules.Bundled); err != nil {
				t.Errorf("a dotted property: %v", err)
			}
		})
		t.Run("rules in a set, and files in a set", func(t *testing.T) {
			var fs []rules.File
			for i, from := range []int{0, 2048} {
				fs = append(fs, shipped(t, fmt.Sprintf("f%d", i), props(ruleLines("P", from, from+2048, block(serial))...)))
			}
			if _, err := rules.New(fs...); err != nil {
				t.Errorf("4096 rules: %v", err)
			}
			fs = append(fs, shipped(t, "f2", props(fmt.Sprintf(serial, "One"))))
			if _, err := rules.New(fs...); !errors.Is(err, rules.ErrBound) {
				t.Errorf("4097 rules: %v", err)
			}
			suffix := "{property: %s, suffix: true, action: replace, class: serial}"
			if _, err := rules.New(shipped(t, "s512", props(ruleLines("P", 0, 512, suffix)...))); err != nil {
				t.Errorf("512 suffix rules: %v", err)
			}
			over := shipped(t, "s513", props(ruleLines("P", 0, 513, suffix)...))
			if _, err := rules.New(over); !errors.Is(err, rules.ErrBound) {
				t.Errorf("513 suffix rules: %v", err)
			}
			var named []rules.File
			for i := range 17 {
				named = append(named, shipped(t, fmt.Sprintf("f%d", i), fileHead+"properties: []\n"))
			}
			if _, err := rules.New(named...); err != nil {
				t.Errorf("base and 16 files: %v", err)
			}
			extra := shipped(t, "f17", fileHead+"properties: []\n")
			if _, err := rules.New(append(named, extra)...); !errors.Is(err, rules.ErrBound) {
				t.Errorf("base and 17 files: %v", err)
			}
		})
		t.Run("a roost file is read by its name, and a FIFO, a missing file and a directory are refused without blocking",
			func(t *testing.T) {
				dir := t.TempDir()
				write := func(name, text string) {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				write("acme.yaml", props("{property: A, action: replace, class: serial}"))
				write("bad.yaml", props(keepA))
				if err := syscall.Mkfifo(filepath.Join(dir, "pipe.yaml"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(dir, "dir.yaml"), 0o700); err != nil {
					t.Fatal(err)
				}
				fsys := os.DirFS(dir)
				if f, err := rules.Read(fsys, "acme"); err != nil || f.Count() != 1 {
					t.Errorf("acme: %d rules, %v", f.Count(), err)
				}
				for name, want := range map[string]error{"bad": rules.ErrAction, "pipe": yamlread.ErrNotRegular,
					"dir": yamlread.ErrNotRegular, "none": yamlread.ErrMissing, "Bad Name": rules.ErrName} {
					if _, err := rules.Read(fsys, name); !errors.Is(err, want) {
						t.Errorf("%s: %v, want %v", name, err, want)
					}
				}
			})
	})
}

// nodesAt is a file of 2048 rules at the node limit, or over it by extra nodes.
func nodesAt(extra int) string {
	var rs []string
	rs = append(rs, ruleLines("P", 0, 1029, block("{property: %s, action: replace, class: serial}"))...)
	rs = append(rs, ruleLines("Q", 0, 1019, block("{property: %s, action: replace, class: name, domain: true}"))...)
	text := props(rs...)
	if extra > 0 {
		text += strings.Repeat("x: 1\n", extra)
	}
	return text
}
