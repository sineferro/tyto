// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/ipmi/records"
)

// IPMIRecord is a sensor data record, by one of its forms.
type IPMIRecord struct {
	// ID is its record id, which a raw record holds itself.
	ID                *uint16                    `yaml:"id,omitempty"`
	Full              *records.Full              `yaml:"full,omitempty"`
	Compact           *records.Compact           `yaml:"compact,omitempty"`
	EventOnly         *records.EventOnly         `yaml:"eventOnly,omitempty"`
	FRULocator        *records.FRULocator        `yaml:"fruLocator,omitempty"`
	ControllerLocator *records.ControllerLocator `yaml:"controllerLocator,omitempty"`
	// Raw is the whole record with its header, in hexadecimal.
	Raw *string `yaml:"raw,omitempty"`
	// Reading is what the record's sensors read; left out, they have no reading.
	Reading *IPMIReading `yaml:"reading,omitempty"`

	thresholds map[string]bool // those that a full record states, by their keys, as one of zero is a threshold too
}

// thresholdKeys are the keys of the thresholds, by the bits of records.Full.Compared.
var thresholdKeys = []string{"lowerNonCritical", "lowerCritical", "lowerNonRecoverable", "upperNonCritical", "upperCritical",
	"upperNonRecoverable"}

// thresholdsStated notes which thresholds each full record of the set's document states, which its values cannot tell.
func (i *IPMI) thresholdsStated(doc *yaml.Node) {
	if i == nil {
		return
	}
	sdr := below(doc, "ipmi", "sdr")
	for n := range i.SDR {
		stated := map[string]bool{}
		if t := below(sdr.Content[n], "full", "thresholds"); t != nil {
			for k := 0; k < len(t.Content); k += 2 {
				stated[t.Content[k].Value] = true
			}
		}
		i.SDR[n].thresholds = stated
	}
}

// below is the value at the keys, each in the mapping that the one before it holds, or nil.
func below(n *yaml.Node, keys ...string) *yaml.Node {
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	for _, key := range keys {
		var v *yaml.Node
		for k := 0; k+1 < len(n.Content); k += 2 {
			if n.Content[k].Value == key {
				v = n.Content[k+1]
			}
		}
		if v == nil {
			return nil
		}
		n = v
	}
	return n
}

// IPMIReading is what a sensor reads: a source, or a value that never changes.
type IPMIReading struct {
	// Source is a stated row's: a signal's quantity, which the record's factors turn into a raw value, a part's presence or a
	// value that the machine holds.
	Source string `yaml:"source,omitempty"`
	// States are the states asserted by each text of a source that is not a quantity; any other text asserts none.
	States map[string]uint16 `yaml:"states,omitempty"`
	// Value is a raw value, or of a sensor without thresholds the states asserted.
	Value *uint16 `yaml:"value,omitempty"`
}

// The most records of a repository, and the most bytes of one: its header, and the length that its last byte can tell.
const MaxSDRs, maxSDR = 1024, 5 + 255

// quantityPrefix begins a source that is a signal's quantity.
const quantityPrefix = "q:"

// allStates are the states that a reading has bits for.
const allStates = 0x7fff

// StoredRecord is a record as it is served, and what its sensors read.
type StoredRecord struct {
	records.Stored
	Reading *IPMIReading
}

// Records are the sensor data records in order. They are refused where one cannot be served as it is stated, or not beside
// the others, by its place in the set.
func (i *IPMI) Records() ([]StoredRecord, error) {
	if len(i.SDR) > MaxSDRs {
		return nil, fmt.Errorf("/ipmi/sdr: over %d records", MaxSDRs)
	}
	var out []StoredRecord
	ids, sensors := map[uint16]bool{}, map[records.Key]bool{}
	for n, r := range i.SDR {
		at := fmt.Sprintf("/ipmi/sdr/%d", n)
		s, form, err := r.stored()
		if err != nil {
			return nil, fmt.Errorf("%s%s: %w", at, form, err)
		}
		if ids[s.ID] {
			return nil, fmt.Errorf("%s%s: the record id of another", at, form)
		}
		ids[s.ID] = true
		for _, k := range records.Keys(s.Record) {
			switch {
			case k.Number == 0xff: // which a count that goes past it reaches
				return nil, fmt.Errorf("%s%s/shareCount: a sensor number past 254", at, form)
			case sensors[k]:
				return nil, fmt.Errorf("%s%s/number: the sensor of another record", at, form)
			}
			sensors[k] = true
		}
		if r.Reading != nil {
			if where, err := r.Reading.check(s.Record); err != nil {
				return nil, fmt.Errorf("%s/reading%s: %w", at, where, err)
			}
		}
		out = append(out, StoredRecord{s, r.Reading})
	}
	return out, nil
}

