// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func checkMarker(line []byte) error {
	var m struct {
		Unsanitized int    `json:"unsanitized"`
		Tool        string `json:"tool"`
		Format      int    `json:"format"`
		Created     string `json:"created"`
	}
	if len(line) > MaxMarker || len(line) == 0 || line[len(line)-1] != '\n' ||
		json.Unmarshal(line, &m, json.RejectUnknownMembers(true)) != nil || m.Unsanitized != 1 || m.Format != Format ||
		m.Tool == "" || bytes.Count(line, []byte("\n")) != 1 {
		return errors.New("capdir: not a marker line")
	}
	return nil
}

var (
	logouts = []string{"ok", "failed", "timeout", "none"}
	modes   = []string{"default", "all", "none"}
	reasons = []string{"none", "status", "body", "media", "parse"}
	kinds   = []string{"value", "presence", "type", "length"}
)

// checkFormat reads the top-level format member before the file is decoded whole, so a file of another format is
// refused as one whatever else is wrong with it. A file that is no object, or ends first, is left to the decode.
func checkFormat(data []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil
	}
	for dec.PeekKind() == '"' {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil
		}
		name := tok.String()
		value, err := dec.ReadValue()
		if err != nil {
			return nil
		}
		if name == "format" {
			if string(value) != strconv.Itoa(Format) {
				return ErrFormat
			}
			return nil
		}
	}
	if dec.PeekKind() == '}' {
		return ErrFormat
	}
	return nil
}

// What a resource and a change of volatile.json take once decoded, a little over their structures, and how many times
// its size the entries of a volatile.json may take in all. An entry as capture writes it is far longer than its share.
const (
	refetchCost, changeCost = 256, 64
	volatileRatio           = 8
)

// entriesWithin refuses with ErrLimit a volatile.json whose entries would decode to more than volatileRatio times its
// size, counting them as tokens before any is decoded: a resource is a value in a top-level array, a change a value in
// an array within one. A file that does not read as JSON is left to the decode.
func entriesWithin(data []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	var cost int64
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil
		}
		k := tok.Kind()
		if k == '}' || k == ']' {
			continue
		}
		parent := dec.StackDepth()
		if k == '{' || k == '[' {
			parent--
		}
		if kind, _ := dec.StackIndex(parent); kind == '[' {
			switch parent {
			case 2:
				cost += refetchCost
			case 4:
				cost += changeCost
			}
		}
		if cost > volatileRatio*int64(len(data)) {
			return ErrLimit
		}
	}
}

// MaxStates is the most named states a capture records, and MaxStateName the longest name of one.
const (
	MaxStates    = 8
	MaxStateName = 64
)

