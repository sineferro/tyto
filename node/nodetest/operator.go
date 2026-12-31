// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// AdvancedBy asks the operator to advance the node clock by the duration given.
func AdvancedBy(t *testing.T, n Served, by string) {
	t.Helper()
	AdminWant(t, n, 200, "POST", "/admin/v1/clock/advance", fmt.Sprintf(`{"by":%q}`, by))
}

// AdvanceLater asks n's operator to advance its clock by the duration given, and gives the status it answered: 0 for
// none.
func AdvanceLater(n Served, by string) <-chan int {
	got := make(chan int, 1)
	go func() {
		code, _, _ := AdminSent(n, "POST", "/admin/v1/clock/advance", `{"by":"`+by+`"}`)
		got <- code
	}()
	return got
}

// LevelLater asks n's operator to move it to bundle, and gives the status it answered: 0 for none.
func LevelLater(n Served, bundle string) <-chan int {
	got := make(chan int, 1)
	go func() {
		code, _, _ := AdminSent(n, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
		got <- code
	}()
	return got
}

// ListedRows are the source rows n's status lists, each as its from and its value, by name.
func ListedRows(t *testing.T, n Served) map[string][2]string {
	t.Helper()
	var rows []struct {
		Name, From string
		Value      any
	}
	if err := json.Unmarshal(StatusBlock(t, n)["source"], &rows); err != nil {
		t.Fatal(err)
	}
	out := map[string][2]string{}
	for _, r := range rows {
		out[r.Name] = [2]string{r.From, fmt.Sprint(r.Value)}
	}
	return out
}

// ScaleAct is the operator's body setting the node clock's scale to f.
func ScaleAct(f int) string { return fmt.Sprintf(`{"scale":%d}`, f) }

// ScaleOf is the scale of the node clock, as the operator reads it.
func ScaleOf(t *testing.T, n Served) float64 {
	t.Helper()
	var got struct{ Scale float64 }
	testkit.Must(t, json.Unmarshal([]byte(AdminWant(t, n, 200, "GET", "/admin/v1/clock", "")), &got))
	return got.Scale
}

// Scheduled adds an entry for act with body, due after, and gives its id.
func Scheduled(t *testing.T, n Served, after, act, body string) int {
	t.Helper()
	return ScheduledAs(t, n, 200, after, act, body)
}

// ScheduledAs is Scheduled where the API is expected to answer want, and as because where a refusal's word is given; the id
// is 0 for any but 200.
func ScheduledAs(t *testing.T, n Served, want int, after, act, body string, because ...string) int {
	t.Helper()
	got := AdminWant(t, n, want, "POST", "/admin/v1/schedule/add",
		fmt.Sprintf(`{"after":%q,"act":%q,"body":%s}`, after, act, body), because...)
	var added struct {
		ID int `json:"id"`
	}
	if want == 200 {
		testkit.Must(t, json.Unmarshal([]byte(got), &added))
	}
	return added.ID
}

// ScheduleOf is the node's schedule as the operator API lists it.
func ScheduleOf(t *testing.T, n Served) bodies.Schedule {
	t.Helper()
	var got bodies.Schedule
	testkit.Must(t, json.Unmarshal([]byte(AdminWant(t, n, 200, "GET", "/admin/v1/schedule", "")), &got))
	return got
}

// SlotOf is the entry id of the node's schedule.
func SlotOf(t *testing.T, n Served, id int) bodies.ScheduleEntry {
	t.Helper()
	for _, e := range ScheduleOf(t, n).Entries {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("the schedule holds no entry %d", id)
	return bodies.ScheduleEntry{}
}

// SnapshotOf is the node's snapshot as the operator API serves it.
func SnapshotOf(t *testing.T, n Served) string {
	t.Helper()
	code, body := AdminSend(t, n, "GET", "/admin/v1/snapshot", "")
	if code != 200 {
		t.Fatalf("GET snapshot = %d %s", code, body)
	}
	return body
}

// SurfaceRows are the surfaces status lists, none where it lists none.
func SurfaceRows(t *testing.T, n Served) []operator.Surface {
	t.Helper()
	var doc struct{ Surfaces []operator.Surface }
	testkit.Must(t, json.Unmarshal([]byte(AdminWant(t, n, 200, "GET", "/admin/v1/status", "")), &doc))
	return doc.Surfaces
}

// SurfaceSet sets the BMC's Redfish surface to state, for end where it is not empty, and gives the status the act answered.
func SurfaceSet(t *testing.T, n Served, state, end string) int {
	t.Helper()
	body := `{"controller":"bmc","surface":"redfish","state":"` + state + `"`
	if end != "" {
		body += `,"for":"` + end + `"`
	}
	code, _ := AdminSend(t, n, "POST", "/admin/v1/surface/set", body+"}")
	return code
}

// UnmodelledOf is the node's unmodelled writes and their overflow, as status lists them.
func UnmodelledOf(t *testing.T, n Served) ([]controller.UnmodelledWrite, int) {
	t.Helper()
	block := StatusBlock(t, n)
	var rows []controller.UnmodelledWrite
	var over int
	if raw, ok := block["unmodelledWrite"]; ok {
		if err := json.Unmarshal(raw, &rows); err != nil {
			t.Fatalf("unmodelledWrite %s: %v", raw, err)
		}
	}
	if raw, ok := block["unmodelledUnlisted"]; ok {
		if err := json.Unmarshal(raw, &over); err != nil {
			t.Fatal(err)
		}
	}
	return rows, over
}

// WantSet sets the BMC's Redfish surface to state, for end where it is not empty, and fails unless it is taken.
func WantSet(t *testing.T, n Served, state, end string) {
	t.Helper()
	if code := SurfaceSet(t, n, state, end); code != 204 {
		t.Fatalf("setting the surface to %s for %q = %d, want 204", state, end, code)
	}
}

// WantState fails unless status lists the BMC's Redfish surface alone, in state, and gives its row.
func WantState(t *testing.T, n Served, state string) operator.Surface {
	t.Helper()
	rows := SurfaceRows(t, n)
	if len(rows) != 1 || rows[0].State != state || rows[0].Controller != "bmc" || rows[0].Surface != "redfish" {
		t.Fatalf("status lists surfaces %+v, want the BMC's Redfish surface %s", rows, state)
	}
	return rows[0]
}

// Operated asks the node's operator API for act with body, which must answer 204.
func Operated(t *testing.T, n Served, act, body string) {
	t.Helper()
	if code, got := AdminSend(t, n, "POST", "/admin/v1/machine/"+act, body); code != 204 {
		t.Fatalf("POST %s %s = %d %s, want 204", act, body, code, got)
	}
}

// Accounted is how many requests n logged or counted as dropped: what no life change may lose unsaid.
func Accounted(t *testing.T, n Served) int {
	t.Helper()
	var dropped int
	if raw, ok := StatusBlock(t, n)["requestsDropped"]; ok && json.Unmarshal(raw, &dropped) != nil {
		t.Fatalf("requestsDropped %s", raw)
	}
	return len(RequestsAt(t, n)) + dropped
}

// LoginToken is the token of a session made on n.
func LoginToken(t *testing.T, n Served) string {
	t.Helper()
	token, _ := Login(t, n)
	return token
}

// Restarted checks that n listed one panic in unit and lost the session token held, as after an AC restore.
func Restarted(t *testing.T, n interface {
	Served
	Validity() operator.Validity
}, unit, token string) {
	t.Helper()
	addr := n.RedfishAddr().String()
	ServingAgain(t, addr)
	RefusedWith(t, n, "after the restart", token)
	ReadsWith(t, n, "a session made after the restart", LoginToken(t, n))
	f := n.Validity().Failures
	if len(f) != 1 || f[0].Unit != unit || f[0].Marker != "crash-1" {
		t.Errorf("failures %+v, want one panic in the %s", f, unit)
	}
}

// FailuresAt are the failures the operator listener at addr lists, nil when it lists none.
func FailuresAt(t *testing.T, addr string) []operator.Failure {
	t.Helper()
	raw, ok := StatusBlock(t, TCPAdmin(addr))["failures"]
	if !ok {
		return nil
	}
	var fs []operator.Failure
	if err := json.Unmarshal(raw, &fs); err != nil {
		t.Fatal(err)
	}
	return fs
}
