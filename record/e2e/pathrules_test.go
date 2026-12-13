// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// patterns is a list of n distinct patterns.
func patterns(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "- '^S%d$'\n", i)
	}
	return b.String()
}

func TestPathRulesBounds(t *testing.T) {
	t.Run("a list repeating a pattern is taken and applied", func(t *testing.T) {
		b, out := serveStub(t, script(), newDriven()), outPath(t)
		inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--path-rules",
			rulesFile(t, "- '^S[0-9]+$'\n- '^S[0-9]+$'\n"))...)
		sendTo(t, at, get("/redfish/v1/Systems/S123", at))
		inv.stopped(t, 0)
		for _, l := range commandTrace(t, out).Lines {
			if strings.Contains(string(l.Path), "S123") {
				t.Errorf("path %q, want the segment templated", l.Path)
			}
		}
	})
	t.Run("a list of 4096 patterns is taken", func(t *testing.T) {
		b, out := serveStub(t, script(), newDriven()), outPath(t)
		inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--path-rules",
			rulesFile(t, patterns(4096)))...)
		sendTo(t, at, get("/redfish/v1/Systems/S123", at))
		inv.stopped(t, 0)
	})
	for name, body := range map[string]string{
		"an anchor":              "- &p '^S[0-9]+$'\n",
		"an alias to a pattern":  "- &p '^S[0-9]+$'\n- *p\n",
		"an alias and no anchor": "- *p\n",
		"a second document":      "- '^S[0-9]+$'\n---\n- '^R[0-9]+$'\n",
		"a tag":                  "- !p '^S[0-9]+$'\n",
		"4097 patterns":          patterns(4097),
	} {
		t.Run("a list with "+name+" exits 2 with nothing written or sent", func(t *testing.T) {
			refusedCommand(t, serveStub(t, script(), newDriven()), outPath(t), "--path-rules", rulesFile(t, body))
		})
	}
}
