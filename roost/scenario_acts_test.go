// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
)

// eachAct is every operator step the check of the roost at dir yields, one to a line.
func eachAct(t *testing.T, dir string) []string {
	t.Helper()
	ch, err := checked(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	err = ch.EachAct(func(a roost.StepAct) error {
		out = append(out, fmt.Sprintf("%s %q step %d %s settled=%v body=%s names=%v status=%d", a.File, a.Machine, a.Step,
			a.Act, a.Settled, a.Body, a.Names, a.Status))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEachAct(t *testing.T) {
	const saves = "  - session: {login: admin, requests: [{method: GET, path: /redfish/v1, save: [{name: s, answer: true}]}]}\n"
	files := map[string]string{
		// m1 holds the role and the override; m2 holds neither, so the scenario is not run on it.
		"a.yaml": scHead + "roles: [manager]\nwith: {v: x, n: 5}\nmachines: {m1: {with: {v: y}}}\nsteps:\n" + saves +
			"  - operator: {act: machine-button, body: {computer: \"{manager}\", n: \"{n}\"}}\n" +
			"  - operator: {act: clock-advance, body: {by: \"{v}\"}, expect: {status: 409}}\n" +
			"  - operator: {act: machine-reseat, body: {component: \"{$s}\", other: 1}}\n",
		// No machine has the need: it is checked once, on its own parameters and with no role.
		"b.yaml": scHead + "needs: [post-code]\nroles: [manager]\nwith: {v: 1}\nsteps:\n" +
			"  - operator: {act: no-such-act, body: {a: \"{v}\"}}\n" +
			"  - operator: {act: machine-button, body: {computer: \"{manager}\"}}\n",
		"c.yaml": scHead + "steps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n",
	}
	got := eachAct(t, scRoost(t, files))
	want := []string{
		`scenarios/a.yaml "m1" step 1 machine-button settled=true ` +
			`body={"computer":"/redfish/v1/Managers/1","n":5} names=[] status=0`,
		`scenarios/a.yaml "m1" step 2 clock-advance settled=true body={"by":"y"} names=[] status=409`,
		`scenarios/a.yaml "m1" step 3 machine-reseat settled=false body= names=[component other] status=0`,
		`scenarios/b.yaml "" step 0 no-such-act settled=true body={"a":1} names=[] status=0`,
		`scenarios/b.yaml "" step 1 machine-button settled=false body= names=[computer] status=0`,
	}
	if len(got) != len(want) {
		t.Fatalf("EachAct gave\n%q\nwant\n%q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("EachAct row %d\n%s\nwant\n%s", i, got[i], want[i])
		}
	}
	t.Run("the first error of f ends it, and is returned", func(t *testing.T) {
		ch, err := checked(t, scRoost(t, files))
		if err != nil {
			t.Fatal(err)
		}
		stop, n := errors.New("stop"), 0
		if err := ch.EachAct(func(roost.StepAct) error { n++; return stop }); !errors.Is(err, stop) || n != 1 {
			t.Errorf("EachAct = %v after %d steps, want stop after 1", err, n)
		}
	})
	t.Run("a body the values alone take past its bound is past it, and one under it is settled", func(t *testing.T) {
		list := func(n int) string { return "{l: [" + strings.Repeat("\"{a}\", ", n) + "]}" }
		dir := scRoost(t, map[string]string{"d.yaml": scHead + "needs: [post-code]\nwith: {a: " + strings.Repeat("a", 1<<10) +
			"}\nsteps:\n  - operator: {act: machine-button, body: " + list(60) + "}\n" +
			"  - operator: {act: machine-button, body: " + list(70) + "}\n"})
		ch, err := checked(t, dir)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		err = ch.EachAct(func(a roost.StepAct) error {
			got = append(got, fmt.Sprintf("step %d settled=%v past=%v body=%d names=%v", a.Step, a.Settled, a.Past, len(a.Body),
				a.Names))
			return nil
		})
		want := []string{fmt.Sprintf("step 0 settled=true past=false body=%d names=[]", len(`{"l":[]}`)+60*(1<<10+2)+59),
			"step 1 settled=false past=true body=0 names=[l]"}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("EachAct gave %q, %v; want %q", got, err, want)
		}
	})
	t.Run("a roost with no operator step yields none", func(t *testing.T) {
		if got := eachAct(t, scRoost(t, map[string]string{"c.yaml": files["c.yaml"]})); len(got) != 0 {
			t.Errorf("EachAct gave %q, want none", got)
		}
	})
}

func TestEachActSchedule(t *testing.T) {
	t.Run("T-MODEL-439", func(t *testing.T) {
		files := map[string]string{
			// m1 has the role and its own parameter; m2 has neither, so the scenario does not run on it.
			"a.yaml": scHead + "roles: [manager]\nwith: {f: x}\nmachines: {m1: {with: {f: y}}}\nschedule:\n" +
				"  - {after: 90s, act: machine-button, body: {computer: \"{manager}\", f: \"{f}\"}}\n" +
				"  - {after: 0s, act: machine-ac-loss, body: {feed: a}}\n" +
				"steps:\n  - operator: {act: clock-advance, body: {by: 1s}}\n",
			// Entries alone, and no machine runs it: checked once, with no role.
			"b.yaml": scHead + "needs: [post-code]\nroles: [manager]\nschedule:\n" +
				"  - {after: 1m, act: machine-button, body: {computer: \"{manager}\"}}\n",
		}
		got := eachAct(t, scRoost(t, files))
		want := []string{
			`scenarios/a.yaml "m1" step 0 schedule-add settled=true ` +
				`body={"after":"1m30s","act":"machine-button","body":{"computer":"/redfish/v1/Managers/1","f":"y"}} ` +
				`names=[] status=0`,
			`scenarios/a.yaml "m1" step 1 schedule-add settled=true ` +
				`body={"after":"0s","act":"machine-ac-loss","body":{"feed":"a"}} names=[] status=0`,
			`scenarios/a.yaml "m1" step 0 clock-advance settled=true body={"by":"1s"} names=[] status=0`,
			`scenarios/b.yaml "" step 0 schedule-add settled=true ` +
				`body={"after":"1m0s","act":"machine-button","body":{"computer":"/redfish/v1"}} names=[] status=0`,
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("EachAct gave\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		var scheduled []bool
		ch, err := checked(t, scRoost(t, files))
		if err != nil {
			t.Fatal(err)
		}
		_ = ch.EachAct(func(a roost.StepAct) error { scheduled = append(scheduled, a.Scheduled); return nil })
		if fmt.Sprint(scheduled) != "[true true false true]" {
			t.Errorf("Scheduled of the acts = %v, want the entries only", scheduled)
		}
	})
}
