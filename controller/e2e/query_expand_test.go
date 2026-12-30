// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
)

// inlining is body with the reference to path replaced by with.
func inlining(body, path, with string) string { return strings.Replace(body, ref(path), with, 1) }

func TestExpand(t *testing.T) {
	cpuLevel2 := inlining(cpuBody, qMetrics, metricsBody)
	t.Run("T-REPLAY-080", func(t *testing.T) {
		r := qsim(t, capture(), nil, qServed(2))
		t.Run("a level inlines what the members link to as captured, and the next their links", func(t *testing.T) {
			answered(t, r.get(qCPUs, qLevels1), inlining(cpusBody, qCPU, cpuBody))
			answered(t, r.get(qCPUs, qLevels2), inlining(cpusBody, qCPU, cpuLevel2))
			answered(t, r.get(qCPUs, "$expand=."), inlining(cpusBody, qCPU, cpuBody))
		})
		t.Run("level 0 expands nothing; a level past the profile's is refused", func(t *testing.T) {
			answered(t, r.get(qCPUs, "$expand=.($levels=0)"), cpusBody)
			refusedWith(t, r.get(qCPUs, "$expand=.($levels=3)"), qServed(2).Expand[""].V.Refusal)
		})
		t.Run("a profile that serves no expand refuses each", func(t *testing.T) {
			off := qsim(t, capture(), nil, qOff())
			for _, q := range []string{qLevels1, "$expand=.($levels=0)"} {
				refusedWith(t, off.get(qCPUs, q), qOff().Expand[""].V.Refusal)
			}
		})
		t.Run("a member the capture does not hold, or holds unreadable, stays a reference", func(t *testing.T) {
			gone, bad := capture(), capture()
			delete(gone, qCPU)
			bad[qCPU] = `{"Id":"1",`
			for name, bodies := range map[string]map[string]string{"absent": gone, "malformed": bad} {
				t.Run(name, func(t *testing.T) { answered(t, qsim(t, bodies, nil, qServed(2)).get(qCPUs, qLevels1), cpusBody) })
			}
		})
	})

	t.Run("T-REPLAY-081", func(t *testing.T) {
		r := qsim(t, capture(), nil, qServed(2))
		inside, linked := inlining(sysBody, qCPUs, cpusBody), strings.Replace(sysBody, ref(qChassis), chassisBody, 1)
		both := strings.Replace(inside, ref(qChassis), chassisBody, 1)
		for kind, want := range map[string]string{".": inside, "~": linked, "*": both} {
			t.Run("$expand="+kind, func(t *testing.T) { answered(t, r.get(qSys, "$expand="+kind), want) })
		}
		if inside == linked || inside == both || linked == both {
			t.Fatal("the three kinds of expand give alike answers of the fixture")
		}
	})

	t.Run("T-REPLAY-082", func(t *testing.T) {
		collection, member := qrefusal(403, "QueryNotSupportedOnResource"), qrefusal(502, "QueryNotSupported")
		rules := qServed(1)
		rules.Expand = map[string]profile.Value[profile.Expansion]{
			"":                    manually(profile.Expansion{Refusal: qrefusal(501, "QueryNotSupported")}),
			"ProcessorCollection": manually(profile.Expansion{Refusal: collection}),
			"Processor":           manually(profile.Expansion{Levels: 3, Refusal: member}),
		}
		r := qsim(t, capture(), nil, rules)
		refusedWith(t, r.get(qCPUs, qLevels2), collection)
		answered(t, r.get(qCPU, "$expand=.($levels=3)"), inlining(cpuBody, qMetrics, metricsBody))
		refusedWith(t, r.get(qCPU, "$expand=.($levels=4)"), member)
		refusedWith(t, r.get(qSys, qLevels1), rules.Expand[""].V.Refusal)
	})

	t.Run("T-REPLAY-083", func(t *testing.T) {
		const captured = `{"captured":"expand"}`
		asked := map[string]string{qCPUs + "?" + qLevels2: captured}
		for name, rules := range map[string]profile.Queries{"served": qServed(2), "refused": qOff()} {
			t.Run(name, func(t *testing.T) {
				asCapturedBody(t, qsim(t, capture(), asked, rules).get(qCPUs, qLevels2), captured)
			})
		}
		r := qsim(t, capture(), asked, qServed(2))
		answered(t, r.get(qCPUs, qLevels2+"&tyto=1"), inlining(cpusBody, qCPU, cpuLevel2))
		answered(t, r.get(qCPUs, qLevels1), inlining(cpusBody, qCPU, cpuBody))
	})
}

