// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

const hotRule = `"when":{"past":"gpu{i}.temp0.upper-critical"},"for":"30s","health":{"of":"gpu{i}","is":"critical"},` +
	`"log":[{"in":"events","entry":"hot","clear":"cool","standing":true}],"set":[{"at":"/redfish/v1#/Name","to":1.50}]`

func TestAlarmActs(t *testing.T) {
	hot := platform.Alarm{When: platform.AlarmCause{Past: "gpu{i}.temp0.upper-critical"}, For: platform.Span(30 * time.Second),
		Health: &platform.AlarmHealth{Of: "gpu{i}", Is: "critical"},
		Log:    []platform.AlarmLog{{In: "events", Entry: "hot", Clear: "cool", Standing: true}},
		Set:    []platform.AlarmSet{{At: "/redfish/v1#/Name", To: platform.AlarmValue{RawMessage: json.RawMessage(`1.50`)}}}}
	var acts []machine.Act
	h := handler(secret, operator.Backend{ReadGuard: time.Minute, AlarmAct: func(a machine.Act) error {
		acts = append(acts, a)
		return nil
	}})
	for _, c := range []struct {
		path, body string
		want       machine.Act // nil for a body that is refused
	}{
		{"alarms/set", `{"name":"hot",` + hotRule + `}`, machine.SetAlarm{Name: "hot", Alarm: hot}},
		{"alarms/set", `{"name":"quiet","when":{"key":"host.power","is":"off"},"log":[],"enabled":false}`,
			machine.SetAlarm{Name: "quiet", Alarm: platform.Alarm{When: platform.AlarmCause{Key: "host.power", Is: "off"},
				Log: []platform.AlarmLog{}, Enabled: new(false)}}},
		{"alarms/clear", `{"name":"hot"}`, machine.ClearAlarm{Name: "hot"}},
		{"alarms/enable", `{"name":"hot","enabled":false}`, machine.EnableAlarm{Name: "hot"}},
		{"alarms/enable", `{"all":true,"enabled":true}`, machine.EnableAlarm{On: true}},
		{"limits/set", `{"signal":"gpu1.temp0","limit":"upper-critical","number":"85"}`,
			machine.SetThresholds{Signal: "gpu1.temp0", Numbers: map[string]string{"upper-critical": "85"}}},
		{"limits/clear", `{"signal":"gpu1.temp0","limit":"upper-critical"}`, machine.ClearThresholds{Signal: "gpu1.temp0",
			Limit: "upper-critical"}},
		{"limits/clear", `{"signal":"gpu1.temp0"}`, machine.ClearThresholds{Signal: "gpu1.temp0"}},
		{"limits/set", `{"signal":"gpu1.temp0","limit":"upper-critical"}`, nil},
		{"limits/set", `{"signal":"gpu1.temp0","limit":"upper-critical","number":""}`, nil},
		{"limits/clear", `{}`, nil},
		{"alarms/set", `{"name":"hot","log":[]}`, nil},
		{"alarms/set", `{"name":"hot","when":{"key":"host.power","is":"off"},"for":"soon","log":[]}`, nil},
		{"alarms/set", `{"name":"hot","when":{"key":"host.power","is":"off"},"set":[{"at":"/a#/b","to":{"c":1}}]}`, nil},
		{"alarms/set", `{"name":"hot","when":{"key":"host.power"},"set":[{"at":"/a#/b","to":null}]}`, nil},
		{"alarms/clear", `{}`, nil},
		{"alarms/enable", `{"enabled":true}`, nil},
		{"alarms/enable", `{"name":"hot","all":true,"enabled":true}`, nil},
		{"alarms/enable", `{"all":false,"enabled":true}`, nil},
	} {
		acts = nil
		w := send(h, "POST", "/admin/v1/"+c.path, c.body)
		if c.want == nil {
			if w.Code != 400 || operator.Reason(w.Code, w.Body.Bytes()) != "bad-body" || acts != nil {
				t.Errorf("%s %s answers %s and does %v, want bad-body", c.path, c.body, w.Body, acts)
			}
			continue
		}
		if w.Code != 204 || !reflect.DeepEqual(acts, []machine.Act{c.want}) {
			t.Errorf("%s %s answers %d and does %+v, want %+v", c.path, c.body, w.Code, acts, c.want)
		}
	}
}

// An alarm is read by its name at the path beside those of the acts, so none may have the name of an act.
func TestNoAlarmIsAnAct(t *testing.T) {
	n := 0
	for _, r := range registered(t) {
		if name, of := strings.CutPrefix(r.Path, "/admin/v1/alarms/"); of && r.Method == http.MethodPost {
			n++
			err := (&platform.Hardware{}).CheckAlarm(name, platform.Alarm{})
			if _, why := platform.AlarmRefusal(err); !strings.Contains(why, name) {
				t.Errorf("an alarm may be named %s: %v", name, err)
			}
		}
	}
	if n != 3 {
		t.Errorf("%d acts on alarms, want 3", n)
	}
}

