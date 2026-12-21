// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// TestConsole drives a host's console by the operator's acts, as a machine's reader and typist at the other end see it.
func TestConsole(t *testing.T) {
	t.Parallel()
	const host, at = `{"computer":"host"}`, "/admin/v1/machine/console"
	output := func(r *replay) string {
		b, _, _ := r.n.Machine().Output("host", 0)
		return string(b)
	}
	typed := func(t *testing.T, r *replay) string {
		t.Helper()
		return strings.TrimSpace(adminWant(t, r.n, 200, "POST", at, host))
	}
	t.Run("the operator writes as the host does, now or by the schedule, and reads once what was typed", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		adminWant(t, r.n, 204, "POST", at+"-write", `{"computer":"host","text":"login: "}`)
		id := scheduled(t, r.n, "1m", "machine-console-write", `{"computer":"host","text":"late"}`)
		if got := output(r); got != "login: " {
			t.Errorf("the host wrote %q before the entry was due", got)
		}
		advancedBy(t, r.n, "1m")
		if e := slotOf(t, r.n, id); e.State != operator.StateFired || e.Status != 204 || output(r) != "login: late" {
			t.Errorf("the entry is %+v and the host wrote %q, want it fired and its text written", e, output(r))
		}
		r.n.Machine().Type("host", []byte("root\r"))
		for _, want := range []string{`{"text":"root\r"}`, `{"text":""}`} {
			if got := typed(t, r); got != want {
				t.Errorf("the act reads %s, want %s", got, want)
			}
		}
		adminWant(t, r.n, 400, "POST", at, `{"computer":"nowhere"}`, "no-computer")
	})
	t.Run("a host that is off writes nothing", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", host)
		advancedBy(t, r.n, "1h")
		adminWant(t, r.n, 409, "POST", at+"-write", `{"computer":"host","text":"x"}`, "not-running")
	})
	t.Run("a move to another level leaves the console as it is", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		adminWant(t, r.n, 204, "POST", at+"-write", `{"computer":"host","text":"before "}`)
		r.n.Machine().Type("host", []byte("typed"))
		was := r.n.Machine()
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if r.n.Machine() == was {
			t.Fatal("the node runs the machine it had before the move")
		}
		adminWant(t, r.n, 204, "POST", at+"-write", `{"computer":"host","text":"after"}`)
		if got := output(r); got != "before after" {
			t.Errorf("after the move the host has written %q", got)
		}
		if got := typed(t, r); got != `{"text":"typed"}` {
			t.Errorf("after the move the act reads %s", got)
		}
	})
}

func TestConsoleDuringMove(t *testing.T) {
	r := modelServed(t, levelsRig(t))
	r.n.Machine().Type("host", []byte("typed"))
	s := stopping(t, "saved")
	moved := levelLater(r.n, "b2")
	nodetest.Within(t, s.at["saved"])
	var got string
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, got, _ = nodetest.AdminSent(r.n, "POST", "/admin/v1/machine/console", `{"computer":"host"}`)
	}()
	if !waiting(t, done, "[sync.Mutex.Lock", "node.(*Node).console") {
		t.Error("the act read the console while the move was taking the machine's state")
	}
	s.letAll()
	nodetest.Within(t, done)
	if code := nodetest.Within(t, moved); code != 204 || strings.TrimSpace(got) != `{"text":"typed"}` {
		t.Errorf("the move = %d and the act reads %s, want 204 and what was typed", code, got)
	}
}
