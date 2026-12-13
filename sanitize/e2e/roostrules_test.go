// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	ruleHead = "apiVersion: tyto/v1\nkind: SanitizerRules\nrevision: 1\n"
	// acmeText takes the Model member, which base keeps, for a serial.
	acmeText   = ruleHead + "properties:\n  - {property: Model, action: replace, class: serial}\n"
	otherText  = ruleHead + "properties:\n  - {property: Id, action: replace, class: serial}\n"
	modelValue = "VX9KQ204BR"
	plant      = "MKRQ7X"
)

// roostWith is a new roost whose sanitizer directory holds the rule files given, by name.
func roostWith(t *testing.T, files map[string]string) string {
	t.Helper()
	r := aRoost(t)
	for name, body := range files {
		p := filepath.Join(r, "sanitizer", name+".yaml")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		writtenFile(t, p, []byte(body))
	}
	return r
}

// modelIn is a capture whose system holds a model base keeps.
func modelIn(t *testing.T) string {
	t.Helper()
	return small(t, nil, jsonAt(sys, classify("Id", "1", "Model", modelValue)))
}

func modelOf(t *testing.T, out string) string {
	t.Helper()
	return stringAt(t, bodyFor0(t, out, sys), "/Model")
}

// rewriteReport edits the rule files the report of out lists.
func rewriteReport(t *testing.T, out string, edit func([]ruleFile) []ruleFile) {
	t.Helper()
	p := defaultReport(out)
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(readFile(t, p), &doc); err != nil {
		t.Fatal(err)
	}
	var files []ruleFile
	if err := json.Unmarshal(doc["rules"], &files); err != nil {
		t.Fatal(err)
	}
	var err error
	if doc["rules"], err = json.Marshal(edit(files)); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	writtenFile(t, p, data)
}

