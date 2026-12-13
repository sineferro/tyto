// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"bytes"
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

// ETag is how a controller tags a body whose readings it changed; a body as captured keeps its captured tag.
type ETag struct {
	Kept bool `yaml:"kept,omitempty"` // the tag is the stamp of the batch first served, which a change of readings keeps
	// Digits is how many hex digits of the body's digest a fresh tag is, quoted; none drops the tag.
	Digits int  `yaml:"digits,omitempty"`
	Upper  bool `yaml:"upper,omitempty"` // the digits are upper case
	// WithoutDateTime leaves the body's DateTime out of the digest, so a change of it alone keeps the tag.
	WithoutDateTime bool `yaml:"withoutDateTime,omitempty"`
}

// Bodies are how a controller writes the readings in its bodies, by surface, and tags a body they changed.
type Bodies struct {
	// a surface not held writes as captured
	Numbers map[Surface]Value[Number] `yaml:"numbers,omitempty" sourced:"{key} number form"`
	ETag    Value[ETag]               `yaml:"etag,omitempty" sourced:"etag form"`
	// UnreadNull says that a reading the controller cannot read is written null, outside the metric reports.
	UnreadNull Value[bool] `yaml:"unreadNull,omitempty" sourced:"null reading form"`
}

// Tag is the tag of body is, served in place of was, the body captured with the tag captured. Neither the tag a
// body repeats nor, where the rule leaves it out, its DateTime is digested.
func (e ETag) Tag(captured string, was, is []byte) string {
	d := e.digested(is)
	if e.Kept || bytes.Equal(e.digested(was), d) {
		return captured
	}
	if e.Digits <= 0 {
		return ""
	}
	sum := sha256.Sum256(d)
	h := hex.EncodeToString(sum[:])[:min(e.Digits, 2*sha256.Size)]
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
