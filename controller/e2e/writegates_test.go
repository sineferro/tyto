// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// writeRoute is one way a client writes: its method, path and body, and the body as the view hands it over.
type writeRoute struct {
	what, method, path string
	body               []byte
	parsed             *controller.Write
}

func writeRoutes(t *testing.T) []writeRoute {
	json := func(what, method, path, body string) writeRoute {
		return writeRoute{what, method, path, []byte(body), handed(t, body)}
	}
	return []writeRoute{
		json("a bound PATCH", "PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Pxe"}}`),
		json("a stored PATCH", "PATCH", syslog, `{"EnableSyslog":true}`),
		json("a machine-effect PATCH", "PATCH", sys1, `{"LocationIndicatorActive":true}`),
		json("a PUT", "PUT", syslog, `{"EnableSyslog":true}`),
		json("a DELETE", "DELETE", syslog, ``),
		json("a reset", "POST", reset1, resetBody("On")),
		json("a SimpleUpdate", "POST", simpleURI, `{"ImageURI":"http://192.0.2.9/fw.bin"}`),
		{"a push", "POST", pushURI, []byte{0, 1, 2}, nil},
		{"a multipart push", "POST", multiURI, []byte("--b\r\n\r\n--b--\r\n"), nil},
		json("a relayed PATCH", "PATCH", relayedWrite, `{"Oem":{"Vendor":{"UpdatePolicyEnabled":true}}}`),
		json("a relayed POST", "POST", relayedWrite+"/Actions/Chassis.Reset", resetBody("PowerCycle")),
		json("a relayed PUT", "PUT", relayedWrite, `{"A":true}`),
		json("a relayed DELETE", "DELETE", relayedWrite, ``),
	}
}

// wantUntouched fails if any write reached the machine, whose commands are the resets given and no more, the binding,
// the store, the unmodelled list or the relay.
func (w *wrig) wantUntouched(what string, resets ...machine.Act) {
	w.t.Helper()
	w.wantCommands(what, resets...)
	w.wantStore(what)
	w.wantUnmodelled(what)
	w.wantBound(what)
	if seen := w.spy.Seen(); len(seen) != 0 {
		w.t.Errorf("%s: %s: %d writes reached the relay, want none", w.f.name, what, len(seen))
	}
}

// states puts a controller in each state a write may find it in and be answered: ready, and in lockdown.
var states = map[string]func(w *wrig){
	"ready":       func(*wrig) {},
	"in lockdown": func(w *wrig) { w.sim.Lockdown(true) },
}

func TestWritesWhileBooting(t *testing.T) {
	t.Run("every write a booting controller is sent is answered not ready and touches nothing, credentials or none",
		func(t *testing.T) {
			forFamilies(t, func(f family, w *wrig) {
				tok, _ := w.login(admin)
				w.sim.Reset()
				for _, r := range writeRoutes(t) {
					for how, h := range map[string][]wire.Header{"Basic": {basicFor(admin)}, "an old token": {bearing(tok)},
						"none": nil} {
						w.wantNotReady(r.what+" with "+how, w.send(r.method, r.path, r.body, r.parsed, h))
					}
				}
				w.wantUntouched("writes while booting", ownReset)
			})
		})
}

func TestWritesNeedCredentials(t *testing.T) {
	t.Run("without credentials that name one account, every write gets the unauthorised form, in every state",
		func(t *testing.T) {
			for _, f := range families {
				for state, put := range states {
					w := writeRig(t, f)
					tok, _ := w.login(admin)
					other, _ := w.login(admin2)
					put(w)
					for how, h := range refusedCredentials(tok, other) {
						for _, r := range writeRoutes(t) {
							w.wantForm(f.name+": "+state+": "+r.what+" with "+how, w.send(r.method, r.path, r.body, r.parsed, h),
								f.rules.Unauthorized)
						}
					}
					w.wantUntouched(state + ": writes without good credentials")
				}
			}
		})
	t.Run("an account whose role holds no write privilege is forbidden every write, in every state", func(t *testing.T) {
		for _, f := range families {
			for state, put := range states {
				w := writeRig(t, f)
				put(w)
				tok, _ := w.login(viewer)
				for who, h := range map[string]wire.Header{"a ReadOnly account's Basic": basicFor(viewer),
					"a ReadOnly account's token": bearing(tok), "an account with no role": basicFor(roleless),
					"an account with a role unknown to the family": basicFor(auditor)} {
					for _, r := range writeRoutes(t) {
						w.wantForm(f.name+": "+state+": "+r.what+" by "+who, w.send(r.method, r.path, r.body, r.parsed,
							[]wire.Header{h}), f.rules.Forbidden)
					}
				}
				w.wantUntouched(state + ": writes by accounts that may not write")
			}
		}
	})
	t.Run("an Administrator's and an Operator's writes reach the write path, by token and by Basic", func(t *testing.T) {
		for _, f := range families {
			for _, who := range []controller.Account{admin, operator} {
				for _, byToken := range []bool{false, true} {
					w := writeRig(t, f)
					h := basicFor(who)
					if byToken {
						tok, _ := w.login(who)
						h = bearing(tok)
					}
					for _, r := range writeRoutes(t) {
						got := w.send(r.method, r.path, r.body, r.parsed, []wire.Header{h})
						if isForm(got, f.rules.Unauthorized) || isForm(got, f.rules.Forbidden) {
							t.Errorf("%s: %s by %s with %s = %d %q, want it judged", f.name, r.what, who.RoleID, h.Name,
								got.Status, got.Body)
						}
					}
					w.wantStore("the writes", kept(syslog, "/EnableSyslog", "true"))
					if seen := w.spy.Seen(); len(seen) != 4 {
						t.Errorf("%s: the relay saw %d writes by %s, want the four relayed", f.name, len(seen), who.RoleID)
					}
				}
			}
		}
	})
	t.Run("a controller that keeps no sessions takes writes from any client", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		m := machinetest.New(clk, nil)
		m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
			return machine.Result{Outcome: machine.Applied}, nil
		})
		ws, cfg := writesWith(formsA, &recBinder{}), updated()
		ws.Update = &cfg
		sim, err := controller.New(writeTree(), direct, m, clk, controller.WithWrites(ws),
			controller.WithBootTime("bmc", bootPause))
		if err != nil {
			t.Fatal(err)
		}
		w := &wrig{rig: &rig{t: t, sim: sim, clk: clk}, m: m, f: families[0], binder: &recBinder{}}
		w.wantDone("a PATCH with no credentials", w.send("PATCH", syslog, nil, handed(t, `{"EnableSyslog":true}`), nil))
		w.wantStore("the PATCH with no credentials", kept(syslog, "/EnableSyslog", "true"))
		wantStatus(t, sim.Do(t.Context(), &controller.Request{Method: "POST", Path: pushURI, Stream: bytes.NewReader(imgGood),
			Length: int64(len(imgGood))}), 202, "an upload with no credentials")
		sim.Lockdown(true)
		w.wantRefusal("a PATCH with no credentials in lockdown", w.send("PATCH", syslog, nil,
			handed(t, `{"SyslogServer":"x"}`), nil), formsA.Lockdown)
		sim.Lockdown(false)
		sim.Reset()
		w.wantNotReady("a PATCH with no credentials while booting", w.send("PATCH", syslog, nil,
			handed(t, `{"SyslogServer":"x"}`), nil))
		w.wantStore("the refused PATCHes with no credentials", kept(syslog, "/EnableSyslog", "true"))
	})
	t.Run("a replay controller answers a request it never read in its malformed form, after the session table",
		func(t *testing.T) {
			r := rigged(t, rulesB, treeWith(420), "seed-unread")
			unread := func(h ...wire.Header) controller.Answer {
				return r.sim.Do(t.Context(), &controller.Request{Method: "POST", Path: systemsPath, Header: h, Unread: true})
			}
			r.wantForm("an unread POST without credentials", unread(), rulesB.Unauthorized)
			r.wantForm("an unread POST", unread(basicFor(admin)), rulesB.Malformed)
		})
}

func TestWritableSet(t *testing.T) {
	t.Run("a resource whose captured Allow lacks the method refuses it as the replay does, before its body", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			for what, parsed := range map[string]*controller.Write{
				"a body": handed(t, `{"HttpPushUri":"/elsewhere"}`), "a body the view refused": nil} {
				got := w.writeAs("PATCH", updateService, []byte(`{}`), parsed)
				if got.Status != 405 || valueOf(got, "Allow") != "GET" {
					t.Errorf("%s: PATCH of a GET-only resource with %s = %d %v, want 405 with its Allow", f.name, what,
						got.Status, got.Header)
				}
			}
			w.wantUnmodelled("PATCH of a GET-only resource")
		})
	})
	t.Run("a read-only property is refused, whatever its class", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("PATCH PowerState", w.write("PATCH", sys1, `{"PowerState":"Off"}`), f.forms.NotWritable,
				"PowerState")
			w.wantRefusal("PATCH a read-only stored property", w.write("PATCH", sys1, `{"Id":"y"}`), f.forms.NotWritable,
				"Id")
			w.wantUntouched("PATCHes of read-only properties")
		})
	})
	t.Run("a live resource's settings object takes its writes, and its Allow judges them", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantDone("PATCH the live BIOS", w.write("PATCH", biosLive, `{"Attributes":{"QuietBoot":"Disabled"}}`))
			w.wantAt("the settings object", biosPending, "/Attributes/QuietBoot", `"Disabled"`)
			w.wantAt("the live resource", biosLive, "/Attributes/QuietBoot", `"Enabled"`)
			w.wantStore("the redirected PATCH", kept(biosPending, "/Attributes/QuietBoot", `"Disabled"`))

			tree := writeTree()
			tree[biosLive], tree[biosPending] = allowing("GET, PATCH", string(tree[biosLive].Body)),
				allowing("GET", string(tree[biosPending].Body))
			s := writeRigOn(t, f, tree)
			if got := s.write("PATCH", biosLive, `{"Attributes":{"QuietBoot":"Disabled"}}`); got.Status != 405 {
				t.Errorf("%s: PATCH of a live resource whose settings object allows no PATCH = %d, want 405", f.name,
					got.Status)
			}
			s.wantStore("a PATCH the settings object does not allow")
		})
	})
	t.Run("without the family's redirection the live resource refuses as its Allow says", func(t *testing.T) {
		w := writeRig(t, families[0])
		writes := writesWith(formsA, w.binder)
		writes.Settings = nil
		n := writeRig(t, families[0], controller.WithWrites(writes))
		wantStatus(t, n.write("PATCH", biosLive, `{"Attributes":{"QuietBoot":"Disabled"}}`), 405,
			"PATCH of the live BIOS with no redirection")
		n.wantStore("PATCH of the live BIOS with no redirection")
	})
}

func TestValueChecks(t *testing.T) {
	t.Run("a value of another JSON type than the captured one is refused", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			for _, c := range []struct{ path, body, value, prop string }{
				{sys1, `{"AssetTag":5}`, "5", "AssetTag"},
				{sys1, `{"AssetTag":{}}`, "{}", "AssetTag"},
				{sys1, `{"AssetTag":null}`, "null", "AssetTag"},
				{sys1, `{"AssetTag":["x"]}`, `["x"]`, "AssetTag"},
				{syslog, `{"EnableSyslog":"yes"}`, "yes", "EnableSyslog"},
				{syslog, `{"EnableSyslog":null}`, "null", "EnableSyslog"},
				{syslog, `{"SyslogPortNumber":"514"}`, "514", "SyslogPortNumber"},
				{syslog, `{"SyslogPortNumber":null}`, "null", "SyslogPortNumber"},
				{syslog, `{"SyslogPortNumber":[514]}`, "[514]", "SyslogPortNumber"},
				{sys1, `{"Boot":{"BootSourceOverrideTarget":5}}`, "5", "Boot/BootSourceOverrideTarget"},
			} {
				w.wantRefusal("PATCH "+c.body, w.write("PATCH", c.path, c.body), f.forms.TypeError, c.value, c.prop)
			}
			w.wantUntouched("PATCHes of the wrong type")
			w.wantDone("PATCH of the captured types", w.write("PATCH", syslog, `{"EnableSyslog":true,"SyslogPortNumber":6514}`))
		})
	})
	t.Run("the length is checked first, and an echoed value is cut short", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			huge := `"` + strings.Repeat("a", 64<<10) + `"`
			got := w.write("PATCH", sys1, `{"AssetTag":`+huge+`}`)
			w.wantRefusal("PATCH of a 64 KiB tag", got, f.forms.Format, strings.Repeat("a", 256), "AssetTag")
			wrongAndLong := `[` + strings.Repeat("1,", 3000) + `1]`
			w.wantRefusal("PATCH of a long value of the wrong type", w.write("PATCH", sys1, `{"AssetTag":`+wrongAndLong+`}`),
				f.forms.Format, wrongAndLong[:256], "AssetTag")
			wide := `"a` + strings.Repeat("\u00e9", 400) + `"`
			typed := w.write("PATCH", syslog, `{"SyslogPortNumber":`+wide+`}`)
			for what, a := range map[string]controller.Answer{"the format refusal": got, "the type refusal": typed} {
				if len(a.Body) > 2048 {
					t.Errorf("%s: %s is %d bytes, want at most 2 KiB", f.name, what, len(a.Body))
				}
				for _, arg := range echoed(t, a.Body) {
					if len(arg) > 256 || !utf8.ValidString(arg) {
						t.Errorf("%s: %s echoes an argument of %d bytes (valid UTF-8 %v), want at most 256", f.name, what,
							len(arg), utf8.ValidString(arg))
					}
				}
			}
			w.wantUntouched("PATCHes of long values")
		})
	})
	t.Run("a PATCH that sets nothing, or that the view could not have handed over, is malformed", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("PATCH {}", w.write("PATCH", syslog, `{}`), f.forms.Malformed)
			w.wantRefusal("PATCH of an empty body", w.write("PATCH", syslog, ``), f.forms.Malformed)
			w.wantRefusal("PATCH the view refused", w.writeAs("PATCH", syslog, []byte(`{"EnableSyslog":true,`+
				`"EnableSyslog":false}`), nil), f.forms.Malformed)
			for what, props := range map[string][]controller.Property{
				"an empty value":          {{Pointer: "/EnableSyslog", Value: nil}},
				"a value that is no JSON": {{Pointer: "/EnableSyslog", Value: []byte("tru")}},
				"a pointer twice": {{Pointer: "/EnableSyslog", Value: []byte("true")},
					{Pointer: "/EnableSyslog", Value: []byte("false")}},
				"a pointer with no leading slash": {{Pointer: "EnableSyslog", Value: []byte("true")}},
			} {
				w.wantRefusal("PATCH with "+what, w.writeAs("PATCH", syslog, []byte(`{}`), &controller.Write{Props: props}),
					f.forms.Malformed)
			}
			w.wantUntouched("malformed PATCHes")
		})
	})
	t.Run("a property's refusal stands under its pointer's key in an annotated family", func(t *testing.T) {
		w := writeRig(t, families[0])
		got := w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Bogus"}}`)
		var body map[string]json.RawMessage
		if err := json.Unmarshal(got.Body, &body); err != nil || len(body) != 1 ||
			body["Boot/BootSourceOverrideTarget@Message.ExtendedInfo"] == nil {
			t.Errorf("an annotated refusal = %q, want only Boot/BootSourceOverrideTarget@Message.ExtendedInfo", got.Body)
		}
	})
}

