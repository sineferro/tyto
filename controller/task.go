// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform/profile"
)

// maxTasks is the most Tasks a controller holds, the oldest finished dropped first.
const maxTasks = 16

// task is one Task a controller made for an update it answered. One that runs has no end yet, and has done percent of
// its phases.
type task struct {
	id         int
	running    bool
	percent    int
	exception  bool
	messages   []string
	start, end time.Time // on the controller's clock as it then was
}

type taskMessage struct {
	MessageID string `json:"MessageId"`
	Severity  string `json:"Severity"`
}

// view is the Task as a client reads it, at path in the type typ.
func (t task) view(path, typ string) []byte {
	state, status, severity, percent := "Completed", "OK", "OK", 100
	switch {
	case t.running:
		state, percent = "Running", t.percent
	case t.exception:
		state, status, severity = "Exception", "Critical", "Critical"
		percent = t.percent
	}
	msgs := make([]taskMessage, len(t.messages))
	for i, m := range t.messages {
		msgs[i] = taskMessage{m, severity}
	}
	b, _ := json.Marshal(struct {
		ODataID         string        `json:"@odata.id"`
		ODataType       string        `json:"@odata.type"`
		ID              string        `json:"Id"`
		Name            string        `json:"Name"`
		TaskState       string        `json:"TaskState"`
		TaskStatus      string        `json:"TaskStatus"`
		PercentComplete int           `json:"PercentComplete"`
		StartTime       string        `json:"StartTime"`
		EndTime         string        `json:"EndTime,omitempty"`
		Messages        []taskMessage `json:"Messages"`
	}{path, typ, strconv.Itoa(t.id), "Update Task " + strconv.Itoa(t.id), state, status, percent,
		t.start.UTC().Format(time.RFC3339), ended(t), msgs})
	return b
}

func ended(t task) string {
	if t.running {
		return ""
	}
	return t.end.UTC().Format(time.RFC3339)
}

// taskPath is the path of task id in collection.
func taskPath(collection string, id int) string { return collection + "/" + strconv.Itoa(id) }

// taskAnswer answers a GET of the Task collection or a member of it as of snap, and reports whether the path is one of those.
func (s *Sim) taskAnswer(r *Request, snap machine.Instant) (Answer, bool) {
	u := s.writeRules.Update
	rest, below := strings.CutPrefix(r.Path, u.Collection)
	if !below || rest != "" && !strings.HasPrefix(rest, "/") {
		return Answer{}, false
	}
	head := s.dated(typed(s.src.Head(), profile.Redfish), snap.Now())
	s.updates.mu.Lock()
	defer s.updates.mu.Unlock()
	tasks := s.updates.tasks
	if m := s.remembered(snap); m != nil {
		tasks = m.tasks
	}
	if rest == "" {
		members := make([]map[string]string, len(tasks))
		for i, t := range tasks {
			members[i] = map[string]string{"@odata.id": taskPath(u.Collection, t.id)}
		}
		b, _ := json.Marshal(map[string]any{"@odata.id": u.Collection, "@odata.type": "#TaskCollection.TaskCollection",
			"Name": "Task Collection", "Members": members, "Members@odata.count": len(members)})
		return Answer{Status: 200, Header: head, Body: b}, true
	}
	for _, t := range tasks {
		if r.Path == taskPath(u.Collection, t.id) {
			return Answer{Status: 200, Header: head, Body: t.view(r.Path, u.Type)}, true
		}
	}
	return s.missing(r.Path, snap.Now()), true
}

// accepted is the answer to an update that made a Task: 202, naming the Task and holding it.
func (s *Sim) accepted(t task, now time.Time) Answer {
	path := taskPath(s.writeRules.Update.Collection, t.id)
	head := append(s.dated(typed(s.src.Head(), profile.Redfish), now), wire.Header{Name: "Location", Value: path})
	return Answer{Status: 202, Header: head, Body: t.view(path, s.writeRules.Update.Type)}
}