func TestRoostRules(t *testing.T) {
	t.Run("T-SAN-267", func(t *testing.T) {
		t.Run("a rule file of the roost is applied after base, and the report lists both with the digest of its bytes",
			func(t *testing.T) {
				r := roostWith(t, map[string]string{"acme": acmeText})
				out, _ := sanitized(t, modelIn(t), testKey, "--roost", r, "--rules", "acme")
				if got := modelOf(t, out); got == modelValue {
					t.Errorf("Model stayed %q: the roost's rule did not apply", got)
				}
				got := reportOf(t, out).Rules
				if len(got) != 2 || got[0].Name != "base" || got[1] != (ruleFile{"acme", 1, sum(acmeText)}) {
					t.Errorf("the report lists %+v, want base, then acme at version 1 with the digest of its bytes", got)
				}
			})
		t.Run("without the file named, Model is kept and only base is listed", func(t *testing.T) {
			r := roostWith(t, map[string]string{"acme": acmeText})
			out, _ := sanitized(t, modelIn(t), testKey, "--roost", r)
			if got := modelOf(t, out); got != modelValue {
				t.Errorf("Model became %q without the rule file", got)
			}
			if got := reportOf(t, out).Rules; len(got) != 1 || got[0].Name != "base" {
				t.Errorf("the report lists %+v, want base alone", got)
			}
		})
		t.Run("the roost may come from the environment, and files apply in the order named", func(t *testing.T) {
			r := roostWith(t, map[string]string{"acme": acmeText, "other": otherText})
			t.Setenv("TYTO_ROOST", r)
			out, _ := sanitized(t, modelIn(t), testKey, "--rules", "other, acme")
			var names []string
			for _, f := range reportOf(t, out).Rules {
				names = append(names, f.Name)
			}
			if !slices.Equal(names, []string{"base", "other", "acme"}) {
				t.Errorf("the report lists %v, want base, other, acme", names)
			}
		})
		t.Run("record sanitize applies the roost's file too, and the trace's stamp lists it", func(t *testing.T) {
			r := roostWith(t, map[string]string{"acme": acmeText})
			run, out := sanitizeHand(t, plainTrace(t), testKey, "--roost", r, "--rules", "acme")
			if run.code != 0 {
				t.Fatalf("exit %d, want 0 (stderr %q)", run.code, run.stderr)
			}
			raw, first := stampOf(t, out)
			var stamp struct{ Rules []ruleFile }
			if err := json.Unmarshal(raw, &stamp); err != nil || len(stamp.Rules) != 2 ||
				stamp.Rules[1] != (ruleFile{"acme", 1, sum(acmeText)}) {
				t.Errorf("the stamp lists %+v (%v), want base and acme with its digest: %s", stamp.Rules, err, first)
			}
		})
		kept := ruleHead + "properties:\n  - {property: " + plant + ", action: keep}\n"
		dead := ruleHead + "properties:\n  - {property: SerialNumber, action: replace, class: name}\n"
		// zed classes Model as acme does not, so acme, named first, makes zed's rule dead.
		zed := ruleHead + "properties:\n  - {property: Model, action: replace, class: name}\n"
		one := map[string]string{"acme": acmeText}
		strayed := map[string]string{"acme": acmeText, "notes": acmeText}
		in := func(names string) []string { return []string{"--roost", "@ROOST@", "--rules", names} }
		const unknown, refused = "rule file %s is unknown\n", "rule file %s is refused\n"
		for name, c := range map[string]struct {
			files map[string]string
			args  []string
			words string
		}{
			"a name the roost lacks":    {one, in("nosuch"), fmt.Sprintf(unknown, "nosuch")},
			"a roost name and no roost": {nil, []string{"--rules", "acme"}, fmt.Sprintf(unknown, "acme")},
			"base":                      {one, in("base"), "rule file base is always applied and cannot be named\n"},
			"a name twice":              {one, in("acme,acme"), "rule file acme is named twice\n"},
			"a name twice, spaced":      {one, in("acme ,acme"), "rule file acme is named twice\n"},
			"a name that is no name":    {one, in("../" + plant), "a rule file is unknown\n"},
			"a file that is refused":    {map[string]string{"acme": kept}, in("acme"), fmt.Sprintf(refused, "acme")},
			"a file an earlier file makes dead": {map[string]string{"acme": acmeText, "zed": zed}, in("acme,zed"),
				fmt.Sprintf(refused, "zed")},
			"a stray in the directory": {strayed, in("acme"), "the roost's sanitizer directory is refused\n"},
		} {
			t.Run(name+" is exit 2, with nothing written, quoting nothing of the file", func(t *testing.T) {
				r := roostWith(t, c.files)
				if name == "a stray in the directory" {
					stray := filepath.Join(r, "sanitizer", "notes")
					if err := os.Rename(stray+".yaml", stray+".txt"); err != nil {
						t.Fatal(err)
					}
				}
				args := []string{"--in", modelIn(t), "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey)}
				for _, a := range c.args {
					args = append(args, strings.Replace(a, "@ROOST@", r, 1))
				}
				got := runSanitize(t, args...)
				if got.code != 2 || !strings.HasSuffix(got.stderr, c.words) || strings.Contains(got.stderr, plant) {
					t.Errorf("exit %d, stderr %q; want 2 saying %q and quoting nothing", got.code, got.stderr, c.words)
				}
			})
		}
		t.Run("a file with a rule base also gives is taken, base applying", func(t *testing.T) {
			r := roostWith(t, map[string]string{"acme": dead})
			got := runSanitize(t, "--in", modelIn(t), "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--roost", r, "--rules", "acme")
			if got.code != 0 && got.code != 1 {
				t.Errorf("exit %d, want an output (stderr %q)", got.code, got.stderr)
			}
		})
		t.Run("a sanitizer that is a plain file refuses a run that names a file, not one that names none", func(t *testing.T) {
			r := aRoost(t)
			writtenFile(t, filepath.Join(r, "sanitizer"), []byte("x"))
			if got := runSanitize(t, "--in", modelIn(t), "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--roost", r, "--rules", "acme"); got.code != 2 {
				t.Errorf("naming a file: exit %d, want 2 (stderr %q)", got.code, got.stderr)
			}
			if got := runSanitize(t, "--in", modelIn(t), "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--roost", r); got.code != 0 && got.code != 1 {
				t.Errorf("naming none: exit %d, want an output (stderr %q)", got.code, got.stderr)
			}
		})
		t.Run("record sanitize refuses what capture sanitize does", func(t *testing.T) {
			run, _ := sanitizeHand(t, plainTrace(t), testKey, "--roost", roostWith(t, nil), "--rules", "acme")
			if run.code != 2 {
				t.Errorf("exit %d, want 2 (stderr %q)", run.code, run.stderr)
			}
		})
		runHooks(t, "roost rules")
		t.Run("a kept secret names the rules that classed it, at most four, and a secret no rule classed says so",
			func(t *testing.T) {
				const secret, query = "rvKeptPw41x", "rvQry55zk"
				r := roostWith(t, map[string]string{"acme": ruleHead + "properties:\n" +
					"  - {property: RvVaultKey, type: ComputerSystem, action: replace, class: secret}\n" +
					"  - {property: RvKeyB, action: replace, class: secret}\n" +
					"  - {property: RvKeyC, action: replace, class: secret}\n" +
					"  - {property: RvKeyD, action: replace, class: secret}\n"})
				const typed = "#ComputerSystem.v1_20_0.ComputerSystem"
				many := classify("@odata.type", typed, "Password", secret, "RvVaultKey", secret, "RvKeyB", secret,
					"RvKeyC", secret, "RvKeyD", secret)
				one := classify("@odata.type", typed, "Password", secret, "RvVaultKey", secret)
				for _, c := range []struct {
					body, want string
				}{
					{many, "<match> classed by base/Password suffix, acme/RvVaultKey on ComputerSystem, acme/RvKeyB, " +
						"acme/RvKeyC, and more"},
					{one, "<match> classed by base/Password suffix, acme/RvVaultKey on ComputerSystem"},
				} {
					body := strings.Replace(c.body, "{", `{"Oem": {"Rv": {"`+secret+`": 1, "/x?tok=`+query+`": 2}}, `, 1)
					out, run := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey, "--roost", r, "--rules", "acme")
					var got []string
					for _, f := range reportOf(t, out).Findings {
						if f.Matcher == "kept-secret" {
							got = append(got, f.Context)
						}
					}
					slices.Sort(got)
					if want := []string{c.want, "<match> classed by no rule"}; !slices.Equal(got, want) {
						t.Errorf("kept-secret contexts %q, want %q", got, want)
					}
					if remainsIn(string(readFile(t, defaultReport(out)))+run.stdout+run.stderr, secret, query) {
						t.Errorf("the report or the run shows a secret")
					}
				}
			})
	})
}

