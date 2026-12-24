// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// OEMCommand is what an OEM or group-extension command of IPMI answers and does.
type OEMCommand struct {
	Answer []OEMField
	// Act is what it has the computer do, "" for nothing, and Guard the state that the host must be in for it, profile.HostOn or
	// profile.HostOff, "" for any.
	Act   platform.ResetAct
	Guard string
	// Set is the place of the setting that it writes, zero for none, and Form how a request says the value.
	Set  Place
	Form profile.OEMForm
}

// OEMField is a part of an answer: Data, or where that is nil what its source has, in its form. The source is a part's
// presence, as PartPresent or PartAbsent, or else a TextSource.
type OEMField struct {
	Data []byte
	Part string
	TextSource
	Form profile.OEMForm
}

// Text is what the field says of text, which the machine holds at its key: the machine's own word where its form is of words,
// and else as Redfish has it.
func (f OEMField) Text(text string) string {
	if f.Form.Words != nil {
		return text
	}
	return Rendered(f.Key, text)
}

// OEMError is an OEM command that the controller cannot have: its place among them, and the key of it that is at fault.
type OEMError struct {
	Row int
	Key string
	Err error
}

func (e *OEMError) Error() string {
	return fmt.Sprintf("/ipmi/oem/value/%d/%s: %v", e.Row, e.Key, e.Err)
}
func (e *OEMError) Unwrap() error { return e.Err }

// The reasons of an OEMError that are of a place.
var (
	ErrOEMPlace = errors.New("a place where the controller's capture holds no text, number or boolean")
	ErrOEMLive  = errors.New("a place of an account, a session, a log entry, a Task or a subscription, or an entity tag, " +
		"which Redfish does not show as captured")
	ErrOEMValue = errors.New("a source whose captured value the form cannot say")
	ErrOEMSet   = errors.New("a place whose value no PATCH changes")
	errOEMForm  = errors.New("a form whose values are not of the kind that the place holds")
)

// newOEM takes the commands, whose places it judges by the capture.
func (s *Sim) newOEM(commands []OEMCommand, revision profile.Revision) error {
	s.ipmi.oem, s.ipmi.revision = commands, revision
	for n, c := range commands {
		for m, f := range c.Answer {
			if f.Place == (Place{}) {
				continue
			}
			if _, err := s.oemHeld(f.Place, f.Form); err != nil {
				return &OEMError{n, fmt.Sprintf("answer/%d/source", m), err}
			}
		}
		if c.Set != (Place{}) {
			if err := s.oemSettable(c); err != nil {
				return &OEMError{n, "write/at", err}
			}
		}
	}
	return nil
}

// tabled says whether Redfish may show something else at a place than what the capture holds there with the machine's values and
// what was set: it answers accounts, sessions, log entries, Tasks and subscriptions from tables, which a place does not reach,
// and an entity tag as it is.
func (s *Sim) tabled(at Place) bool {
	within := func(collection string) bool {
		return collection != "" && (at.Path == collection || strings.HasPrefix(at.Path, collection+"/"))
	}
	if strings.HasSuffix(at.Pointer, "@odata.etag") || within(s.accts) || InSessions(at.Path, s.sessions) ||
		s.updates != nil && within(s.writeRules.Update.Collection) {
		return true
	}
	if s.book == nil {
		return false
	}
	sent := s.book.sent
	return sent != nil && (within(sent.svc.Subscriptions) || within(sent.svc.Stream)) ||
		slices.ContainsFunc(s.book.logs, func(g *grown) bool { return within(g.Entries) })
}

// oemHeld is the value that the capture holds at a place, which the form can say.
func (s *Sim) oemHeld(at Place, form profile.OEMForm) (json.RawMessage, error) {
	if s.tabled(at) {
		return nil, ErrOEMLive
	}
	values, held := s.capturedAt([]Place{at})
	if !held {
		return nil, ErrOEMPlace
	}
	text, ok := scalar(values[0])
	if !ok {
		return nil, ErrOEMPlace
	}
	if _, ok = OEMBytes(form, text, s.ipmi.revision); !ok {
		return nil, ErrOEMValue
	}
	return values[0], nil
}

func (s *Sim) oemSettable(c OEMCommand) error {
	held, err := s.oemHeld(c.Set, c.Form)
	if err != nil {
		return err
	}
	if !s.patchable(c.Set) {
		return ErrOEMSet
	}
	fits := JSONKind(held) == '"' || c.Form.Text == nil
	for word := range c.Form.Words {
		v := literalAs(held, word)
		fits = fits && json.Valid(v) && JSONKind(v) == JSONKind(held)
	}
	if !fits {
		return errOEMForm
	}
	return nil
}

// scalar is the text of a JSON string, number or boolean.
func scalar(v json.RawMessage) (string, bool) {
	switch JSONKind(v) {
	case '"':
		var text string
		return text, json.Unmarshal(v, &text) == nil
	case '0', 'b':
		return strings.TrimSpace(string(v)), true
	}
	return "", false
}

