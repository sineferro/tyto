// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

// acting is a backend that records the acts and calls the operator asked for, answering outcome to each act.
type acting struct {
	acts     []machine.Act
	numbers  []map[string]map[string]string // of the resources of each replacement
	calls    []string
	restored [][]byte
	levelled []string
	outcome  machine.Outcome
}

func (a *acting) backend() operator.Backend {
	return operator.Backend{
		Act: func(x machine.Act) machine.Result {
			a.acts = append(a.acts, x)
			return machine.Result{Outcome: a.outcome}
		},
		Replace: func(x machine.Replace, resources map[string]map[string]string) error {
			a.acts, a.numbers = append(a.acts, x), append(a.numbers, resources)
			return operator.Carried(machine.Result{Outcome: a.outcome})
		},
		Controller: func(id string, c operator.Call) error {
			if id != "bmc" && id != "satellite" {
				return errRefused
			}
			a.calls = append(a.calls, id+" "+string(c))
			return nil
		},
		Log: func(id, log, entry string) error {
			if id != "bmc" || log != "sel" {
				return errRefused
			}
			a.calls = append(a.calls, id+" log "+log+" "+entry)
			return nil
		},
		ApplyFails: func(id, message string) error {
			if id != "bmc" || message != "A.1.Failed" {
				return errRefused
			}
			a.calls = append(a.calls, id+" apply-fails "+message)
			return nil
		},
		Snapshot: func() ([]byte, error) { return []byte(`{"format":1}`), nil },
		Level: func(bundle string) error {
			switch bundle {
			case "stuck":
				return fmt.Errorf("%w: the node holds a state the bundle cannot", operator.ErrConflict)
			case "nosuch":
				return errRefused
			}
			a.levelled = append(a.levelled, bundle)
			return nil
		},
		Restore: func(b []byte) error {
			if strings.Contains(string(b), "refuse") {
				return errRefused
			}
			a.restored = append(a.restored, bytes.Clone(b))
			return nil
		},
	}
}

