// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

const typedSessions = `{"@odata.type":"#SessionCollection.SessionCollection","Members":[]}`

// rootNaming is a service root whose Links.Sessions is the raw JSON value link.
func rootNaming(link string) []byte {
	return []byte(`{"@odata.id":"/redfish/v1","Links":{"Sessions":{"@odata.id":` + link + `}}}`)
}

// answering answers each path in bodies, 2xx, and nothing else.
func answering(bodies map[string]string) func(string) ([]byte, bool) {
	return func(p string) ([]byte, bool) {
		b, ok := bodies[p]
		return []byte(b), ok
	}
}

func TestNamedSessions(t *testing.T) {
	long := "/redfish/v1/" + strings.Repeat("s", 1024-len("/redfish/v1/"))
	for _, c := range []struct {
		name   string
		root   []byte
		bodies map[string]string
		want   string
	}{
		{"a typed collection the root names", rootNaming(`"/redfish/v1/Sessions"`),
			map[string]string{"/redfish/v1/Sessions": typedSessions}, "/redfish/v1/Sessions"},
		{"the slashed form answered", rootNaming(`"/redfish/v1/Sessions/"`),
			map[string]string{"/redfish/v1/Sessions/": typedSessions}, "/redfish/v1/Sessions"},
		{"a name at the bound", rootNaming(`"` + long + `"`), map[string]string{long: typedSessions}, long},
		{"a name past the bound", rootNaming(`"` + long + `s"`), map[string]string{long + "s": typedSessions}, ""},
		{"an untyped collection", rootNaming(`"/redfish/v1/Sessions"`),
			map[string]string{"/redfish/v1/Sessions": `{"Members":[]}`}, ""},
		{"another type", rootNaming(`"/redfish/v1/Sessions"`),
			map[string]string{"/redfish/v1/Sessions": `{"@odata.type":"#ComputerSystem.v1_0_0.ComputerSystem"}`}, ""},
		{"a path not answered 2xx", rootNaming(`"/redfish/v1/Sessions"`), nil, ""},
		{"a link to another service", rootNaming(`"https://bmc/redfish/v1/Sessions"`),
			map[string]string{"https://bmc/redfish/v1/Sessions": typedSessions}, ""},
		{"a link with a query", rootNaming(`"/redfish/v1/Sessions?x"`),
			map[string]string{"/redfish/v1/Sessions?x": typedSessions}, ""},
		{"a link with a fragment", rootNaming(`"/redfish/v1/Sessions#x"`),
			map[string]string{"/redfish/v1/Sessions": typedSessions}, ""},
		{"a link outside the service", rootNaming(`"/other/Sessions"`),
			map[string]string{"/other/Sessions": typedSessions}, ""},
		{"a link that is no string", rootNaming(`7`), nil, ""},
		{"a root with no link", []byte(`{"@odata.id":"/redfish/v1"}`), nil, ""},
		{"a root that is no JSON", []byte(`{"Links":`), nil, ""},
	} {
		got, ok := redfish.NamedSessions(c.root, answering(c.bodies))
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%s: NamedSessions = %q, %v; want %q", c.name, got, ok, c.want)
		}
	}
}

func FuzzNamedSessions(f *testing.F) {
	f.Add([]byte(rootNaming(`"/redfish/v1/Sessions"`)), []byte(typedSessions))
	f.Add([]byte(rootNaming(`"/redfish/v1/Sessions/"`)), []byte(`{"Members":[]}`))
	f.Add([]byte(rootNaming(`"https://bmc/x"`)), []byte(typedSessions))
	f.Fuzz(func(t *testing.T, root, body []byte) {
		got, ok := redfish.NamedSessions(root, func(string) ([]byte, bool) { return body, true })
		if ok && (!strings.HasPrefix(got, "/redfish/v1/") || len(got) > 1024 || strings.ContainsAny(got, "?#")) {
			t.Fatalf("NamedSessions named %q", got)
		}
	})
}
