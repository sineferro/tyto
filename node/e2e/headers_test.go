// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
)

func TestFailures(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-023", func(t *testing.T) {
		c := newCraftedForms(t)
		forms := map[importer.BodyClass]int{}
		for _, f := range c.r.store.Failures() {
			forms[f.Form]++
			got := c.r.Fetch(t, "GET", f.Path)
			asCaptured(t, "GET "+f.Path, got, f)
			if d := date(t, got); !d.Equal(epoch) {
				t.Errorf("GET %s: Date %v, want the node clock's %v", f.Path, d, epoch)
			}
		}
		if forms[importer.FormHTML] != 1 || forms[importer.FormEmpty] != 1 || forms[importer.FormRedfish] != 1 {
			t.Errorf("the capture's failures are of forms %v, want one HTML, one empty and one Redfish", forms)
		}
	})
}

// missingForm is how the machine file says a path it does not have is answered: the content type and body of its error
// form, which an empty one leaves unset.
func missingForm(t *testing.T, m *machines.M, p string) (contentType, body string) {
	t.Helper()
	for _, miss := range m.Machine.Answers.Missing {
		if strings.HasPrefix(p, miss.Under) {
			form, ok := m.Machine.Errors[miss.Form]
			if !ok {
				t.Fatalf("machine %s answers a missing path in the form %q it does not define", m.Name, miss.Form)
			}
			return form.ContentType, form.Body
		}
	}
	t.Fatalf("machine %s says nothing of a missing path at %s", m.Name, p)
	return "", ""
}

func TestNotFound(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-025", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			r := replayMachine(t, m, fixtures.CaptureDirPasses)
			probes := probeAnswers(t, r.store)
			// The probes are the BMC's own answers to a path it has not and to a Chassis member it has not.
			ids := []capdir.ProbeID{"unknown-path"}
			if m.Chassis() != "" {
				ids = append(ids, "unknown-chassis")
			}
			for _, id := range ids {
				p, ok := probes[id]
				if !ok {
					t.Fatalf("the capture holds no answer to its %s probe", id)
				}
				asCaptured(t, "GET "+p.Target, r.Fetch(t, "GET", p.Target), *p.Answer)
			}
			// Any other path the BMC lacks is answered in the form the machine gives for it, and as its probe was.
			wantType, wantBody := missingForm(t, m, m.System())
			page := probes["unknown-path"].Answer
			for _, p := range []string{m.System() + "/TytoAbsent", m.Manager() + "/TytoAbsent/Deeper"} {
				want := *page
				want.Path = p
				got := r.Fetch(t, "GET", p)
				asCaptured(t, "GET "+p, got, want)
				ct, _ := value(got.Headers, "Content-Type")
				if got.Status != 404 || string(got.Body) != wantBody || ct != wantType {
					t.Errorf("GET %s = %d %q (%q), want 404 in the machine's missing form %q (%q)", p, got.Status, got.Body,
						ct, wantBody, wantType)
				}
			}
			// A path the relayed controller lacks is answered as its family has it answer one, not as the BMC does.
			if relayed := m.Relayed(0); relayed != "" {
				under := relayed + "/TytoAbsent"
				got := r.Fetch(t, "GET", under)
				code, id := errorObject(t, got.Body)
				errs := relayErrors(t, m)
				if got.Status != 404 || code != errs.Code.V+"ResourceNotFound" || id != errs.MessageID.V+"ResourceNotFound" {
					t.Errorf("GET %s = %d code %q id %q, want 404 in the relayed controller's ResourceNotFound", under,
						got.Status, code, id)
				}
				if bmc := family(t, m).Errors; errs.Code.V == bmc.Code.V || errs.MessageID.V == bmc.MessageID.V {
					t.Errorf("the relayed controller's error form is the BMC's: %q", errs.Code.V)
				}
			}
		})
	})
}

