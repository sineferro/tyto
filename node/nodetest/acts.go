// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/operator"
)

// BootTime is how long the BMC of the node that c starts boots.
func (c Rig) BootTime(t *testing.T) time.Duration {
	t.Helper()
	pl, err := admitted.PlatformIn(c.Roost, c.Platform, c.Bundle)
	testkit.Must(t, err)
	return generate.BootTime(&pl.Hardware, "bmc")
}

// NowOf is the time of the node's clock.
func NowOf(t *testing.T, n Served) time.Time {
	t.Helper()
	var got struct{ Now time.Time }
	testkit.Must(t, json.Unmarshal([]byte(AdminWant(t, n, 200, "GET", "/admin/v1/clock", "")), &got))
	return got.Now
}

// FaultsCleared clears every protocol fault.
func FaultsCleared(t *testing.T, n Served) {
	t.Helper()
	AdminWant(t, n, 204, "POST", FaultsAt+"/clear", `{"all":true}`)
}

// WantFaultsApplied checks how often each fault listed applied.
func WantFaultsApplied(t *testing.T, n Served, what string, want ...int) {
	t.Helper()
	var rows []operator.Fault
	testkit.Must(t, json.Unmarshal([]byte(AdminWant(t, n, 200, "GET", FaultsAt, "")), &rows))
	if len(rows) != len(want) {
		t.Fatalf("%s: %d faults are listed, want %d", what, len(rows), len(want))
	}
	for i, r := range rows {
		if r.Applied != want[i] {
			t.Errorf("%s: fault %d applied %d times, want %d", what, r.ID, r.Applied, want[i])
		}
	}
}

// IPMISet sets the IPMI surface of the node's BMC to state and checks what the act answers.
func IPMISet(t *testing.T, n Served, state string, want int, because ...string) {
	t.Helper()
	body := `{"controller":"bmc","surface":"ipmi","state":"` + state + `"}`
	AdminWant(t, n, want, "POST", "/admin/v1/surface/set", body, because...)
}

// WantIPMI checks the state of the IPMI surface, and what status says began it.
func WantIPMI(t *testing.T, n Served, what, state, by string, trigger int) {
	t.Helper()
	for _, row := range SurfaceRows(t, n) {
		if row.Surface != "ipmi" {
			continue
		}
		if row.State != state || row.By != by || by == "trigger" && (row.Trigger == nil || *row.Trigger != trigger) {
			t.Errorf("%s: the IPMI surface is %+v, want it %s by %q %d", what, row, state, by, trigger)
		}
		return
	}
	t.Errorf("%s: status lists no IPMI surface", what)
}

// CardPulled takes the counted machine's card out.
func CardPulled(t *testing.T, n Served) {
	t.Helper()
	Operated(t, n, "remove", `{"component":"card1"}`)
}

// CardReseated puts the counted machine's card back.
func CardReseated(t *testing.T, n Served) {
	t.Helper()
	Operated(t, n, "reseat", `{"component":"card1"}`)
}

// HostWrites has the host write text to its console.
func HostWrites(t *testing.T, n Served, text string) {
	t.Helper()
	b, err := json.Marshal(map[string]string{"computer": "host", "text": text})
	testkit.Must(t, err)
	Operated(t, n, "console-write", string(b))
}

// TokenStatus is the status of a read in the Redfish session of the token.
func TokenStatus(t *testing.T, n Served, token string) int {
	t.Helper()
	code, _ := GetWith(t, n.RedfishAddr().String(), SystemsAt, token)
	return code
}

// ReadsAs is the status of a read with the account's credentials.
func (r *Replay) ReadsAs(t *testing.T, a controller.Account) int {
	t.Helper()
	as := *r
	as.Account = a
	return as.Fetch(t, "GET", SystemsAt).Status
}

// Enrolled makes the account over Redfish.
func (r *Replay) Enrolled(t *testing.T, a controller.Account) {
	t.Helper()
	body := fmt.Sprintf(`{"UserName":%q,"Password":%q,"RoleId":%q}`, a.UserName, a.Password, a.RoleID)
	if got := r.Fetch(t, "POST", AccountsPath, body); got.Status != 201 {
		t.Fatalf("the create of %s = %d", a.UserName, got.Status)
	}
}

// WithPassword is the account with another password.
func WithPassword(a controller.Account, password string) controller.Account {
	a.Password = password
	return a
}

// ResetAs has a client reset the system, by a reset of kind.
func ResetAs(t *testing.T, r Replayed, kind string) {
	t.Helper()
	if got := r.replay().Fetch(t, "POST", SystemReset, `{"ResetType":"`+kind+`"}`); got.Status/100 != 2 {
		t.Fatalf("%s = %d %s", kind, got.Status, got.Body)
	}
}

// SetsNTP turns the stored machine's NTP on or off.
func SetsNTP(t *testing.T, r Replayed, on string) {
	t.Helper()
	got := r.replay().Fetch(t, "PATCH", ProtocolsPath, `{"NTP":{"ProtocolEnabled":`+on+`}}`)
	if got.Status/100 != 2 {
		t.Fatalf("NTP set to %s = %d %s", on, got.Status, got.Body)
	}
}

// ShownText is the text that Redfish shows at a property.
func ShownText(t *testing.T, r Replayed, path, pointer string) string {
	t.Helper()
	text, err := strconv.Unquote(ServedLiteral(t, r, path, pointer))
	if err != nil {
		t.Fatalf("%s#%s: %v", path, pointer, err)
	}
	return text
}

// ManagerTime is the manager's DateTime.
func ManagerTime(t *testing.T, r Replayed) string {
	t.Helper()
	return strings.Trim(ServedLiteral(t, r, TheManager, "/DateTime"), `"`)
}

// WantShown checks a text that Redfish shows.
func WantShown(t *testing.T, what string, r Replayed, path, pointer, want string) {
	t.Helper()
	if got := ServedLiteral(t, r, path, pointer); got != `"`+want+`"` {
		t.Errorf("%s, %s shows %s at %s, want %s", what, path, got, pointer, want)
	}
}

// WantDate checks the Date of an answer.
func WantDate(t *testing.T, what string, got *wire.Response, want time.Time) {
	t.Helper()
	if date, n := wire.Get(got.Headers, "Date"); date != want.UTC().Format(http.TimeFormat) {
		t.Errorf("%s is dated %s, %v, want %v", what, date, n, want)
	}
}

// ShownEntry is an entry of the log as Redfish shows it.
type ShownEntry struct {
	ID                                                               string `json:"Id"`
	Created                                                          time.Time
	EntryType, Severity, Message, GeneratorID, SensorType, EntryCode string
	MessageID, OemSensorType                                         string
	SensorNumber                                                     int
}

// ShownEntries are those of the log, in the order of its collection.
func ShownEntries(t *testing.T, r Replayed) []ShownEntry {
	t.Helper()
	var coll struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	testkit.Must(t, json.Unmarshal(r.replay().Fetch(t, "GET", EventsAt).Body, &coll))
	var out []ShownEntry
	for _, m := range coll.Members {
		got := r.replay().Fetch(t, "GET", m.ID)
		var e ShownEntry
		if got.Status != 200 || json.Unmarshal(got.Body, &e) != nil {
			t.Fatalf("GET %s = %d %s", m.ID, got.Status, got.Body)
		}
		out = append(out, e)
	}
	return out
}
