// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

var errNoAlarm = errors.New("operator: there is no alarm of the name")

type (
	alarmNamed struct {
		Name string `json:"name" minLength:"1"`
	}
	// alarmsEnable turns on or off the alarm of a name, or all.
	alarmsEnable struct {
		Name    string `json:"name"`
		All     bool   `json:"all"`
		Enabled bool   `json:"enabled"`
	}
	enableByName struct {
		Name    string `json:"name" minLength:"1"`
		Enabled bool   `json:"enabled"`
	}
	enableAll struct {
		All     bool `json:"all" enum:"true"`
		Enabled bool `json:"enabled"`
	}
	// limitNumber is a limit of a signal, or the hysteresis of one side, and the number that it is given.
	limitNumber struct {
		Signal string `json:"signal" minLength:"1"`
		Limit  string `json:"limit" minLength:"1"`
		Number string `json:"number" minLength:"1"`
	}
	limitNamed struct {
		Signal string `json:"signal" minLength:"1"`
		Limit  string `json:"limit,omitempty"`
	}
	setAlarmBody bodies.SetAlarm
	// alarmSet has the schema of a bodies.AlarmSet.
	alarmSet bodies.AlarmSet
)

func (alarmsEnable) Schema(r huma.Registry) *huma.Schema {
	return oneOf(r, reflect.TypeFor[enableByName](), reflect.TypeFor[enableAll]())
}

// alarm is b as a hardware file has it. The two have one form in JSON.
func (b setAlarmBody) alarm() (a platform.Alarm, err error) {
	text, err := json.Marshal(b.AlarmRule)
	if err == nil {
		err = json.Unmarshal(text, &a)
	}
	if err != nil {
		return a, AtAlarm("/for", "a time that is not written as 30s", ErrBody)
	}
	return a, nil
}

// AlarmOf is a as the operator reads it, but for its parts.
func AlarmOf(a machine.Alarm) bodies.Alarm {
	out := bodies.Alarm{Name: a.Name, Of: bodies.AlarmOfOperator, Changed: a.Own && a.Given}
	if a.Own {
		out.Of = bodies.AlarmOfPlatform
	}
	a.Enabled = new(a.On())
	text, _ := json.Marshal(a.Alarm)
	_ = json.Unmarshal(text, &out.AlarmRule)
	return out
}

// AlarmPlace is a property that an alarm sets while it stands by one key: To is its value in JSON.
type AlarmPlace struct{ Path, Pointer, To string }

// AlarmEntry is an entry of a controller's log that tells that an alarm stands by a key, or is over. At is of the controller's
// clock, and Message nil where it is withheld.
type AlarmEntry struct {
	Controller, Path string
	Alarm, Key       string
	At               time.Time
	Severity         string
	Message          *string
}

func (bl *builder) alarms() {
	b := bl.b
	if b.Alarms != nil {
		add(bl, openRead("alarms"), 0, func(ctx context.Context, _ *struct{}) (*reply[[]bodies.Alarm], error) {
			return &reply[[]bodies.Alarm]{AlarmsFor(ctx, b.Alarms(""))}, nil
		})
		op := openRead("alarms/{name}", http.StatusNotFound)
		op.OperationID = "alarm"
		add(bl, op, 0, func(ctx context.Context, in *struct {
			Name string `path:"name"`
		}) (*reply[bodies.Alarm], error) {
			one := AlarmsFor(ctx, b.Alarms(in.Name))
			if len(one) == 0 {
				return nil, errNoAlarm
			}
			return &reply[bodies.Alarm]{one[0]}, nil
		})
	}
	if b.AlarmAct == nil {
		return
	}
	add(bl, post("alarms/set"), nodeapi.MaxAlarmBody, func(_ context.Context, in *named[setAlarmBody]) (*ack, error) {
		a, err := in.Body.alarm()
		if err != nil {
			return nil, err
		}
		return nil, b.AlarmAct(machine.SetAlarm{Name: in.Body.Name, Alarm: a})
	})
	add(bl, post("alarms/clear"), maxActBytes, func(_ context.Context, in *named[alarmNamed]) (*ack, error) {
		return nil, b.AlarmAct(machine.ClearAlarm{Name: in.Body.Name})
	})
	add(bl, post("alarms/enable"), maxActBytes, func(_ context.Context, in *named[alarmsEnable]) (*ack, error) {
		return nil, b.AlarmAct(machine.EnableAlarm{Name: in.Body.Name, On: in.Body.Enabled})
	})
	add(bl, post("limits/set"), maxActBytes, func(_ context.Context, in *named[limitNumber]) (*ack, error) {
		return nil, b.AlarmAct(machine.SetThresholds{Signal: in.Body.Signal,
			Numbers: map[string]string{in.Body.Limit: in.Body.Number}})
	})
	add(bl, post("limits/clear"), maxActBytes, func(_ context.Context, in *named[limitNamed]) (*ack, error) {
		return nil, b.AlarmAct(machine.ClearThresholds{Signal: in.Body.Signal, Limit: in.Body.Limit})
	})
}

// alarmPlace is where in an alarm a refusal is, as a JSON pointer, and why.
type alarmPlace struct{ at, why string }

// AtAlarm is err, whose answer says where in the alarm that was sent it is, and why in words that quote nothing of it.
func AtAlarm(at, why string, err error) error { return locatedError{alarmPlace{at, why}, err} }

func (p alarmPlace) members() string {
	return membersOf(member{"at", p.at, pathRE}, member{"why", p.why, whyRE})
}

// TransformSchema has a value be a text, a number or a boolean.
func (alarmSet) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["to"] = &huma.Schema{OneOf: []*huma.Schema{{Type: huma.TypeString}, {Type: huma.TypeNumber},
		{Type: huma.TypeBoolean}}}
	return s
}
