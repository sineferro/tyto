// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"reflect"
	"testing"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// A form of no body has no message to give, whatever id it states.
func TestRefusalID(t *testing.T) {
	for form, want := range map[profile.Form]string{profile.Redfish: "Base.1.8.ResourceInUse", profile.Empty: ""} {
		s := &Sim{writeRules: &Writes{Forms: profile.Writes{Machine: profile.Value[profile.Refusal]{
			V: profile.Refusal{Status: 409, Form: form, Message: "ResourceInUse"}}}},
			errs: profile.Errors{MessageID: profile.Value[string]{V: "Base.1.8."}}}
		if got := s.refusalID(machine.Result{Outcome: machine.Refused}); got != want {
			t.Errorf("a refusal of the form %s has the message %q, want %q", form, got, want)
		}
	}
}

// What a Task's message says is what the set has of it, else the family's own where its text has no place to fill.
func TestSays(t *testing.T) {
	stated := update.Said{Text: "The set's own.", Args: []string{"a"}}
	s := &Sim{writeRules: &Writes{Update: &update.Config{Says: map[string]update.Said{"Base.1.8.GeneralError": stated}}},
		errs: profile.Errors{MessageID: profile.Value[string]{V: "Base.1.8."}}}
	for id, want := range map[string]update.Said{
		"Base.1.8.GeneralError":     stated,
		"Base.1.8.ResourceInUse":    {Text: messages["ResourceInUse"].Text, Args: []string{}},
		"Base.1.8.ResourceNotFound": {},
		"Base.1.8.Nothing":          {},
		"Other.1.0.ResourceInUse":   {},
	} {
		if got := s.says(id); !reflect.DeepEqual(got, want) {
			t.Errorf("%s says %+v, want %+v", id, got, want)
		}
	}
}
