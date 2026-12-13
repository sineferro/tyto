// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// absolute is target in absolute form naming the run's own authority, its scheme in the case given.
func absolute(r *rig, scheme, target string) string { return scheme + "://" + r.run.Addr() + target }

// decisions are what a line records of the run's judgments of its path, which an absolute-form request naming
// the run gets as its path form does.
type decisions struct {
	path, location string
	taskOf         bool
	reason         string
}

// withTwins is rules, each followed by its twin answering the same path in absolute form, which the stub
// otherwise does not take as the path.
func withTwins(rules ...stubbmc.Rule) []stubbmc.Rule {
	var out []stubbmc.Rule
	for _, r := range rules {
		twin := r
		twin.Match.Path = "*://*" + r.Match.Path
		out = append(out, r, twin)
	}
	return out
}

func decided(l trace.Line) decisions {
	d := decisions{path: string(l.Path), location: string(l.RespHeaders.Location), taskOf: l.TaskOf != 0}
	if l.ReqBody != nil {
		d.reason = l.ReqBody.Reason
	}
	return d
}

func TestAbsoluteForm(t *testing.T) {
	const (
		uuid    = "/redfish/v1/Systems/3f2504e0-4f89-11d3-9a0c-0305e82c3301"
		push    = "/redfish/v1/UpdateService/push"
		action  = system + "/Actions/ComputerSystem.Reset"
		monitor = "/redfish/v1/TaskService/TaskMonitors/77"
	)
	rules := func() []stubbmc.Rule {
		return []stubbmc.Rule{
			answer("GET", "/redfish/v1/UpdateService", 200, `{"HttpPushUri":"`+push+`"}`, jsonType),
			answer("POST", push, 202, ""),
			answer("POST", action, 202, "", wire.Header{Name: "Location", Value: monitor}),
			answer("GET", monitor, 200, `{}`),
			answer("GET", uuid, 200, `{}`),
		}
	}
	// walk sends the same requests in the form form gives them, and returns each line's decisions in order.
	walk := func(t *testing.T, form func(r *rig, target string) string) []decisions {
		t.Helper()
		r := newRig(t, script(withTwins(rules()...)...), nil)
		for _, raw := range []string{
			get(form(r, "/redfish/v1/UpdateService"), r.run.Addr()),
			request("POST", form(r, push), r.run.Addr(), "firmware"),
			request("POST", form(r, action), r.run.Addr(), `{"ResetType":"On"}`),
			get(form(r, monitor), r.run.Addr()),
			get(form(r, uuid+"?$select=Id"), r.run.Addr()),
		} {
			if got := okExchange(t, r, raw); statusOf(t, got) >= 400 {
				t.Fatalf("%q answered %q", firstLine(raw), firstLine(string(got)))
			}
		}
		tr := r.finish()
		var out []decisions
		for _, l := range tr.Lines {
			out = append(out, decided(l))
		}
		return out
	}
	t.Run("an absolute-form request naming the run is templated, linked and stored as its path form is", func(t *testing.T) {
		pathForm := walk(t, func(_ *rig, target string) string { return target })
		if len(pathForm) != 5 || pathForm[1].reason != trace.ReasonUpload || !pathForm[3].taskOf ||
			strings.Contains(pathForm[4].path, "3f2504e0") {
			t.Fatalf("the path form's decisions %+v: an upload, a task linked and an identifier templated", pathForm)
		}
		for _, scheme := range []string{"https", "HTTPS"} {
			got := walk(t, func(r *rig, target string) string { return absolute(r, scheme, target) })
			for i := range pathForm {
				if i >= len(got) || got[i] != pathForm[i] {
					t.Errorf("%s: request %d decided %+v, the path form %+v", scheme, i+1, got, pathForm)
					break
				}
			}
		}
	})
	t.Run("the target is relayed and recorded as sent", func(t *testing.T) {
		r := newRig(t, script(withTwins(rules()...)...), nil)
		target := absolute(r, "https", uuid)
		okExchange(t, r, get(target, r.run.Addr()))
		tr := r.finish()
		if log := r.bmc.Log(); len(log) != 1 || log[0].Target != target {
			t.Errorf("the stub got %+v, want the target as sent", log)
		}
		if l := lineFor(t, tr, "GET", target); string(l.RawPath) != target {
			t.Errorf("rawPath %q, want the target as sent", l.RawPath)
		}
	})
	t.Run("an absolute-form Basic request to an open path starts no role read; to any other path it does",
		func(t *testing.T) {
			root := answer("GET", "/redfish/v1/", 200, `{}`)
			root.NoAuth = true
			r := newRig(t, authScript(append(withTwins(root, answer("GET", "/redfish/v1/Systems", 200, `{}`)),
				account(accountsPath+"/1", acctUser, acctRole))...), nil)
			// The service root takes any credentials: a read started from it would carry these.
			answered(t, r, get(absolute(r, "https", "/redfish/v1/"), r.run.Addr(), basic("other", "pw")), 200)
			creds := basic(acctUser, acctPassword)
			answered(t, r, get(absolute(r, "https", "/redfish/v1/Systems"), r.run.Addr(), creds), 200)
			r.bmc.roleDone(t)
			tr := r.finish()
			_, want, _ := strings.Cut(creds, ": ")
			for _, e := range r.bmc.Log() {
				if v, _ := valueOf(e.Headers, "Authorization"); strings.HasPrefix(e.Target, accountsPath) && v != want {
					t.Errorf("the read of %s carried Authorization %q, want the protected path's", e.Target, v)
				}
			}
			wantRole(t, tr, acctRole)
		})
}
