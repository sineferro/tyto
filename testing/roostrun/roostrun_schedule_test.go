// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scheduleHead is the start of a scenario the levels machine runs, the schedule and the steps of it after.
const scheduleHead = "apiVersion: roost/v1\nkind: Scenario\nneeds: [reset]\nmachines: {levels: {start: {bundle: b1}}}\n"

// failing is an entry the node takes and cannot carry out when it falls due: the feed is none of the machine's.
const failing = "{after: %s, act: machine-ac-loss, body: {feed: no-such-feed}}"

// status is a wait on the operator's status that holds when its count of failed scheduled acts is want.
func failedCount(want string) string {
	return "  - wait: {operatorStatus: true, polls: 1, expect: {at: {/runValidity/scheduleFailed: " + want + "}}}\n"
}

// scenarioRun runs the scenario with this body on a copy of the roost and gives its result on the levels machine.
func scenarioRun(t *testing.T, body string) Result {
	t.Helper()
	dir := copied(t)
	if err := os.WriteFile(filepath.Join(dir, "scenarios", "sched.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"sched"}})
	if err != nil {
		t.Fatal(err)
	}
	return one(t, rs, "sched", "levels")
}

func TestSchedule(t *testing.T) {
	t.Run("T-MODEL-447", func(t *testing.T) {
		t.Run("a step's add of an entry due at once has made it before the next step", func(t *testing.T) {
			want(t, scenarioRun(t, scheduleHead+"steps:\n  - operator: {act: schedule-add, body: "+
				"{after: 0s, act: machine-ac-loss, body: {feed: no-such-feed}}}\n"+failedCount("1")), Pass, "")
		})
	})
	t.Run("T-MODEL-441", func(t *testing.T) {
		t.Run("an entry due at once has been made before the first step", func(t *testing.T) {
			body := scheduleHead + "schedule:\n  - " + fmt.Sprintf(failing, "0s") + "\nsteps:\n" + failedCount("1")
			want(t, scenarioRun(t, body), Pass, "")
		})
		t.Run("an entry with a wait is not made until the clock has run it", func(t *testing.T) {
			want(t, scenarioRun(t, scheduleHead+"schedule:\n  - "+fmt.Sprintf(failing, "5m")+"\nsteps:\n"+
				"  - wait: {operatorStatus: true, polls: 1, expect: {excludes: [scheduleFailed]}}\n"+
				"  - operator: {act: clock-advance, body: {by: 4m}}\n"+
				"  - wait: {operatorStatus: true, polls: 1, expect: {excludes: [scheduleFailed]}}\n"+
				"  - operator: {act: clock-advance, body: {by: 1m}}\n"+failedCount("1")), Pass, "")
		})
		t.Run("a count of failed entries that is not the schedule's fails", func(t *testing.T) {
			want(t, scenarioRun(t, scheduleHead+"schedule:\n  - "+fmt.Sprintf(failing, "0s")+"\nsteps:\n"+failedCount("2")), Fail,
				"step 0 check 0: wait bound")
		})
		t.Run("a scenario of a schedule and no steps is not applicable, its node never served", func(t *testing.T) {
			want(t, scenarioRun(t, scheduleHead+"schedule:\n  - "+fmt.Sprintf(failing, "0s")+"\n"), NotApplicable, "no steps")
		})
		t.Run("the machine's own parameters fill the bodies, over the scenario's", func(t *testing.T) {
			body := "apiVersion: roost/v1\nkind: Scenario\nneeds: [reset]\nwith: {feed: no-such-feed}\n" +
				"machines: {levels: {start: {bundle: b1}, with: {feed: feed-a}}}\nschedule:\n" +
				"  - {after: 0s, act: machine-ac-loss, body: {feed: \"{feed}\"}}\nsteps:\n" +
				"  - wait: {operatorStatus: true, polls: 1, expect: {excludes: [scheduleFailed]}}\n"
			want(t, scenarioRun(t, body), Pass, "")
		})
		t.Run("a role the machine's family gives fills a body", func(t *testing.T) {
			body := scheduleHead + "roles: [system]\nschedule:\n" +
				"  - {after: 0s, act: pins-set, body: {controller: bmc, path: \"{system}\", pointer: /Name, value: Pinned}}\n" +
				"steps:\n  - session: {login: admin, requests: [{method: GET, path: \"{system}\",\n" +
				"      expect: {at: {/Name: Pinned}}}]}\n"
			want(t, scenarioRun(t, body), Pass, "")
		})
		t.Run("an entry the machine's values take past the bound of a body fails the run", func(t *testing.T) {
			l := strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 1<<10)+", ", 64), ", ")
			want(t, scenarioRun(t, scheduleHead+"with: {l: ["+l+"]}\nschedule:\n"+
				"  - {after: 1h, act: machine-button, body: {computer: \"{l}\", other: \"{l}\"}}\nsteps:\n"+failedCount("0")),
				Fail, "schedule refused")
		})
		t.Run("an entry the node refuses to load fails the run, saying so", func(t *testing.T) {
			want(t, scenarioRun(t, scheduleHead+"schedule:\n  - {after: 721h, act: clock-scale, body: {scale: 2}}\nsteps:\n"+
				failedCount("1")), Fail, "schedule refused")
		})
	})
}
