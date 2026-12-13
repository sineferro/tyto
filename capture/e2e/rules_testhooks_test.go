// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	ruleHead = "apiVersion: tyto/v1\nkind: SanitizerRules\nrevision: 1\n"
	acmeV1   = ruleHead + "properties:\n  - {property: BoardSN, action: replace, class: serial}\n"
	otherV1  = ruleHead + "properties:\n  - {property: BoardTag, action: replace, class: serial}\n"
)

// ruleFiles are the rule files of a roost and the family globex that names acme, as a roost holds them.
func ruleFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	r := gitRoost(t)
	writeFamily(t, r, "globex", "sanitizerRules: [acme]\n")
	for name, body := range files {
		if err := os.MkdirAll(filepath.Join(r, "sanitizer"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r, "sanitizer", name+".yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// reportRules are the rule files the one report of the roost's sanitized captures lists, as name and digest.
func reportRules(t *testing.T, r string) [][2]string {
	t.Helper()
	reports, err := filepath.Glob(filepath.Join(r, "captures", "sanitized", "*.sanitize-report.json"))
	if err != nil || len(reports) != 1 {
		t.Fatalf("the roost holds reports %v (%v), want one", reports, err)
	}
	data, err := os.ReadFile(reports[0])
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Rules []struct{ Name, SHA256 string }
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var out [][2]string
	for _, f := range doc.Rules {
		out = append(out, [2]string{f.Name, f.SHA256})
	}
	return out
}

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestRoostRules(t *testing.T) {
	t.Run("T-CAP-269", func(t *testing.T) {
		t.Run("a default capture applies its family's files, and --rules adds to them, each stamped by the digest it read",
			func(t *testing.T) {
				withCredentials(t)
				b := serve(t, nil)
				r := ruleFiles(t, map[string]string{"acme": acmeV1, "other": otherV1})
				// The file is rewritten while the run is under way: the stamp holds the bytes the run read at the start.
				phaseAt(t, func() {
					edited := []byte(acmeV1 + "# edited\n")
					if err := os.WriteFile(filepath.Join(r, "sanitizer", "acme.yaml"), edited, 0o600); err != nil {
						t.Error(err)
					}
				})
				got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t),
					"--family", "globex", "--rules", "other")...)
				if got.code != 0 {
					t.Fatalf("the run exited %d, want 0 (stderr %q)", got.code, got.stderr)
				}
				rules := reportRules(t, r)
				if len(rules) != 3 || rules[0][0] != "base" || rules[1] != [2]string{"acme", digest(acmeV1)} ||
					rules[2] != [2]string{"other", digest(otherV1)} {
					t.Errorf("the report lists %v, want base, acme with the digest of the bytes first read, and other", rules)
				}
			})
		t.Run("a family that names no rule file and no --rules apply base alone", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r := ruleFiles(t, map[string]string{"acme": acmeV1})
			writeFamily(t, r, "plain", "")
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t),
				"--family", "plain")...)
			if rules := reportRules(t, r); got.code != 0 || len(rules) != 1 || rules[0][0] != "base" {
				t.Errorf("exit %d, the report lists %v; want 0 and base alone (stderr %q)", got.code, rules, got.stderr)
			}
		})
		kept := ruleHead + "properties:\n  - {property: MKRQ7X, action: keep}\n"
		for name, c := range map[string]struct {
			files map[string]string
			args  []string
		}{
			"a file the family names that the roost lacks": {nil, nil},
			"a file that is refused":                       {map[string]string{"acme": kept}, nil},
			"a name the family and --rules both give":      {map[string]string{"acme": acmeV1}, []string{"--rules", "acme"}},
			"base named": {map[string]string{"acme": acmeV1}, []string{"--rules", "base"}},
		} {
			t.Run(name+" is exit 2, with nothing sent and nothing made", func(t *testing.T) {
				withCredentials(t)
				b := serve(t, nil)
				r := ruleFiles(t, c.files)
				args := append([]string{"--roost", r, "--key", keyFile(t), "--family", "globex"}, c.args...)
				got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), args...)...)
				if got.code != 2 || strings.Contains(got.stderr, "MKRQ7X") {
					t.Errorf("exit %d, want 2 quoting nothing of the file (stderr %q)", got.code, got.stderr)
				}
				nothingReached(t, b, filepath.Join(r, "captures"))
			})
		}
		t.Run("--raw reads no sanitizer directory, plain file or unreadable; the same file without --raw is exit 2",
			func(t *testing.T) {
				for name, damage := range map[string]func(t *testing.T, dir string){
					"a plain file": func(t *testing.T, dir string) {
						if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
							t.Fatal(err)
						}
					},
					"an unreadable directory": func(t *testing.T, dir string) {
						if err := os.Mkdir(dir, 0o000); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() { os.Chmod(dir, 0o700) })
					},
				} {
					withCredentials(t)
					raw, plain := ruleFiles(t, nil), ruleFiles(t, nil)
					damage(t, filepath.Join(raw, "sanitizer"))
					damage(t, filepath.Join(plain, "sanitizer"))
					b := serve(t, nil)
					got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--roost", raw, "--family", "globex")...)
					if made, _ := os.ReadDir(filepath.Join(raw, "captures", "raw")); got.code != 0 || len(made) != 1 {
						t.Errorf("%s with --raw: exit %d, raw outputs %v; want 0 and the raw capture (stderr %q)", name, got.code,
							made, got.stderr)
					}
					b2 := serve(t, nil)
					again := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b2.Addr(), "--roost", plain, "--key",
						keyFile(t), "--family", "globex")...)
					if again.code != 2 {
						t.Errorf("%s without --raw: exit %d, want 2 (stderr %q)", name, again.code, again.stderr)
					}
					nothingReached(t, b2, filepath.Join(plain, "captures"))
				}
			})
		t.Run("a resume applies its first run's family, so a vendor file is not dropped by it", func(t *testing.T) {
			withCredentials(t)
			b := serveMockup(t, nil)
			tgt := "https://" + b.Addr()
			r := ruleFiles(t, map[string]string{"acme": acmeV1})
			key := keyFile(t)
			got := asDefault(t, t.Context(), sanitizingArgs(t, tgt, "--roost", r, "--key", key, "--family", "globex",
				"--max-requests", "40")...)
			if got.code != 10 {
				t.Fatalf("the first run exited %d, want 10 (stderr %q)", got.code, got.stderr)
			}
			raw, _ := rawIn(t, r)
			got = asDefault(t, t.Context(), "--resume", raw, "--target", tgt, "--roost", r, "--key", key,
				"--max-requests", "50000")
			if got.code != 0 {
				t.Fatalf("the resume exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			if rules := reportRules(t, r); len(rules) != 2 || rules[1] != [2]string{"acme", digest(acmeV1)} {
				t.Errorf("the resume's report lists %v, want base and acme", rules)
			}
		})
	})
}
