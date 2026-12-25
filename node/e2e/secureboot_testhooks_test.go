// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/node/nodetest"
)

const (
	secureBoot = cardSystem + "/SecureBoot"
	pkCerts    = secureBoot + "/SecureBootDatabases/PK/Certificates"
	dbCerts    = secureBoot + "/SecureBootDatabases/db/Certificates"
	cardTasks  = "/redfish/v1/TaskService/Tasks/"
)

// secured is a card whose Secure Boot a client sets up.
type secured struct{ *replay }

// send makes a request, which is to be answered with status, and lets a minute pass, in which a computer restarts.
func (s secured) send(t *testing.T, method, path, body string, status int) string {
	t.Helper()
	got := s.Fetch(t, method, path, body)
	if got.Status != status {
		t.Fatalf("%s %s = %d %s, want %d", method, path, got.Status, got.Body, status)
	}
	s.clk.Advance(time.Minute)
	return string(got.Body)
}

func (s secured) restart(t *testing.T) {
	t.Helper()
	s.send(t, "POST", cardSystem+"/Actions/ComputerSystem.Reset", `{"ResetType":"ForceRestart"}`, 204)
}

// shows fails unless the resource says that the next boot is a secure one as enable does, that this one is as now does, and
// the mode.
func (s secured) shows(t *testing.T, when, enable, now, mode string) {
	t.Helper()
	for at, want := range map[string]string{"/SecureBootEnable": enable, "/SecureBootCurrentBoot": `"` + now + `"`,
		"/SecureBootMode": `"` + mode + `"`} {
		if got := servedLiteral(t, s.replay, secureBoot, at); got != want {
			t.Errorf("%s: %s is %s, want %s", when, at, got, want)
		}
	}
}

// enrolls posts a certificate as the platform key and gives the id of the Task it is answered with.
func (s secured) enrolls(t *testing.T) string {
	t.Helper()
	var task struct{ ID, Name, TaskState string }
	body := s.send(t, "POST", pkCerts, certBody(t, "Platform"), 202)
	if err := json.Unmarshal([]byte(body), &task); err != nil || task.ID == "" || task.TaskState != "Running" ||
		!strings.HasPrefix(task.Name, "Certificate Enrollment") {
		t.Fatalf("the certificate is answered with %s, want a Task that runs", body)
	}
	return task.ID
}

// ends waits for the Task to end, as the controller follows the machine, and fails unless that is in state.
func (s secured) ends(t *testing.T, id, state string) {
	t.Helper()
	got, _, ended := taskRead(t, s.replay, cardTasks+id)
	for ; !ended; got, _, ended = taskRead(t, s.replay, cardTasks+id) {
		nodetest.Within(t, moves)
	}
	if got != state {
		t.Errorf("the Task ended as %s, want %s", got, state)
	}
}