// portsRefs is a collection of n ports, each holding a Metrics of its own, and its bodies.
func portsRefs(n int) (path string, bodies map[string]string, bare, inlined string) {
	path = "/redfish/v1/Chassis/1/Ports"
	bodies = capture()
	var refs, full []string
	for i := 1; i <= n; i++ {
		p, m := path+"/"+strconv.Itoa(i), path+"/"+strconv.Itoa(i)+"/Metrics"
		bodies[p] = `{"@odata.id":"` + p + `","Id":"` + strconv.Itoa(i) + `","Metrics":` + ref(m) + `}`
		bodies[m] = `{"@odata.id":"` + m + `","Id":"M","Speed":1}`
		refs = append(refs, ref(p))
		full = append(full, inlining(bodies[p], m, bodies[m]))
	}
	bodies[path] = pageOf(path, "PortCollection", n, 0, n, "")
	return path, bodies, bodies[path], strings.Replace(bodies[path], strings.Join(refs, ","), strings.Join(full, ","), 1)
}

// A captured answer is served before any profile rule, so what the rules do with an expand of a collection of ports is
// told apart here by the ways that refuse it or answer it bare.
func TestPortsExpandWays(t *testing.T) {
	t.Run("T-REPLAY-121", func(t *testing.T) {
		path, bodies, bare, inlined := portsRefs(3)
		for _, c := range []struct {
			name   string
			rule   profile.Expansion
			status int
			body   string
		}{
			{"supported", profile.Expansion{Levels: 2, Refusal: qrefusal(501, "QueryNotSupportedOnResource")}, 200, inlined},
			{"refused with 404", profile.Expansion{Refusal: profile.Refusal{Status: 404, Form: profile.Empty}}, 404, ""},
			{"answered with bare references", profile.Expansion{}, 200, bare},
		} {
			t.Run(c.name, func(t *testing.T) {
				rules := qServed(2)
				rules.Expand["PortCollection"] = manually(c.rule)
				got := qsim(t, bodies, nil, rules).get(path, qLevels2)
				if got.status != c.status || got.body != c.body {
					t.Errorf("= %d %.300q;\nwant %d %.300q", got.status, got.body, c.status, c.body)
				}
			})
		}
	})
}

// systemsOf is a collection of the own system and a relayed one, its bodies, and the answers a level 2 expand gives of
// it where the relayed member is expanded no further, and where it is expanded as the own one is.
func systemsOf() (bodies map[string]string, capped, whole string) {
	const board = "/redfish/v1/Systems/Board_0"
	boardBody := `{"@odata.id":"` + board + `","@odata.type":"#ComputerSystem.v1_1_0.ComputerSystem","Id":"B",` +
		`"Processors":` + ref(board+"/Processors") + `}`
	boardCPUs := `{"@odata.id":"` + board + `/Processors","Members":[]}`
	bodies = capture()
	bodies[board], bodies[board+"/Processors"] = boardBody, boardCPUs
	bodies[qSystems] = `{"@odata.id":"` + qSystems + `","@odata.type":"#ComputerSystemCollection.ComputerSystemCollection",` +
		`"Members@odata.count":2,"Members":[` + ref(qSys) + `,` + ref(board) + `]}`
	head := `{"@odata.id":"` + qSystems + `","@odata.type":"#ComputerSystemCollection.ComputerSystemCollection",` +
		`"Members@odata.count":2,"Members":[` + inlining(sysBody, qCPUs, cpusBody) + `,`
	return bodies, head + boardBody + `]}`, head + inlining(boardBody, board+"/Processors", boardCPUs) + `]}`
}

// qrelay is a relay whose own rules for an expand are queries.
type qrelay struct {
	answering
	queries profile.Queries
}

func (r *qrelay) Queries() profile.Queries { return r.queries }

func (*qrelay) Owner() *controller.Sim { return nil }

