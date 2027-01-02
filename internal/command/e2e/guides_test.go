// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// guideStep is a platform that a guide starts a node of, at its bundle, or a call of curl that sends the operator API a body.
var guideStep = regexp.MustCompile(`tyto serve --roost (testing|/tmp)/roost --platform (\w+)(?: --bundle (\w+))?|` +
	`(?:-X (PATCH) )?-d '(\{[^']*\})'[^$]*\$O/([a-z/-]+)`)

// TestGuideActs makes each act that a guide shows, in order, of a node of the platform that the guide last started.
func TestGuideActs(t *testing.T) {
	t.Parallel()
	roost := filepath.Join(root, "testing", "roost")
	for _, name := range []string{"test-a-tool.md", "operator.md"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc, err := os.ReadFile(filepath.Join(root, "docs", "guides", name))
			if err != nil {
				t.Fatal(err)
			}
			var platform []string
			var admin string
			acts := 0
			for _, m := range guideStep.FindAllStringSubmatch(string(doc), -1) {
				if m[1] != "" {
					platform, admin = []string{"--roost", roost, "--platform", m[2], "--bundle", m[3]}, ""
					if m[1] != "testing" {
						platform[1] = withBMC(t, roost, m[2])
					}
					if m[3] == "" {
						platform = platform[:4]
					}
					continue
				}
				if admin == "" {
					_, admin = started(t, platform...)
				}
				if code, said := asks(t, admin, cmp.Or(m[4], "POST"), m[6], m[5]); code/100 != 2 {
					t.Errorf("on %v, %s of %s is answered %d %s", platform, m[6], m[5], code, said)
				}
				acts++
			}
			// What is asked by the shell function node is for a machine that a plant drives, and is refused there.
			shown := strings.Count(string(doc), `-d '`) - strings.Count(string(doc), "\n    node admin/v1/machine/input -d '")
			if acts == 0 || acts != shown {
				t.Errorf("%d acts were made of the %d that the guide shows", acts, shown)
			}
		})
	}
}

// withBMC is a copy of roost whose platform has its BMC as a component, as the guide says of the copy that it serves.
func withBMC(t *testing.T, roost, platform string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(roost)); err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(dir, "platforms", platform, "hardware.yaml")
	was, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	now := strings.Replace(string(was), "\ncomponents:\n", "\ncomponents:\n  bmc: {kind: bmc}\n", 1)
	if err := os.WriteFile(at, []byte(now), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
