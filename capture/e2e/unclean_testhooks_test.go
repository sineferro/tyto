// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// TestUncleanEnds pins that a body ending uncleanly within a secret, cut short or at the cap, as it is read or as it
// is held until the run knows its secrets, keeps none of the secret's bytes: what of it came is redacted; that one
// ending cleanly in bytes that only begin the password keeps them; and that a held coded body nothing of which
// decoded has no file.
func TestUncleanEnds(t *testing.T) {
	const echo, root = "/redfish/v1/Echo", "/redfish/v1/"
	before := func(at string) string { return `{"@odata.id":"` + at + `","D":"` + strings.Repeat("x", 40) }
	// lineOf runs on a BMC answering target with rule, and gives the error and body file of its line, nil for none.
	lineOf := func(t *testing.T, target string, rule stubbmc.Rule, maxBody int64) (string, []byte) {
		t.Helper()
		var b *bmc
		if target == root {
			b = serveBare(t, func(sc *stubbmc.Script) {
				sc.Auth, sc.Sessions = nil, nil
				sc.Rules = append(sc.Rules, rule)
			})
		} else {
			b = serveTree(t, at(root, rootLinking(echo)), rule)
		}
		r, _ := newRun(t, b)
		if maxBody > 0 {
			r.Limits.MaxBody = maxBody
		}
		complete(t, r)
		for _, l := range readOut(t, atrest.Dir{Path: r.Out.Path}).Requests {
			if l.URL != target {
				continue
			}
			if l.Body == nil {
				return l.Error, nil
			}
			data, err := os.ReadFile(filepath.Join(r.Out.Path, l.Body.File))
			if err != nil {
				t.Fatal(err)
			}
			return l.Error, data
		}
		t.Fatalf("no line of %s", target)
		return "", nil
	}
	cutShort := func(t *testing.T, target string) {
		body := before(target) + password + strings.Repeat("y", len(before(target))+1) + `"}`
		came := len(body)/2 - len(before(target)) // the stub cuts at half the body
		rule := answer("GET", target, 0, http.StatusOK, jsonHead(body), body)
		rule.Fault = stubbmc.FaultResetMidBody
		if _, data := lineOf(t, target, rule, 0); came < 2 || came >= len(password) ||
			string(data) != before(target)+credential.Redaction(came) {
			t.Errorf("the body kept is %q, want the password's first %d bytes redacted", data, came)
		}
	}
	t.Run("cut short within the password", func(t *testing.T) { cutShort(t, echo) })
	t.Run("held, cut short within the password", func(t *testing.T) { cutShort(t, root) })
	t.Run("cut at the cap within the password", func(t *testing.T) {
		body := before(echo) + password + `"}`
		capped := len(before(echo)) + 5
		_, data := lineOf(t, echo, answer("GET", echo, 0, http.StatusOK, jsonHead(body), body), int64(capped))
		if string(data) != (before(echo) + credential.Redaction(5))[:capped] {
			t.Errorf("the body kept is %q, want the password's first 5 bytes redacted, kept to the cap", data)
		}
	})
	t.Run("ending cleanly in what only begins the password", func(t *testing.T) {
		body := before(echo) + password[:5]
		if _, data := lineOf(t, echo, answer("GET", echo, 0, http.StatusOK, jsonHead(body), body), 0); string(data) != body {
			t.Errorf("the body kept is %q, want it whole", data)
		}
	})
	t.Run("held, a coded body nothing of which decoded has no file", func(t *testing.T) {
		const garbage = "not a gzip stream"
		head := append(jsonHead(garbage), wire.Header{Name: "Content-Encoding", Value: "gzip"})
		if words, data := lineOf(t, root, answer("GET", root, 0, http.StatusOK, head, garbage), 0); data != nil ||
			words != "a content coding not read" {
			t.Errorf("the line has error %q and a body file of %q, want the coding's error and none", words, data)
		}
	})
}
