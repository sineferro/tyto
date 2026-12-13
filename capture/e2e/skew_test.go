// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// dated answers GET path's ordinal-th request with a JSON body and the Date fields given.
func dated(path string, ordinal int, body string, dates ...string) stubbmc.Rule {
	var headers []wire.Header
	for _, d := range dates {
		headers = append(headers, wire.Header{Name: "Date", Value: d})
	}
	return withHeaders(path, ordinal, body, headers...)
}

// skewIs holds when capture.json records the skew want, or none when want is nil.
func skewIs(t *testing.T, out string, want *capdir.Skew) {
	t.Helper()
	got := captured(t, out).Skew
	if (got == nil) != (want == nil) || got != nil && *got != *want {
		t.Errorf("capture.json skew %+v, want %+v", got, want)
	}
}

func TestClockSkew(t *testing.T) {
	const root = "/redfish/v1/"
	imf := func(at time.Time) string { return at.UTC().Format(http.TimeFormat) }

	t.Run("T-CAP-076", inBubble(func(t *testing.T) {
		const late = 2 * time.Second
		b := serveTree(t, delayed(dated(root, 0, rootLinking(), imf(epoch.Add(late-9*time.Second))), late))
		r, _ := newRun(t, b)
		clean(t, driven(t, r, b))
		skewIs(t, r.Out.Path, &capdir.Skew{MS: -9000, Seq: 1})
	}))

	t.Run("T-CAP-229", func(t *testing.T) {
		t.Run("the first Date that parses, read when its head arrives", inBubble(func(t *testing.T) {
			const late = 2 * time.Second
			login := answer("POST", coll, 0, 201, []wire.Header{{Name: "X-Auth-Token", Value: "stub-session-token-x"},
				{Name: "Location", Value: session1}, {Name: "Date", Value: "soon"},
				{Name: "Date", Value: imf(epoch.Add(-time.Hour))}, {Name: "Content-Length", Value: "2"}}, "{}")
			rfc850 := epoch.Add(late + 5*time.Second).UTC().Format("Monday, 02-Jan-06 15:04:05 GMT")
			snapshot := delayed(dated(coll, 1, `{"Members":[]}`, rfc850), late)
			b := serveBare(t, func(sc *stubbmc.Script) {
				scripted(session1, login, snapshot)(sc)
				sc.Rules = append(sc.Rules, at(root, rootLinking()))
			})
			r, _ := newRun(t, b)
			clean(t, driven(t, r, b))
			skewIs(t, r.Out.Path, &capdir.Skew{MS: 5000, Seq: 3})
		}))
		t.Run("no Date", inBubble(func(t *testing.T) {
			b := serveTree(t, at(root, rootLinking()))
			r, _ := newRun(t, b)
			clean(t, driven(t, r, b))
			skewIs(t, r.Out.Path, nil)
			data, err := os.ReadFile(filepath.Join(r.Out.Path, "capture.json"))
			if err != nil || strings.Contains(string(data), `"skew"`) {
				t.Errorf("capture.json %s (%v), want no skew field", data, err)
			}
		}))
		t.Run("a malformed head gives none", inBubble(func(t *testing.T) {
			b := serveTree(t, raw("GET", coll, 1, 200, "Date: "+imf(epoch), "X-Odd : 1"),
				dated("/redfish/v1/Systems", 0, `{"Members":[]}`, imf(epoch.Add(-3*time.Second))), at(root, rootLinking()))
			r, _ := newRun(t, b)
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			systems := lineFor(t, d, "GET", "/redfish/v1/Systems")
			if snap := lineFor(t, d, "GET", coll); snap.Seq != 3 || snap.Status != 0 {
				t.Fatalf("the start snapshot is line %d with status %d, want line 3, malformed", snap.Seq, snap.Status)
			}
			skewIs(t, r.Out.Path, &capdir.Skew{MS: -3000, Seq: systems.Seq})
		}))
		t.Run("asctime", inBubble(func(t *testing.T) {
			b := serveTree(t, dated(root, 0, rootLinking(), epoch.Add(-time.Second).UTC().Format(time.ANSIC)))
			r, _ := newRun(t, b)
			clean(t, driven(t, r, b))
			skewIs(t, r.Out.Path, &capdir.Skew{MS: -1000, Seq: 1})
		}))
	})

	t.Run("T-CAP-231", func(t *testing.T) {
		// login answers the scripted login with the Date fields given.
		login := func(dates ...string) stubbmc.Rule {
			headers := []wire.Header{{Name: "X-Auth-Token", Value: "stub-session-token-x"}, {Name: "Location", Value: session1}}
			for _, d := range dates {
				headers = append(headers, wire.Header{Name: "Date", Value: d})
			}
			return answer("POST", coll, 0, 201, append(headers, wire.Header{Name: "Content-Length", Value: "2"}), "{}")
		}
		scriptedTree := func(t *testing.T, first ...stubbmc.Rule) *bmc {
			return serveBare(t, func(sc *stubbmc.Script) { scripted(session1, first...)(sc) })
		}
		for _, c := range []struct {
			name string
			tree func(t *testing.T) *bmc
			want capdir.Skew
		}{
			{"the first of two", func(t *testing.T) *bmc {
				return scriptedTree(t, login(imf(epoch.Add(8*time.Second))),
					dated(root, 0, rootLinking(), imf(epoch.Add(4*time.Second))))
			}, capdir.Skew{MS: 4000, Seq: 1}},
			{"a head 1.5 s late", func(t *testing.T) *bmc {
				return serveTree(t, delayed(dated(root, 0, rootLinking(), imf(epoch)), 1500*time.Millisecond))
			}, capdir.Skew{MS: -1500, Seq: 1}},
			{"rounded toward zero", func(t *testing.T) *bmc {
				return serveTree(t, delayed(dated(root, 0, rootLinking(), imf(epoch)), 2000500*time.Microsecond))
			}, capdir.Skew{MS: -2000, Seq: 1}},
			{"read at the head, not the body's end", func(t *testing.T) *bmc {
				slow := dated(root, 0, rootLinking(), imf(epoch.Add(time.Second)))
				slow.Respond.Trickle = &stubbmc.Trickle{Bytes: 7, Every: time.Second} // four pieces over 3 s
				return serveTree(t, slow)
			}, capdir.Skew{MS: 1000, Seq: 1}},
			{"on the login's answer", func(t *testing.T) *bmc {
				return scriptedTree(t, login(imf(epoch.Add(2*time.Second))), at(root, rootLinking()))
			}, capdir.Skew{MS: 2000, Seq: 2}},
			{"on a 404", func(t *testing.T) *bmc {
				return serveTree(t, answer("GET", "/redfish/v1/Systems", 0, 404, []wire.Header{
					{Name: "Date", Value: imf(epoch.Add(-7 * time.Second))}, {Name: "Content-Length", Value: "0"}}, ""),
					at(root, rootLinking()))
			}, capdir.Skew{MS: -7000, Seq: 4}},
		} {
			t.Run(c.name, inBubble(func(t *testing.T) {
				b := c.tree(t)
				r, _ := newRun(t, b)
				clean(t, driven(t, r, b))
				skewIs(t, r.Out.Path, &c.want)
			}))
		}
	})

}
