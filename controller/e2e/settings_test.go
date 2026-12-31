// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/machinetest"
)

const sessionService = "/redfish/v1/SessionService"

// capturedTimeout is what the settings tree's session service captures, apart from either family's own timeout.
const capturedTimeout = 420

// writtenPolicy is a policy a write sets, each value apart from both captured policies on the side its bound is
// tested from, so that neither captured value passes for it.
var writtenPolicy = policy{"MinPasswordLength": 10, "MaxPasswordLength": 16, "AccountLockoutThreshold": 4,
	"AccountLockoutDuration": 60, "AccountLockoutCounterResetAfter": 50}

var policyNames = []string{"MinPasswordLength", "MaxPasswordLength", "AccountLockoutThreshold", "AccountLockoutDuration",
	"AccountLockoutCounterResetAfter"}

// body is p as a write's body, in policyNames' order.
func (p policy) body() string {
	var parts []string
	for _, k := range policyNames {
		if v, ok := p[k]; ok {
			parts = append(parts, fmt.Sprintf("%q:%v", k, v))
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// settingsMap is the account map with the session service's PATCH needing ConfigureManager, which UserAdmin lacks.
var settingsMap = append(acctMap[:len(acctMap):len(acctMap)], mapping{Entity: "SessionService",
	OperationMap: map[string][]privSet{"GET": needs("Login"), "PATCH": needs("ConfigureManager")}})

// settingsTree is the account tree over p with a session service a PATCH may write, capturing timeout seconds.
func settingsTree(maps []mapping, p policy, timeout int) captured {
	tree := acctTree(maps, acctRoles, p)
	tree[sessionService] = allowing("GET, PATCH", `{"@odata.type":"#SessionService.v1_1_9.SessionService",`+
		`"@odata.id":"`+sessionService+`","Id":"SessionService","ServiceEnabled":true,"SessionTimeout":`+
		strconv.Itoa(timeout)+`,"Sessions":{"@odata.id":"`+sessionsPath+`"}}`)
	return tree
}

// settingsRig is an account rig over tree whose session timeout is the one tree captures.
func settingsRig(t *testing.T, f family, tree captured, opts ...controller.Option) *wrig {
	t.Helper()
	return writeRigOn(t, f, tree, append([]controller.Option{controller.WithSessions(
		sessionsFrom([]byte("seed-settings-"+f.name), configured, f.rules, tree))}, opts...)...)
}

// wantPolicy fails unless p governs creates and logins, every bound tested from both sides. Each account it makes
// is named apart by tag.
func (w *wrig) wantPolicy(what, tag string, p policy) {
	w.t.Helper()
	lo, hi := p["MinPasswordLength"].(int), p["MaxPasswordLength"].(int)
	for n, c := range []struct {
		length int
		ok     bool
	}{{lo - 1, false}, {lo, true}, {hi, true}, {hi + 1, false}} {
		name, pw := fmt.Sprintf("%s-len-%d", tag, n), strings.Repeat("k", c.length)
		got := w.enrol(admin, name, pw, "ReadOnly")
		if !c.ok {
			w.wantPropRefusal(fmt.Sprintf("%s: a password of %d", what, c.length), got, w.f.forms.Format, "Password")
			continue
		}
		if got.Status != http.StatusCreated {
			w.t.Errorf("%s: %s: a password of %d = %d %q, want 201", w.f.name, what, c.length, got.Status, got.Body)
		}
	}
	pw := strings.Repeat("m", lo)
	n, hold, reset := p["AccountLockoutThreshold"].(int), p.seconds("AccountLockoutDuration"),
		p.seconds("AccountLockoutCounterResetAfter")
	who := tag + "-lock"
	w.enrolled(who, pw, "Operator")
	w.failTimes(who, n-1)
	w.wantLogsIn(what+": one short of the threshold", who, pw)
	w.failTimes(who, n)
	w.wantShutOut(what+": at the threshold", who, pw)
	w.after(hold - time.Nanosecond)
	w.wantShutOut(what+": a moment before the lock ends", who, pw)
	w.after(time.Nanosecond)
	w.wantLogsIn(what+": once the lock ends", who, pw)
	w.failTimes(who, n-1)
	w.after(reset - time.Nanosecond)
	w.failAs(who, false)
	w.wantShutOut(what+": a failure a moment inside reset-after", who, pw)
	w.after(hold)
	w.failTimes(who, n-1)
	w.after(reset)
	w.failAs(who, true)
	w.wantLogsIn(what+": a failure reset-after past the last", who, pw)
}

// wantPolicyReads fails unless the account service reads p.
func (w *wrig) wantPolicyReads(what string, p policy) {
	w.t.Helper()
	var pairs []string
	for _, k := range policyNames {
		pairs = append(pairs, "/"+k, strconv.Itoa(p[k].(int)))
	}
	w.wantAt(w.f.name+": "+what, accountService, pairs...)
}

// alive says whether the session at loc is live, read by Basic, which does not use it.
func (w *wrig) alive(loc string) bool {
	w.t.Helper()
	got := w.do("GET", loc, "", basicFor(admin2))
	switch {
	case got.Status == http.StatusOK:
		return true
	case isForm(got, w.f.rules.NotFound):
		return false
	}
	w.t.Fatalf("%s: GET %s = %d %q, want 200 or the session not-found form", w.f.name, loc, got.Status, got.Body)
	return false
}

// wantTimeout fails unless a session made now and left idle lives d, and not a moment longer.
func (w *wrig) wantTimeout(what string, d time.Duration) {
	w.t.Helper()
	_, loc := w.login(viewer)
	w.after(d - time.Nanosecond)
	if !w.alive(loc) {
		w.t.Errorf("%s: %s: a session idle a moment short of %v has expired", w.f.name, what, d)
	}
	w.after(time.Nanosecond)
	if w.alive(loc) {
		w.t.Errorf("%s: %s: a session idle %v is still live", w.f.name, what, d)
	}
}

func setTimeout(d int) string { return `{"SessionTimeout":` + strconv.Itoa(d) + `}` }

func TestSettings(t *testing.T) {
	t.Run("T-ACCT-001", func(t *testing.T) {
		for i, f := range families {
			p := policies[i]
			t.Run(f.name+": a written policy reads back and governs creates and lockout from the write on", func(t *testing.T) {
				w := settingsRig(t, f, settingsTree(acctMap, p, capturedTimeout))
				w.wantPolicy("the captured policy", "cap", p)
				who := "before-w"
				w.enrolled(who, "pw-lock-0123", "Operator")
				w.failTimes(who, 1)
				w.wantDone("the write", w.write("PATCH", accountService, writtenPolicy.body(), basicFor(keeper)))
				w.failTimes(who, writtenPolicy["AccountLockoutThreshold"].(int)-1)
				w.wantShutOut("an account made before the write, a failure before it counted", who, "pw-lock-0123")
				w.wantPolicyReads("after the write", writtenPolicy)
				w.wantPolicy("the written policy", "wr", writtenPolicy)
				w.wantUnmodelled("policy writes")
			})
			t.Run(f.name+": a written policy survives a reset and a restore; a factory default restores the captured",
				func(t *testing.T) {
					tree := settingsTree(acctMap, p, capturedTimeout)
					w := settingsRig(t, f, tree)
					w.wantDone("the write", w.write("PATCH", accountService, writtenPolicy.body()))
					w.sim.Reset()
					w.after(bootPause)
					w.wantPolicyReads("after a reset", writtenPolicy)
					w.wantPolicy("after a reset", "rs", writtenPolicy)
					other := settingsRig(t, f, tree)
					testkit.Must(t, other.sim.Restore(w.sim.Save()))
					other.wantPolicyReads("after a restore", writtenPolicy)
					other.wantPolicy("after a restore", "rt", writtenPolicy)
					w.sim.FactoryDefault()
					w.after(bootPause)
					w.wantPolicyReads("after a factory default", p)
					w.wantPolicy("after a factory default", "fd", p)
				})
			t.Run(f.name+": a lock under way keeps its end under a weaker policy", func(t *testing.T) {
				w := settingsRig(t, f, settingsTree(acctMap, p, capturedTimeout))
				const who, pw = "held-a", "pw-lock-0123"
				w.enrolled(who, pw, "Operator")
				w.failTimes(who, p["AccountLockoutThreshold"].(int))
				w.wantDone("a threshold of 0", w.write("PATCH", accountService, `{"AccountLockoutThreshold":0}`))
				w.wantShutOut("the lock under a threshold of 0", who, pw)
				w.wantDone("a duration of 1", w.write("PATCH", accountService, `{"AccountLockoutDuration":1}`))
				w.after(p.seconds("AccountLockoutDuration") - time.Nanosecond)
				w.wantShutOut("a moment before the lock's own end", who, pw)
				w.after(time.Nanosecond)
				w.wantLogsIn("at the lock's own end", who, pw)
			})
			t.Run(f.name+": one value written alone leaves the others as they stand", func(t *testing.T) {
				w := settingsRig(t, f, settingsTree(acctMap, p, capturedTimeout))
				w.wantDone("the threshold", w.write("PATCH", accountService, `{"AccountLockoutThreshold":4}`))
				w.wantDone("the minimum", w.write("PATCH", accountService, `{"MinPasswordLength":10}`))
				want := p.with("AccountLockoutThreshold", 4, "MinPasswordLength", 10)
				w.wantPolicyReads("after two writes", want)
				w.wantPolicy("after two writes", "one", want)
			})
			t.Run(f.name+": an account not allowed to write the policy is refused and changes nothing", func(t *testing.T) {
				for _, maps := range [][]mapping{acctMap, nil} {
					w := settingsRig(t, f, settingsTree(maps, p, capturedTimeout))
					what := fmt.Sprintf("map %v", maps != nil)
					for _, who := range []controller.Account{operator, viewer} {
						w.wantForbidden(what+": "+who.UserName, w.write("PATCH", accountService, writtenPolicy.body(),
							basicFor(who)))
					}
					w.wantPolicyReads(what+": after the refusals", p)
					w.wantStore(what + ": after the refusals")
					w.wantPolicy(what+": after the refusals", "no", p)
					w.wantDone(what+": the account manager", w.write("PATCH", accountService,
						`{"MinPasswordLength":10}`, basicFor(keeper)))
					w.wantPolicyReads(what+": after the account manager's write", p.with("MinPasswordLength", 10))
				}
			})
		}
		t.Run("a map silent on the services, or saying NoAuth, leaves their writes to the privilege each needs",
			func(t *testing.T) {
				silent := slices.DeleteFunc(slices.Clone(acctMap), func(m mapping) bool { return m.Entity == "AccountService" })
				noAuth := append(slices.Clone(silent),
					mapping{Entity: "AccountService", OperationMap: map[string][]privSet{"PATCH": needs("NoAuth")}},
					mapping{Entity: "SessionService", OperationMap: map[string][]privSet{"PATCH": needs("NoAuth")}})
				for what, maps := range map[string][]mapping{"a silent map": silent, "a NoAuth map": noAuth} {
					w := settingsRig(t, families[0], settingsTree(maps, policyA, capturedTimeout))
					w.wantForbidden(what+": an Operator's policy", w.write("PATCH", accountService,
						`{"MinPasswordLength":10}`, basicFor(operator)))
					w.wantForbidden(what+": an Operator's timeout", w.write("PATCH", sessionService, setTimeout(45),
						basicFor(operator)))
					w.wantForbidden(what+": the account manager's timeout", w.write("PATCH", sessionService, setTimeout(45),
						basicFor(keeper)))
					w.wantStore(what + ": after the refusals")
					w.wantDone(what+": the account manager's policy", w.write("PATCH", accountService,
						`{"MinPasswordLength":10}`, basicFor(keeper)))
					w.wantDone(what+": an administrator's timeout", w.write("PATCH", sessionService, setTimeout(45)))
				}
			})
		t.Run("a value that is not a whole number in range is refused in the family's form and changes nothing",
			func(t *testing.T) {
				bad := map[string][]string{"TypeError": {`"10"`, `10.0`, `1e1`, `null`, `true`, `{}`, `[10]`},
					"NotInList": {`-1`, `1048577`, `99999999999999999999`}}
				for i, f := range families {
					p := policies[i]
					w := settingsRig(t, f, settingsTree(acctMap, p, capturedTimeout))
					for _, k := range policyNames {
						for form, vs := range bad {
							want := f.forms.TypeError
							if form == "NotInList" {
								want = f.forms.NotInList
							}
							for _, v := range vs {
								w.wantPropRefusal(k+" = "+v, w.write("PATCH", accountService, `{"`+k+`":`+v+`}`), want, k)
							}
						}
						other := "AccountLockoutThreshold"
						if k == other {
							other = "MinPasswordLength"
						}
						mixed := `{"` + other + `":10,"` + k + `":"x"}`
						w.wantPropRefusal(mixed, w.write("PATCH", accountService, mixed), f.forms.TypeError, k)
					}
					w.wantPolicyReads("after the refusals", p)
					w.wantStore("after the refusals")
					w.wantUnmodelled("refused policy writes")
					w.wantPolicy("after the refusals", "bad", p)
				}
			})
		t.Run("a minimum above a held maximum is refused, naming the bound written", func(t *testing.T) {
			for i, f := range families {
				p := policies[i]
				w := settingsRig(t, f, settingsTree(acctMap, p, capturedTimeout))
				hi := p["MaxPasswordLength"].(int)
				w.wantPropRefusal("a minimum above the captured maximum", w.write("PATCH", accountService,
					fmt.Sprintf(`{"MinPasswordLength":%d}`, hi+1)), f.forms.NotInList, "MinPasswordLength")
				w.wantPropRefusal("a maximum below the captured minimum", w.write("PATCH", accountService,
					fmt.Sprintf(`{"MaxPasswordLength":%d}`, p["MinPasswordLength"].(int)-1)), f.forms.NotInList,
					"MaxPasswordLength")
				w.wantPolicyReads("after the refusals", p)
				w.wantStore("after the refusals")
				w.wantDone("a minimum equal to the captured maximum", w.write("PATCH", accountService,
					fmt.Sprintf(`{"MinPasswordLength":%d}`, hi)))
				w.wantDone("both raised together", w.write("PATCH", accountService,
					fmt.Sprintf(`{"MinPasswordLength":%d,"MaxPasswordLength":%d}`, hi+1, hi+2)))
				w.wantPolicy("both raised together", "both", p.with("MinPasswordLength", hi+1, "MaxPasswordLength", hi+2))
				w.wantDone("a minimum equal to the maximum written before", w.write("PATCH", accountService,
					fmt.Sprintf(`{"MinPasswordLength":%d}`, hi+2)))
			}
		})
		t.Run("a maximum of zero holds no maximum", func(t *testing.T) {
			w := settingsRig(t, families[0], settingsTree(acctMap, policyA, capturedTimeout))
			w.wantDone("the write", w.write("PATCH", accountService, `{"MaxPasswordLength":0}`))
			long := strings.Repeat("z", 200)
			wantStatus(t, w.enrol(admin, "long-a", long, "ReadOnly"), http.StatusCreated, "a password of 200")
			w.wantLogsIn("a password of 200", "long-a", long)
		})
		t.Run("a value the service does not show, or the family marks read-only, is not written", func(t *testing.T) {
			ws := writesWith(formsA, &recBinder{})
			ws.Properties = map[controller.Place]controller.WriteRule{
				{Path: accountService, Pointer: "/MaxPasswordLength"}: {ReadOnly: true}}
			w := settingsRig(t, families[0], settingsTree(acctMap, policyA.with("AccountLockoutCounterResetAfter", nil),
				capturedTimeout), controller.WithWrites(withReset(ws)))
			w.wantRefusal("a read-only maximum", w.write("PATCH", accountService, `{"MaxPasswordLength":16}`),
				formsA.NotWritable, "MaxPasswordLength")
			w.wantRefusal("a reset-after not shown", w.write("PATCH", accountService,
				`{"AccountLockoutCounterResetAfter":50}`), formsA.NotWritable, "AccountLockoutCounterResetAfter")
			w.wantUnmodelled("a value not shown", controller.UnmodelledWrite{Method: "PATCH", Path: accountService,
				Property: "AccountLockoutCounterResetAfter", Count: 1})
			w.wantStore("after the refusals")
			w.wantDone("a minimum the family leaves writable", w.write("PATCH", accountService, `{"MinPasswordLength":10}`))
			w.wantStore("after the minimum", kept(accountService, "/MinPasswordLength", "10"))
		})
		t.Run("a controller that keeps no sessions holds no settings: their writes are its family's to judge",
			func(t *testing.T) {
				clk := clock.NewDriven(epoch)
				sim, err := controller.New(settingsTree(acctMap, policyA, capturedTimeout), direct, machinetest.New(clk, nil),
					clk, controller.WithWrites(withReset(writesWith(formsA, nil))), controller.WithBootTime("bmc", bootPause))
				testkit.Must(t, err)
				for _, c := range []struct{ path, body, prop string }{{accountService, `{"MinPasswordLength":10}`,
					"MinPasswordLength"}, {sessionService, setTimeout(45), "SessionTimeout"}} {
					got := sim.Do(context.Background(), &controller.Request{Method: "PATCH", Path: c.path,
						Body: []byte(c.body), Write: handed(t, c.body)})
					if got.Status != formsA.NotWritable.V.Status {
						t.Errorf("a PATCH of %s = %d %q, want the not-writable refusal", c.prop, got.Status, got.Body)
					}
				}
				want := []controller.UnmodelledWrite{{Method: "PATCH", Path: accountService, Property: "MinPasswordLength",
					Count: 1},
					{Method: "PATCH", Path: sessionService, Property: "SessionTimeout", Count: 1}}
				if got := sim.Unmodelled(); !slices.Equal(got, want) {
					t.Errorf("unmodelled writes %+v, want %+v", got, want)
				}
				if n := len(sim.Save().Store); n != 0 {
					t.Errorf("the store holds %d values, want none", n)
				}
			})
		t.Run("on a service that takes no PATCH, a restore stores no value, and one an action keeps governs only in range",
			func(t *testing.T) {
				tree := settingsTree(acctMap, policyA, capturedTimeout)
				svc := tree[accountService]
				svc.Header = []wire.Header{{Name: "Allow", Value: "GET"}}
				tree[accountService] = svc
				threshold := controller.Place{Path: accountService, Pointer: "/AccountLockoutThreshold"}
				rig := func(class controller.WriteClass) *wrig {
					ws := writesWith(formsA, nil)
					ws.Properties = map[controller.Place]controller.WriteRule{threshold: {Class: class}}
					return settingsRig(t, families[0], tree, controller.WithWrites(withReset(ws)))
				}
				for _, v := range []string{`3`, `-1`, `99999999`} {
					wantDurable(t, rig(controller.WriteStored).sim.Restore(controller.Durable{Store: []controller.StoredValue{
						kept(accountService, "/AccountLockoutThreshold", v)}}), "a stored threshold of %s", v)
				}
				for _, v := range []string{`-1`, `4.5`, `99999999`} {
					w := rig(controller.WriteActed)
					testkit.Must(t, w.sim.Restore(controller.Durable{Store: []controller.StoredValue{
						kept(accountService, "/AccountLockoutThreshold", v)}}))
					w.enrolled("acted-a", "pw-lock-0123", "Operator")
					w.failTimes("acted-a", 3)
					w.wantShutOut("the captured threshold under a kept "+v, "acted-a", "pw-lock-0123")
				}
			})
		t.Run("a restore takes only a policy a write could have set", func(t *testing.T) {
			tree := settingsTree(acctMap, policyA, capturedTimeout)
			ws := writesWith(formsA, nil)
			ws.Properties = nil
			w := settingsRig(t, families[0], tree, controller.WithWrites(withReset(ws)))
			w.wantDone("the policy", w.write("PATCH", accountService, writtenPolicy.body()))
			w.wantDone("the timeout", w.write("PATCH", sessionService, setTimeout(45)))
			enc, err := w.sim.Save().Encode()
			testkit.Must(t, err)
			if _, err := controller.ReadDurable(jsonwalk.New(enc), w.sim.Storable(), 0, 0); err != nil {
				t.Errorf("the saved settings do not read back within the controller's store bound: %v", err)
			}
			for what, k := range map[string]controller.StoredValue{
				"a string":                          kept(accountService, "/MinPasswordLength", `"10"`),
				"a fraction":                        kept(accountService, "/AccountLockoutThreshold", `4.5`),
				"a negative":                        kept(accountService, "/AccountLockoutDuration", `-1`),
				"past the bound":                    kept(accountService, "/AccountLockoutCounterResetAfter", `1048577`),
				"a minimum above the maximum":       kept(accountService, "/MinPasswordLength", `21`),
				"a value the service does not show": kept(accountService, "/PasswordExpirationDays", `10`),
			} {
				other := settingsRig(t, families[0], tree)
				wantDurable(t, other.sim.Restore(controller.Durable{Store: []controller.StoredValue{k}}), "%s", what)
				other.wantPolicy(what+": after the refused restore", "dr", policyA)
			}
			other := settingsRig(t, families[0], tree)
			testkit.Must(t, other.sim.Restore(controller.Durable{Store: []controller.StoredValue{
				kept(accountService, "/MinPasswordLength", `21`), kept(accountService, "/MaxPasswordLength", `30`)}}))
			other.wantPolicy("a restored pair", "pr", policyA.with("MinPasswordLength", 21, "MaxPasswordLength", 30))
		})
	})
	t.Run("T-ACCT-002", func(t *testing.T) {
		for _, f := range families {
			t.Run(f.name+": a timeout written within bounds reads back and governs idle expiry from the write on",
				func(t *testing.T) {
					w := settingsRig(t, f, settingsTree(settingsMap, policyA, capturedTimeout))
					w.wantTimeout("the captured timeout", capturedTimeout*time.Second)
					_, before := w.login(viewer)
					w.after(10 * time.Second)
					w.wantDone("a shorter timeout", w.write("PATCH", sessionService, setTimeout(45)))
					w.wantAt(f.name+": after the write", sessionService, "/SessionTimeout", "45")
					w.after(35*time.Second - time.Nanosecond)
					if !w.alive(before) {
						t.Errorf("%s: a session made before the write expired short of the new timeout", f.name)
					}
					w.after(time.Nanosecond)
					if w.alive(before) {
						t.Errorf("%s: a session made before the write outlived the new timeout", f.name)
					}
					w.wantTimeout("the shorter timeout", 45*time.Second)
					_, before = w.login(viewer)
					w.wantDone("a longer timeout", w.write("PATCH", sessionService, setTimeout(900)))
					w.after(capturedTimeout * time.Second)
					if !w.alive(before) {
						t.Errorf("%s: a session made before the longer timeout expired at the captured one", f.name)
					}
					w.wantTimeout("the longer timeout", 900*time.Second)
					w.wantUnmodelled("timeout writes")
				})
			t.Run(f.name+": a session in use is not cut by a shorter timeout", func(t *testing.T) {
				w := settingsRig(t, f, settingsTree(settingsMap, policyA, capturedTimeout))
				tok, loc := w.login(viewer)
				w.wantDone("a shorter timeout", w.write("PATCH", sessionService, setTimeout(45)))
				for range 6 {
					w.after(30 * time.Second)
					w.wantReads(f.name+": a session in use", tok)
				}
				w.after(45 * time.Second)
				if w.alive(loc) {
					t.Errorf("%s: a session idle for the timeout after its use is still live", f.name)
				}
			})
			t.Run(f.name+": a timeout outside the bounds or of another type is refused and changes nothing",
				func(t *testing.T) {
					w := settingsRig(t, f, settingsTree(settingsMap, policyA, capturedTimeout))
					for _, v := range []string{`29`, `86401`, `0`, `-30`, `99999999999999999999`} {
						w.wantPropRefusal("a timeout of "+v, w.write("PATCH", sessionService, `{"SessionTimeout":`+v+`}`),
							f.forms.NotInList, "SessionTimeout")
					}
					for _, v := range []string{`"300"`, `300.5`, `3e2`, `null`, `false`, `{}`} {
						w.wantPropRefusal("a timeout of "+v, w.write("PATCH", sessionService, `{"SessionTimeout":`+v+`}`),
							f.forms.TypeError, "SessionTimeout")
					}
					w.wantAt(f.name+": after the refusals", sessionService, "/SessionTimeout", strconv.Itoa(capturedTimeout))
					w.wantStore("after the refusals")
					w.wantTimeout("after the refusals", capturedTimeout*time.Second)
					for _, d := range []int{30, 86400} {
						w.wantDone(fmt.Sprintf("a timeout of %d", d), w.write("PATCH", sessionService, setTimeout(d)))
					}
					w.wantTimeout("at the upper bound", 86400*time.Second)
				})
			t.Run(f.name+": an account not allowed to write the timeout is refused and changes nothing", func(t *testing.T) {
				for _, maps := range [][]mapping{settingsMap, nil} {
					w := settingsRig(t, f, settingsTree(maps, policyA, capturedTimeout))
					what := fmt.Sprintf("map %v", maps != nil)
					for _, who := range []controller.Account{keeper, operator, viewer} {
						w.wantForbidden(what+": "+who.UserName, w.write("PATCH", sessionService, setTimeout(45),
							basicFor(who)))
					}
					w.wantStore(what + ": after the refusals")
					w.wantTimeout(what+": after the refusals", capturedTimeout*time.Second)
					w.wantDone(what+": an administrator", w.write("PATCH", sessionService, setTimeout(45)))
					w.wantTimeout(what+": after the administrator's write", 45*time.Second)
				}
			})
		}
		t.Run("a written timeout survives a reset and a restore; a factory default restores the captured", func(t *testing.T) {
			tree := settingsTree(settingsMap, policyA, capturedTimeout)
			w := settingsRig(t, families[0], tree)
			w.wantDone("the write", w.write("PATCH", sessionService, setTimeout(45)))
			w.sim.Reset()
			w.after(bootPause)
			w.wantTimeout("after a reset", 45*time.Second)
			other := settingsRig(t, families[0], tree)
			testkit.Must(t, other.sim.Restore(w.sim.Save()))
			other.wantTimeout("after a restore", 45*time.Second)
			w.sim.FactoryDefault()
			w.after(bootPause)
			w.wantAt("after a factory default", sessionService, "/SessionTimeout", strconv.Itoa(capturedTimeout))
			w.wantTimeout("after a factory default", capturedTimeout*time.Second)
			wantDurable(t, settingsRig(t, families[0], tree).sim.Restore(controller.Durable{Store: []controller.StoredValue{
				kept(sessionService, "/SessionTimeout", `29`)}}), "a restored timeout below the bound")
		})
		t.Run("a timeout the service does not show is the family's to store, and governs only as a whole number in bounds",
			func(t *testing.T) {
				ws := writesWith(formsA, nil)
				ws.Properties = map[controller.Place]controller.WriteRule{
					{Path: sessionService, Pointer: "/SessionTimeout"}: {Class: controller.WriteStored}}
				tree := settingsTree(settingsMap, policyA, capturedTimeout)
				tree[sessionService] = allowing("GET, PATCH", `{"@odata.id":"`+sessionService+`","ServiceEnabled":true}`)
				w := settingsRig(t, families[0], tree, controller.WithWrites(withReset(ws)))
				w.wantDone("a timeout of another type", w.write("PATCH", sessionService, `{"SessionTimeout":"45"}`))
				w.wantTimeout("a stored timeout of another type", rulesA.Timeout)
				w.wantDone("a timeout in bounds", w.write("PATCH", sessionService, setTimeout(45)))
				w.wantTimeout("a stored timeout in bounds", 45*time.Second)
			})
		t.Run("the operator's timeout outranks a written one", func(t *testing.T) {
			w := settingsRig(t, families[0], settingsTree(settingsMap, policyA, capturedTimeout))
			testkit.Must(t, w.sim.SetTimeout(200*time.Second))
			w.wantDone("the write", w.write("PATCH", sessionService, setTimeout(45)))
			w.wantAt("under the operator's timeout", sessionService, "/SessionTimeout", "45")
			w.wantTimeout("under the operator's timeout", 200*time.Second)
		})
	})
}
