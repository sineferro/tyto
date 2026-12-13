// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/profile"
)

// pinSet are pins over whole bodies: each path's body with the pointers a pin set.
type pinSet map[string]struct {
	body string
	at   []string
}

func (p pinSet) Over(path string, body []byte) ([]byte, []string) {
	if v, ok := p[path]; ok {
		return []byte(v.body), v.at
	}
	return body, nil
}

func (pinSet) Write(string, []controller.Property) bool { return false }

const (
	qAccounts = "/redfish/v1/AccountService/Accounts"
	qAccount  = qAccounts + "/2"
)

func TestPinsInQueries(t *testing.T) {
	lit := strings.Replace(sysBody, `"IndicatorLED":"Off"`, `"IndicatorLED":"Lit"`, 1)
	account := `{"@odata.id":"` + qAccount + `","UserName":"captured"}`
	bodies := capture()
	bodies[qAccounts] = pageOf(qAccounts, "ManagerAccountCollection", 1, 0, 1, "")
	bodies[qAccounts] = strings.Replace(bodies[qAccounts], ref(qAccounts+"/1"), ref(qAccount), 1)
	bodies[qAccount] = account
	pinned := account[:len(account)-len(`"captured"}`)] + `"pinned-user"}`
	pins := pinSet{qSys: {lit, []string{"/IndicatorLED"}}, qAccount: {pinned, []string{"/UserName"}}}
	r := qsim(t, bodies, nil, qServed(3), controller.WithPins(pins, false))
	t.Run("a pinned member reads pinned inlined by an expand, and the answer is marked", func(t *testing.T) {
		for _, q := range []string{"$expand=.", "$expand=*", qLevels1} {
			got := r.get(qSystems, q)
			if want := inlining(systemsBody, qSys, lit); got.status != 200 || got.body != want || !got.pinned {
				t.Errorf("?%s = %d %.300q, pinned %t; want %.300q, marked", q, got.status, got.body, got.pinned, want)
			}
		}
	})
	t.Run("the one member ?only reads is read pinned, and the answer is marked", func(t *testing.T) {
		if got := r.get(qAccounts, "only"); got.status != 200 || got.body != pinned || !got.pinned {
			t.Errorf("?only = %d %q, pinned %t; want the pinned member, marked", got.status, got.body, got.pinned)
		}
	})
	t.Run("an expand that inlines nothing pinned, or a $select of what no pin touched, is not marked", func(t *testing.T) {
		for path, q := range map[string]string{qSys: "$select=Id", qCPUs: qLevels1} {
			if got := r.get(path, q); got.status != 200 || got.pinned {
				t.Errorf("GET %s?%s = %d, pinned %t; want it unmarked", path, q, got.status, got.pinned)
			}
		}
		got := r.get(qSys, "$select=IndicatorLED")
		if want := sysKept(`,"IndicatorLED":"Lit"`); got.status != 200 || got.body != want || !got.pinned {
			t.Errorf("$select=IndicatorLED = %d %q, pinned %t; want the pin, marked", got.status, got.body, got.pinned)
		}
	})
	t.Run("a refused query of a pinned resource is not marked", func(t *testing.T) {
		off := qsim(t, bodies, nil, qOff(), controller.WithPins(pins, false))
		if got := off.get(qSys, "$select=IndicatorLED"); got.status/100 == 2 || got.pinned {
			t.Errorf("a refused $select = %d, pinned %t; want refused, unmarked", got.status, got.pinned)
		}
	})
	t.Run("an expand inlines a pinned member under the fresh tag its plain read carries", func(t *testing.T) {
		tagged := strings.TrimSuffix(sysBody, "}") + `,"@odata.etag":` + jsonQuoted(capturedTag) + "}"
		held := capture()
		held[qSys] = tagged
		lit := strings.Replace(tagged, `"IndicatorLED":"Off"`, `"IndicatorLED":"Lit"`, 1)
		tr := qsim(t, held, nil, qServed(3), controller.WithPins(pinSet{qSys: {lit, []string{"/IndicatorLED"}}}, false),
			controller.WithBinding(controller.Binding{ETag: func(string) profile.ETag { return lower24 }}))
		fresh := tr.get(qSys, "").tag()
		if fresh == "" || fresh == capturedTag {
			t.Fatalf("the pinned system is tagged %q, want a fresh tag", fresh)
		}
		for _, q := range []string{"$expand=.", "$expand=*", qLevels1} {
			body := tr.get(qSystems, q).body
			if !strings.Contains(body, `"@odata.etag":`+jsonQuoted(fresh)) || strings.Contains(body, jsonQuoted(capturedTag)) {
				t.Errorf("?%s does not repeat the fresh tag %s alone: %s", q, fresh, body)
			}
		}
	})
}

func TestPinnedConditional(t *testing.T) {
	matching := wire.Header{Name: "If-None-Match", Value: capturedTag}
	root := `{"@odata.id":"/redfish/v1","Id":"Root"}`
	bodies := map[string]string{"/redfish/v1": root}
	plain := qsim(t, bodies, nil, qServed(2))
	if got := plain.get("/redfish/v1", "", matching); got.status != 304 || got.pinned {
		t.Fatalf("an unpinned conditional read = %d, pinned %t; want the captured 304, unmarked", got.status, got.pinned)
	}
	pins := pinSet{"/redfish/v1": {`{"@odata.id":"/redfish/v1","Id":"PinnedRoot"}`, []string{"/Id"}}}
	got := qsim(t, bodies, nil, qServed(2), controller.WithPins(pins, false)).get("/redfish/v1", "", matching)
	if got.status != 200 || !strings.Contains(got.body, `"PinnedRoot"`) || !got.pinned {
		t.Errorf("a conditional read of the pinned root = %d %q, pinned %t; want the pinned body, marked", got.status, got.body,
			got.pinned)
	}
}
