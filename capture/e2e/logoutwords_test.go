// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// TestLogoutWords pins that why a session was not deleted, or may be left, is told in fixed words: the session's path
// and its collection are the BMC's to choose.
func TestLogoutWords(t *testing.T) {
	const mark = "bmcChosenQ7"
	collection := "/redfish/v1/" + mark + "/Sessions"
	session := collection + "/" + mark
	root := `{"@odata.id":"/redfish/v1/","Links":{"Sessions":{"@odata.id":"` + collection + `"}}}`
	for name, c := range map[string]struct {
		created []wire.Header
		deleted int
	}{
		"a DELETE refused": {[]wire.Header{{Name: "X-Auth-Token", Value: "tok-1"}, {Name: "Location", Value: session}}, 500},
		"a session not taken": {[]wire.Header{{Name: "X-Auth-Token", Value: "tok-1"},
			{Name: "Location", Value: "/elsewhere/" + mark}}, 204},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"@odata.id":"` + session + `"}`
			b := serveBare(t, func(sc *stubbmc.Script) {
				sc.Auth, sc.Sessions = nil, nil
				sc.Rules = append(sc.Rules, at("/redfish/v1/", root),
					answer("POST", collection, 0, http.StatusCreated, append(c.created,
						wire.Header{Name: "Content-Type", Value: "application/json"},
						wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(body))}), body),
					at(collection, listing(collection, session)), answer("DELETE", session, 0, c.deleted, nil, ""))
			})
			r, _ := newRun(t, b)
			res := complete(t, r)
			if res.sum.Logout == nil {
				t.Fatalf("run = %v; want the logout failed", res)
			}
			if strings.Contains(res.sum.Logout.Error(), mark) {
				t.Errorf("the logout's error quotes a path the BMC chose: %q", res.sum.Logout)
			}
		})
	}
}