func TestVerifyRules(t *testing.T) {
	t.Run("T-SAN-268", func(t *testing.T) {
		made := func(t *testing.T) (out, r string) {
			t.Helper()
			r = roostWith(t, map[string]string{"acme": acmeText, "other": otherText})
			out, _ = sanitized(t, modelIn(t), testKey, "--roost", r, "--rules", "acme")
			return out, r
		}
		t.Run("with no --rules, verify takes base and acme from the report and passes", func(t *testing.T) {
			out, r := made(t)
			if got := runVerify(t, "--in", out, "--roost", r); got.code != 0 {
				t.Errorf("verify exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			if got := runVerify(t, "--in", out, "--roost", r, "--rules", "acme"); got.code != 0 {
				t.Errorf("verify with --rules exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			t.Setenv("TYTO_ROOST", r)
			if got := runVerify(t, "--in", out); got.code != 0 {
				t.Errorf("verify with TYTO_ROOST exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
		})
		for name, args := range map[string][]string{"from the report": nil, "given by --rules": {"--rules", "acme"}} {
			t.Run("acme's bytes changed after sanitizing is exit 2 naming acme, "+name, func(t *testing.T) {
				out, r := made(t)
				writtenFile(t, filepath.Join(r, "sanitizer", "acme.yaml"), []byte(acmeText+"# edited\n"))
				got := runVerify(t, append([]string{"--in", out, "--roost", r}, args...)...)
				if got.code != 2 || !strings.Contains(got.stderr, "acme") {
					t.Errorf("exit %d, stderr %q; want 2 naming acme", got.code, got.stderr)
				}
			})
		}
		t.Run("base's digest differing from the report's is no refusal: a tyto upgrade changes base", func(t *testing.T) {
			out, r := made(t)
			rewriteReport(t, out, func(f []ruleFile) []ruleFile { f[0].SHA256 = sum("another base"); return f })
			if got := runVerify(t, "--in", out, "--roost", r); got.code != 0 {
				t.Errorf("exit %d, stderr %q; want 0", got.code, got.stderr)
			}
		})
		t.Run("a file the report records and no roost holds is exit 2", func(t *testing.T) {
			out, _ := made(t)
			if got := runVerify(t, "--in", out); got.code != 2 {
				t.Errorf("verify with no roost exited %d, want 2 (stderr %q)", got.code, got.stderr)
			}
		})
		t.Run("--rules that leave out or reorder the report's files are exit 2 naming the first that differs",
			func(t *testing.T) {
				r := roostWith(t, map[string]string{"acme": acmeText, "other": otherText})
				out, _ := sanitized(t, modelIn(t), testKey, "--roost", r, "--rules", "acme,other")
				for rules, want := range map[string]string{
					"acme":       "rule file other is left out of --rules, though the report lists it\n",
					"other,acme": "rule file other is not the one the report lists there\n",
				} {
					got := runVerify(t, "--in", out, "--roost", r, "--rules", rules)
					if got.code != 2 || !strings.HasSuffix(got.stderr, want) {
						t.Errorf("--rules %s: exit %d, stderr %q; want 2 and %q", rules, got.code, got.stderr, want)
					}
				}
				if got := runVerify(t, "--in", out, "--roost", r, "--rules", "acme, other"); got.code != 0 {
					t.Errorf("--rules as the report lists them: exit %d, want 0 (stderr %q)", got.code, got.stderr)
				}
			})
		t.Run("a file the report does not record is exit 2 naming it", func(t *testing.T) {
			out, r := made(t)
			got := runVerify(t, "--in", out, "--roost", r, "--rules", "other")
			if got.code != 2 || !strings.Contains(got.stderr, "other") {
				t.Errorf("exit %d, stderr %q; want 2 naming other", got.code, got.stderr)
			}
		})
		t.Run("a report that is no report is exit 2, and none beside the output leaves verify as it was, saying so",
			func(t *testing.T) {
				out, r := made(t)
				report := defaultReport(out)
				writtenFile(t, report, []byte("{"))
				if got := runVerify(t, "--in", out, "--roost", r); got.code != 2 {
					t.Errorf("a broken report: exit %d, want 2 (stderr %q)", got.code, got.stderr)
				}
				if err := os.Remove(report); err != nil {
					t.Fatal(err)
				}
				const unchecked = "tyto capture verify: no report beside --in, so no rule file is held to its digest\n"
				if got := runVerify(t, "--in", out); got.code != 0 || got.stderr != unchecked {
					t.Errorf("no report: exit %d, stderr %q; want 0 and %q", got.code, got.stderr, unchecked)
				}
			})
	})
}
