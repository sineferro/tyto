// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/profile"
)

// files is a capture of a few bodies, by path.
type files map[string]string

func (f files) Captured(p string) (controller.Resource, bool) {
	b, ok := f[p]
	return controller.Resource{Status: 200, Body: []byte(b)}, ok
}
func (files) Query(string, string) (controller.Resource, bool) { return controller.Resource{}, false }
func (files) Example(profile.Form) (controller.Resource, bool) { return controller.Resource{}, false }
func (files) Head() []wire.Header                              { return nil }

const (
	registryFile = `{"Location":[{"Language":"en"},{"Language":"en","Uri":"/reg"}]}`
	registryBody = `{"RegistryEntries":{"Attributes":[
		{"AttributeName":"Mode","Type":"Enumeration","Value":[{"ValueName":"A"},{"ValueName":"B"}]},
		{"AttributeName":"Quiet","Type":"Boolean"},
		{"AttributeName":"Cores","Type":"Integer","LowerBound":1,"UpperBound":16},
		{"AttributeName":"Label","Type":"String","ReadOnly":true},
		{"AttributeName":"Odd","Type":"Opaque"},
		{"AttributeName":"Free","Type":"Enumeration","Value":[]}]}}`
	namedSettings = `{"AttributeRegistry":"Reg.1"}`
)

// captureOf is a capture holding the registry file of Reg.1 and the registry it locates.
func captureOf(file, reg string) files {
	return files{"/redfish/v1/Registries/Reg.1": file, "/reg": reg}
}

func TestRegistry(t *testing.T) {
	t.Run("the registry the settings name is read from where its file locates it", func(t *testing.T) {
		reg, at := registry(captureOf(registryFile, registryBody), []byte(namedSettings))
		if at != "/reg" || len(reg) != 6 || !reg["Label"].readOnly || reg["Mode"].kind != "Enumeration" ||
			*reg["Cores"].lo != 1 || *reg["Cores"].hi != 16 || strings.Join(reg["Mode"].values, ",") != "A,B" {
			t.Errorf("registry = %+v at %q, want the six attributes as described, at /reg", reg, at)
		}
	})
	t.Run("settings naming none, or a registry not held whole, have none", func(t *testing.T) {
		var names []string
		for i := range maxRegistered + 1 {
			names = append(names, fmt.Sprintf(`{"AttributeName":"a%d","Type":"String"}`, i))
		}
		many := `{"RegistryEntries":{"Attributes":[` + strings.Join(names, ",") + `]}}`
		values := `{"RegistryEntries":{"Attributes":[{"AttributeName":"E","Type":"Enumeration","Value":[` +
			strings.Repeat(`{"ValueName":"v"},`, maxRegValues) + `{"ValueName":"w"}]}]}}`
		for name, c := range map[string]struct {
			src      files
			settings string
		}{
			"no name":             {captureOf(registryFile, registryBody), `{}`},
			"a name with a slash": {captureOf(registryFile, registryBody), `{"AttributeRegistry":"Reg/1"}`},
			"no registry file":    {files{"/reg": registryBody}, namedSettings},
			"no location":         {captureOf(`{"Location":[{"Language":"en"}]}`, registryBody), namedSettings},
			"no registry":         {files{"/redfish/v1/Registries/Reg.1": registryFile}, namedSettings},
			"a registry no JSON":  {captureOf(registryFile, `{"RegistryEntries":`), namedSettings},
			"a fractional bound": {captureOf(registryFile, `{"RegistryEntries":{"Attributes":[{"AttributeName":"C",`+
				`"Type":"Integer","UpperBound":1.5}]}}`), namedSettings},
			"an attribute twice": {captureOf(registryFile, `{"RegistryEntries":{"Attributes":[{"AttributeName":"C"},`+
				`{"AttributeName":"C"}]}}`), namedSettings},
			"an attribute unnamed": {captureOf(registryFile, `{"RegistryEntries":{"Attributes":[{"Type":"String"}]}}`),
				namedSettings},
			"too many attributes": {captureOf(registryFile, many), namedSettings},
			"too many values":     {captureOf(registryFile, values), namedSettings},
		} {
			unnamed := strings.HasPrefix(name, "no name") || strings.HasPrefix(name, "a name")
			if reg, at := registry(c.src, []byte(c.settings)); reg != nil || (at == "") != unnamed {
				t.Errorf("%s: registry = %+v at %q, want none, and where it was sought unless unnamed", name, reg, at)
			}
		}
	})
	t.Run("a value is judged by the attribute's registry type", func(t *testing.T) {
		reg, _ := registry(captureOf(registryFile, registryBody), []byte(namedSettings))
		for _, c := range []struct {
			name, value string
			want        controller.Verdict
		}{
			{"Mode", `"A"`, controller.Passed}, {"Mode", `"C"`, controller.NotInList}, {"Mode", `1`, controller.TypeError},
			{"Quiet", `true`, controller.Passed}, {"Quiet", `"false"`, controller.Passed},
			{"Quiet", `"maybe"`, controller.TypeError}, {"Quiet", `1`, controller.TypeError},
			{"Cores", `1`, controller.Passed}, {"Cores", `16`, controller.Passed}, {"Cores", `"8"`, controller.Passed},
			{"Cores", `0`, controller.NotInList}, {"Cores", `17`, controller.NotInList},
			{"Cores", `1.5`, controller.TypeError}, {"Cores", `"x"`, controller.TypeError},
			{"Cores", `true`, controller.TypeError},
			{"Label", `"x"`, controller.Passed}, {"Label", `7`, controller.TypeError},
			{"Odd", `"x"`, controller.Unjudged}, {"Free", `"x"`, controller.Unjudged},
		} {
			if got := reg[c.name].judge(json.RawMessage(c.value)); got != c.want {
				t.Errorf("%s = %s: %v, want %v", c.name, c.value, got, c.want)
			}
		}
	})
}