var (
	stateName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	// unitName is a unit's label. Lower case keeps most serials and asset tags out; sanitize refuses one that holds a
	// value of the capture.
	unitName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	// familyName is a family's name, which a roost reads as a name of its layout.
	familyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// ValidFamily says whether s is a family's name: a letter or digit, then at most 127 letters, digits, dots, underscores
// and hyphens.
func ValidFamily(s string) bool { return familyName.MatchString(s) }

// ValidUnit says whether s is the label of a unit: a lower-case letter, then at most 31 lower-case letters, digits and
// hyphens. The empty string is no label: a capture with no unit leaves the member out.
func ValidUnit(s string) bool { return unitName.MatchString(s) }

// ValidState says whether s is a name of a state: lower-case words of letters and digits joined by hyphens, at most
// MaxStateName characters.
func ValidState(s string) bool { return len(s) <= MaxStateName && stateName.MatchString(s) }

// ValidStates says whether states are at most MaxStates names of states, none twice.
func ValidStates(states []string) bool {
	return len(states) <= MaxStates && !slices.ContainsFunc(states, func(s string) bool { return !ValidState(s) }) &&
		len(slices.Compact(slices.Sorted(slices.Values(states)))) == len(states)
}

// checkCapture holds what the writer and the reader share. A time is UTC only when it was read
// as Z or built in UTC: an offset of zero written as +00:00 is another location.
func checkCapture(c Capture) error {
	for _, t := range []time.Time{c.Start, c.End} {
		if t.Location() != time.UTC {
			return fmt.Errorf("%s is not written in UTC with a Z", t.Format(time.RFC3339))
		}
	}
	if !slices.Contains(logouts, c.Logout) {
		return errors.New("logout is not a known mode")
	}
	if c.Stop != "" && !c.Stop.known() {
		return errors.New("a stop no run gives")
	}
	if !slices.Contains(modes, c.Pass2) {
		return errors.New("pass2 is not a known mode")
	}
	if c.Skew != nil && c.Skew.Seq < 1 {
		return fmt.Errorf("skew at seq %d", c.Skew.Seq)
	}
	if c.Runs != nil && len(c.Runs) < 2 {
		return errors.New("runs listed for a capture never resumed")
	}
	if err := checkRuns(c.Runs, false); err != nil {
		return err
	}
	if h := c.HostState; (h.Changed != nil) != (h.Start != nil && h.End != nil) {
		return errors.New("hostState.changed is given with both maps, and only then")
	}
	if !ValidStates(c.States) {
		return errors.New("states are not at most 8 distinct names")
	}
	if c.Unit != "" && !ValidUnit(c.Unit) {
		return errors.New("unit is not a label of at most 32 characters")
	}
	for _, l := range c.Caps {
		if l.Collection == "" || l.Pages < 0 || l.Entries < 0 || l.Count != nil && *l.Count < 0 {
			return fmt.Errorf("a cap of %d pages, %d entries", l.Pages, l.Entries)
		}
	}
	return nil
}

// checkVolatile holds what the writer and the reader share. A pointer is the BMC's text, so no error
// quotes one.
func checkVolatile(v Volatile) error {
	lastFirst, lastSecond := 0, 0
	for i, r := range v.Resources {
		flags := r.Capped != nil && r.ETagChanged != nil && r.LengthChanged != nil
		noFlags := r.Capped == nil && r.ETagChanged == nil && r.LengthChanged == nil
		// The pass follows the first, so every first line is below every second one.
		switch {
		case r.URL == "":
			return fmt.Errorf("resource %d: no url", i)
		case r.First <= lastFirst || r.Second <= lastSecond || r.First >= v.Resources[0].Second:
			return fmt.Errorf("resource %d: lines %d and %d after %d and %d", i, r.First, r.Second, lastFirst, lastSecond)
		case r.Status != 0 && (r.Status < 100 || r.Status > 999):
			return fmt.Errorf("resource %d: status %d", i, r.Status)
		case r.Compared && (r.Reason != "" || r.Changes == nil || !flags || r.Status != 200):
			return fmt.Errorf("resource %d: compared without its changes and flags alone", i)
		case !r.Compared && (!slices.Contains(reasons, r.Reason) || r.Changes != nil || !noFlags):
			return fmt.Errorf("resource %d: not compared, with changes or flags", i)
		case !r.Compared && !agrees(r.Reason, r.Status):
			return fmt.Errorf("resource %d: a reason that does not fit status %d", i, r.Status)
		}
		for j, c := range r.Changes {
			switch {
			case !slices.Contains(kinds, c.Kind):
				return fmt.Errorf("resource %d: change %d of an unknown kind", i, j)
			case !pointer(c.Pointer):
				return fmt.Errorf("resource %d: change %d: not a JSON pointer", i, j)
			case j > 0 && c.Pointer <= r.Changes[j-1].Pointer:
				return fmt.Errorf("resource %d: change %d: pointers not rising", i, j)
			}
		}
		lastFirst, lastSecond = r.First, r.Second
	}
	return nil
}

// agrees says whether a resource not compared for reason can have status: none alone with no status,
// status with one neither 200 nor none, and the others with 200.
func agrees(reason string, status int) bool {
	switch reason {
	case "none":
		return status == 0
	case "status":
		return status != 0 && status != 200
	}
	return status == 200
}

// pointer says whether p is a JSON pointer: empty, or starting / with ~ only as ~0 or ~1.
func pointer(p string) bool {
	if p != "" && p[0] != '/' {
		return false
	}
	for i := range len(p) {
		if p[i] == '~' && (i+1 == len(p) || p[i+1] != '0' && p[i+1] != '1') {
			return false
		}
	}
	return true
}

func checkLink(l Link) error {
	switch {
	case !slices.Contains(actions, l.Action):
		return errors.New("an unknown link action")
	case l.Action == ActionSkipped && !slices.Contains(rules, l.Rule), l.Action != ActionSkipped && l.Rule != "":
		return fmt.Errorf("a rule that does not fit a link %s", l.Action)
	}
	return nil
}

func checkProbe(p Probe) error {
	sent := p.Outcome == OutcomeSent
	switch {
	case p.ID == "":
		return errors.New("no id")
	case !slices.Contains(outcomes, p.Outcome):
		return errors.New("an unknown probe outcome")
	case sent != (p.Seq != nil) || p.Seq != nil && *p.Seq < 1:
		return fmt.Errorf("seq on a probe %s", p.Outcome)
	case (sent || p.Outcome == OutcomeInterrupted) && p.Target == "", p.Outcome == OutcomeNotApplicable && p.Target != "":
		return fmt.Errorf("a target that does not fit a probe %s", p.Outcome) // the target is the BMC's text
	}
	return nil
}

func checkRequest(r Request) error {
	if !slices.Contains(phases, r.Phase) {
		return errors.New("an unknown phase")
	}
	if b := r.Body; b != nil && (b.Len < 0 || !filepath.IsLocal(b.File)) {
		return fmt.Errorf("a body file that does not fit its length %d", b.Len)
	}
	if b := r.Body; b != nil && b.Coding != "" && b.Coding != "gzip" && b.Coding != "deflate" {
		return errors.New("a body decoded from a coding the tool never decodes")
	}
	if r.RawReason && !isEscaped(r.Reason) {
		return errors.New("rawReason on a reason not escaped")
	}
	if r.Resent && r.Reused {
		return errors.New("resent on a reused connection")
	}
	for k, i := range r.RawHeaders {
		if i < 0 || i >= len(r.RespHeaders) || !isEscaped(r.RespHeaders[i][1]) || k > 0 && i <= r.RawHeaders[k-1] {
			return fmt.Errorf("rawHeaders index %d", i)
		}
	}
	if t := r.Timing; min(t.DNS, t.Connect, t.TLS, t.TTFB, t.Total) < 0 {
		return fmt.Errorf("negative timing %+v", t)
	}
	return nil
}

// decode reads one value into v with encoding/json/v2, whose
// Unmarshal refuses keys in another case, keys twice, unknown fields, trailing data and arrays of
// another length, which v1 accepts. A null it would take as empty, so the scan refuses it first.
// Its refusals give the offset alone: the library's words quote names, numbers and bytes of the data.
func decode(data []byte, v any) error {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("not valid JSON after offset %d", dec.InputOffset())
		}
		if tok.Kind() == 'n' {
			return errors.New("a null member")
		}
	}
	if err := json.Unmarshal(data, v, json.RejectUnknownMembers(true)); err != nil {
		if e, ok := errors.AsType[*json.SemanticError](err); ok {
			return fmt.Errorf("a value not of the format after offset %d", e.ByteOffset)
		}
		return errors.New("a value not of the format")
	}
	return present(data, reflect.TypeOf(v).Elem(), "")
}