// stored is the record, and the key of its form.
func (r IPMIRecord) stored() (s records.Stored, form string, err error) {
	var stated records.Record
	forms := 0
	for _, f := range []struct {
		key    string
		record records.Record
		given  bool
	}{{"/full", r.Full, r.Full != nil}, {"/compact", r.Compact, r.Compact != nil},
		{"/eventOnly", r.EventOnly, r.EventOnly != nil}, {"/fruLocator", r.FRULocator, r.FRULocator != nil},
		{"/controllerLocator", r.ControllerLocator, r.ControllerLocator != nil}, {"/raw", nil, r.Raw != nil}} {
		if f.given {
			form, stated = f.key, f.record
			forms++
		}
	}
	switch {
	case forms != 1:
		return s, "", errors.New("not one form of a record")
	case r.Raw != nil:
		if r.ID != nil {
			return s, "/id", errors.New("an id beside a raw record, which holds its own")
		}
		s, err = rawRecord(*r.Raw)
		return s, form, err
	case r.ID == nil:
		return s, "/id", errors.New("left out")
	case !recordID(*r.ID):
		return s, "/id", errRecordID
	}
	if r.Full != nil {
		for bit, key := range thresholdKeys {
			if !r.thresholds[key] && r.Full.Compared()>>bit&1 != 0 {
				return s, "/full/thresholds/" + key, errors.New("left out, where the masks have a reading compared with it")
			}
		}
	}
	b, err := records.Encode(*r.ID, stated)
	return records.Stored{ID: *r.ID, Bytes: b, Record: stated}, form, err
}

var errRecordID = errors.New("a record id of 0000h or FFFFh, which ask for the first and the last")

func recordID(id uint16) bool { return id != 0 && id != 0xffff }

func rawRecord(text string) (records.Stored, error) {
	if len(text) > 2*maxSDR {
		return records.Stored{}, errors.New("longer than a record can be")
	}
	b, err := hex.DecodeString(text)
	if err != nil {
		return records.Stored{}, errors.New("no bytes in hexadecimal")
	}
	id, r, err := records.Decode(b)
	if errors.Is(err, ipmi.ErrUnserved) {
		id, r, err = uint16(b[0])|uint16(b[1])<<8, nil, nil
	}
	switch {
	case err != nil:
	case !recordID(id):
		err = errRecordID
	case b[4] == 0:
		err = errors.New("a header alone, where a client may take the records to end")
	}
	return records.Stored{ID: id, Bytes: b, Record: r}, err
}

// check refuses a reading that the sensors of r could not have, by the key that is at fault.
func (g *IPMIReading) check(r records.Record) (key string, err error) {
	s := records.SensorOf(r)
	if s == nil {
		return "", errors.New("a record of no sensor that tyto reads")
	}
	if _, own := s.ID(); !own {
		return "", errors.New("a sensor of another owner than the controller, 0x20 on channel 0")
	}
	_, quantity := strings.CutPrefix(g.Source, quantityPrefix)
	most := uint16(allStates)
	if s.HasThresholds() {
		most = 0xff
	}
	switch {
	case (g.Source == "") == (g.Value == nil):
		return "", errors.New("not one of a source and a value")
	case (g.States != nil) != (g.Source != "" && !quantity):
		return "/states", errors.New("states are of a source that is not a quantity, and of each such")
	case quantity:
		full, ok := r.(*records.Full)
		if !ok {
			return "/source", errors.New("a quantity for a compact record, which has no factors")
		}
		_, err := full.Inverse()
		return "/source", err
	case g.States != nil && s.HasThresholds():
		return "/states", errors.New("states of a sensor with thresholds")
	case g.Value != nil && *g.Value > most:
		return "/value", errors.New("past what the sensor can read")
	}
	for _, bits := range g.States {
		if bits > allStates {
			return "/states", errors.New("a state past the fifteenth")
		}
	}
	return "", nil
}
