// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
)

// Surface is a kind of place a reading is shown in.
type Surface int

const (
	SensorReading Surface = iota + 1 // a Sensor resource's Reading
	Legacy                           // a reading in a Thermal or Power array member
	Listed                           // a Reading beside the DataSourceUri that names its sensor, as ThermalMetrics lists one
	Report                           // a metric report entry's MetricValue
)

// Number is how a surface writes a reading. A stated row and a binding file spell it as the generator's Form does.
type Number int

const (
	// AsCaptured keeps the captured literal's JSON type, number or string, and its count of decimals.
	AsCaptured Number = iota
	// Shortest writes the fewest digits, and an integral value as an integer.
	Shortest
	// IntString writes a string of the value rounded to an integer.
	IntString
)

// Spelling is how a metric report entry spells a boolean.
type Spelling int

const (
	// KeptSpelling spells each entry as it was captured, which may differ from one metric to the next.
	KeptSpelling Spelling = iota
	Words                 // "true" and "false"
	Digits                // "1" and "0"
)

// EntryForms are how a controller writes a metric report entry's value beyond the number form of its surface.
type EntryForms struct {
	Bools Spelling `yaml:"bools,omitempty"`
	// Invalid is the value of an entry whose quantity the controller cannot read; none leaves the value as captured.
	Invalid string `yaml:"invalid,omitempty"`
	// Stale is where within an entry a mark says that its value is stale: true while its quantity cannot be read,
	// false while it can. It is written only where the entry was captured holding it as true or false.
	Stale string `yaml:"stale,omitempty"`
}

// ETag is how a controller tags a body whose readings it changed; a body as captured keeps its captured tag.
type ETag struct {
	Kept bool `yaml:"kept,omitempty"` // the tag is the stamp of the batch first served, which a change of readings keeps
	// Digits is how many hex digits of the body's digest a fresh tag is, quoted; none drops the tag.
	Digits int  `yaml:"digits,omitempty"`
	Upper  bool `yaml:"upper,omitempty"` // the digits are upper case
	// WithoutDateTime leaves the body's DateTime out of the digest, so a change of it alone keeps the tag.
	WithoutDateTime bool `yaml:"withoutDateTime,omitempty"`
	// Seeded draws a fresh tag from the controller's seed, its path and its body, as no public digest of the body.
	Seeded bool `yaml:"seeded,omitempty"`
	// InBody is how a body repeats its tag as @odata.etag; none repeats it only where the captured body repeats the
	// captured tag.
	InBody Repeat `yaml:"inBody,omitempty"`
}

// Repeat is the form a body repeats its tag in.
type Repeat int

// AsHeader repeats the tag as the head gives it, character for character.
const AsHeader Repeat = iota + 1

// Bodies are how a controller writes the readings in its bodies, by surface, and tags a body they changed.
type Bodies struct {
	// a surface not held writes as captured
	Numbers map[Surface]Value[Number] `yaml:"numbers,omitempty" sourced:"{key} number form"`
	ETag    Value[ETag]               `yaml:"etag,omitempty" sourced:"etag form"`
	// UnreadNull says that a reading the controller cannot read is written null, outside the metric reports.
	UnreadNull Value[bool]       `yaml:"unreadNull,omitempty" sourced:"null reading form"`
	Report     Value[EntryForms] `yaml:"report,omitempty" sourced:"report entry forms"`
	// Invalid is how each surface writes a reading the controller cannot read, where the family states it; a surface
	// not held writes it as UnreadNull says. The metric reports have forms of their own.
	Invalid map[Surface]Value[Invalid] `yaml:"invalid,omitempty" sourced:"{key} invalid form"`
}

// Invalid is how a surface writes a reading the controller cannot read: the reading in its form, the State and
// Health of the Status beside it, and whether what holds the reading is still listed, where given. A part not given is
// written as the generic default writes it, which keeps what holds the reading listed.
type Invalid struct {
	Reading  Unread  `yaml:"reading,omitempty"`
	State    string  `yaml:"state,omitempty"`
	Health   string  `yaml:"health,omitempty"`
	Resource Listing `yaml:"resource,omitempty"`
}

// Listing is whether what holds a reading the controller cannot read is listed: a sensor in the collections that
// list it, or a member in the array that holds it, and whether a sensor still answers at its own path.
type Listing int

const (
	Kept    Listing = iota + 1 // listed as captured
	Dropped                    // left out, the count beside it lessened, and a sensor not found at its own path
	// Unlisted is left out as Dropped is, a sensor still answering at its own path. It is provisional: no capture yet
	// shows a controller doing it.
	Unlisted
)

// Unread is the form of a reading the controller cannot read.
type Unread int

const (
	Null    Unread = iota + 1 // written null
	Omitted                   // left out, with its member
	Last                      // written as the machine last read it
)

// String is the form as a run's validity lists it: each part given, in order.
func (f Invalid) String() string {
	var parts []string
	if f.Reading != 0 {
		parts = append(parts, "reading "+unreadNames[f.Reading])
	}
	if f.State != "" {
		parts = append(parts, "state "+f.State)
	}
	if f.Health != "" {
		parts = append(parts, "health "+f.Health)
	}
	if f.Resource != 0 {
		parts = append(parts, "resource "+listingNames[f.Resource])
	}
	return strings.Join(parts, ", ")
}

// Tag is the tag of body is at path, served in place of was, the body captured with the tag captured, where a
// seeded tag is drawn under key. Neither the tag a body repeats nor, where the rule leaves it out, its DateTime is
// digested.
func (e ETag) Tag(key []byte, path, captured string, was, is []byte) string {
	d := e.digested(is)
	if e.Kept || bytes.Equal(e.digested(was), d) {
		return captured
	}
	if e.Digits <= 0 {
		return ""
	}
	sum := sha256.Sum256(d)
	drawn := sum[:]
	if e.Seeded {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(path))
		m.Write([]byte{0})
		m.Write(d)
		drawn = m.Sum(nil)
	}
	h := hex.EncodeToString(drawn)[:min(e.Digits, 2*sha256.Size)]
	if e.Upper {
		h = strings.ToUpper(h)
	}
	return `"` + h + `"`
}

// digested is body without the top-level members a tag does not cover. A body that is not one object is digested
// whole.
func (e ETag) digested(body []byte) []byte {
	ms, err := redfish.Members(body)
	if err != nil {
		return body
	}
	out := make([]byte, 0, len(body))
	at := 0
	for _, m := range ms {
		if m.Name == "@odata.etag" || e.WithoutDateTime && m.Name == "DateTime" {
			out = append(out, body[at:m.Key.Start]...)
			at = m.Value.End
		}
	}
	return append(out, body[at:]...)
}
