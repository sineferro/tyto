// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"reflect"
	"testing"

	"github.com/sineferro/tyto/roost"
)

// FuzzMachine reads whatever it is given: a machine is read or refused in a word of the fixed vocabulary, which no input
// can change, and one that is read reads again the same, whether or not it was kept.
func FuzzMachine(f *testing.F) {
	resources, failures, switches, marks := many(3)
	for _, seed := range []string{
		root, resources, failures, switches, marks, pad(root, 512),
		root + "failures: [{path: /redfish/v1/x, status: 404, form: e, error: {code: C, messageId: M, args: [a]}}]\n",
		root + "hostOff: {dark: [c], status: 503, form: e, edits: [{path: /redfish/v1, pointer: /a, value: 1}]}\n",
		machine + "switches: [s]\nresources:\n  - {path: /redfish/v1, style: c, when: [s], body: {Id: r}}\n" +
			"  - {path: /redfish/v1, style: c, when: [\"!s\"], text: x}\n",
		machine + "resources:\n  - {path: /redfish/v1, style: c, body: {n: 0x10}}\n",
		machine + "resources:\n  - {path: /redfish/v1, style: c, text: x, contentType: ''}\n",
		machine + "resources:\n  - {path: /redfish/v1, style: c, body: {}, other: x}\n",
		machine + "resources:\n  - {path: /redfish/v1, style: c, body: {a: 1, a: 2}}\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := roost.ReadMachine(data)
		if err != nil {
			if !said(err) {
				t.Fatalf("a refusal outside the vocabulary: %q", err)
			}
			return
		}
		again, err := roost.ReadMachine(data)
		if err != nil || !reflect.DeepEqual(m, again) {
			t.Fatalf("read once, and again as another machine (%v)", err)
		}
	})
}
