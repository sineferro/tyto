// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sineferro/roost/format/scenariofile"
)

// Every kind of step that the format has is one the engine runs, but request, which reading a scenario makes a session of. A
// kind that it does not know is told as that.
func TestStepKinds(t *testing.T) {
	const unknown = "unknown step"
	kinds := reflect.TypeFor[scenariofile.Step]()
	for i := range kinds.NumField() {
		field := kinds.Field(i)
		if field.Name == "Name" {
			continue
		}
		var st scenariofile.Step
		reflect.ValueOf(&st).Elem().Field(i).Set(reflect.New(field.Type.Elem()))
		got := newPlay(&scenariofile.Scenario{}, Target{Client: &http.Client{}}).step(t.Context(), st).Why
		if want := field.Name == "Request"; (got == unknown) != want {
			t.Errorf("a step of %s alone fails with %q; want %q of it: %v", field.Name, got, unknown, want)
		}
	}
}