// present refuses an object that lacks a field of t, the type it was read into: the zero values
// Unmarshal leaves cannot tell a missing field from an empty one. Fields marked omitempty or
// omitzero are optional. It runs on data Unmarshal has taken into t.
func present(data []byte, t reflect.Type, at string) error {
	missing, err := presentIn(jsontext.NewDecoder(bytes.NewReader(data)), t)
	if err != nil {
		return err
	}
	if missing != "" {
		return fmt.Errorf("no %s", at+missing)
	}
	return nil
}

// presentIn reads the next value of d as one of type t, and returns the path below it of the first field it lacks
// in the order of t's fields, depth first, or "" when it lacks none.
func presentIn(d *jsontext.Decoder, t reflect.Type) (string, error) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Slice {
		if err := expect(d, '['); err != nil {
			return "", err
		}
		var missing string
		for i := 0; d.PeekKind() != ']'; i++ {
			m, err := presentIn(d, t.Elem())
			if err != nil {
				return "", err
			}
			if m != "" && missing == "" {
				missing = "/" + strconv.Itoa(i) + m
			}
		}
		return missing, expect(d, ']')
	}
	if t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() {
		return "", d.SkipValue()
	}
	if err := expect(d, '{'); err != nil {
		return "", err
	}
	fs := fieldsOf(t)
	seen, below := make([]bool, len(fs.list)), make([]string, len(fs.list))
	for d.PeekKind() != '}' {
		tok, err := d.ReadToken()
		if err != nil {
			return "", err
		}
		i, ok := fs.at[tok.String()]
		if !ok {
			if err := d.SkipValue(); err != nil {
				return "", err
			}
			continue
		}
		seen[i] = true
		if below[i], err = presentIn(d, fs.list[i].t); err != nil {
			return "", err
		}
	}
	if err := expect(d, '}'); err != nil {
		return "", err
	}
	for i, f := range fs.list {
		switch {
		case !seen[i] && !f.optional:
			return "/" + f.name, nil
		case below[i] != "":
			return "/" + f.name + below[i], nil
		}
	}
	return "", nil
}

// expect reads the next token of d, which must be of kind k.
func expect(d *jsontext.Decoder, k jsontext.Kind) error {
	tok, err := d.ReadToken()
	if err == nil && tok.Kind() != k {
		err = errors.New("a value of another kind")
	}
	return err
}

// structFields are the fields of a struct type by their JSON names, in the type's order.
type structFields struct {
	list []structField
	at   map[string]int
}

type structField struct {
	name     string
	optional bool
	t        reflect.Type
}

// fieldCache holds the fields of each struct type present has met: a type's tags are read once, not once a line.
var fieldCache sync.Map

func fieldsOf(t reflect.Type) structFields {
	if fs, ok := fieldCache.Load(t); ok {
		return fs.(structFields)
	}
	fs := structFields{at: map[string]int{}}
	for i := range t.NumField() {
		name, opts, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		fs.at[name] = len(fs.list)
		fs.list = append(fs.list, structField{name, opts == "omitempty" || opts == "omitzero", t.Field(i).Type})
	}
	fieldCache.Store(t, fs)
	return fs
}
