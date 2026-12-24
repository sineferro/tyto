// SPDX-License-Identifier: BSD-3-Clause

package capdir_test

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
)

// TestVocabularies pins the on-disk words: a constant renamed in Go keeps its word, and a word the reader takes is a
// constant.
func TestVocabularies(t *testing.T) {
	for name, want := range map[string][][2]string{
		"phase": {{string(capdir.PhaseSession), "session"}, {string(capdir.PhaseHost), "host"},
			{string(capdir.PhaseCrawl), "crawl"}, {string(capdir.PhaseProbe), "probe"},
			{string(capdir.PhaseHealth), "health"}, {string(capdir.PhasePass2), "pass2"}},
		"action": {{string(capdir.ActionFetched), "fetched"}, {string(capdir.ActionAlias), "alias"},
			{string(capdir.ActionFragment), "fragment"}, {string(capdir.ActionExternal), "external"},
			{string(capdir.ActionSkipped), "skipped"}, {string(capdir.ActionCapped), "capped"},
			{string(capdir.ActionUnfetched), "unfetched"}},
		"rule": {{string(capdir.RuleAction), "action"}, {string(capdir.RuleSSE), "sse"},
			{string(capdir.RuleUpload), "upload"}, {string(capdir.RuleAttachment), "attachment"},
			{string(capdir.RuleImage), "image"}, {string(capdir.RuleURI), "uri"},
			{string(capdir.RuleSession), "session"}, {string(capdir.RuleOutside), "outside"},
			{string(capdir.RuleRedacted), "redacted"}},
		"outcome": {{string(capdir.OutcomeSent), "sent"}, {string(capdir.OutcomeNotApplicable), "not-applicable"},
			{string(capdir.OutcomeUnsent), "unsent"}, {string(capdir.OutcomeInterrupted), "interrupted"}},
		"stop": {{string(capdir.StopComplete), "complete"}, {string(capdir.StopMaxRequests), "max-requests"},
			{string(capdir.StopMaxRuntime), "max-runtime"}, {string(capdir.StopSignal), "signal"},
			{string(capdir.StopWriteError), "write-error"}, {string(capdir.StopMaxLinks), "max-links"},
			{string(capdir.StopMaxLog), "max-log"}, {string(capdir.StopMaxBodies), "max-bodies"},
			{string(capdir.StopMaxLine), "max-line"}, {string(capdir.StopUnreachable), "unreachable"},
			{string(capdir.StopPin), "pin"}, {string(capdir.StopAuth), "auth"}, {string(capdir.StopPolicy), "policy"},
			{string(capdir.StopUnhealthy), "unhealthy"}, {string(capdir.StopUnhealthyTime), "unhealthy-time"}},
		"probe": {{string(capdir.ProbeSelectID), "select-id"}, {string(capdir.ProbeTopSkip), "top-skip"},
			{string(capdir.ProbeOnly), "only"}, {string(capdir.ProbeUnknownPath), "unknown-path"},
			{string(capdir.ProbeUnknownChassis), "unknown-chassis"}, {string(capdir.ProbeNoCredentials), "no-credentials"},
			{string(capdir.ProbeInvalidToken), "invalid-token"},
			{string(capdir.ProbeRootNoCredentials), "root-no-credentials"},
			{string(capdir.ProbeRootIfNoneMatch), "root-if-none-match"},
			{string(capdir.ProbeSensorsExpand1), "sensors-expand-1"}, {string(capdir.ProbePortsExpand2), "ports-expand-2"},
			{string(capdir.ProbeProcessorExpand3), "processor-expand-3"}},
	} {
		t.Run(name, func(t *testing.T) {
			var consts []string
			for _, w := range want {
				if w[0] != w[1] {
					t.Errorf("constant %q, want the word %q", w[0], w[1])
				}
				consts = append(consts, w[0])
			}
			if got := capdir.Words()[name]; !slices.Equal(got, consts) {
				t.Errorf("the package lists\n %q\nwant\n %q", got, consts)
			}
		})
	}
}
