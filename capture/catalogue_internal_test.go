// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

func TestCatalogueIsCapdirs(t *testing.T) {
	var sent []capdir.ProbeID
	for _, e := range probeCatalogue {
		sent = append(sent, e.id)
	}
	if want := capdir.ProbeIDs(); !slices.Equal(sent, want) {
		t.Errorf("the run sends %q, want the probes capdir lists, in its order: %q", sent, want)
	}
}

// redfish names the rules and actions of a link in words of its own, which capture converts to capdir's: every word it
// can give must be one of them, and every rule of capdir must be reachable.
func TestRedfishWordsAreCapdirs(t *testing.T) {
	const sessions = "/redfish/v1/SessionService/Sessions"
	body := `{"Actions":{"#A.B":{"target":"/redfish/v1/A/Actions/A.B"}},"ServerSentEventUri":"/redfish/v1/e",` +
		`"HttpPushUri":"/redfish/v1/p","MultipartHttpPushUri":"/redfish/v1/m","AdditionalDataURI":"/redfish/v1/d",` +
		`"Image":"/redfish/v1/i","SomeUri":"/redfish/v1/u","OtherURL":"/redfish/v1/u2","@odata.id":"/redfish/v1/x"}`
	links, err := redfish.Links([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	rules, actions := map[capdir.Rule]bool{}, map[capdir.Action]bool{}
	for _, l := range links {
		a, r := redfish.Skip(l, sessions)
		actions[capdir.Action(a)], rules[capdir.Rule(r)] = true, true
	}
	for _, raw := range []string{"https://pdu.example/x", sessions + "/1", "/redfish/v1/Systems/1/Actions/X",
		"/other", "/redfish/v1/ok"} {
		a, r := redfish.Skip(redfish.Link{Raw: raw}, sessions)
		actions[capdir.Action(a)], rules[capdir.Rule(r)] = true, true
	}
	wantRules := []capdir.Rule{capdir.RuleAction, capdir.RuleSSE, capdir.RuleUpload, capdir.RuleAttachment, capdir.RuleImage,
		capdir.RuleURI, capdir.RuleSession, capdir.RuleOutside}
	for r := range rules {
		if r != "" && !slices.Contains(wantRules, r) {
			t.Errorf("redfish gives the rule %q, which capdir does not list", r)
		}
	}
	for _, r := range wantRules {
		if !rules[r] {
			t.Errorf("no link reached the rule %q", r)
		}
	}
	for a := range actions {
		if !slices.Contains([]capdir.Action{"", capdir.ActionExternal, capdir.ActionSkipped}, a) {
			t.Errorf("redfish gives the action %q, which capdir does not list", a)
		}
	}
}
