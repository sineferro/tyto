// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"fmt"
	"path"
	"strings"

	"github.com/sineferro/tyto/internal/wire"
)

func splitTarget(target string) (p, query string) {
	p, query, _ = strings.Cut(target, "?")
	return p, query
}

// matchesRequest requires every header of the rule to be among the request's.
func (m Match) matchesRequest(method, target string, headers []wire.Header) bool {
	p, query := splitTarget(target)
	if m.Method != "" && m.Method != method || m.Query != "" && m.Query != query || !pathMatches(m.Path, p) {
		return false
	}
	for _, want := range m.Headers {
		found := false
		for _, h := range headers {
			if strings.EqualFold(h.Name, want.Name) && h.Value == want.Value {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// valid refuses a malformed path pattern, which would otherwise match nothing and let an
// assertion hold vacuously.
func (m Match) valid() error {
	if _, err := path.Match(m.Path, ""); err != nil {
		return fmt.Errorf("path pattern %q: %w", m.Path, err)
	}
	return nil
}

func pathMatches(pattern, p string) bool {
	if pattern == "" {
		return true
	}
	ok, _ := path.Match(pattern, p)
	return ok
}

// pickRule returns the index of the rule that answers, or -1. counts holds each rule's matches so
// far; an ordinal rule answers its ordinal-th match.
func pickRule(rules []Rule, counts []int, method, target string, headers []wire.Header) int {
	for i, r := range rules {
		if r.Match.matchesRequest(method, target, headers) && (r.Match.Ordinal == 0 || r.Match.Ordinal == counts[i]+1) {
			return i
		}
	}
	return -1
}

// countMatches charges an authorised request to every rule it matches, not only the one that
// answers: ordinals count requests, not answers.
func countMatches(rules []Rule, counts []int, method, target string, headers []wire.Header) {
	for i, r := range rules {
		if r.Match.matchesRequest(method, target, headers) {
			counts[i]++
		}
	}
}

// Pick is the rule that would answer a first request of method and target, with no headers, and whether any would:
// the rule order the stub applies, for callers that build scripts to check what they will serve. It ignores the
// credentials, and a rule with an Ordinal above 1 never matches a first request.
func (s *Script) Pick(method, target string) (Rule, bool) {
	i := pickRule(s.Rules, make([]int, len(s.Rules)), method, target, nil)
	if i < 0 {
		return Rule{}, false
	}
	return s.Rules[i], true
}
