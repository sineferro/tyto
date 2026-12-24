// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"net/http"
	"strings"
	"testing"
)

const qPath = sysPath + "?$select=Id&$top=2"

// queried is the queries the service was sent, by path, of the reads after the session's own.
func queried(b *scBMC) []string {
	var out []string
	for _, h := range b.sent() {
		if h.method == "GET" && h.path != "/redfish/v1/" {
			out = append(out, h.path+"?"+h.query)
		}
	}
	return out
}

func TestScenarioQuery(t *testing.T) {
	t.Run("a request's query goes to the service as written, and a wait's too", func(t *testing.T) {
		b := newSCBMC(t)
		wait := "  - wait: {request: {method: GET, path: \"" + sysPath + "?$expand=.($levels=1)\"}, polls: 1, " +
			"expect: {at: {/Id: \"1\"}}}\n"
		scPassed(t, scRun(t, "", ses(get(qPath, "expect: {at: {/Id: \"1\"}}"))+wait, b.target()))
		want := []string{sysPath + "?$select=Id&$top=2", sysPath + "?$expand=.($levels=1)"}
		if got := queried(b); !slicesEqual(got, want) {
			t.Fatalf("sent %q, want %q", got, want)
		}
	})
	t.Run("a placeholder fills a query, and a value that breaks the query fails the request unsent", func(t *testing.T) {
		b := newSCBMC(t)
		s := get(sysPath+"?$top={n}", "")
		scPassed(t, scRun(t, "with: {n: 2}\n", ses(s), b.target()))
		if got := queried(b); !slicesEqual(got, []string{sysPath + "?$top=2"}) {
			t.Fatalf("sent %q", got)
		}
		for _, bad := range []string{"a b", "a#b", "a?b"} {
			b := newSCBMC(t)
			scFailed(t, scRun(t, "with: {n: \""+bad+"\"}\n", ses(get(sysPath+"?$top={n}", "")), b.target()), 0, 0, -1,
				"substitution")
			if got := queried(b); len(got) != 0 {
				t.Fatalf("a request with the query %q was sent: %q", bad, got)
			}
		}
	})
	t.Run("a saved Location that carries a query is sent as it is", func(t *testing.T) {
		b := newSCBMC(t)
		b.over = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != "POST" || r.URL.Path != "/redfish/v1/Created" {
				return false
			}
			w.Header().Set("Location", qPath)
			w.WriteHeader(201)
			return true
		}
		s := ses("{method: POST, path: /redfish/v1/Created, body: {}, save: [{name: made, header: Location}]}",
			get("\"{$made}\"", "expect: {at: {/Id: \"1\"}}"))
		scPassed(t, scRun(t, "", s, b.target()))
		if got := queried(b); !slicesEqual(got, []string{qPath}) {
			t.Fatalf("sent %q", got)
		}
	})
	t.Run("captured asks the node for the path with its query, and the binding for the path without", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		tg := b.target()
		tg.Bench = n
		want := `{"Id":"1","PowerState":"Off"}`
		b.res[sysPath] = `{"Id":"1","PowerState":"On"}`
		n.captured[qPath] = []byte(want)
		s := ses(get(qPath, "expect: {captured: {json: true}}"))
		scFailed(t, scRun(t, "", s, tg), 0, 0, 0, "captured")
		n.bound[sysPath] = []string{"/PowerState"}
		scPassed(t, scRun(t, "", s, tg))
		// the capture of the bare path, or of another query, is not the answer to this one
		delete(n.captured, qPath)
		n.captured[sysPath] = []byte(b.res[sysPath])
		n.captured[sysPath+"?$top=2"] = []byte(b.res[sysPath])
		scFailed(t, scRun(t, "", s, tg), 0, 0, 0, "captured")
	})
	t.Run("a captured path with a query is read from its own path, and another's from the one named", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		tg := b.target()
		tg.Bench = n
		n.captured[qPath] = []byte(b.res[sysPath])
		scPassed(t, scRun(t, "", ses(get(sysPath, "expect: {captured: {json: \""+qPath+"\"}}")), tg))
		other := ses(get(sysPath, "expect: {captured: {json: \""+sysPath+"?$top=3\"}}"))
		scFailed(t, scRun(t, "", other, tg), 0, 0, 0, "captured")
	})
}

func slicesEqual(a, b []string) bool { return strings.Join(a, "\n") == strings.Join(b, "\n") }
