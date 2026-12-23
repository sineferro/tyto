// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// forms are the ways a body or a header may carry each secret: as it is and in base64, padded and not, standard
// and for URLs.
func forms(secrets ...string) []string {
	var out []string
	for _, s := range secrets {
		out = append(out, s)
		for _, e := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding,
			base64.RawURLEncoding} {
			out = append(out, e.EncodeToString([]byte(s)))
		}
	}
	return out
}

// holdsNone fails when any file under dir holds any of the forms.
func holdsNone(t *testing.T, what, dir string, forms []string) {
	t.Helper()
	for name, data := range treeOf(t, dir) {
		for _, f := range forms {
			if strings.Contains(data, f) {
				t.Errorf("%s: %s holds a secret of %d bytes", what, name, len(f))
			}
		}
	}
}

// TestEchoedSecrets pins that a BMC echoing the password it was sent, or the token it issued, gets neither into the
// capture: capture scrubs its own secrets as it writes.
func TestEchoedSecrets(t *testing.T) {
	const (
		echo  = "/redfish/v1/Echo"
		token = "stub-session-token-1"
	)
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
	secrets := forms(password, token, user+":"+password)
	rawHoldsNone := func(t *testing.T, dir string) {
		t.Helper()
		holdsNone(t, "the raw capture", dir, secrets)
	}

	t.Run("in a body, a header and a reason", func(t *testing.T) {
		body := `{"@odata.id":"` + echo + `","Description":"` + password + `","Token":"` + token + `","B":"` +
			base64.StdEncoding.EncodeToString([]byte(password)) + `","Basic":"` + basic + `","Ref":` +
			odata(echo+"/"+token) + `}`
		rule := answer("GET", echo, 0, 200, []wire.Header{{Name: "Content-Type", Value: "application/json"},
			{Name: "Content-Length", Value: strconv.Itoa(len(body))}, {Name: "X-Echo", Value: token}}, body)
		rule.Respond.Reason = "OK " + password
		b := serveTree(t, at("/redfish/v1/", rootLinking(echo)), rule)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		rawHoldsNone(t, r.Out.Path)
	})

	t.Run("in a refused login's answer", func(t *testing.T) {
		body := `{"error":{"message":"the password ` + password + ` is wrong"}}`
		b := serveTree(t, at("/redfish/v1/", rootLinking()), answer("POST", coll, 0, http.StatusUnauthorized,
			[]wire.Header{{Name: "Content-Type", Value: "application/json"},
				{Name: "Content-Length", Value: strconv.Itoa(len(body))}}, body))
		r, _ := newRun(t, b)
		if res := complete(t, r); res.sum.Exit != 11 {
			t.Fatalf("run = %v; want the login refused", res)
		}
		rawHoldsNone(t, r.Out.Path)
	})

	const same = "tokSameAsId7f3a"
	// sameAs is a BMC whose session at id is issued the token token.
	sameAs := func(t *testing.T, id, token string) *bmc {
		session := coll + "/" + id
		created := `{"@odata.id":"` + session + `","Id":"` + id + `"}`
		return serveBare(t, func(sc *stubbmc.Script) {
			sc.Auth, sc.Sessions = nil, nil
			sc.Rules = append(sc.Rules, at("/redfish/v1/", rootLinking()),
				answer("POST", coll, 0, http.StatusCreated, []wire.Header{{Name: "X-Auth-Token", Value: token},
					{Name: "Location", Value: session}, {Name: "Content-Type", Value: "application/json"},
					{Name: "Content-Length", Value: strconv.Itoa(len(created))}}, created),
				at(coll, listing(coll, session)), answer("DELETE", session, 0, http.StatusNoContent, nil, ""))
		})
	}

	t.Run("a journal names a session only when its path holds no secret, and knows the other by digest", func(t *testing.T) {
		for _, c := range []struct {
			id     string
			hidden int
		}{{same, 1}, {"7", 0}} {
			r := killable(t, sameAs(t, c.id, same))
			dir := killRun(t, r, "line", 3)
			j := journalOf(t, dir)
			if named := len(j.Sessions) == 1 && j.Sessions[0] == coll+"/"+c.id; named == (c.hidden == 1) ||
				len(j.HiddenSessions) != c.hidden || j.SessionsDropped != 0 {
				t.Errorf("session %s: the journal names %d sessions, hides %d and drops %d; want it named %v", c.id,
					len(j.Sessions), len(j.HiddenSessions), j.SessionsDropped, c.hidden == 0)
			}
			holdsNone(t, "the killed run", dir, forms(same))
		}
	})

	t.Run("as a session id, in its Location and its DELETE: a policy stop, the session deleted", func(t *testing.T) {
		session := coll + "/" + same
		b := sameAs(t, same, same)
		r, _ := newRun(t, b)
		if res := complete(t, r); res.sum.Exit != 4 || res.sum.Stop != capdir.StopPolicy || res.sum.Logout != nil {
			t.Errorf("run = %v; want exit 4, a policy stop, the session deleted", res)
		}
		if !slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool { return e.Method == "DELETE" && e.Target == session }) {
			t.Errorf("the run sent %v, with no DELETE of %s", targets(b.Log()), session)
		}
		if d := readOut(t, r.Out); len(linesOf(d, "DELETE", session)) != 0 {
			t.Error("the logout's line names the session as the BMC gave it")
		}
		rawHoldsNone(t, r.Out.Path)
		holdsNone(t, "the raw capture", r.Out.Path, forms(same))
	})
}
