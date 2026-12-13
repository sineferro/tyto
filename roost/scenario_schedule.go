// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"
)

// ErrSchedule is a schedule whose bodies the machine's values do not settle, or hold past a body's bound.
var ErrSchedule = errors.New("roost: a scheduled body that the machine's values do not settle")

// Scheduled is an entry of the schedule as a node takes it: the act and its body with the machine's values in, due After
// the node holds it.
type Scheduled struct {
	After time.Duration
	Act   string
	Body  []byte
}

// ScheduleOf is the entries of the schedule for machine, whose family gives roles, in the order they are written. The
// machine's own parameters stand in for the scenario's.
func (s *Scenario) ScheduleOf(machine string, roles map[string]string) ([]Scheduled, error) {
	values := s.Values(s.withOf(machine), roles)
	var out []Scheduled
	for _, e := range s.Schedule {
		body, settled, err := EncodeBody(e.Body.V, values)
		if err != nil || !settled {
			return nil, ErrSchedule
		}
		out = append(out, Scheduled{After: time.Duration(*e.After), Act: e.Act, Body: body})
	}
	return out, nil
}

// asAdded is the body of the operator's schedule-add that holds e with body, which the check of the roost judges as it
// judges the call the node is loaded with.
func (e ScheduleEntry) asAdded(body []byte) []byte {
	out, _ := json.Marshal(struct {
		After string          `json:"after"`
		Act   string          `json:"act"`
		Body  json.RawMessage `json:"body"`
	}{time.Duration(*e.After).String(), e.Act, body})
	return out
}

// withOf is the scenario's parameters with the machine's own put over them.
func (s *Scenario) withOf(machine string) map[string]Param {
	with := make(map[string]Param, len(s.With))
	maps.Copy(with, s.With)
	maps.Copy(with, s.Machines[machine].With)
	return with
}

// standIn is values with a path for each role it lacks, which a scenario no machine runs has none of: an entry then still
// settles, so that the check judges its act, its wait and its body whole.
func (s *Scenario) standIn(values func(string) ([]byte, bool)) func(string) ([]byte, bool) {
	return func(name string) ([]byte, bool) {
		if raw, ok := values(name); ok || !slices.Contains(s.Roles, name) {
			return raw, ok
		}
		return []byte(`"/redfish/v1"`), true
	}
}
