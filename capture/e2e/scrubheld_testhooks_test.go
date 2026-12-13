// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// jsonHead is the head of a JSON answer of body.
func jsonHead(body string) []wire.Header {
	return []wire.Header{{Name: "Content-Type", Value: "application/json"},
		{Name: "Content-Length", Value: strconv.Itoa(len(body))}}
}

// issuing is a login that answers 201 with token, its session at coll/id, the session listed and deleted.
func issuing(id, token string) []stubbmc.Rule {
	session := coll + "/" + id
	created := `{"@odata.id":"` + session + `","Id":"` + id + `"}`
	return []stubbmc.Rule{answer("POST", coll, 0, http.StatusCreated, append([]wire.Header{{Name: "X-Auth-Token",
		Value: token}, {Name: "Location", Value: session}}, jsonHead(created)...), created),
		at(coll, listing(coll, session)), answer("DELETE", session, 0, http.StatusNoContent, nil, "")}
}

// scriptedRoot is a BMC with no auth of its own: the root and rules as given.
func scriptedRoot(t *testing.T, root string, rules ...stubbmc.Rule) *bmc {
	return serveBare(t, func(sc *stubbmc.Script) {
		sc.Auth, sc.Sessions = nil, nil
		sc.Rules = append(append(sc.Rules, at("/redfish/v1/", root)), rules...)
	})
}

// echoOf is the rule of a resource at /redfish/v1/Echo whose Description is text.
func echoOf(text string) stubbmc.Rule {
	return at("/redfish/v1/Echo", `{"@odata.id":"/redfish/v1/Echo","Description":`+quoted(text)+`}`)
}

// TestSecretsHeldBack pins that every secret the run learns is kept from disk, however it reaches the run: a host
// state's value, a token issued in a head cut short or in a chunked trailer, a token the service root names before
// the login issues it, and secrets whose echoes overlap.
func TestSecretsHeldBack(t *testing.T) {
	t.Run("in a host state's value", func(t *testing.T) {
		const systems, one = "/redfish/v1/Systems", "/redfish/v1/Systems/1"
		b := serveTree(t, at("/redfish/v1/", `{"@odata.id":"/redfish/v1/","Systems":`+odata(systems)+`}`),
			at(systems, listing(systems, one)), at(one, `{"@odata.id":"`+one+`","PowerState":"`+password+`"}`))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		holdsNone(t, "the raw capture", r.Out.Path, forms(password))
	})
	t.Run("a token in a chunked trailer is neither taken nor written", func(t *testing.T) {
		const token = "trailerTok9f3aZZ"
		login := stubbmc.Rule{Match: stubbmc.Match{Method: "POST", Path: coll}, Raw: &stubbmc.Raw{Bytes: []byte(
			"HTTP/1.1 201 Created\r\nLocation: " + coll + "/7\r\nContent-Type: application/json\r\n" +
				"Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\nX-Auth-Token: " + token + "\r\n\r\n"), End: stubbmc.RawKeep}}
		b := scriptedRoot(t, rootLinking("/redfish/v1/Echo"), login, echoOf(token))
		r, _ := newRun(t, b)
		if res := complete(t, r); res.sum.Exit != 11 {
			t.Errorf("run = %v; want the login refused: its head carries no token", res)
		}
		for _, e := range b.Log() {
			if v, _ := header(e, "X-Auth-Token"); v == token {
				t.Fatalf("%s %s carried the trailer's token", e.Method, e.Target)
			}
		}
		holdsNone(t, "the raw capture", r.Out.Path, forms(token))
	})
	t.Run("a token in a head cut short", func(t *testing.T) {
		const token = "partialTok7c1dQQ"
		rules := issuing(token, token)
		rules[0].Fault = stubbmc.FaultCloseInHead
		b := scriptedRoot(t, rootLinking(), rules...)
		r, _ := newRun(t, b)
		complete(t, r)
		holdsNone(t, "the raw capture", r.Out.Path, forms(token))
	})
	t.Run("in the service root, before the login issues it", func(t *testing.T) {
		const token = "futureTok4b2eWWW"
		b := scriptedRoot(t, `{"@odata.id":"/redfish/v1/","Oem":{"Hint":"`+token+`"}}`, issuing("7", token)...)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		holdsNone(t, "the raw capture", r.Out.Path, forms(token))
	})
	t.Run("in a resume's service root, before the resume's login issues it", inBubble(func(t *testing.T) {
		const token = "stub-session-token-2" // the stub's second session: the resume's
		root := `{"@odata.id":"/redfish/v1/","Systems":` + odata(hosts) + `,"Chassis":` + odata(enclosures) +
			`,"Oem":{"Hint":"` + token + `"}}`
		b := smallTree(t, answer("GET", "/redfish/v1/", 2, http.StatusOK, jsonHead(root), root))
		dir := killRun(t, killable(t, b), "journal", 7)
		clean(t, resumedSends(t, b, dir, nil))
		holdsNone(t, "the resumed capture", dir, forms(token))
	}))
	t.Run("in the service root of a run on Basic auth, which logs in to nothing", func(t *testing.T) {
		b := scriptedRoot(t, `{"@odata.id":"/redfish/v1/","Oem":{"Hint":"`+password+`"}}`)
		r, _ := newRun(t, b)
		r.Auth.Basic = true
		clean(t, complete(t, r))
		holdsNone(t, "the raw capture", r.Out.Path, forms(password))
		if lines := readOut(t, atrest.Dir{Path: r.Out.Path}).Requests; len(lines) == 0 || lines[0].URL != "/redfish/v1/" {
			t.Errorf("the lines begin %+v, want the service root's", lines[:min(1, len(lines))])
		}
	})
	t.Run("in the certificate's subject and issuer, in capture.json and the journal", inBubble(func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(4), Subject: pkix.Name{CommonName: password},
			NotBefore: epoch.Add(-time.Hour), NotAfter: epoch.Add(24 * time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		b := serveBare(t, func(sc *stubbmc.Script) {
			withCertificate(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key})(sc)
			addRules(smallRules()...)(sc)
		})
		holdsNone(t, "a killed run", killRun(t, killable(t, b), "journal", 3), forms(password))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		holdsNone(t, "the raw capture", r.Out.Path, forms(password))
	}))
	t.Run("where a token's echo overlaps the password's", func(t *testing.T) {
		const token = "ssTAILSECRET9900" // starts with the password's last two bytes
		b := scriptedRoot(t, rootLinking("/redfish/v1/Echo"), append(issuing("7", token), echoOf("fake-pa"+token))...)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		holdsNone(t, "the raw capture", r.Out.Path, []string{token[2:], "TAILSECRET"})
	})
}