// FuzzRegistry reads any registry: one read whole names each attribute once and judges any value without failing.
func FuzzRegistry(f *testing.F) {
	for _, b := range []string{registryBody, `{"RegistryEntries":{"Attributes":[]}}`, `{}`, `[]`, `{"RegistryEntries":`,
		`{"RegistryEntries":{"Attributes":[{"AttributeName":"C","Type":"Integer","LowerBound":9,"UpperBound":1}]}}`} {
		f.Add([]byte(b), []byte(`"A"`))
		f.Add([]byte(b), []byte(`17`))
	}
	f.Fuzz(func(t *testing.T, body, value []byte) {
		reg, at := registry(captureOf(registryFile, string(body)), []byte(namedSettings))
		if reg != nil && at == "" {
			t.Fatalf("registry %+v at %q", reg, at)
		}
		if len(value) == 0 || !json.Valid(value) {
			return
		}
		for name, a := range reg {
			if name == "" || len(a.values) > maxRegValues {
				t.Fatalf("attribute %q of %d values", name, len(a.values))
			}
			a.judge(value)
		}
	})
}

// A registry stands in for the set's enumeration of an attribute it describes, and leaves it to one it does not.
func TestRegistryOverEnumerations(t *testing.T) {
	st := &staged{at: []string{"Attributes"}, kinds: map[string]byte{"Mode": '"', "Other": '"'},
		enums:    map[string][]string{"Mode": {"X"}, "Other": {"X"}},
		registry: map[string]attribute{"Mode": {kind: "Enumeration", values: []string{"A"}}}}
	for _, c := range []struct {
		name, value string
		want        controller.Verdict
	}{
		{"Mode", `"A"`, controller.Passed}, {"Mode", `"X"`, controller.NotInList},
		{"Other", `"X"`, controller.Passed}, {"Other", `"A"`, controller.NotInList},
	} {
		if got := st.check(controller.Property{Pointer: "/Attributes/" + c.name, Value: json.RawMessage(c.value)}); got !=
			c.want {
			t.Errorf("%s = %s: %v, want %v", c.name, c.value, got, c.want)
		}
	}
}
