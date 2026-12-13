// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/capture"
)

func TestMemberCapSetting(t *testing.T) {
	withCredentials(t)
	b := serveMockup(t, nil)
	out := filepath.Join(t.TempDir(), "out")
	killedChild(t, nil, "journal", 9, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--no-probes",
		"--max-requests", "100")...)
	if got := journalOf(t, out).Settings["max-members"]; got != "2000" {
		t.Fatalf("with no cap set the journal records max-members %q, want 2000", got)
	}
	t.Run("a journal made before the member cap is refused", func(t *testing.T) {
		dir := copyCapture(t, out)
		editJournal(t, dir, func(j map[string]any) { delete(j["settings"].(map[string]any), "max-members") })
		commandRefused(t, b, dir)
	})
}

func TestResumeLiftsAndMemberCaps(t *testing.T) {
	const a, up, z, w, k, pc = "/redfish/v1/A", "/redfish/v1/Up", "/redfish/v1/Z", "/redfish/v1/W", "/redfish/v1/K",
		"/redfish/v1/Paged"
	tree := func(t *testing.T) *bmc {
		return serveTree(t, at("/redfish/v1/", rootLinking(a, up, z, pc)), at(a, `{"@Redfish.ActionInfo":"`+k+`"}`),
			at(up, `{"HttpPushUri":"`+k+`"}`), at(z, `{"W":`+odata(w)+`}`), at(w, `{"X":`+odata(k)+`}`), at(k, "{}"),
			atQuery(pc, "$skip=2", `{"Members":[`+odata(pc+"/3")+","+odata(pc+"/4")+`]}`),
			at(pc, `{"@odata.id":"`+pc+`","Members@odata.count":4,"Members":[`+odata(pc+"/1")+","+odata(pc+"/2")+
				`],"Members@odata.nextLink":"`+pc+`?$skip=2"}`),
			at(pc+"/1", "{}"), at(pc+"/2", "{}"), at(pc+"/3", "{}"), at(pc+"/4", "{}"))
	}
	limits := func(r *capture.Run) { r.Limits.MaxMembers = 3 }
	for _, point := range []string{up, z, pc, w, pc + "?$skip=2", k} {
		t.Run("killed after "+point, inBubble(func(t *testing.T) {
			want, wholeLog, log := rebuiltAsWhole(t, tree, limits, point)
			if !sent("GET", k)(wholeLog) || len(want.Capture.Caps) != 1 {
				t.Fatalf("the uninterrupted run fetched %v with caps %s; want the lifted key and one cap",
					targets(wholeLog), asText(want.Capture.Caps))
			}
			if count(log, "GET", k)+count(log, "GET", pc+"/4") != 1 {
				t.Errorf("the stub saw %v; want the lifted key once and the capped member never", targets(log))
			}
		}))
	}
}
