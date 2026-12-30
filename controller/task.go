// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish/dmtf"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller/update"
)

type taskMessage struct {
	MessageID   string   `json:"MessageId"`
	Message     string   `json:"Message,omitempty"`
	MessageArgs []string `json:"MessageArgs,omitzero"` // none, where a message is known to have none, is a list of none
	Severity    string   `json:"Severity"`
}

// says is what is known of the message id that a Task shows: what the service has of it, else, for one that the family refuses a
// write with, what that refusal says.
func (s *Sim) says(id string) update.Said {
	known, ok := s.writeRules.Update.Says[id]
	name, family := strings.CutPrefix(id, s.errs.MessageID.V)
	if m, base := dmtf.BaseMessage(name); !ok && family && base && places(m.Text) == 0 {
		return update.Said{Text: m.Text, Args: []string{}}
	}
	return known
}

// taskView is t as a client of the update service reads it, at path.
func (s *Sim) taskView(t update.Task, path string) []byte {
	state, status, severity, percent := "Completed", "OK", "OK", 100
	switch {
	case t.Running:
		state, percent = cmp.Or(t.State, "Running"), t.Percent
	case t.Exception:
		state, status, severity = "Exception", "Critical", "Critical"
		percent = t.Percent
	}
	msgs := make([]taskMessage, len(t.Messages))
	for i, m := range t.Messages {
		msgs[i] = taskMessage{m, s.says(m).Text, s.says(m).Args, severity}
	}
	var hides *bool
	var payload *update.Payload
	if rule := s.writeRules.Update.Payload; rule != "" {
		if rule == platform.PayloadShown {
			payload = t.Payload
		}
		hides = new(payload == nil)
	}
	b, _ := json.Marshal(struct {
		ODataID         string          `json:"@odata.id"`
		ODataType       string          `json:"@odata.type"`
		ID              string          `json:"Id"`
		Name            string          `json:"Name"`
		TaskState       string          `json:"TaskState"`
		TaskStatus      string          `json:"TaskStatus"`
		PercentComplete int             `json:"PercentComplete"`
		StartTime       string          `json:"StartTime"`
		EndTime         string          `json:"EndTime,omitempty"`
		Messages        []taskMessage   `json:"Messages"`
		TaskMonitor     string          `json:"TaskMonitor,omitempty"`
		HidePayload     *bool           `json:"HidePayload,omitempty"`
		Payload         *update.Payload `json:"Payload,omitempty"`
	}{path, s.writeRules.Update.Type, strconv.Itoa(t.ID), cmp.Or(t.Name, "Update Task") + " " + strconv.Itoa(t.ID), state,
		status, percent, t.Start.UTC().Format(time.RFC3339), ended(t), msgs, s.writeRules.Update.Monitors.Path(t.ID), hides,
		payload})
	return b
}

func ended(t update.Task) string {
	if t.Running {
		return ""
	}
	return t.End.UTC().Format(time.RFC3339)
}

// taskAnswer answers a GET of the Task collection or a member of it, in either slash form, as of view, and reports whether the
// path is one of those.
func (s *Sim) taskAnswer(r *Request, view View) (Answer, bool) {
	body, held, mine := s.taskAt(r.Path, view)
	switch now := view.Machine.Now(); {
	case !mine:
		return Answer{}, false
	case !held:
		return s.missing(r.Path, now), true
	default:
		return Answer{Status: 200, Header: s.dated(typed(s.src.Head(), profile.Redfish), now), Body: body}, true
	}
}

// taskAt is the Task collection or the member of it at path, in either slash form, as of view, and whether there is one there;
// mine is false for any other path.
func (s *Sim) taskAt(path string, view View) (body []byte, held, mine bool) {
	if s.updates == nil {
		return nil, false, false
	}
	u := s.writeRules.Update
	p := strings.TrimSuffix(path, "/")
	rest, below := strings.CutPrefix(p, u.Collection)
	if !below || rest != "" && !strings.HasPrefix(rest, "/") {
		return nil, false, false
	}
	tasks := s.tasksAsOf(view)
	if rest == "" {
		members := make([]map[string]string, len(tasks))
		for i, t := range tasks {
			members[i] = map[string]string{"@odata.id": u.TaskPath(t.ID)}
		}
		b, _ := json.Marshal(map[string]any{"@odata.id": u.Collection, "@odata.type": "#TaskCollection.TaskCollection",
			"Name": "Task Collection", "Members": members, "Members@odata.count": len(members)})
		return b, true, true
	}
	for _, t := range tasks {
		if p == u.TaskPath(t.ID) {
			return s.taskView(t, p), true, true
		}
	}
	return nil, false, true
}

func (s *Sim) tasksAsOf(view View) []update.Task {
	if m := s.remembered(view); m != nil {
		return m.tasks
	}
	return s.updates.Tasks()
}

// monitorAnswer answers a GET of the monitor of a Task, in either slash form, as of view: as the update was answered while the
// Task runs, and then with what it came to. It reports false for a path of no monitor.
func (s *Sim) monitorAnswer(r *Request, view View) (Answer, bool) {
	monitors, now := s.writeRules.Update.Monitors, view.Machine.Now()
	path := strings.TrimSuffix(r.Path, "/")
	if !monitors.Hold(path) {
		return Answer{}, false
	}
	for _, t := range s.tasksAsOf(view) {
		switch {
		case monitors.Path(t.ID) != path:
		case t.Running:
			return s.accepted(t, now), true
		case t.Exception:
			return s.reply(profile.Refusal{Status: http.StatusInternalServerError, Form: profile.Redfish,
				Message: "GeneralError"}, now, ""), true
		default:
			return s.reply(s.writeRules.Forms.Done.V, now, ""), true
		}
	}
	return s.missing(r.Path, now), true
}

// accepted is the answer to an update that made a Task: 202, naming the Task and holding it.
func (s *Sim) accepted(t update.Task, now time.Time) Answer {
	path := s.writeRules.Update.TaskPath(t.ID)
	head := append(s.dated(typed(s.src.Head(), profile.Redfish), now), wire.Header{Name: "Location", Value: path})
	return Answer{Status: 202, Header: head, Body: s.taskView(t, path)}
}