func TestContentLength(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-027", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			r := replayMachine(t, m, fixtures.CrawlDir)
			check := func(method, p string, at int) {
				t.Helper()
				got := r.Fetch(t, method, p)
				v, n := value(got.Headers, "Content-Length")
				if n != 1 || v != strconv.Itoa(len(got.Body)) {
					t.Errorf("%s %s: %d Content-Length %q for a %d-byte body, want one, the body's", method, p, n, v,
						len(got.Body))
				}
				if at >= 0 && (at >= len(got.Headers) || !strings.EqualFold(got.Headers[at].Name, "Content-Length")) {
					t.Errorf("%s %s: Content-Length moved from its captured place %d: %q", method, p, at, head(got.Headers))
				}
			}
			all := append(r.store.Resources(), r.store.Failures()...)
			if len(all) == 0 {
				t.Fatal("the capture holds nothing")
			}
			for _, res := range all {
				at := slices.IndexFunc(res.Headers, func(h importer.Header) bool {
					return strings.EqualFold(h.Name, "Content-Length")
				})
				if at < 0 {
					t.Fatalf("%s: the captured head holds no Content-Length", res.Path)
				}
				if strings.TrimSuffix(res.Path, "/") == sessionsAt {
					at = -1 // live state: its head is the captured one's without the ETag that named the captured body
				}
				check("GET", res.Path, at)
			}
			owned := []string{m.System()}
			if m.Relayed(0) != "" {
				owned = append(owned, m.Relayed(0))
			}
			for _, p := range owned {
				check("GET", p+"/TytoAbsent", -1)
				check("PATCH", p, -1)
			}
			check("GET", path.Dir(m.Chassis())+"/TytoAbsent", -1)
		})
	})
}

func TestFingerprints(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-040", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			type level struct {
				name  string
				on    []string
				paths []string
			}
			levels := []level{{"reference", nil, []string{m.System(), m.Relayed(0)}}}
			stub := earlyStub(t, m)
			switch {
			case stub != "":
				levels = append(levels, level{"early", []string{"early"}, []string{m.System(), stub}})
			case slices.Contains(m.Machine.Switches, "early"):
				levels = append(levels, level{"early", []string{"early"}, []string{m.System()}})
			default:
				t.Logf("n/a: machine %s has no early level", m.Name)
			}
			for _, c := range levels {
				r := replayMachine(t, m, fixtures.CrawlDir, c.on...)
				marks := marksOf(m.Families(t), r.store)
				labels := map[answerer.ID]bool{}
				for _, p := range c.paths {
					want, ok := r.store.Resource(p)
					if !ok {
						t.Fatalf("%s: %s was not captured", c.name, p)
					}
					got := r.Fetch(t, "GET", p)
					asCaptured(t, c.name+": GET "+p, got, want)
					who := answerer.Answering(marks, fromWire(got.Headers))
					if owner := ownedBy(t, m, p, c.on...); who != owner {
						t.Errorf("%s: %s carries %q's fingerprint, the machine's controller is %q's", c.name, p, who, owner)
					}
					labels[who] = true
				}
				switch {
				case c.name == "early" && len(c.paths) == 1:
					// No stub stands in the relayed controller's place: its tree is absent, and only the BMC answers.
					if _, held := r.store.Resource(m.Relayed(0)); held || labels[m.RelayAnswerer(t)] || len(labels) != 1 {
						t.Errorf("the early level holds %s: %v, with the marks %v, want it absent, and the BMC's alone",
							m.Relayed(0), held, labels)
					}
				case c.name == "early":
					ctl := m.Resource(t, c.paths[1], c.on...).Style
					_, etags := value(r.Fetch(t, "GET", c.paths[1]).Headers, "ETag")
					if m.Machine.Styles[ctl].ETag != nil || etags != 0 || !labels[answerer.BMC] || labels[m.RelayAnswerer(t)] {
						t.Errorf("the early level's stub has %d ETags and the marks %v, want none, and the BMC's", etags, labels)
					}
				case !labels[m.RelayAnswerer(t)] || !labels[answerer.BMC]:
					t.Errorf("the reference level serves the fingerprints %v, want the BMC's and the relay's", labels)
				}
			}
		})
	})
}

// earlyStub is the path of the stub the machine's early variant has in the relayed controller's place, or none.
func earlyStub(t *testing.T, m *machines.M) string {
	t.Helper()
	x, err := m.Machine.Expand([]string{"early"})
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range x.Resources {
		if res.Style == "stub" {
			return res.Path
		}
	}
	return ""
}

