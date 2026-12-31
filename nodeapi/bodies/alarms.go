// SPDX-License-Identifier: BSD-3-Clause

package bodies

import (
	"encoding/json"
	"time"
)

// AlarmRule is what an alarm waits for and what it does, in the words of a hardware file.
type AlarmRule struct {
	When    AlarmCause   `json:"when"`
	For     string       `json:"for,omitempty"`
	Health  *AlarmHealth `json:"health,omitempty"`
	Log     []AlarmLog   `json:"log,omitzero" maxItems:"8" nullable:"false"`
	Set     []AlarmSet   `json:"set,omitempty" maxItems:"16" nullable:"false"`
	Enabled *bool        `json:"enabled,omitempty"`
}

// AlarmCause is a limit that is passed, or a key of the machine and, where given, the value that it has to have.
type AlarmCause struct {
	Past string `json:"past,omitempty" minLength:"1" maxLength:"512"`
	Key  string `json:"key,omitempty" minLength:"1" maxLength:"512"`
	Is   string `json:"is,omitempty" minLength:"1" maxLength:"512"`
}

// AlarmHealth is the health that a part or a computer has at best while the alarm stands.
type AlarmHealth struct {
	Of string `json:"of" minLength:"1" maxLength:"512"`
	Is string `json:"is" enum:"warning,critical"`
}

// AlarmLog is a log that tells of the alarm, by the entries of the controller's set.
type AlarmLog struct {
	In       string `json:"in" minLength:"1"`
	Entry    string `json:"entry,omitempty" minLength:"1"`
	Clear    string `json:"clear,omitempty" minLength:"1"`
	Standing bool   `json:"standing,omitempty"`
}

// AlarmSet is a property that has another value while the alarm stands.
type AlarmSet struct {
	At string          `json:"at" minLength:"1" maxLength:"512"`
	To json.RawMessage `json:"to"`
}

// SetAlarm is an alarm as an operator sets it.
type SetAlarm struct {
	Name string `json:"name" minLength:"1" maxLength:"64"`
	AlarmRule
}

// The words of an alarm's Of: whose it is.
const (
	AlarmOfPlatform = "platform"
	AlarmOfOperator = "operator"
	AlarmOfSensor   = "sensor"
)

// Alarm is an alarm that a node has, or a limit of a signal, which is what a sensor itself tells by.
type Alarm struct {
	Name string `json:"name"`
	AlarmRule
	Of      string      `json:"of" enum:"platform,operator,sensor"`
	Limit   *AlarmLimit `json:"limit,omitempty"`   // of a sensor's
	Changed bool        `json:"changed,omitempty"` // one of the platform's, or a limit, that is not as the node started with it
	Parts   []AlarmPart `json:"parts"`
}

// AlarmLimit is what the reading of a signal is held to. A limit that is passed ends once the reading is back from the number by
// more than the hysteresis, which is "" for none. The number is "" while a client of the controller has taken it out.
type AlarmLimit struct {
	Number     string `json:"number"`
	Hysteresis string `json:"hysteresis,omitempty"`
	Metal      string `json:"metal,omitempty"` // the metal's own number, where that is another
}

// AlarmPart is one key of the machine that an alarm waits for, and whether the alarm stands by it.
type AlarmPart struct {
	Key    string     `json:"key"`
	Owner  string     `json:"owner,omitempty"` // the part or the computer that the key is of
	Stands bool       `json:"stands"`
	Since  *time.Time `json:"since,omitempty"` // when it came to stand, and at what value of the key
	Value  *string    `json:"value,omitempty"`
	Due    *time.Time `json:"due,omitempty"` // when it will stand, where the cause holds and has not lasted long enough yet
	// Worsens is the part or the computer whose health the alarm worsens while it stands by the key: the Of of its health with
	// each hole filled.
	Worsens string `json:"worsens,omitempty"`
}