// literalAs is a text as a JSON value of the kind of held.
func literalAs(held json.RawMessage, text string) json.RawMessage {
	if JSONKind(held) != '"' {
		return json.RawMessage(text)
	}
	b, _ := jsontext.AppendQuote(nil, text) // a text of a request is valid UTF-8, and a word of a file is too
	return b
}

// OEMAnswer is what a command answers now, with zeros for what its sources have no value for.
func (i IPMITable) OEMAnswer(row int) []byte { return i.s.oemAnswers(i.s.ipmi.oem[row : row+1])[0] }

// OEMAnswers are those of every command, at one instant.
func (i IPMITable) OEMAnswers() [][]byte { return i.s.oemAnswers(i.s.ipmi.oem) }

func (s *Sim) oemAnswers(commands []OEMCommand) [][]byte {
	snap := s.m.View()
	var places []Place
	for _, c := range commands {
		for _, f := range c.Answer {
			if f.Place != (Place{}) {
				places = append(places, f.Place)
			}
		}
	}
	values, out := s.valuesAt(places, snap), make([][]byte, len(commands))
	for n, c := range commands {
		for _, f := range c.Answer {
			if f.Data != nil {
				out[n] = append(out[n], f.Data...)
				continue
			}
			field := make([]byte, f.Form.Size())
			if text, ok := s.oemText(f, values, snap); ok {
				if b, ok := OEMBytes(f.Form, text, s.ipmi.revision); ok {
					field = b
				}
			}
			out[n] = append(out[n], field...)
		}
	}
	return out
}

// oemText is what the source of f has, of the values at places and of the machine.
func (s *Sim) oemText(f OEMField, values map[Place]json.RawMessage, snap machine.Instant) (string, bool) {
	switch {
	case f.Part != "":
		if goneIn(f.Part, snap) {
			return PartAbsent, true
		}
		return PartPresent, true
	case f.Key == "":
		return scalar(values[f.Place])
	}
	v, ok := snap.Value(f.Key)
	return f.Text(s.ownText(f.Key, v.Text, snap)), ok && v.Validity == machine.Valid
}

// RunOEM does what a command does: an act as Control does one, refused with ipmitable.ErrGuard while the host is in the other
// state, or a write of the setting that value says, by the PATCH that would.
func (i IPMITable) RunOEM(row int, value []byte) error {
	s, c := i.s, i.s.ipmi.oem[row]
	if c.Act != "" {
		return i.act(c.Act, func(power string) error {
			if c.Guard != "" && isOn(power) != (c.Guard == profile.HostOn) {
				return ipmitable.ErrGuard
			}
			return nil
		})
	}
	gate := i.write
	if s.identifying(c.Set) {
		gate = i.turn
	}
	return gate(func() error {
		if s.writesLocked(false) {
			return ipmitable.ErrBusy
		}
		text, ok := oemValue(c.Form, value)
		if !ok {
			return ipmitable.ErrField
		}
		held, _ := s.capturedAt([]Place{c.Set})
		return s.setAt([]Place{c.Set}, []json.RawMessage{literalAs(held[0], text)}, s.m.View())
	})
}

// OEMBytes say a value in the form f, if it can: a text is cut to its field after a whole character and has no zero in it,
// which would end it, a number is rounded, and revision reads a version.
func OEMBytes(f profile.OEMForm, value string, revision profile.Revision) ([]byte, bool) {
	switch {
	case f.Text != nil:
		n := min(*f.Text, len(value))
		for n > 0 && n < len(value) && !utf8.RuneStart(value[n]) {
			n--
		}
		return append([]byte(value[:n]), make([]byte, *f.Text-n)...), !strings.Contains(value, "\x00")
	case f.Version != nil:
		r, ok := revision(value)
		return []byte{r.Major, r.Minor}, ok
	case f.Integer == nil:
		if b, ok := f.Words[value]; ok {
			return []byte{b}, true
		}
		return nil, false
	}
	n, err := strconv.ParseFloat(value, 64)
	if n = math.Round(n); err != nil || !(n >= 0 && n < math.Exp2(float64(8**f.Integer))) {
		return nil, false
	}
	out := binary.LittleEndian.AppendUint32(nil, uint32(n))[:*f.Integer]
	if f.BigEndian {
		slices.Reverse(out)
	}
	return out, true
}

// oemValue is what bytes of the size of f say, if it is anything. A Version's say nothing.
func oemValue(f profile.OEMForm, b []byte) (string, bool) {
	switch {
	case f.Text != nil:
		text := strings.TrimRight(string(b), "\x00")
		return text, utf8.ValidString(text) && !strings.Contains(text, "\x00")
	case f.Integer != nil:
		var n uint32
		for i := range b {
			at := i
			if !f.BigEndian {
				at = len(b) - 1 - i
			}
			n = n<<8 | uint32(b[at])
		}
		return strconv.FormatUint(uint64(n), 10), true
	}
	for word, byWord := range f.Words {
		if byWord == b[0] {
			return word, true
		}
	}
	return "", false
}