// A token that may only read is never told a value that a key which may hold a secret has, or has to have.
func TestReaderOfAlarms(t *testing.T) {
	kept := func(key, is string) bodies.Alarm {
		return operator.AlarmOf(machine.Alarm{Name: "x", Alarm: platform.Alarm{When: platform.AlarmCause{Key: key, Is: is}}})
	}
	for key, told := range map[string]bool{"host.setting.Password": false, "{c*}.staged.Password": false,
		"host.{w*}.Password": false, "host.media.cd": false, "gpu{i}.fw.active": true, "host.power": true} {
		b := operator.Backend{Alarms: func(string) []bodies.Alarm { return []bodies.Alarm{kept(key, "marked")} }}
		if got := asReader(operator.Handler(twoReaders, b), "/admin/v1/alarms").Body.String(); strings.Contains(got,
			"marked") != told || strings.Contains(got, `"is":"withheld"`) == told {
			t.Errorf("of %s a reader is told %s", key, got)
		}
		if got := send(handler(secret, b), "GET", "/admin/v1/alarms", "").Body.String(); !strings.Contains(got, "marked") {
			t.Errorf("of %s the admin is told %s", key, got)
		}
	}
	own := []bodies.MachineValue{{Key: "a:x", Value: new("marked")}}
	if got := operator.ValuesFor(t.Context(), own); got[0].Value != nil || got[0].Validity != operator.Withheld {
		t.Errorf("an operator's alarm in the state is told: %+v", got)
	}
}

// A refusal says where in the alarm it is, and never more than words of its own.
func TestAlarmRefused(t *testing.T) {
	var refuse error
	h := handler(secret, operator.Backend{ReadGuard: time.Minute, AlarmAct: func(machine.Act) error { return refuse }})
	for _, c := range []struct{ at, why, want string }{
		{"/set/0/at", "a place that no capture has", `{"reason":"invalid","at":"/set/0/at","why":"a place that no capture has"}`},
		{`/"marked"`, "marked\nwhy", `{"reason":"invalid"}`},
	} {
		refuse = operator.AtAlarm(c.at, c.why, operator.Invalid("invalid"))
		w := send(h, "POST", "/admin/v1/alarms/set", `{"name":"hot",`+hotRule+`}`)
		if w.Code != 400 || w.Body.String() != c.want+"\n" || operator.Reason(w.Code, w.Body.Bytes()) != "invalid" {
			t.Errorf("the refusal is %d %s, want %s", w.Code, w.Body, c.want)
		}
	}
}

func TestAlarmReads(t *testing.T) {
	at, staged := time.Unix(1, 0).UTC(), "marked"
	hot := operator.AlarmOf(machine.Alarm{Name: "hot", Own: true, Given: true, Alarm: platform.Alarm{
		When: platform.AlarmCause{Key: "host.power", Is: "off"}, For: platform.Span(time.Second), Log: []platform.AlarmLog{}}})
	hot.Parts = []bodies.AlarmPart{{Key: "gpu1.temp0", Owner: "gpu1", Stands: true, Since: &at, Value: new("95")},
		{Key: "host.setting.Password", Stands: true, Since: &at, Value: &staged}, {Key: "f:gpu1.absent"}}
	set := operator.AlarmOf(machine.Alarm{Name: "set", Given: true})
	b := operator.Backend{Alarms: func(name string) []bodies.Alarm {
		switch name {
		case "":
			return []bodies.Alarm{hot, set}
		case "hot":
			return []bodies.Alarm{hot}
		}
		return nil
	}}
	const rule = `"when":{"key":"host.power","is":"off"},"for":"1s","log":[],"enabled":true`
	want := `{"name":"hot",` + rule + `,"of":"platform","changed":true,"parts":[` +
		`{"key":"gpu1.temp0","owner":"gpu1","stands":true,"since":"1970-01-01T00:00:01Z","value":"95"},` +
		`{"key":"host.setting.Password","stands":true,"since":"1970-01-01T00:00:01Z"},{"key":"f:gpu1.absent","stands":false}]}`
	h := operator.Handler(twoReaders, b)
	if got := strings.TrimSpace(asReader(h, "/admin/v1/alarms/hot").Body.String()); got != want {
		t.Errorf("a token that may only read gets\n%s, want\n%s", got, want)
	}
	h = handler(secret, b)
	all := send(h, "GET", "/admin/v1/alarms", "").Body.String()
	var rows []struct{ Name, Of string }
	testkit.Must(t, json.Unmarshal([]byte(all), &rows))
	if len(rows) != 2 || rows[1].Of != "operator" || !strings.Contains(all, `"value":"marked"`) {
		t.Errorf("the admin gets %s", all)
	}
	if w := send(h, "GET", "/admin/v1/alarms/none", ""); w.Code != 404 || w.Body.Len() != 0 {
		t.Errorf("an alarm that is none answers %d %s", w.Code, w.Body)
	}
	if w := send(h, "POST", "/admin/v1/alarms/hot", ""); w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Errorf("a POST to an alarm answers %d, allowing %q", w.Code, w.Header().Get("Allow"))
	}
}

func asReader(h http.Handler, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer "+reading)
	return serve(h, r)
}
