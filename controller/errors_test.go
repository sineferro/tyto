// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

type answers = profile.Writes

type worded = profile.Value[profile.Refusal]

func wording(message string) worded {
	return worded{V: profile.Refusal{Status: 400, Form: profile.Redfish, Message: message}}
}

// A family may word a refusal in a Base message other than the usual one, and the refusal fills its arguments.
func TestFormWords(t *testing.T) {
	s := boundsSim(t)
	s.writeRules.Forms.NotWritable, s.writeRules.Forms.Malformed = wording("PropertyUnknown"), wording("EmptyJSON")
	if !s.writeRules.complete() {
		t.Fatal("the forms are refused")
	}
	wants := func(what string, a Answer, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if a.Status != 400 || !bytes.Contains(a.Body, []byte(part)) {
				t.Errorf("%s = %d %s, want %q", what, a.Status, a.Body, part)
			}
		}
	}
	wants("an unknown property", patchProps(s, Property{Pointer: "/Absent", Value: json.RawMessage("1")}),
		`.PropertyUnknown"`, "The property 'Absent' is not in the list of valid properties for the resource.")
	wants("an empty object", patchProps(s), `.EmptyJSON"`, "The request body submitted contained an empty JSON object")
}

// A message whose arguments are not those the refusal gives would be served with a hole in its text, or a value where it
// names a property.
func TestFormArguments(t *testing.T) {
	refused := map[string][]string{ // by form: messages of as many arguments, or fewer, that mean another thing
		"done": {"PropertyUnknown"}, "lockdown": {"PropertyUnknown"}, "malformed": {"InvalidJSON"},
		"notWritable": {"PropertyValueNotInList", "InvalidObject"}, "missing": {"ActionParameterMissing", "AccessDenied"},
		"notInList": {"PropertyValueError", "PropertyValueIncorrect", "ActionParameterValueNotInList"},
		"typeError": {"PropertyMissing"}, "format": {"StringValueTooLong"},
		"unsupported": {"ActionParameterUnknown", "InvalidURI"},
		"machine":     {"ResourceExhaustion"}, "exists": {"PropertyValueResourceConflict"}, "limit": {"PropertyMissing"},
		"notReady": {"PropertyMissing"},
	}
	for name, c := range map[string]struct {
		at    func(*answers) *worded
		taken []string
	}{
		"done":        {func(w *answers) *worded { return &w.Done }, []string{"Success"}},
		"lockdown":    {func(w *answers) *worded { return &w.Lockdown }, []string{"InternalError"}},
		"notWritable": {func(w *answers) *worded { return &w.NotWritable }, []string{"PropertyUnknown", "InternalError"}},
		"notInList":   {func(w *answers) *worded { return &w.NotInList }, []string{"PropertyValueOutOfRange"}},
		"typeError":   {func(w *answers) *worded { return &w.TypeError }, []string{"PropertyValueFormatError"}},
		"format":      {func(w *answers) *worded { return &w.Format }, []string{"PropertyValueNotInList"}},
		"malformed":   {func(w *answers) *worded { return &w.Malformed }, []string{"EmptyJSON", "UnrecognizedRequestBody"}},
		"unsupported": {func(w *answers) *worded { return &w.Unsupported }, []string{"ActionDeprecated"}},
		"machine":     {func(w *answers) *worded { return &w.Machine }, []string{"InternalError"}},
		"exists":      {func(w *answers) *worded { return &w.Exists }, []string{"ResourceAlreadyExists"}},
		"missing":     {func(w *answers) *worded { return &w.Missing }, []string{"CreateFailedMissingReqProperties"}},
		"limit":       {func(w *answers) *worded { return &w.Limit }, []string{"CreateLimitReachedForResource"}},
		// The controller does not know how long it will be, so that message alone may stand unfilled.
		"notReady": {func(w *answers) *worded { return &w.NotReady }, []string{"ServiceTemporarilyUnavailable"}},
	} {
		w := Writes{Forms: writeForms()}
		try := func(message string, want bool) {
			*c.at(&w.Forms) = wording(message)
			if got := w.complete(); got != want {
				t.Errorf("%s worded as %s: taken %v, want %v", name, message, got, want)
			}
		}
		for _, message := range c.taken {
			try(message, true)
		}
		for _, message := range append(refused[name], "NoSuchMessage") {
			try(message, false)
		}
	}
}

// An update's refusal has an argument for each place of its message, or none and a message that roosts have always named so.
func TestUpdateWords(t *testing.T) {
	for _, c := range []struct {
		message string
		args    []string
		want    bool
	}{
		{"InternalError", nil, true}, {"ServiceDisabled", nil, false}, {"LicenseRequired", nil, false},
		{"PropertyValueNotInList", nil, true}, {"NoSuchMessage", nil, false},
		{"ServiceDisabled", []string{"a"}, true}, {"PropertyValueNotInList", []string{"a", "b"}, true},
		{"PropertyValueNotInList", []string{"a"}, false}, {"InternalError", []string{"a"}, false},
	} {
		now := wording(c.message).V
		u := update.Config{Ledger: update.NewLedger(), MaxImage: 1,
			Slots:      func(map[string]string) []machine.WriteSlot { return nil },
			Collection: "c", Type: "t", Refusals: map[string]update.Refusal{"x": {Now: &now, Args: c.args}}}
		if got := answersUpdates(&u); got != c.want {
			t.Errorf("%s of %q: taken %v, want %v", c.message, c.args, got, c.want)
		}
	}
}

// An argument that a roost states of an update's refusal is cut as any that a refusal echoes.
func TestUpdateArgumentBound(t *testing.T) {
	s := boundsSim(t)
	now := wording("ServiceDisabled").V
	s.writeRules.Update = &update.Config{Refusals: map[string]update.Refusal{"x": {Now: &now,
		Args: []string{strings.Repeat("a", 256) + "b"}}}}
	a, _ := s.updateRefusal(0, "x", now, s.clk.Now())
	if whole := strings.Repeat("a", 256); !bytes.Contains(a.Body, []byte(whole)) || bytes.Contains(a.Body, []byte(whole+"b")) {
		t.Errorf("the refusal is %s, want its argument cut to 256 bytes", a.Body)
	}
}

func TestCompleteWritesTask(t *testing.T) {
	w := Writes{Forms: writeForms(), Certificates: []CertificateCollection{{Path: "/a"}, {Path: "/b", Most: 1}}}
	if !w.complete() {
		t.Error("collections with no Task and no update service: refused, want them taken")
	}
	w.Certificates[1].Task = true
	if w.complete() {
		t.Error("a collection with a Task and no update service: taken, want it refused")
	}
}
