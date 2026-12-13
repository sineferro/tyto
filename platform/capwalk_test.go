// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"reflect"
	"slices"
	"testing"
)

type okParam struct{}

func (*okParam) check() error { return nil }

type notParam struct{}

func TestWalkCapabilities(t *testing.T) {
	t.Run("a struct of tagged checker pointers gives its tag names in order", func(t *testing.T) {
		type good struct {
			Two *okParam `yaml:"two-b,omitempty"`
			One *okParam `yaml:"one-a"`
		}
		got, err := walkCapabilities(reflect.TypeFor[good]())
		if err != nil || !slices.Equal(got, []string{"two-b", "one-a"}) {
			t.Errorf("walk = %v, %v; want [two-b one-a]", got, err)
		}
	})
	t.Run("the real set of capabilities walks clean and names what On names", func(t *testing.T) {
		names, err := walkCapabilities(reflect.TypeFor[Capabilities]())
		if err != nil || len(names) == 0 || !slices.Equal(names, CapabilityNames()) {
			t.Errorf("walk = %v, %v; want %v", names, err, CapabilityNames())
		}
		got := (Capabilities{Reset: &Reset{}, PostCode: &PostCode{}}).On()
		if !slices.Equal(got, []string{"reset", "post-code"}) {
			t.Errorf("On = %v; want [reset post-code]", got)
		}
		if got := (Capabilities{}).On(); len(got) != 0 {
			t.Errorf("On of none = %v", got)
		}
	})
	for name, typ := range map[string]reflect.Type{
		"a field that is not a pointer": reflect.TypeFor[struct {
			A okParam `yaml:"a"`
		}](),
		"a pointer to a type that checks nothing": reflect.TypeFor[struct {
			A *notParam `yaml:"a"`
		}](),
		"a field with no tag": reflect.TypeFor[struct{ A *okParam }](),
		"a field with a dash": reflect.TypeFor[struct {
			A *okParam `yaml:"-"`
		}](),
		"a map field": reflect.TypeFor[struct {
			A map[string]*okParam `yaml:"a"`
		}](),
		"an unexported field": reflect.TypeFor[struct {
			a *okParam `yaml:"a"`
		}](),
		"a repeated tag": reflect.TypeFor[struct {
			A *okParam `yaml:"a"`
			B *okParam `yaml:"a"`
		}](),
		"a type that is not a struct": reflect.TypeFor[int](),
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			if got, err := walkCapabilities(typ); err == nil {
				t.Errorf("walk = %v, nil; want an error", got)
			}
		})
	}
}

// Every capability's parameters are checked by the capability itself.
func TestParamChecks(t *testing.T) {
	for _, c := range []struct {
		name string
		caps Capabilities
		ok   bool
	}{
		{"reset of a known act", Capabilities{Reset: &Reset{Acts: map[string]ResetAct{"On": ActOn}}}, true},
		{"reset of an unknown act", Capabilities{Reset: &Reset{Acts: map[string]ResetAct{"On": "explode"}}}, false},
		{"a boot override with an empty mode", Capabilities{BootOverride: &BootOverride{Modes: []string{""}}}, false},
		{"a boot override", Capabilities{BootOverride: &BootOverride{Modes: []string{"UEFI"}}}, true},
		{"stored settings of nothing", Capabilities{StoredSettings: &StoredSettings{}}, false},
		{"virtual media of no protocol", Capabilities{VirtualMedia: &VirtualMedia{}}, false},
		{"virtual media of one", Capabilities{VirtualMedia: &VirtualMedia{Protocols: []string{"HTTP"}}}, true},
		{"a post code of no codes", Capabilities{PostCode: &PostCode{Resource: "{manager}/P", Pointer: "/C", Off: "0"}}, false},
		{"password keeps sessions", Capabilities{PasswordKeepsSessions: &PasswordKeepsSessions{}}, true},
		{"none", Capabilities{}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.caps.check(); (err == nil) != c.ok {
				t.Errorf("check = %v; want ok %v", err, c.ok)
			}
		})
	}
}
