// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

const (
	everyAlarm = `{machine {alarms {name enabled of changed past key is for health worsens logs number hysteresis
		parts {key stands since value due owner {... on Component {component} ... on Computer {computer}}
			worsens {... on Component {component} ... on Computer {computer}}}}}}`

	toldEntry = "        entries:\n          said: {entryType: Event, severity: OK, message: \"It is {value}.\"}\n"
	markRule  = `{"name":"mark","when":{"past":"gpu{i}.temp0.upper-critical"},"for":"30s",` +
		`"set":[{"at":"/redfish/v1/Systems/1/Processors/GPU{i}/#/Name","to":"HOT"}],"log":[{"in":"own","entry":"hot"}]}`
)

// alarmedRig is a node with two GPUs that have alarms, which answers questions.
func alarmedRig(t *testing.T, changes ...machines.Change) rig {
	t.Helper()
	cfg := levelRig(t, "limits", changes...)
	cfg.GraphQL = true
	return cfg
}

// answerIn is the answer to a question as a T.
func answerIn[T any](t *testing.T, n *Node, question string) (of T) {
	t.Helper()
	var a struct{ Data struct{ Machine *T } }
	a.Data.Machine = &of
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "POST", "/admin/v1/graphql", questionBody(t, question))), &a))
	return of
}