func TestExpandAcrossRelay(t *testing.T) {
	const board = "/redfish/v1/Systems/Board_0"
	t.Run("T-REPLAY-204", func(t *testing.T) {
		bodies, capped, whole := systemsOf()
		serving := func(rules map[string]profile.Value[profile.Expansion]) *qrig {
			rl := &qrelay{answering: answering{open: true}, queries: profile.Queries{Expand: rules}}
			return qsim(t, bodies, nil, qServed(2), relaying(func(p string) bool { return strings.HasPrefix(p, board) }, rl))
		}
		level := func(n int) profile.Value[profile.Expansion] { return manually(profile.Expansion{Levels: n}) }
		for _, c := range []struct {
			name  string
			rules map[string]profile.Value[profile.Expansion]
			want  string
		}{
			{"no level", map[string]profile.Value[profile.Expansion]{"": level(0)}, capped},
			{"no level for the collection", map[string]profile.Value[profile.Expansion]{"": level(2),
				"ComputerSystemCollection": level(0)}, capped},
			{"levels for the member's type alone", map[string]profile.Value[profile.Expansion]{"": level(0),
				"ComputerSystem": level(2)}, capped},
			{"a level to spare", map[string]profile.Value[profile.Expansion]{"": level(1)}, whole},
		} {
			t.Run(c.name, func(t *testing.T) { answered(t, serving(c.rules).get(qSystems, qLevels2), c.want) })
		}
	})
	t.Run("a relayed member the relay answered not ready is inlined in that form, at any level", func(t *testing.T) {
		const notReady = `{"error":{"code":"not ready"}}`
		bodies, _, _ := systemsOf()
		delete(bodies, board)
		for _, n := range []string{"1", "2"} {
			rd := reader{bodies: bodies, notReady: map[string]string{board: notReady}}
			r := qsimOver(t, qheld(bodies), rd, qServed(2), qbound)
			got := r.get(qSystems, "$expand=.($levels="+n+")")
			if got.status != 200 || !strings.Contains(got.body, notReady) || strings.Contains(got.body, `"Id":"B"`) {
				t.Errorf("level %s = %d %.300q, want the not-ready body inlined", n, got.status, got.body)
			}
		}
		r := qsim(t, bodies, nil, qServed(2))
		if got := r.get(qSystems, qLevels1); strings.Contains(got.body, "not ready") || !strings.Contains(got.body, ref(board)) {
			t.Errorf("a member that failed otherwise = %.300q, want it a reference", got.body)
		}
	})
}

// fan is a collection of n references to the one metrics body, and the expand of it at level 1.
func fan(n int) (bodies map[string]string, expanded string) {
	bodies = capture()
	refs := strings.TrimSuffix(strings.Repeat(ref(qMetrics)+",", n), ",")
	head := `{"@odata.id":"/redfish/v1/Fan","@odata.type":"#FanCollection.FanCollection","Members":[`
	bodies["/redfish/v1/Fan"] = head + refs + `]}`
	return bodies, head + strings.TrimSuffix(strings.Repeat(metricsBody+",", n), ",") + `]}`
}

func TestExpandBounds(t *testing.T) {
	const bodies = 12
	deep := qServed(6)
	t.Run("by count: served at the bound, refused one past it, and counted as refused at the bound", func(t *testing.T) {
		for _, c := range []struct {
			n      int
			served bool
		}{{bodies, true}, {bodies + 1, false}} {
			held, want := fan(c.n)
			r := qsimOver(t, qheld(held), reader{bodies: held}, deep, redfish.ExpandLimits{Bodies: bodies, Bytes: 1 << 20})
			got := r.get("/redfish/v1/Fan", qLevels1)
			if c.served {
				answered(t, got, want)
			} else {
				refusedWith(t, got, deep.Expand[""].V.Refusal)
			}
			if bounded := r.bounded.Load(); (bounded == 0) != c.served {
				t.Errorf("%d lookups: %d answers counted as refused at the bound", c.n, bounded)
			}
		}
	})
	t.Run("by bytes: served at the bound, refused one byte past it", func(t *testing.T) {
		held, want := fan(5)
		for _, c := range []struct {
			most   int
			served bool
		}{{len(want), true}, {len(want) - 1, false}} {
			r := qsimOver(t, qheld(held), reader{bodies: held}, deep, redfish.ExpandLimits{Bodies: 1 << 10, Bytes: c.most})
			got := r.get("/redfish/v1/Fan", qLevels1)
			if c.served {
				answered(t, got, want)
			} else {
				refusedWith(t, got, deep.Expand[""].V.Refusal)
			}
		}
	})
	t.Run("an exploding fan-out is refused in allocation bounded by the bytes bound", func(t *testing.T) {
		const most = 256 << 10
		held := capture()
		held["/redfish/v1/Self"] = `{"@odata.id":"/redfish/v1/Self","Members":[` +
			strings.TrimSuffix(strings.Repeat(ref("/redfish/v1/Self")+",", 20), ",") + `]}`
		r := qsimOver(t, qheld(held), reader{bodies: held}, deep, redfish.ExpandLimits{Bodies: 1 << 20, Bytes: most})
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got := r.get("/redfish/v1/Self", "$expand=.($levels=6)")
		runtime.ReadMemStats(&after)
		refusedWith(t, got, deep.Expand[""].V.Refusal)
		if used := after.TotalAlloc - before.TotalAlloc; used > 8*most {
			t.Errorf("the refused expand allocated %d bytes against a bound of %d", used, most)
		}
		if bounded := r.bounded.Load(); bounded != 1 {
			t.Errorf("the refused expand was counted %d times, want 1", bounded)
		}
	})
}
