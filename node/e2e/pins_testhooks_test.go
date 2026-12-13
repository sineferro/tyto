// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"strings"
	"testing"
)

func TestPinsAcrossRestart(t *testing.T) {
	t.Run("a restart loses the controllers' state and keeps the operator's pins", func(t *testing.T) {
		n := supervised(t, 3)
		token := loginToken(t, n)
		pin := pinJSON("bmc", systemsAt, "/Members@odata.count", "", "", "5")
		if code := pinAt(t, n, "set", pin); code != 204 {
			t.Fatalf("pin = %d, want 204", code)
		}
		panicsOnce(t, 3, "redfish")
		c, br := sent(t, n.RedfishAddr().String(), systemsAt, token)
		if status, closed := answerOrClose(t, c, br); status != 0 || !closed {
			t.Errorf("the request whose view panicked was answered %d", status)
		}
		restarted(t, n, "redfish", token)
		got := redfishDo(t, n, "GET", systemsAt, "", "Authorization", basicOf(nodeAdmin))
		if got.Status != 200 || !strings.Contains(got.Body, `"Members@odata.count":5`) {
			t.Errorf("GET %s after the restart = %d %q, want the pinned count", systemsAt, got.Status, got.Body)
		}
		if pins := pinsOf(t, statusBlock(t, n)["pins"]); len(pins) != 1 || pins[0].Path != systemsAt {
			t.Errorf("status lists %+v after the restart, want the one pin", pins)
		}
	})
}

func TestPinValueKept(t *testing.T) {
	t.Parallel()
	n := supervised(t, 3)
	for _, c := range []struct{ value, kept string }{{`{ "a" : [ 1 ] }`, `{"a":[1]}`}, {`40.50`, `40.50`}} {
		body := `{"controller":"bmc","path":"` + systemsAt + `","pointer":"/Members@odata.count","value":` + c.value + `}`
		if code := pinAt(t, n, "set", body); code != 204 {
			t.Fatalf("pin of %s = %d, want 204", c.value, code)
		}
		if pins := pinsOf(t, statusBlock(t, n)["pins"]); len(pins) != 1 || string(pins[0].Value) != c.kept {
			t.Errorf("a pin of %s is listed as %+v, want it kept as %s", c.value, pins, c.kept)
		}
	}
}