func TestBodyStyle(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-042", func(t *testing.T) {
		for _, need := range []string{"relay", "relays"} {
			machines.Each(t, []string{need}, bodyStyles)
		}
	})
}

// bodyStyles checks that a replay of m serves a native body it captured pretty as captured, and each body its
// controllers write in the encoding the machine gives that controller.
func bodyStyles(t *testing.T, m *machines.M) {
	dump := rewritten(t, m.Crawl(t, fixtures.CrawlDir), map[string]func([]byte) []byte{
		m.System(): func(b []byte) []byte {
			var pretty bytes.Buffer
			testkit.Must(t, json.Indent(&pretty, b, "", "  "))
			return pretty.Bytes()
		},
	})
	table := m.Families(t)
	r := replaying(t, importedAs(t, dump, m.Machine.Family, table), table)
	nat := r.Fetch(t, "GET", m.System())
	want, _ := r.store.Resource(m.System())
	asCaptured(t, "GET "+m.System(), nat, want)
	if !bytes.Contains(nat.Body, []byte("\n  \"")) {
		t.Errorf("the native body is not served pretty: %q", nat.Body)
	}
	paths := []string{m.Manager()}
	for i := 0; m.Path("ComputerSystem", i) != ""; i++ {
		if p := m.Path("ComputerSystem", i); p != m.System() {
			paths = append(paths, p)
		}
	}
	for _, p := range paths {
		style := m.Machine.Styles[m.Resource(t, p).Style]
		got := r.Fetch(t, "GET", p)
		want, _ := r.store.Resource(p)
		asCaptured(t, "GET "+p, got, want)
		var keys []string
		dec := json.NewDecoder(bytes.NewReader(got.Body))
		_, _ = dec.Token()
		for dec.More() {
			k, _ := dec.Token()
			keys = append(keys, k.(string))
			var skip json.RawMessage
			_ = dec.Decode(&skip)
		}
		width := 2
		if style.Indent != nil {
			width = *style.Indent
		}
		switch {
		case len(keys) < 5:
			t.Errorf("%s has %d members, too few to show their order: %q", p, len(keys), got.Body)
		case style.Encoding == "indented":
			if !bytes.HasPrefix(got.Body, []byte("{\n"+strings.Repeat(" ", width)+`"`)) {
				t.Errorf("%s is not served indented by %d, as the machine writes it: %q", p, width, got.Body)
			}
		case bytes.ContainsAny(got.Body, "\n"):
			t.Errorf("%s is not served compact, as the machine writes it %q: %q", p, style.Encoding, got.Body)
		case style.Encoding == "sorted" && !slices.IsSorted(keys):
			t.Errorf("%s is not served with its keys sorted, as the machine writes it: %q", p, got.Body)
		case style.Encoding != "sorted" && slices.IsSorted(keys):
			t.Errorf("%s is served with its keys sorted, which the machine does not write: %q", p, got.Body)
		}
	}
}

func TestDateClock(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-045", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			r := replayMachine(t, m, fixtures.CrawlDir)
			const delta = 37 * time.Second
			paths := []string{m.System()}
			if m.Relayed(0) != "" {
				paths = append(paths, m.Relayed(0))
			}
			for _, p := range paths {
				want, _ := r.store.Resource(p)
				var capturedDate string
				for _, h := range want.Headers {
					if strings.EqualFold(h.Name, "Date") {
						capturedDate = h.Value
					}
				}
				// The instant is the node clock's, behind it by the skew where the relay answers.
				at := r.clk.Now()
				if o := ownedBy(t, m, p); o != answerer.BMC && o != answerer.Unknown {
					at = at.Add(-m.Skew(t, relayName(t, m), string(o)))
				}
				before := date(t, r.Fetch(t, "GET", p))
				r.clk.Advance(delta)
				after := date(t, r.Fetch(t, "GET", p))
				if !before.Equal(at) || after.Sub(before) != delta || before.Format(http.TimeFormat) == capturedDate ||
					capturedDate == "" {
					t.Errorf("%s: Date %v then %v across %v (captured %q); want it to follow the clock, never the capture",
						p, before, after, delta, capturedDate)
				}
			}
		})
	})
}