func TestMachineActs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path, body string
		want       machine.Act
	}{
		{"/admin/v1/machine/button", `{"computer":"host"}`, machine.Power{Computer: "host", Op: machine.Button}},
		{"/admin/v1/machine/button-hold", `{"computer":"host"}`, machine.Power{Computer: "host", Op: machine.ButtonHold}},
		{"/admin/v1/machine/reset-button", `{"computer":"host"}`, machine.Reset{Target: "host", Class: machine.HostReset}},
		{"/admin/v1/machine/nmi-button", `{"computer":"host"}`, machine.Power{Computer: "host", Op: machine.NMI}},
		{"/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`, machine.Feed{Feed: "feed-a"}},
		{"/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`, machine.Feed{Feed: "feed-a", On: true}},
		{"/admin/v1/machine/ac-cycle", `{"computer":"host"}`, machine.Reset{Target: "host", Class: machine.ACCycle}},
		{"/admin/v1/machine/reseat", `{"component":"gpu3"}`, machine.Reseat{Component: "gpu3"}},
		{"/admin/v1/machine/replace", `{"serial":"SN-1","component":"gpu3"}`,
			machine.Replace{Component: "gpu3", Serial: "SN-1"}},
		{"/admin/v1/machine/replace", `{"component":"gpu3","serial":"SN-1","identity":{"uuid":"U-1","mac.P1":"M-1"}}`,
			machine.Replace{Component: "gpu3", Serial: "SN-1", Identity: map[statekey.Key]string{
				statekey.Quantity("gpu3.uuid"): "U-1", statekey.Quantity("gpu3.mac.P1"): "M-1"}}},
		{"/admin/v1/machine/baseline", `{}`, machine.Baseline{}},
		{"/admin/v1/machine/baseline", `{"again":true}`, machine.Baseline{Again: true}},
		{"/admin/v1/machine/firmware", `{"component":"gpu3","firmware":"fw","slot":"pending","version":"2.0"}`,
			machine.WriteSlot{Component: "gpu3", Firmware: "fw", Slot: statekey.Pending, Version: "2.0"}},
		{"/admin/v1/machine/choose", `{"component":"card1","choice":"mode","slot":"pending","value":"Plain"}`,
			machine.Choose{Component: "card1", Choice: "mode", Slot: statekey.Pending, Value: "Plain"}},
		{"/admin/v1/machine/install", `{"computer":"host","images":[{"component":"disk","firmware":"os","version":"2.0"},` +
			`{"component":"card1","firmware":"nic","version":"40.1"}]}`, machine.Install{Computer: "host",
			Images: []machine.InstallImage{{Component: "disk", Firmware: "os", Version: "2.0"},
				{Component: "card1", Firmware: "nic", Version: "40.1"}}}},
		{"/admin/v1/machine/hold", `{"signal":"gpu1.temp0","value":"36.25"}`,
			machine.SetSignal{Quantity: "gpu1.temp0", Text: "36.25"}},
		{"/admin/v1/machine/input", `{"signal":"psu1.load0","value":"3100.5"}`,
			machine.SetInput{Quantity: "psu1.load0", Text: "3100.5"}},
		{"/admin/v1/machine/input", `{"signal":"psu1.load0"}`, machine.SetInput{Quantity: "psu1.load0"}},
		{"/admin/v1/machine/inputs", `{"inputs":[{"signal":"chassis.inlet","value":"25.5"},{"signal":"chassis.flow"}]}`,
			machine.SetInputs{Inputs: []machine.SetInput{{Quantity: "chassis.inlet", Text: "25.5"}, {Quantity: "chassis.flow"}}}},
		{"/admin/v1/machine/release", `{"signal":"gpu1.temp0"}`, machine.SetSignal{Quantity: "gpu1.temp0"}},
		{"/admin/v1/machine/freeze", `{"signal":"gpu1.temp0"}`, machine.Freeze{Quantity: "gpu1.temp0"}},
		{"/admin/v1/machine/offset", `{"signal":"gpu1.temp0","by":"-4.5"}`,
			machine.Offset{Quantity: "gpu1.temp0", By: "-4.5"}},
		{"/admin/v1/machine/remove", `{"component":"gpu3"}`, machine.Fault{Target: "gpu3", Name: statekey.FaultAbsent}},
		{"/admin/v1/machine/misseat", `{"component":"riser"}`, machine.Misseat{Component: "riser"}},
		{"/admin/v1/machine/link", `{"component":"gpu3","width":0}`, machine.Link{Component: "gpu3"}},
		{"/admin/v1/machine/link", `{"component":"gpu3","width":8}`, machine.Link{Component: "gpu3", Width: 8}},
		{"/admin/v1/machine/link", `{"computer":"host","port":"eth0","up":false}`,
			machine.PortLink{Computer: "host", Port: "eth0", Down: true}},
		{"/admin/v1/machine/link", `{"computer":"host","port":"eth0","up":true}`,
			machine.PortLink{Computer: "host", Port: "eth0"}},
		{"/admin/v1/machine/links", `{"links":[{"component":"gpu3","width":8},{"computer":"host","port":"eth0","up":false},` +
			`{"component":"gpu4","width":0}]}`, machine.Links{Links: []machine.Link{{Component: "gpu3", Width: 8},
			{Component: "gpu4"}}, Ports: []machine.PortLink{{Computer: "host", Port: "eth0", Down: true}}}},
		{"/admin/v1/machine/cable", `{"computer":"host","port":"eth0","out":true}`,
			machine.Cable{Computer: "host", Port: "eth0", Out: true}},
		{"/admin/v1/machine/cable", `{"computer":"host","port":"eth0","out":false}`,
			machine.Cable{Computer: "host", Port: "eth0"}},
		{"/admin/v1/machine/condition", `{"component":"gpu3","health":"critical"}`,
			machine.Condition{Component: "gpu3", Health: statekey.HealthCritical}},
		{"/admin/v1/machine/condition", `{"component":"gpu3","health":"ok"}`,
			machine.Condition{Component: "gpu3", Health: statekey.HealthOK}},
		{"/admin/v1/machine/host-fault", `{"computer":"host","fault":"post-hang","state":"MemoryInit"}`,
			machine.Fault{Target: "host", Name: statekey.FaultPostHang, Arg: "MemoryInit"}},
		{"/admin/v1/machine/host-fault", `{"computer":"host","fault":"no-bootable-device"}`,
			machine.Fault{Target: "host", Name: statekey.FaultNoBoot}},
		{"/admin/v1/machine/host-clear", `{"computer":"host","fault":"override-ignored-once"}`,
			machine.Fault{Target: "host", Name: statekey.FaultIgnoreOverride, Clear: true}},
		{"/admin/v1/machine/console-write", `{"computer":"host","text":"login: \u001b[0m\r\n"}`,
			machine.ConsoleWrite{Computer: "host", Text: "login: \x1b[0m\r\n"}},
	}
	t.Run("each physical act is the machine act its body names, answered 204 when applied", func(t *testing.T) {
		for _, c := range cases {
			a := &acting{outcome: machine.Applied}
			h := handler(secret, a.backend())
			if w := send(h, "POST", c.path, c.body); w.Code != 204 || w.Body.Len() != 0 {
				t.Errorf("POST %s = %d %s, want 204", c.path, w.Code, w.Body)
			}
			if !reflect.DeepEqual(a.acts, []machine.Act{c.want}) {
				t.Errorf("POST %s acted %+v, want %+v", c.path, a.acts, c.want)
			}
		}
	})
	t.Run("a new controller comes with the numbers of its resources, and without a serial number", func(t *testing.T) {
		a := &acting{outcome: machine.Applied}
		const nic = "/redfish/v1/Managers/1/EthernetInterfaces/1"
		body := `{"component":"bmc","resources":{"` + nic + `":{"mac":"M-1"}}}`
		if w := send(handler(secret, a.backend()), "POST", "/admin/v1/machine/replace", body); w.Code != 204 {
			t.Fatalf("POST = %d %s, want 204", w.Code, w.Body)
		}
		want := []map[string]map[string]string{{nic: {"mac": "M-1"}}}
		if !reflect.DeepEqual(a.acts, []machine.Act{machine.Replace{Component: "bmc"}}) || !reflect.DeepEqual(a.numbers, want) {
			t.Errorf("replaced %+v with %v, want the bmc with %v", a.acts, a.numbers, want)
		}
	})
	t.Run("an act the machine finds invalid is 400, and one it does not carry out 409", func(t *testing.T) {
		for _, o := range []struct {
			outcome machine.Outcome
			code    int
		}{{machine.Invalid, 400}, {machine.Refused, 409}, {machine.Unreachable, 409}} {
			a := &acting{outcome: o.outcome}
			if w := send(handler(secret, a.backend()), "POST", cases[0].path, cases[0].body); w.Code != o.code {
				t.Errorf("an act answered %s = %d, want %d", o.outcome, w.Code, o.code)
			}
		}
	})
	t.Run("a body that is not the act's is 400 and acts on nothing", func(t *testing.T) {
		for _, c := range []struct{ path, body string }{
			{"/admin/v1/machine/button", `{}`},
			{"/admin/v1/machine/button", `{"computer":""}`},
			{"/admin/v1/machine/button", `{"computer":"host","feed":"feed-a"}`},
			{"/admin/v1/machine/button", `{"computer":"host","computer":"arm"}`},
			{"/admin/v1/machine/button", `{"Computer":"host"}`},
			{"/admin/v1/machine/button", `{"computer":"host","computer":"host"}`},
			{"/admin/v1/machine/button", `{"computer":7}`},
			{"/admin/v1/machine/button", `{"computer":"host"} {}`},
			{"/admin/v1/machine/button", `["host"]`},
			{"/admin/v1/machine/button-hold", `{}`},
			{"/admin/v1/machine/reset-button", `{}`},
			{"/admin/v1/machine/nmi-button", `{"computer":""}`},
			{"/admin/v1/machine/replace", `{"serial":"SN-1"}`},
			{"/admin/v1/machine/replace", `{"component":"bmc","serial":""}`},
			{"/admin/v1/machine/replace", `{"component":"bmc","resources":{}}`},
			{"/admin/v1/machine/replace", `{"component":"bmc","resources":{"/redfish/v1/Managers/1":{}}}`},
			{"/admin/v1/machine/replace", `{"component":"bmc","resources":{"/redfish/v1/Managers/1":{"mac":7}}}`},
			{"/admin/v1/machine/replace", `{"component":"gpu3","serial":"SN-1","identity":{"uuid":7}}`},
			{"/admin/v1/machine/replace", `{"component":"gpu3","serial":"SN-1","identity":"U-1"}`},
			{"/admin/v1/machine/firmware", `{"component":"gpu3","firmware":"fw","slot":"pending"}`},
			{"/admin/v1/machine/hold", `{"signal":"gpu1.temp0","value":""}`},
			{"/admin/v1/machine/input", `{"signal":"psu1.load0","value":3100.5}`},
			{"/admin/v1/machine/input", `{"signal":"psu1.load0","value":""}`},
			{"/admin/v1/machine/input", `{"signal":"psu1.load0","value":null}`},
			{"/admin/v1/machine/input", `{"value":"3100.5"}`},
			{"/admin/v1/machine/inputs", `{"inputs":[]}`},
			{"/admin/v1/machine/inputs", `{"inputs":[{"signal":"psu1.load0","value":"1"},{"signal":"psu1.load1","value":2}]}`},
			{"/admin/v1/machine/inputs", `{"signal":"psu1.load0","value":"1"}`},
			{"/admin/v1/machine/hold", `{"signal":"gpu1.temp0","value":36.25}`},
			{"/admin/v1/machine/release", `{"signal":"gpu1.temp0","value":"1"}`},
			{"/admin/v1/machine/offset", `{"signal":"gpu1.temp0"}`},
			{"/admin/v1/machine/offset", `{"signal":"gpu1.temp0","by":4.5}`},
			{"/admin/v1/machine/link", `{"component":"gpu3"}`},
			{"/admin/v1/machine/link", `{"component":"gpu3","width":-1}`},
			{"/admin/v1/machine/link", `{"component":"","width":1}`},
			{"/admin/v1/machine/link", `{"component":"gpu3","width":65}`},
			{"/admin/v1/machine/link", `{"computer":"host","port":"eth0"}`},
			{"/admin/v1/machine/link", `{"computer":"host","port":"","up":true}`},
			{"/admin/v1/machine/link", `{"component":"gpu3","width":8,"up":true}`},
			{"/admin/v1/machine/link", `{"component":"gpu3","width":8,"computer":"host","port":"eth0","up":true}`},
			{"/admin/v1/machine/link", `{"component":"gpu3","width":"8"}`},
			{"/admin/v1/machine/links", `{"links":[]}`},
			{"/admin/v1/machine/links", `{"links":[{"component":"gpu3","width":8},{"component":"gpu4"}]}`},
			{"/admin/v1/machine/links", `{"component":"gpu3","width":8}`},
			{"/admin/v1/machine/baseline", `{"again":"yes"}`},
			{"/admin/v1/machine/cable", `{"computer":"host","port":"eth0"}`},
			{"/admin/v1/machine/cable", `{"computer":"host","port":"","out":true}`},
			{"/admin/v1/machine/cable", `{"computer":"host","port":"eth0","out":"yes"}`},
			{"/admin/v1/machine/condition", `{"component":"gpu3","health":"Critical"}`},
			{"/admin/v1/machine/condition", `{"component":"gpu3"}`},
			{"/admin/v1/machine/host-fault", `{"computer":"host","fault":"absent"}`},
			{"/admin/v1/machine/host-fault", `{"computer":"host"}`},
			{"/admin/v1/machine/host-clear", `{"computer":"host","fault":"settings-unconsumed","state":"x"}`},
			{"/admin/v1/machine/console-write", `{"computer":"host"}`},
			{"/admin/v1/machine/console-write", `{"computer":"host","text":""}`},
			{"/admin/v1/machine/reseat", `{"component":"` + strings.Repeat("g", 5<<10) + `"}`},
		} {
			a := &acting{outcome: machine.Applied}
			want := 400
			if len(c.body) > 4<<10 {
				want = 413
			}
			if w := send(handler(secret, a.backend()), "POST", c.path, c.body); w.Code != want || len(a.acts) != 0 {
				t.Errorf("POST %s %.60s = %d acting %+v, want %d and no act", c.path, c.body, w.Code, a.acts, want)
			}
		}
	})
	t.Run("the acts are POSTs only", func(t *testing.T) {
		a := &acting{outcome: machine.Applied}
		if w := send(handler(secret, a.backend()), "GET", "/admin/v1/machine/button", ""); w.Code != 405 {
			t.Errorf("GET of an act = %d, want 405", w.Code)
		}
	})
}

func TestConsoleAct(t *testing.T) {
	t.Parallel()
	read := func(typed string, err error) (asked []string, code int, body string) {
		h := handler(secret, operator.Backend{Console: func(computer string) ([]byte, error) {
			asked = append(asked, computer)
			return []byte(typed), err
		}})
		w := send(h, "POST", "/admin/v1/machine/console", `{"computer":"host"}`)
		return asked, w.Code, strings.TrimSpace(w.Body.String())
	}
	t.Run("it answers what was typed to the computer, and the bytes themselves where they are no text", func(t *testing.T) {
		for typed, want := range map[string]string{
			"":                 `{"text":""}`,
			"root\r\x03\u00e9": `{"text":"root\r\u0003` + "\u00e9" + `"}`,
			"a\xffb":           `{"text":"a` + "\ufffd" + `b","base64":"Yf9i"}`,
		} {
			if asked, code, body := read(typed, nil); code != 200 || body != want || !reflect.DeepEqual(asked, []string{"host"}) {
				t.Errorf("typed %q to %v answers %d %s, want 200 %s", typed, asked, code, body, want)
			}
		}
	})
	t.Run("a refusal of the node is a 400 that says bad-request", func(t *testing.T) {
		if _, code, body := read("secret", errRefused); code != 400 || body != `{"reason":"bad-request"}` {
			t.Errorf("a refused read = %d %q, want 400 and bad-request", code, body)
		}
	})
}

func TestControllerCalls(t *testing.T) {
	t.Parallel()
	t.Run("each call is made of the controller its body names", func(t *testing.T) {
		a := &acting{}
		h := handler(secret, a.backend())
		for _, c := range []struct{ path, body string }{
			{"/admin/v1/controller/reset", `{"controller":"satellite"}`},
			{"/admin/v1/controller/factory-default", `{"controller":"bmc"}`},
			{"/admin/v1/controller/lockdown", `{"controller":"bmc"}`},
			{"/admin/v1/controller/unlock", `{"controller":"bmc"}`},
			{"/admin/v1/controller/reports", `{"controller":"satellite","refresh":"stopped"}`},
			{"/admin/v1/controller/reports", `{"controller":"satellite","refresh":"running"}`},
			{"/admin/v1/controller/log", `{"controller":"bmc","log":"sel","entry":"note"}`},
			{"/admin/v1/controller/apply-fails", `{"controller":"bmc","message":"A.1.Failed"}`},
		} {
			if w := send(h, "POST", c.path, c.body); w.Code != 204 {
				t.Errorf("POST %s = %d, want 204", c.path, w.Code)
			}
		}
		want := []string{"satellite reset", "bmc factory-default", "bmc lockdown", "bmc unlock", "satellite reports-stop",
			"satellite reports-run", "bmc log sel note", "bmc apply-fails A.1.Failed"}
		if !reflect.DeepEqual(a.calls, want) {
			t.Errorf("calls %v, want %v", a.calls, want)
		}
	})
	t.Run("a call of no controller, or with a body not the call's, is 400 and calls nothing", func(t *testing.T) {
		a := &acting{}
		h := handler(secret, a.backend())
		for _, body := range []string{`{"controller":"dpu"}`, `{}`, `{"controller":"bmc","on":true}`, `{"id":"bmc"}`} {
			if w := send(h, "POST", "/admin/v1/controller/reset", body); w.Code != 400 {
				t.Errorf("POST reset %s = %d, want 400", body, w.Code)
			}
		}
		for _, body := range reportsRefused {
			if w := send(h, "POST", "/admin/v1/controller/reports", body); w.Code != 400 {
				t.Errorf("POST reports %s = %d, want 400", body, w.Code)
			}
		}
		for _, body := range logRefused {
			if w := send(h, "POST", "/admin/v1/controller/log", body); w.Code != 400 {
				t.Errorf("POST log %s = %d, want 400", body, w.Code)
			}
		}
		for _, body := range applyFailsRefused {
			if w := send(h, "POST", "/admin/v1/controller/apply-fails", body); w.Code != 400 {
				t.Errorf("POST apply-fails %s = %d, want 400", body, w.Code)
			}
		}
		if len(a.calls) != 0 {
			t.Errorf("calls %v, want none", a.calls)
		}
	})
}

// applyFailsRefused are bodies the failed apply act refuses: a message the set does not state, or a field missing,
// empty, past its bound or not its own.
var applyFailsRefused = []string{`{"controller":"bmc","message":"B.1"}`, `{"controller":"bmc"}`,
	`{"controller":"bmc","message":""}`, `{"controller":"bmc","message":"` + strings.Repeat("A", 129) + `"}`,
	`{"controller":"bmc","message":"A.1.Failed","settings":"kept"}`, `{"message":"A.1.Failed"}`}

// logRefused are bodies the log act refuses: one a log the controller does not grow, or with a field missing, empty or
// not its own.
var logRefused = []string{`{"controller":"bmc","log":"other","entry":"note"}`, `{"controller":"bmc","log":"sel"}`,
	`{"controller":"bmc","log":"sel","entry":""}`, `{"controller":"bmc","log":"sel","entry":"note","at":1}`,
	`{"log":"sel","entry":"note"}`}

// reportsRefused are bodies the reports call refuses: a refresh it does not know, none, or one not a string.
var reportsRefused = []string{`{"controller":"bmc","refresh":"paused"}`, `{"controller":"bmc"}`,
	`{"controller":"bmc","refresh":""}`, `{"controller":"bmc","refresh":true}`, `{"refresh":"stopped"}`,
	`{"controller":"bmc","refresh":"Stopped"}`}

func TestLevelAct(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-317", func(t *testing.T) {
		t.Run("the act names the bundle the node is to be at, answered 204", func(t *testing.T) {
			a := &acting{}
			if w := send(handler(secret, a.backend()), "POST", "/admin/v1/level", `{"bundle":"b2"}`); w.Code != 204 ||
				w.Body.Len() != 0 || !reflect.DeepEqual(a.levelled, []string{"b2"}) {
				t.Errorf("level = %d %q moving to %q, want 204 and b2", w.Code, w.Body, a.levelled)
			}
		})
		t.Run("a bundle the node lacks is 400, one it cannot be at in its state 409, and neither moves it", func(t *testing.T) {
			for bundle, want := range map[string]int{"nosuch": 400, "stuck": 409} {
				a := &acting{}
				w := send(handler(secret, a.backend()), "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
				if w.Code != want || len(a.levelled) != 0 {
					t.Errorf("level to %s = %d, want %d", bundle, w.Code, want)
				}
			}
		})
		t.Run("a body that is not the act's is 400 and moves nothing", func(t *testing.T) {
			for _, body := range []string{`{}`, `{"bundle":""}`, `{"bundle":"b2","on":["l2"]}`, `{"bundle":7}`, `{"bundle":null}`,
				`{"bundle":"b2","bundle":"b1"}`, `["b2"]`, `{"bundle":"b2"} {}`} {
				a := &acting{}
				w := send(handler(secret, a.backend()), "POST", "/admin/v1/level", body)
				if w.Code != 400 || len(a.levelled) != 0 {
					t.Errorf("level %s = %d moving to %q, want 400 and no move", body, w.Code, a.levelled)
				}
			}
		})
		t.Run("a node with no level to move has no such route", func(t *testing.T) {
			b := (&acting{}).backend()
			b.Level = nil
			if w := send(handler(secret, b), "POST", "/admin/v1/level", `{"bundle":"b2"}`); w.Code != 404 {
				t.Errorf("level on a node that cannot move = %d, want 404", w.Code)
			}
		})
		t.Run("it is an act a scenario may make", func(t *testing.T) {
			if err := operator.Check("level", []byte(`{"bundle":"b2"}`)); err != nil {
				t.Errorf("Check(level) = %v, want nil", err)
			}
			if err := operator.Check("level", []byte(`{"bundle":"b2","on":[]}`)); !errors.Is(err, operator.ErrBody) {
				t.Errorf("Check(level) with a switch = %v, want ErrBody", err)
			}
		})
	})
}
