// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/tyto/scenario"
)

// expectOf is the expect of the one wait a scenario holds.
func expectOf(t *testing.T, at string) *scenariofile.Expect {
	t.Helper()
	s := scn(t, "", "  - wait: {operatorStatus: true, polls: 1, expect: {at: {"+at+"}}}\n")
	return s.Steps[0].Wait.Expect
}

// sourcesOver is the cost of judging 64 pointers of 64 status sources each over a status of about 900 KiB.
func TestJudgeWorkSources(t *testing.T) {
	var rows, pointers, checks []string
	for i := range 4096 {
		v := strings.Repeat("v", 200)
		if i%64 == 63 {
			v = "z" // the last of each pointer's sources matches, so all of them are read
		}
		rows = append(rows, fmt.Sprintf(`{"name":"n%d","value":"%s"}`, i, v))
	}
	for p := range 64 {
		var srcs []string
		for i := range 64 {
			srcs = append(srcs, fmt.Sprintf("{source: n%d}", p*64+i))
		}
		pointers = append(pointers, fmt.Sprintf(`"p%d":"z"`, p))
		checks = append(checks, fmt.Sprintf("/p%d: {oneOf: [%s]}", p, strings.Join(srcs, ", ")))
	}
	n := newSCNode()
	n.status = `{"runValidity":{"source":[` + strings.Join(rows, ",") + `],` + strings.Join(pointers, ",") + `}}`
	e := expectOf(t, strings.Join(checks, ", "))
	body := []byte(n.status[len(`{"runValidity":`) : len(n.status)-1])
	why, _, work := scenario.JudgeWorked(e, 200, 0, body, n)
	t.Logf("4096 sources over %d KiB: %d bytes judged (%s)", len(n.status)>>10, work, why)
	if why != "" {
		t.Errorf("judged %q, want every check met", why)
	}
	if got := n.reads.Load(); got != 1 {
		t.Errorf("the status was read %d times, want once", got)
	}
	if limit := int64(3 * len(n.status)); work > limit {
		t.Errorf("judging charged %d bytes, want at most %d: the status read once, and each source compared", work, limit)
	}
}

// TestJudgeWorkHas is the cost of a has of a value of 61 KB over 4096 elements.
func TestJudgeWorkHas(t *testing.T) {
	var els []string
	for i := range 4096 {
		els = append(els, fmt.Sprint(i))
	}
	want := strings.Repeat("x", 61<<10)
	e := expectOf(t, "/arr: {has: \""+want+"\"}")
	body := []byte(`{"arr":[` + strings.Join(els, ",") + `]}`)
	why, _, work := scenario.JudgeWorked(e, 200, 0, body, newSCNode())
	t.Logf("has of 61 KB over 4096 elements: %d bytes judged (%s)", work, why)
	if why != "has" {
		t.Errorf("judged %q, want has", why)
	}
	if limit := int64(4 * (len(want) + len(body))); work > limit {
		t.Errorf("judging charged %d bytes, want at most %d: the wanted value walked once", work, limit)
	}
}

// A has looks through 4096 elements, and through none of a longer list.
func TestHasBound(t *testing.T) {
	list := strings.Repeat("0,", 4095) + "1"
	e := expectOf(t, "/arr: {has: 1}")
	for body, want := range map[string]string{`{"arr":[` + list + `]}`: "", `{"arr":[0,` + list + `]}`: "has"} {
		if why, _ := scenario.Judge(e, 200, 0, []byte(body), nil); why != want {
			t.Errorf("a list of %d bytes that has the value is judged %q, want %q", len(body), why, want)
		}
	}
}

// TestJudgeWorkBudget is a run whose checks compare more than a run may: it stops with its bound, well before its polls end.
func TestJudgeWorkBudget(t *testing.T) {
	b := newSCBMC(t)
	b.res["/redfish/v1/Big"] = `{"A":"` + strings.Repeat("a", 1000<<10) + `"}`
	n := newSCNode()
	tg := b.target()
	tg.Bench = n
	s := scn(t, "", "  - wait: {polls: 1024, every: 1s, request: {method: GET, path: /redfish/v1/Big}, expect: {at: {/A: x}}}\n")
	scFailed(t, scGo(t, s, tg), 0, -1, 0, "bound exceeded")
	if got := len(n.advanced()); got >= 1000 {
		t.Errorf("the wait went on for %d advances past its budget", got)
	}
	short := scn(t, "", "  - wait: {polls: 8, every: 1s, request: {method: GET, path: /redfish/v1/Big}, expect: {at: {/A: x}}}\n")
	scFailed(t, scGo(t, short, tg), 0, -1, 0, "wait bound")
}

// TestJudgeSpentBudget is a check met past the run's budget: it is not compared, a not no more than an equal.
func TestJudgeSpentBudget(t *testing.T) {
	var members []string
	for i := range 2000 {
		members = append(members, fmt.Sprintf(`"m%d":%d`, i, i))
	}
	body := []byte(`{"A":{` + strings.Join(members, ",") + `}}`)
	value := "{" + strings.ReplaceAll(strings.Join(members, ","), `"`, "") + "}"
	allocs := map[string]float64{}
	for _, op := range []string{"equal: ", "not: "} {
		e := expectOf(t, "/A: {"+op+value+"}")
		allocs[op] = testing.AllocsPerRun(5, func() {
			if why := scenario.JudgeSpent(e, body); why != "bound exceeded" {
				t.Fatalf("judged %q past the budget, want bound exceeded", why)
			}
		})
	}
	// Under the race detector a sync.Pool drops entries at random, so the counts wander by some dozens; comparing the
	// 2000 members costs at least one allocation for each.
	if allocs["not: "] > allocs["equal: "]+1000 {
		t.Errorf("a not past the budget made %v allocations, an equal %v: it compared before it charged", allocs["not: "],
			allocs["equal: "])
	}
}

// TestRunDeadline is a run that outlasts its time: it fails with its bound, and logs out nothing it never opened.
func TestRunDeadline(t *testing.T) {
	b := newSCBMC(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	b.over = func(w http.ResponseWriter, r *http.Request) bool {
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return false
	}
	defer scenario.RunTime(scenario.RunTime(50 * time.Millisecond))
	scFailed(t, scRun(t, "", ses(get("/redfish/v1/Systems/1", "")), b.target()), 0, -1, -1, "bound exceeded")
}
