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
var guideStep = regexp.MustCompile(`tyto serve --roost testing/roost --platform (\w+)(?: --bundle (\w+))?|` +
	`(?:-X (PATCH) )?-d '(\{[^']*\})'[^$]*\$O/([a-z/-]+)`)

// TestGuideActs makes each act that a guide shows, in order, of a node of the platform that the guide last started.
func TestGuideActs(t *testing.T) {
	t.Parallel()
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
					platform, admin = []string{"--platform", m[1], "--bundle", m[2]}, ""
					if m[2] == "" {
						platform = platform[:2]
					}
					continue
				}
				if admin == "" {
					_, admin = started(t, append(platform, "--roost", filepath.Join(root, "testing", "roost"))...)
				}
				if code, said := asks(t, admin, cmp.Or(m[3], "POST"), m[5], m[4]); code/100 != 2 {
					t.Errorf("on %v, %s of %s is answered %d %s", platform, m[5], m[4], code, said)
				}
				acts++
			}
			if shown := strings.Count(string(doc), `-d '`); acts == 0 || acts != shown {
				t.Errorf("%d acts were made of the %d that the guide shows", acts, shown)
			}
		})
	}
}
