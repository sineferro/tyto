// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"cmp"
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// TestRefusedResource pins that a 401 the run's credentials outlive is the resource's own answer: it is recorded, told and
// passed by, at the cost of one request each and one login in all, while credentials no longer taken still end the run.
func TestRefusedResource(t *testing.T) {
	const window = time.Minute
	refusing := func(path string, ordinal int) stubbmc.Rule { return answer("GET", path, ordinal, 401, nil, "") }
	letters := lettered[:6]
	// tree links each letter from the root, and a child from the last.
	child := letters[5] + "/Child"
	tree := func(t *testing.T, first ...stubbmc.Rule) *bmc {
		rules := slices.Clone(first)
		rules = append(rules, at("/redfish/v1/", rootLinking(letters...)), at(letters[5], `{"C":`+odata(child)+`}`),
			at(child, "{}"))
		for _, l := range letters[:5] {
			rules = append(rules, at(l, "{}"))
		}
		return serveTree(t, rules...)
	}
	logged := func(r *capture.Run) *bytes.Buffer {
		var log bytes.Buffer
		r.Log = slog.New(slog.NewJSONHandler(&log, nil))
		return &log
	}
	for _, basic := range []bool{false, true} {
		t.Run("many resources refused, Basic auth "+asText(basic), inBubble(func(t *testing.T) {
			var rules []stubbmc.Rule
			for _, l := range letters[:5] {
				rules = append(rules, refusing(l, 0))
			}
			b := tree(t, rules...)
			r, _ := newRun(t, b)
			r.Auth.Basic, r.Limits.Interval = basic, 2*window // no login is recent
			log := logged(r)
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			for i, l := range letters[:5] {
				want := 1
				if i == 0 && !basic {
					want = 2 // asked again after a login
				}
				lines := linesOf(d, "GET", l)
				if len(lines) != want || lines[len(lines)-1].Status != 401 {
					t.Errorf("%s has lines %v, want %d, the last its 401", l, lines, want)
				}
				if !bytes.Contains(log.Bytes(), []byte(`"url":"`+l+`"`)) {
					t.Errorf("the log does not name %s: %s", l, log)
				}
			}
			asked := slices.DeleteFunc(linesOf(d, "GET", coll), func(l capdir.Request) bool { return l.Phase != "health" })
			if len(asked) != 5 {
				t.Errorf("the run asked %d times whether its credentials stand, want once for each refusal", len(asked))
			}
			logins := 2
			if basic {
				logins = 0
			}
			if n := count(b.Log(), "POST", coll); n != logins {
				t.Errorf("%d logins, want %d", n, logins)
			}
			wasRead(t, b, letters[5], child)
		}))
		t.Run("a resource refused, then what the run had read, Basic auth "+asText(basic), inBubble(func(t *testing.T) {
			b := tree(t, refusing(letters[0], 0), refusing(letters[1], 0), refusing(coll, 3))
			r, _ := newRun(t, b)
			r.Auth.Basic = basic
			ended(t, driven(t, r, b), r.Out.Path, 11, "auth")
			if n := count(b.Log(), "GET", letters[2]); n != 0 {
				t.Errorf("the run went on to %s", letters[2])
			}
		}))
		t.Run("a resume that meets a refusal first goes on, Basic auth "+asText(basic), inBubble(func(t *testing.T) {
			b := tree(t, fault("GET", letters[1], 1, stubbmc.FaultHang), refusing(letters[1], 0))
			r := killable(t, b)
			r.Auth.Basic = basic
			cancelled(t, b, r, sent("GET", letters[1]))
			clean(t, resumeIn(t, b, r.Out.Path, func(r *capture.Run) { r.Auth.Basic = basic }))
			wasRead(t, b, child)
		}))
		t.Run("a resume refused what the first run had read ends, Basic auth "+asText(basic), inBubble(func(t *testing.T) {
			rules := []stubbmc.Rule{fault("GET", letters[1], 1, stubbmc.FaultHang)}
			for n := 2; n < 8; n++ {
				rules = append(rules, refusing(coll, n))
			}
			for _, l := range letters[1:] {
				rules = append(rules, refusing(l, 0))
			}
			b := tree(t, rules...)
			r := killable(t, b)
			r.Auth.Basic = basic
			cancelled(t, b, r, sent("GET", letters[1]))
			ended(t, resumeIn(t, b, r.Out.Path, func(r *capture.Run) { r.Auth.Basic = basic }), r.Out.Path, 11, "auth")
		}))
	}
	t.Run("a session that expires after a refusal is replaced, and the resource read", inBubble(func(t *testing.T) {
		b := tree(t, refusing(letters[0], 0), refusing(letters[1], 1), refusing(coll, 3))
		r, _ := newRun(t, b)
		r.Limits.Interval = 2 * window
		clean(t, driven(t, r, b))
		statusesAre(t, readOut(t, r.Out), letters[1], 401, 200)
		if n := count(b.Log(), "POST", coll); n != 3 {
			t.Errorf("%d logins, want the first, the refusal's and the expiry's", n)
		}
	}))
	t.Run("a login refused after a refusal is sent once, and ends the run", inBubble(func(t *testing.T) {
		b := tree(t, refusing(letters[0], 0), refusing(letters[1], 0), refusing(coll, 3), answer("POST", coll, 3, 401, nil, ""))
		r, _ := newRun(t, b)
		r.Limits.Interval = 2 * window
		ended(t, driven(t, r, b), r.Out.Path, 11, "auth")
		if n := count(b.Log(), "POST", coll); n != 3 {
			t.Errorf("%d logins, want the refused one the last", n)
		}
		lastIs(t, b, "DELETE", coll+"/2")
	}))
	t.Run("nothing read before the refusal: recorded, and the run goes on", inBubble(func(t *testing.T) {
		b := tree(t, refusing(coll, 1), refusing(coll, 2))
		r, _ := newRun(t, b)
		clean(t, driven(t, r, b))
		wasRead(t, b, child)
	}))
	for _, open := range []string{"", "/redfish", "/redfish/v1/$metadata", "/redfish/v1/odata"} {
		t.Run("a login that opens nothing but "+cmp.Or(open, "the root")+" ends the run, and a resume of one stopped before",
			inBubble(func(t *testing.T) {
				closed := func(first ...stubbmc.Rule) *bmc {
					for _, p := range append([]string{coll, hosts}, letters...) {
						first = append(first, refusing(p, 0))
					}
					if open != "" {
						first = append(first, at(open, "{}"))
					}
					return tree(t, first...)
				}
				b := closed()
				r, _ := newRun(t, b)
				ended(t, driven(t, r, b), r.Out.Path, 11, "auth")
				b = closed(fault("GET", letters[4], 1, stubbmc.FaultHang), answer("GET", letters[4], 0, 404, nil, ""),
					answer("GET", letters[5], 0, 404, nil, ""))
				r = killable(t, b)
				cancelled(t, b, r, sent("GET", letters[4]))
				ended(t, resumeIn(t, b, r.Out.Path, nil), r.Out.Path, 11, "auth")
			}))
	}
	t.Run("a session that expires is replaced where what was read first needs none", inBubble(func(t *testing.T) {
		b := tree(t, refusing(coll, 0), refusing(hosts, 0), at("/redfish", "{}"), refusing(letters[0], 2),
			refusing(letters[1], 1))
		r, _ := newRun(t, b)
		r.Limits.Interval = 2 * window
		clean(t, driven(t, r, b))
		statusesAre(t, readOut(t, r.Out), letters[1], 401, 200)
	}))
	t.Run("a resume does not ask again for a refused resource, settled when the run stopped", inBubble(func(t *testing.T) {
		b := tree(t, refusing(hosts, 0), refusing(letters[0], 0), refusing(letters[1], 0),
			fault("GET", letters[2], 1, stubbmc.FaultHang))
		r := killable(t, b)
		cancelled(t, b, r, sent("GET", letters[2]))
		clean(t, resumeIn(t, b, r.Out.Path, nil))
		if n, m := count(b.Log(), "GET", letters[0]), count(b.Log(), "GET", letters[1]); n != 2 || m != 1 {
			t.Errorf("%s and %s were asked %d and %d times, want 2 and 1, none by the resume", letters[0], letters[1], n, m)
		}
		wasRead(t, b, child)
	}))
	t.Run("a resume after a stop right at a refusal goes on past it", inBubble(func(t *testing.T) {
		b := tree(t, refusing(letters[0], 0))
		r := killable(t, b)
		// The answer that settles the refusal is the last line the first run writes.
		lines := dryRun(t, func(t *testing.T) *bmc { return tree(t, refusing(letters[0], 0)) }, nil)
		settled := slices.IndexFunc(lines, func(l capdir.Request) bool { return l.Phase == "health" })
		dir := killRun(t, r, "journal", lines[settled].Seq)
		clean(t, resumeIn(t, b, dir, nil))
		if n := count(b.Log(), "GET", letters[0]); n != 2 {
			t.Errorf("%s was asked %d times, want 2, none by the resume", letters[0], n)
		}
	}))
	t.Run("a signal before the refusal is settled: the resume asks again", inBubble(func(t *testing.T) {
		b := tree(t, refusing(letters[5], 1), refusing(letters[5], 2), fault("GET", coll, 2, stubbmc.FaultHang))
		r := killable(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		w := launchWatched(t, ctx, r, b)
		w.reach(t, func(log []stubbmc.Entry) bool { return count(log, "GET", coll) == 2 })
		cancel()
		ended(t, w.finish(t), r.Out.Path, 10, "signal")
		clean(t, resumeIn(t, b, r.Out.Path, nil))
		wasRead(t, b, child)
	}))
}