// echoed is every MessageArgs entry anywhere in body.
func echoed(t *testing.T, body []byte) []string {
	t.Helper()
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if args, isList := e.([]any); k == "MessageArgs" && isList {
					for _, a := range args {
						s, _ := a.(string)
						out = append(out, s)
					}
				}
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("body %.80q: %v", body, err)
	}
	walk(v)
	return out
}

func TestRestoreRefuses(t *testing.T) {
	good := kept(syslog, "/SyslogServer", `"192.0.2.7"`)
	for what, d := range map[string]controller.Durable{
		"a value at an unclassified place":  {Store: []controller.StoredValue{good, kept(sys1, host, `"h"`)}},
		"a value at a bound place":          {Store: []controller.StoredValue{good, kept(sys1, target, `"Pxe"`)}},
		"a value at a machine-effect place": {Store: []controller.StoredValue{good, kept(sys1, locate, `true`)}},
		"a value at a read-only place":      {Store: []controller.StoredValue{good, kept(sys1, "/Id", `"y"`)}},
		"a place twice":                     {Store: []controller.StoredValue{good, good}},
		"a value of another type":           {Store: []controller.StoredValue{good, kept(syslog, "/EnableSyslog", `"yes"`)}},
		"a value that is not JSON":          {Store: []controller.StoredValue{good, kept(syslog, "/EnableSyslog", `tru`)}},
		"an empty value":                    {Store: []controller.StoredValue{good, kept(syslog, "/EnableSyslog", ``)}},
		"a report entry with no reports": {Store: []controller.StoredValue{good},
			Reports: []controller.ReportValue{{ID: "rpt.temp"}}},
	} {
		w := writeRig(t, families[0])
		w.wantDone("PATCH before the restore", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.1"}`))
		w.sim.Lockdown(true)
		d.Lockdown = false
		wantDurable(t, w.sim.Restore(d), "restore of %s", what)
		w.wantStore("after a refused restore of "+what, kept(syslog, "/SyslogServer", `"192.0.2.1"`))
		w.wantRefusal("a PATCH after a refused restore of "+what, w.write("PATCH", syslog, `{"EnableSyslog":true}`),
			formsA.Lockdown)
	}
	t.Run("a controller that takes no writes restores nothing but nothing", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-no-writes")
		if d := r.sim.Save(); len(d.Store) != 0 || len(d.Reports) != 0 || d.Lockdown {
			t.Errorf("a controller that takes no writes saves %+v, want nothing", d)
		}
		for what, d := range map[string]controller.Durable{"a store": {Store: []controller.StoredValue{good}},
			"a lockdown": {Lockdown: true}} {
			wantDurable(t, r.sim.Restore(d), "restore of %s onto a controller that takes no writes", what)
		}
		if err := r.sim.Restore(controller.Durable{}); err != nil {
			t.Errorf("restore of nothing onto a controller that takes no writes = %v, want nil", err)
		}
	})
}