// The alarms are those of the plain call, before and after acts on them, and the ways on lead to what Redfish shows of them.
func TestQuestionsOfAlarms(t *testing.T) {
	t.Parallel()
	r := modelServed(t, alarmedRig(t))
	asPlain := func(when string) {
		t.Helper()
		var want []any
		for _, a := range adminRead[[]bodies.Alarm](t, r.n, "alarms") {
			health, logs := bodies.AlarmHealth{}, []string{}
			if a.Health != nil {
				health = *a.Health
			}
			limit := bodies.AlarmLimit{}
			if a.Limit != nil {
				limit = *a.Limit
			}
			for _, l := range a.Log {
				logs = append(logs, l.In)
			}
			want = append(want, map[string]any{"name": a.Name, "enabled": a.Enabled, "of": a.Of, "changed": a.Changed,
				"past": a.When.Past, "key": a.When.Key, "is": a.When.Is, "for": a.For, "health": health.Is, "worsens": health.Of,
				"logs": logs, "parts": a.Parts, "number": limit.Number, "hysteresis": limit.Hysteresis})
		}
		got := answerTo(t, r.n, everyAlarm).Data.Machine["alarms"]
		if got, want := blankless(lean(t, got)), blankless(lean(t, want)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s the alarms are\n%v\nand by the plain call\n%v", when, got, want)
		}
	}
	asPlain("at first")
	operated := func(act, body string) { adminWant(t, r.n, 204, "POST", "/admin/v1/"+act, body) }
	operated("alarms/set", markRule)
	operated("machine/hold", `{"signal":"gpu1.temp0","value":"95"}`)
	asPlain("while one waits")
	adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"30s"}`)
	operated("machine/remove", `{"component":"psu1"}`)
	operated("alarms/enable", `{"name":"gpu-fatal","enabled":false}`)
	asPlain("once it stands")

	type part struct {
		Alarm   struct{ Name string }
		Stands  bool
		Redfish []struct{ Path, Pointer, Value string }
		Log     []struct{ Controller, Path, Severity, Message string }
	}
	got := answerIn[struct {
		Signal struct{ Alarms []part }
		Out    struct{ Alarms []part }
		Host   struct{ Alarms []part }
	}](t, r.n, `{machine {signal(name: "gpu1.temp0") {alarms(standing: true) {alarm {name} stands redfish {path pointer value}
		log {controller path severity message}}} out: component(name: "psu1") {alarms {alarm {name} stands}}
		host: computer(name: "host") {alarms(standing: true) {alarm {name} stands}}}}`)
	if h := got.Host.Alarms; len(h) != 1 || h[0].Alarm.Name != "psu-out" {
		t.Errorf("the computer has the alarms %+v, want the one that worsens its health", h)
	}
	if got.Signal.Alarms = slices.DeleteFunc(got.Signal.Alarms, func(p part) bool {
		return p.Alarm.Name == "gpu1.temp0.upper-critical"
	}); len(got.Signal.Alarms) != 2 || got.Signal.Alarms[0].Alarm.Name != "gpu-hot" ||
		got.Signal.Alarms[1].Alarm.Name != "mark" ||
		len(got.Out.Alarms) != 1 || got.Out.Alarms[0].Alarm.Name != "psu-out" || !got.Out.Alarms[0].Stands {
		t.Fatalf("a signal that is too hot and a supply that is out have the alarms %+v", got)
	}
	hot, mark := got.Signal.Alarms[0], got.Signal.Alarms[1]
	if len(hot.Log) != 2 || len(mark.Log) != 1 || len(hot.Redfish) != 0 || len(mark.Redfish) != 1 {
		t.Fatalf("they lead to %+v and %+v, want two entries, and one and a property", hot, mark)
	}
	for _, e := range append(hot.Log, mark.Log...) {
		var is struct{ Severity, Message string }
		testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", e.Path).Body, &is))
		if e.Controller != "bmc" || is.Message == "" || is.Message != e.Message || is.Severity != e.Severity {
			t.Errorf("the entry %+v is %+v over Redfish", e, is)
		}
	}
	var is struct{ Name json.RawMessage }
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", mark.Redfish[0].Path).Body, &is))
	const gpu = "/redfish/v1/Systems/1/Processors/GPU1" // with no slash at the end, which the alarm has
	if p := mark.Redfish[0]; p.Path != gpu || p.Pointer != "/Name" || p.Value != string(is.Name) || p.Value != `"HOT"` {
		t.Errorf("the property %+v is %s over Redfish", p, is.Name)
	}
}

// blankless is v without the texts that are empty, which an answer has as null.
func blankless(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = blankless(v[i])
		}
	case map[string]any:
		for name, one := range v {
			if v[name] = blankless(one); one == "" {
				delete(v, name)
			}
		}
	}
	return v
}

// One question gives one instant: the state, the alarms and the entries of the logs all of it, while acts go on.
func TestQuestionsOfAlarmsAtOneInstant(t *testing.T) {
	t.Parallel()
	n := modelServed(t, alarmedRig(t)).n
	const question = `{machine {state(keys: ["l:gpu1.temp0.upper-critical"]) {key}
		signal(name: "gpu1.temp0") {alarms(standing: true) {log {message}}}
		all: alarm(name: "gpu-hot") {stands parts {log {severity}}} late: alarm(name: "late") {parts {due}}}}`
	adminWant(t, n, 204, "POST", "/admin/v1/alarms/set", `{"name":"late","when":{"past":"gpu{i}.temp0.upper-critical"},`+
		`"for":"1h","log":[]}`)
	var acts, reads sync.WaitGroup
	done, seen := make(chan struct{}), sync.Map{}
	acts.Go(func() {
		for range 14 { // of which the logs hold every entry
			adminWant(t, n, 204, "POST", "/admin/v1/machine/hold", `{"signal":"gpu1.temp0","value":"95"}`)
			adminWant(t, n, 204, "POST", "/admin/v1/machine/hold", `{"signal":"gpu1.temp0","value":"50"}`)
		}
	})
	for range 4 {
		reads.Go(func() {
			for last := false; !last; {
				select {
				case <-done:
					last = true
				default:
				}
				data, of, err := n.ask(t.Context(), question, "", nil)
				var a struct {
					Machine struct {
						State  []any
						Signal struct{ Alarms []any }
						All    struct {
							Stands bool
							Parts  []struct{ Log []any }
						}
						Late struct{ Parts []struct{ Due *time.Time } }
					}
				}
				if err != nil || json.Unmarshal(data, &a) != nil || len(a.Machine.All.Parts) != 2 ||
					len(a.Machine.Late.Parts) != 2 {
					t.Errorf("%s %v", data, err)
					return
				}
				m := a.Machine
				past := len(m.State) == 1
				odd := len(m.All.Parts[0].Log)/2%2 == 1 // two entries, one in each log, for each change
				if (m.Late.Parts[0].Due != nil) != past || m.All.Stands != past ||
					(len(m.Signal.Alarms) == 2) != past || odd != past || len(m.All.Parts[0].Log)%2 != 0 {
					t.Errorf("at %d the answer is of several instants: %s", of.Seq, data)
				}
				if was, held := seen.LoadOrStore(fmt.Sprint(of.Seq), string(data)); held && was != string(data) {
					t.Errorf("two answers at %d differ", of.Seq)
				}
			}
		})
	}
	acts.Wait()
	close(done)
	reads.Wait()
}

// An alarm that waits for a setting has it in its state, in what it stands at and in the words of a log. A token that may only
// read is told of the alarm, and none of these.
func TestReaderOfTheAlarmsOfAMachine(t *testing.T) {
	t.Parallel()
	const reader, password = "a-token-that-may-only-read", "MARKED-password"
	cfg := alarmedRig(t, machines.Replace("platforms/limits/controllers/bmc/L1.yaml", "        entries:\n", toldEntry))
	cfg.Readers = []string{reader}
	n := modelServed(t, cfg).n
	const rule = `"when":{"key":"host.setting.AdminPassword"%s},"log":[%s]}`
	adminWant(t, n, 204, "POST", "/admin/v1/alarms/set", `{"name":"told",`+fmt.Sprintf(rule, "", `{"in":"own","entry":"said"}`))
	adminWant(t, n, 204, "POST", "/admin/v1/alarms/set", `{"name":"is",`+fmt.Sprintf(rule, `,"is":"\"`+password+`\""`, ""))
	if got := n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"}, Act: machine.Stage{
		Computer: "host", Settings: map[string]string{"AdminPassword": `"` + password + `"`}, Now: true}}); got.Outcome !=
		machine.Applied {
		t.Fatalf("the setting is %v, want it applied", got)
	}
	const question = `{machine {state {key value validity} alarms(standing: true) {name is parts {key value stands
		log {path message}}}}}`
	for _, c := range []struct{ method, path, body string }{{"GET", "alarms", ""}, {"GET", "alarms/is", ""},
		{"GET", "machine", ""}, {"GET", "machine/changes", ""}, {"GET", "status", ""},
		{"POST", "graphql", questionBody(t, question)}} {
		req, err := http.NewRequest(c.method, "http://"+n.AdminAddr().String()+"/admin/v1/"+c.path, strings.NewReader(c.body))
		testkit.Must(t, err)
		req.Header.Set("Authorization", "Bearer "+reader)
		resp, err := http.DefaultClient.Do(req)
		testkit.Must(t, err)
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		testkit.Must(t, err)
		if tells := strings.Contains(string(b), "MARKED"); resp.StatusCode != 200 || tells {
			t.Errorf("%s = %d for a reader, and tells the password %t", c.path, resp.StatusCode, tells)
		}
		all := adminWant(t, n, 200, c.method, "/admin/v1/"+c.path, c.body)
		if strings.Contains(all, "MARKED") != (c.path != "status") {
			t.Errorf("%s tells the admin %s", c.path, all)
		}
		if c.path == "graphql" && strings.Count(string(b), `"stands":true`) != 2 {
			t.Errorf("a reader is told of the alarms %s", b)
		}
	}
	entry := answerIn[struct {
		Alarm struct {
			Parts []struct{ Log []struct{ Message string } }
		}
	}](t, n, `{machine {alarm(name: "told") {parts {log {message}}}}}`)
	if want := "It is \"" + password + "\"."; len(entry.Alarm.Parts) != 1 || len(entry.Alarm.Parts[0].Log) != 1 ||
		entry.Alarm.Parts[0].Log[0].Message != want {
		t.Errorf("the entry is %+v, want one that has the setting", entry)
	}
}

// A BMC that runs from its firmware image has the logs that its firmware keeps: an alarm of the machine still stands, and no
// entry is made up for it.
func TestAlarmsOfAnEmulatedBMC(t *testing.T) {
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	cfg := alarmedRig(t, machines.Write("platforms/limits/emulation/bmc.yaml", emutest.Recipe(hex.EncodeToString(sum[:]))))
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, _ := emuUp(t, cfg, p)
	adminWant(t, e.n, 204, "POST", "/admin/v1/machine/hold", `{"signal":"gpu1.temp0","value":"95"}`)
	got := answerIn[struct {
		Alarm struct {
			Stands bool
			Parts  []struct{ Log []any }
		}
	}](t, e.n, `{machine {alarm(name: "gpu-hot") {stands parts {log {path}}}}}`)
	if !got.Alarm.Stands || len(got.Alarm.Parts) != 2 || len(got.Alarm.Parts[0].Log) != 0 {
		t.Errorf("with the firmware's logs the alarm is %+v", got.Alarm)
	}
}