func certBody(t *testing.T, name string) string {
	t.Helper()
	cert, _ := pemOf(t, name)
	b, err := json.Marshal(map[string]string{"CertificateString": cert, "CertificateType": "PEM"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A client enrolls a platform key and enables Secure Boot, which is in effect after the resets that each of them takes, and in no
// boot without a key. The certificates outlive a reset of the controller, its factory default and a snapshot.
func TestSecureBoot(t *testing.T) {
	watchMoves(t)
	s := secured{firstModelled(t, machines.Named(t, "card"))}
	s.shows(t, "as captured", "false", "Disabled", "SetupMode")
	id := s.enrolls(t)
	s.send(t, "POST", pkCerts, certBody(t, "Second"), 400)
	if state, _, ended := taskRead(t, s.replay, cardTasks+id); state != "Running" || ended {
		t.Errorf("before the restart the Task is %s, want it running", state)
	}
	s.shows(t, "with a key posted", "false", "Disabled", "SetupMode")
	s.restart(t)
	s.ends(t, id, "Completed")
	s.shows(t, "with a key enrolled", "false", "Disabled", "UserMode")
	s.send(t, "PATCH", secureBoot, `{"SecureBootEnable":true}`, 204)
	s.shows(t, "once enabled", "true", "Disabled", "UserMode")
	s.restart(t)
	s.shows(t, "after one reset", "true", "Disabled", "UserMode")
	s.restart(t)
	s.shows(t, "after the last", "true", "Enabled", "UserMode")
	snap := adminWant(t, s.n, 200, "GET", "/admin/v1/snapshot", "")

	s.send(t, "DELETE", pkCerts+"/1", "", 204)
	s.shows(t, "with the key deleted", "true", "Enabled", "UserMode")
	s.restart(t)
	s.shows(t, "started without a key", "true", "Disabled", "SetupMode")

	adminWant(t, s.n, 204, "POST", "/admin/v1/restore", snap)
	for _, act := range []string{"reset", "factory-default"} {
		adminWant(t, s.n, 204, "POST", "/admin/v1/controller/"+act, `{"controller":"bmc"}`)
		s.clk.Advance(time.Minute)
	}
	s.shows(t, "restored, and the controller reset", "true", "Enabled", "UserMode")
	if got := servedLiteral(t, s.replay, pkCerts+"/1", "/Subject/CommonName"); got != `"Platform"` {
		t.Errorf("the platform key is of %s, want the one that was posted", got)
	}
}

// Secure Boot enabled with no platform key waits for one, and the Task of a key that is deleted before it is enrolled ends in an
// exception. One that replaces a key still in effect waits for nothing.
func TestSecureBootWithoutKey(t *testing.T) {
	watchMoves(t)
	s := secured{firstModelled(t, machines.Named(t, "card"))}
	s.send(t, "PATCH", secureBoot, `{"SecureBootEnable":true}`, 204)
	s.restart(t)
	s.restart(t)
	s.shows(t, "enabled with no key", "true", "Disabled", "SetupMode")
	id := s.enrolls(t)
	s.send(t, "DELETE", pkCerts+"/1", "", 204)
	s.ends(t, id, "Exception")
	id = s.enrolls(t)
	s.restart(t)
	s.ends(t, id, "Completed")
	s.shows(t, "with a key", "true", "Enabled", "UserMode")

	s.send(t, "DELETE", pkCerts+"/2", "", 204)
	if got := s.send(t, "POST", pkCerts, certBody(t, "Next"), 202); !strings.Contains(got, `"TaskState":"Completed"`) {
		t.Errorf("a key posted while the last is in effect is answered with %s, want a Task that is completed", got)
	}
	s.restart(t)
	s.shows(t, "with the key replaced before a restart", "true", "Enabled", "UserMode")
}

// twoKeys is a card whose collection holds two platform keys and sets SecureBootEnable by them.
func twoKeys(t *testing.T) secured {
	t.Helper()
	watchMoves(t)
	return secured{firstModelled(t, machines.CraftedNamed(t, "card", machines.Replace(cardSet,
		"most: 1\n        choice: card.platform-key", "most: 2\n        choice: card.secure-boot")))}
}

// A choice stays with a collection that holds any certificate, and its resets are not counted anew by a second, which waits by
// the Task of the first. Once it is in effect a further one asks nothing of the part, which may be out.
func TestCertificateChoiceKept(t *testing.T) {
	s := twoKeys(t)
	id := s.enrolls(t)
	s.restart(t)
	if second := s.enrolls(t); second != id {
		t.Errorf("the second certificate waits by Task %s, want the first's, %s", second, id)
	}
	s.restart(t)
	s.ends(t, id, "Completed")
	s.send(t, "DELETE", pkCerts+"/1", "", 204)
	if got := servedLiteral(t, s.replay, secureBoot, "/SecureBootEnable"); got != "true" {
		t.Errorf("with one of two certificates deleted the choice is %s, want it still true", got)
	}
	adminWant(t, s.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"card"}`)
	s.send(t, "POST", pkCerts, certBody(t, "Third"), 202)
}

// An operator who sets the choice back leaves the certificates, and the next one that is posted sets it again: before it was in
// effect, and while it still is.
func TestCertificateChoiceOfOperator(t *testing.T) {
	for _, inEffect := range []bool{false, true} {
		s := twoKeys(t)
		id := s.enrolls(t)
		state := "Exception"
		if inEffect {
			s.restart(t)
			s.restart(t)
			state = "Completed"
		}
		adminWant(t, s.n, 204, "POST", "/admin/v1/machine/choose",
			`{"component":"card","choice":"secure-boot","slot":"pending","value":"false"}`)
		s.ends(t, id, state)
		if got := servedLiteral(t, s.replay, pkCerts, "/Members@odata.count"); got != "1" {
			t.Errorf("in effect %v: the collection holds %s certificates, want the one posted", inEffect, got)
		}
		if got := servedLiteral(t, s.replay, secureBoot, "/SecureBootEnable"); got != "false" {
			t.Errorf("in effect %v: the choice is %s, want it as the operator set it", inEffect, got)
		}
		s.send(t, "POST", pkCerts, certBody(t, "Second"), 202)
		s.restart(t)
		s.restart(t)
		if got := servedLiteral(t, s.replay, secureBoot, "/SecureBootEnable"); got != "true" {
			t.Errorf("in effect %v: after a second certificate the choice is %s, want true", inEffect, got)
		}
	}
}

// The Task of a certificate and an update under way are apart.
func TestCertificateBesideUpdate(t *testing.T) {
	h := holdImage(t, imageOS)
	s := secured{cardLinked(t)}
	id := s.enrolls(t)
	loc := s.started(t, h)
	s.restart(t)
	s.ends(t, id, "Completed")
	h.free()
	for updatesOf(t, s.replay).Runs[0].Phase != update.PhaseApply {
		nodetest.Within(t, moves)
	}
	if state, _, _ := taskRead(t, s.replay, loc); state != "Completed" {
		t.Errorf("the update's Task is %s, want it completed", state)
	}
}

// Where Tasks show their requests and have monitors, the Task of a certificate has a monitor and says that its request is hidden.
func TestCertificateTaskHidesItsRequest(t *testing.T) {
	watchMoves(t)
	s := secured{firstModelled(t, machines.CraftedNamed(t, "card", machines.Replace(cardSet,
		"      completes: transferred\n",
		"      completes: transferred\n      payload: shown\n      monitors: /redfish/v1/TaskMonitors\n")))}
	id := s.enrolls(t)
	task := string(s.Fetch(t, "GET", cardTasks+id, "").Body)
	if !strings.Contains(task, `"HidePayload":true`) || strings.Contains(task, `"Payload"`) {
		t.Errorf("the Task is %s, want its request hidden", task)
	}
	s.send(t, "GET", "/redfish/v1/TaskMonitors/"+id, "", 202)
	s.restart(t)
	s.ends(t, id, "Completed")
	s.send(t, "GET", "/redfish/v1/TaskMonitors/"+id, "", 204)
}

// What makes the controller start again leaves the certificates and loses their Tasks, and a loss of power is a reset of the
// computer too.
func TestCertificatesOverRestarts(t *testing.T) {
	t.Parallel()
	for act, c := range map[string]struct{ body, mode string }{
		"controller/reset": {`{"controller":"bmc"}`, "SetupMode"}, "machine/ac-cycle": {`{"computer":"host"}`, "UserMode"}} {
		s := secured{firstModelled(t, machines.Named(t, "card"))}
		id := s.enrolls(t)
		adminWant(t, s.n, 204, "POST", "/admin/v1/"+act, c.body)
		s.clk.Advance(5 * time.Minute)
		s.shows(t, "after "+act, "false", "Disabled", c.mode)
		s.send(t, "GET", cardTasks+id, "", 404)
		s.send(t, "GET", pkCerts+"/1", "", 200)
		s.restart(t)
		s.shows(t, "restarted after "+act, "false", "Disabled", "UserMode")
	}
}

// A level whose set does not take certificates is not moved to while the controller holds one that a client added.
func TestCertificatesOverLevels(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "card")
	to := admitted.To(machines.Crafted(t, machines.Cut(cardSet, "  certificates:\n", "  machine-acts:\n")),
		admission.Request{Platform: "card"})
	cfg.Level = func(string) (*admission.Resolved, error) { return to("b1") }
	s := secured{modelServed(t, cfg)}
	s.send(t, "POST", dbCerts, certBody(t, "First"), 201)
	adminWant(t, s.n, 409, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	s.send(t, "DELETE", dbCerts+"/1", "", 204)
	adminWant(t, s.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
}

// A collection with no Task answers with the certificate, and a query of the collection reads what it holds.
func TestCertificateQueried(t *testing.T) {
	t.Parallel()
	s := secured{firstModelled(t, machines.CraftedNamed(t, "card", machines.Replace("families/plain.yaml", "defaults:\n",
		"defaults:\n  queries: {expand: {\"\": {value: {levels: 1}, from: manual}}}\n")))}
	s.send(t, "POST", dbCerts, certBody(t, "First"), 201)
	s.send(t, "POST", dbCerts, certBody(t, "Second"), 201)
	got := s.send(t, "GET", dbCerts+"?$expand=.", "", 200)
	if !strings.Contains(got, `"First"`) || !strings.Contains(got, `"Second"`) {
		t.Errorf("the collection expanded reads %s, want both certificates", got)
	}
	if got := servedLiteral(t, s.replay, pkCerts, "/Members@odata.count"); got != "0" {
		t.Errorf("the platform key's collection holds %s, want none of another's", got)
	}
	s.shows(t, "with other certificates", "false", "Disabled", "SetupMode")
}
