// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// TestSecretInKeyPath pins that a secret within a path the run keys on, which the capture would name as another
// path than the BMC's, ends the run as a policy stop once the login is in, its session deleted; and that a secret
// in no such path ends nothing.
func TestSecretInKeyPath(t *testing.T) {
	const other = "/redfish/v1/Other-" + password
	loginIn := func(collection, id, token string) []stubbmc.Rule {
		session := collection + "/" + id
		created := `{"@odata.id":"` + session + `"}`
		return []stubbmc.Rule{answer("POST", collection, 0, http.StatusCreated, append([]wire.Header{
			{Name: "X-Auth-Token", Value: token}, {Name: "Location", Value: session}}, jsonHead(created)...), created),
			at(collection, listing(collection, session)), answer("DELETE", session, 0, http.StatusNoContent, nil, "")}
	}
	for _, c := range []struct {
		name, root string
		login      []stubbmc.Rule
		exit       int
		basic      bool
	}{
		{"a token that is the session's id", rootLinking(), issuing("tokSessId7c2f0000", "tokSessId7c2f0000"), 4, false},
		{"the password within the session collection's path",
			`{"@odata.id":"/redfish/v1/","Links":{"Sessions":{"@odata.id":"` + other + `"}}}`,
			loginIn(other, "7", "tokColl5d1e9a000"), 4, false},
		{"a token holding the password", rootLinking(), issuing("7", "tok-"+password+"-000"), 4, false},
		{"a token in no path the run keys on", rootLinking(), issuing("7", "tokNone8b3f1c000"), 0, false},
		{"on Basic auth, the password within the session collection's path",
			`{"@odata.id":"/redfish/v1/","Links":{"Sessions":{"@odata.id":"` + other + `"}}}`, nil, 4, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := scriptedRoot(t, c.root, c.login...)
			r, _ := newRun(t, b)
			r.Auth.Basic = c.basic
			res := complete(t, r)
			if res.sum.Exit != c.exit || c.exit == 4 && res.sum.Stop != capdir.StopPolicy {
				t.Errorf("run = %v; want exit %d", res, c.exit)
			}
			if c.basic {
				return
			}
			for _, e := range b.Log() {
				if e.Method == "DELETE" {
					return
				}
			}
			t.Errorf("the run sent %v, with no DELETE of its session", targets(b.Log()))
		})
	}
}