func TestWriteConcurrency(t *testing.T) {
	w := writeRig(t, families[1])
	saved := w.sim.Save()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		refusals int // answers to the machine-effect PATCH that refused it as not writable
	)
	run := func(n int, f func(i int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range n {
				f(i)
			}
		}()
	}
	known := map[int]bool{}
	for _, v := range []int{formsB.Done.V.Status, formsB.Lockdown.V.Status,
		formsB.NotWritable.V.Status, formsB.NotReady.V.Status} {
		known[v] = true
	}
	run(200, func(int) {
		if got := w.write("PATCH", syslog, `{"EnableSyslog":true}`); !known[got.Status] && !got.Unanswered {
			t.Errorf("a stored PATCH under load = %d", got.Status)
		}
	})
	run(200, func(int) {
		got := w.write("PATCH", sys1, `{"LocationIndicatorActive":true}`)
		if !known[got.Status] && !got.Unanswered {
			t.Errorf("a machine-effect PATCH under load = %d", got.Status)
		}
		if got.Status == formsB.NotWritable.V.Status {
			mu.Lock()
			refusals++
			mu.Unlock()
		}
	})
	run(200, func(int) { w.do("GET", syslog, "", basicFor(admin)) })
	run(200, func(int) { _ = w.sim.Save() })
	run(100, func(int) { _ = w.sim.Restore(saved) })
	run(100, func(i int) { w.sim.Lockdown(i%2 == 0) })
	run(20, func(int) { w.sim.Reset() })
	run(200, func(int) { _ = w.sim.Unmodelled() })
	wg.Wait()
	got := w.sim.Unmodelled()
	n := 0
	if len(got) == 1 {
		n = got[0].Count
	}
	if len(got) > 1 || n != refusals {
		t.Errorf("unmodelled writes %+v after %d machine-effect refusals, want one entry counting each", got, refusals)
	}
}
