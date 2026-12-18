// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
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
	ErrOEMForm  = errors.New("a form whose values are not of the kind that the place holds")
)

// newOEM takes the commands, whose places it judges by the capture.
func (s *Sim) newOEM(commands []OEMCommand, revision profile.Revision) error {
	s.oem, s.revision = commands, revision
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
		s.upd != nil && within(s.w.Update.Collection) {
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
	if _, ok = form.Bytes(text, s.revision); !ok {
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
	fits := kind(held) == '"' || c.Form.Text == nil
	for word := range c.Form.Words {
		v := literalAs(held, word)
		fits = fits && json.Valid(v) && kind(v) == kind(held)
	}
	if !fits {
		return ErrOEMForm
	}
	return nil
}

// scalar is the text of a JSON string, number or boolean.
func scalar(v json.RawMessage) (string, bool) {
	switch kind(v) {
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
	if kind(held) != '"' {
		return json.RawMessage(text)
	}
	b, _ := jsontext.AppendQuote(nil, text) // a text of a request is valid UTF-8, and a word of a file is too
	return b
}

// OEMAnswer is what a command answers now, with zeros for what its sources have no value for.
func (i IPMITable) OEMAnswer(row int) []byte { return i.s.oemAnswers(i.s.oem[row : row+1])[0] }

// OEMAnswers are those of every command, at one instant.
func (i IPMITable) OEMAnswers() [][]byte { return i.s.oemAnswers(i.s.oem) }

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
			if text, ok := f.in(values, snap); ok {
				if b, ok := f.Form.Bytes(text, s.revision); ok {
					field = b
				}
			}
			out[n] = append(out[n], field...)
		}
	}
	return out
}

// in is what the field's source has, of the values at places and of the machine.
func (f OEMField) in(values map[Place]json.RawMessage, snap machine.Instant) (string, bool) {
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
	return f.Text(v.Text), ok && v.Validity == machine.Valid
}

// RunOEM does what a command does: an act as Control does one, refused with ipmi.ErrGuard while the host is in the other state,
// or a write of the setting that value says, by the PATCH that would.
func (i IPMITable) RunOEM(row int, value []byte) error {
	s, c := i.s, i.s.oem[row]
	if c.Act != "" {
		return i.act(c.Act, func(power string) error {
			if c.Guard != "" && isOn(power) != (c.Guard == profile.HostOn) {
				return ipmi.ErrGuard
			}
			return nil
		})
	}
	gate := i.write
	if s.identifying(c.Set) {
		gate = i.turn
	}
	return gate(func() error {
		if _, refused := s.lockedOut(false, s.clk.Now()); refused {
			return ipmi.ErrBusy
		}
		text, ok := c.Form.Value(value)
		if !ok {
			return ipmi.ErrField
		}
		held, _ := s.capturedAt([]Place{c.Set})
		return s.setAt([]Place{c.Set}, []json.RawMessage{literalAs(held[0], text)}, s.m.View())
	})
}
