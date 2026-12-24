// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"maps"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/ingest/importer"
)

// A relayed controller is answered where it answered, dark where the capture shows a trace of it and no answer: a failure
// at a path that names it, a failure it gave, or a link to such a path that nothing answered; and absent where it shows
// none. A path names it where it is the member its family's key reads, or a segment holds the mark of its systems' names.
func TestRelay(t *testing.T) {
	keyed := markedTable.Rules[markedFamily]
	marked := keyed
	marked.Fingerprint.Controllers = maps.Clone(keyed.Fingerprint.Controllers)
	m := marked.Fingerprint.Controllers[string(relayCtl)]
	m.NameContains = "Board_"
	marked.Fingerprint.Controllers[string(relayCtl)] = m
	relayFailed := rec{root + "/Oem/Away", 503, []answerer.Header{{Name: "ETag", Value: relayTag},
		{Name: "Pragma", Value: "no-cache"}, {Name: "Content-Type", Value: "application/json"}}, `{}`}
	members := func(path string, ms ...string) rec {
		body := `{"Members": [`
		for i, m := range ms {
			if i > 0 {
				body += ", "
			}
			body += `{"@odata.id": "` + m + `"}`
		}
		return native(path, body+`]}`)
	}
	for _, c := range []struct {
		name  string
		marks bool
		recs  []rec
		want  importer.Shown
	}{
		{"an answer of its own", false, []rec{relayed(relayMgr, `{"FirmwareVersion": "SAT-L1"}`)}, importer.Answered},
		{"nothing of it", true, nil, importer.Absent},
		{"a failure at the member the key reads", false, []rec{failed(relayMgr, 503, "", "")}, importer.Dark},
		{"a failure at the member the key reads, in its slashed form", false, []rec{failed(relayMgr+"/", 503, "", "")},
			importer.Dark},
		{"a failure it gave", false, []rec{relayFailed}, importer.Dark},
		{"a failure at a path its mark names", true, []rec{failed(root+"/Systems/Board_0", 503, "", "")}, importer.Dark},
		{"a failure at that path, for a family that marks none", false, []rec{failed(root+"/Systems/Board_0", 503, "", "")},
			importer.Absent},
		{"a link nothing answered to the member the key reads", false, []rec{members(root+"/Managers", relayMgr)},
			importer.Dark},
		{"a link nothing answered to a path its mark names", true, []rec{members(root+"/Systems", root+"/Systems/Board_0")},
			importer.Dark},
		{"a link to a path its mark names that the BMC answered itself", true, []rec{
			members(root+"/UpdateService/FirmwareInventory", root+"/UpdateService/FirmwareInventory/Board_0"),
			native(root+"/UpdateService/FirmwareInventory/Board_0", `{"Name": "Board_0"}`)}, importer.Absent},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := imported(t, crawlOf(t, label, markedFamily, append(referenceTree(), c.recs...)...), importer.Options{})
			rules := keyed
			if c.marks {
				rules = marked
			}
			if got := s.Relay(rules, string(relayCtl)); got != c.want {
				t.Errorf("Relay = %v, want %v", got, c.want)
			}
		})
	}
}
