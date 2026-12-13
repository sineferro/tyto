// SPDX-License-Identifier: BSD-3-Clause

package record

import "testing"

// FuzzIsCreate holds that a query, whatever follows it, never makes a path a create or not one, and that the
// session path with any query is one.
func FuzzIsCreate(f *testing.F) {
	f.Add("/redfish/v1/Systems", "x=1")
	f.Add(sessionsPath, "")
	f.Add(sessionsPath+"//", "%")
	f.Add(sessionsPath+"/1", "/../..")
	f.Add("/redfish/v1/x/../SessionService/Sessions/", "x")
	f.Fuzz(func(t *testing.T, p, query string) {
		if isCreate("POST", p) != isCreate("POST", p+"?"+query) {
			t.Errorf("%q and %q with the query %q disagree", p, p, query)
		}
		if !isCreate("POST", sessionsPath+"?"+query) {
			t.Errorf("the session path with the query %q is no create", query)
		}
	})
}