// TestResumeLosesRedactedLinks pins that a resume, which reads the earlier run's bodies back as written, never
// requests a link holding a redaction, but reports it as skipped for one; and that a run fetches the same link.
func TestResumeLosesRedactedLinks(t *testing.T) {
	const acct = "/redfish/v1/AccountService/Accounts/" + user // the password is the user name in these
	tree := func(t *testing.T) *bmc {
		return scriptedRoot(t, rootLinking(acct), append(issuing("7", "tokAcct6e0b2d000"),
			at(acct, `{"@odata.id":"`+acct+`","UserName":"`+user+`"}`))...)
	}
	linkTo := func(t *testing.T, dir string) capdir.Link {
		t.Helper()
		for _, l := range readOut(t, atrest.Dir{Path: dir}).Links {
			if strings.HasPrefix(l.Key, "/redfish/v1/AccountService/Accounts/") {
				return l
			}
		}
		t.Fatalf("links.jsonl holds no link to the account")
		return capdir.Link{}
	}
	t.Run("a run fetches it", func(t *testing.T) {
		b := tree(t)
		r, _ := newRun(t, b)
		r.Auth.Password = user
		clean(t, complete(t, r))
		if !slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool { return e.Target == acct }) {
			t.Errorf("the run sent %v, never %s", targets(b.Log()), acct)
		}
		if l := linkTo(t, r.Out.Path); l.Action != capdir.ActionFetched {
			t.Errorf("the link is %+v, want fetched", l)
		}
	})
	t.Run("fetched before the kill, a resume's second pass leaves it out, as a run's takes it", inBubble(
		func(t *testing.T) {
			b := scriptedRoot(t, rootLinking(acct), append(issuing("7", "tokAcct6e0b2d000"), at(coll+"/7", odata(coll+"/7")),
				at(acct, `{"@odata.id":"`+acct+`","@odata.type":"`+sensorKind+`","UserName":"`+user+`"}`))...)
			all := func(r *capture.Run) {
				r.Auth.Password, r.Pass2, r.Limits.Pass2Changes = user, capture.Pass2All, 10000
			}
			r := killable(t, b)
			all(r)
			dir := killRun(t, r, "journal", 12) // past the account's line
			n := len(b.Log())
			clean(t, resumeIn(t, b, dir, all))
			for _, e := range b.Log()[n:] {
				if strings.Contains(e.Target, "redacted") || e.Target == acct {
					t.Errorf("the resume sent %s %s", e.Method, e.Target)
				}
			}
			if v := readOut(t, atrest.Dir{Path: dir}).Volatile; slices.ContainsFunc(v.Resources, func(e capdir.Refetch) bool {
				return strings.Contains(e.URL, "AccountService")
			}) {
				t.Errorf("volatile.json lists the account: %+v", v.Resources)
			}
			fresh, _ := newRun(t, b)
			all(fresh)
			clean(t, driven(t, fresh, b))
			if v := readOut(t, fresh.Out).Volatile; !slices.ContainsFunc(v.Resources, func(e capdir.Refetch) bool {
				return strings.Contains(e.URL, "AccountService")
			}) {
				t.Errorf("a run's volatile.json lists no account: %+v", v.Resources)
			}
		}))
	t.Run("a resume reports it skipped, as redacted", inBubble(func(t *testing.T) {
		b := tree(t)
		r := killable(t, b)
		r.Auth.Password = user
		dir := killRun(t, r, "journal", 3)
		n := len(b.Log())
		clean(t, resumeIn(t, b, dir, func(rr *capture.Run) { rr.Auth.Password = user }))
		for _, e := range b.Log()[n:] {
			if strings.Contains(e.Target, "redacted") || e.Target == acct {
				t.Errorf("the resume sent %s %s", e.Method, e.Target)
			}
		}
		if l := linkTo(t, dir); l.Action != capdir.ActionSkipped || l.Rule != capdir.RuleRedacted {
			t.Errorf("the link is %+v, want skipped as redacted", l)
		}
	}))
}

// TestTokenLength pins that a token shorter than 16 bytes or longer than 4 KiB is a policy stop, its session
// deleted and the service root's and the login's bodies, held until the token was known, dropped unwritten; and
// that one longer than a header line is never taken at all.
func TestTokenLength(t *testing.T) {
	for _, c := range []struct {
		n       int
		exit    int
		deleted bool
	}{{15, 4, true}, {16, 0, true}, {4 << 10, 0, true}, {4<<10 + 1, 4, true}, {64 << 10, 11, false}} {
		token := strings.Repeat("t", c.n)
		b := scriptedRoot(t, rootLinking(), issuing("7", token)...)
		r, _ := newRun(t, b)
		res := complete(t, r)
		deleted := slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool {
			v, _ := header(e, "X-Auth-Token")
			return e.Method == "DELETE" && e.Target == coll+"/7" && v == token
		})
		if res.sum.Exit != c.exit || deleted != c.deleted || c.exit == 4 && res.sum.Stop != capdir.StopPolicy {
			t.Errorf("a token of %d bytes: run = %v, its session deleted %t; want exit %d, deleted %t", c.n, res,
				deleted, c.exit, c.deleted)
		}
		holdsNone(t, "the capture", r.Out.Path, []string{token})
		if c.exit == 11 {
			continue
		}
		for _, l := range readOut(t, r.Out).Requests {
			if held := l.URL == "/redfish/v1/" || l.Method == "POST" && l.URL == coll; held && (l.Body != nil) != (c.exit == 0) {
				t.Errorf("a token of %d bytes: %s %s has body file %v; want one only when the token is taken", c.n,
					l.Method, l.URL, l.Body)
			}
		}
	}
}
