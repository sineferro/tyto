// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
)

// A stale ETag stands in for the tag the body is served under, which a pin may have made fresh: each fresh tag is made
// stale its own way, and the body is served as the pin left it.
func TestStaleChangedTag(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
		r := replayMachine(t, m, fixtures.CaptureDir)
		sensor := m.Path("Sensor", 0)
		armed(t, r.n, `{"kind":"stale-etag","path":"`+sensor+`"}`)
		captured := resourceAt(t, r.store, sensor)
		was := capturedTag(captured.Headers)
		rule := r.Profile.Bodies.ETag.V
		staleOf := map[string]string{}
		for _, v := range []string{"71", "72"} {
			if code := pinAt(t, r.n, "set", pinJSON("bmc", sensor, "/Reading", "", "", v)); code != 204 {
				t.Fatalf("pin %s = %d, want 204", v, code)
			}
			got := r.Fetch(t, "GET", sensor)
			tag, _ := value(got.Headers, "ETag")
			fresh := rule.Tag(nil, "", was, captured.Body, got.Body)
			if fresh == was || tag == fresh || tag == was || len(tag) != len(fresh) {
				t.Errorf("pinned to %s: served under %s, want a stale stand-in for the body's fresh tag %s, not the captured %s",
					v, tag, fresh, was)
			}
			staleOf[fresh] = tag
		}
		if stale := slices.Sorted(maps.Values(staleOf)); len(staleOf) != 2 || stale[0] == stale[1] {
			t.Errorf("stale tags %v, want two fresh tags each made stale its own way", staleOf)
		}
	})
}

// rootTag is the one ETag the store's root was captured with.
func rootTag(t *testing.T, s *importer.Store) string {
	t.Helper()
	return tagAt(t, s, "/redfish/v1")
}

// tagAt is the one ETag the store's resource at p was captured with.
func tagAt(t *testing.T, s *importer.Store, p string) string {
	t.Helper()
	etag, n := "", 0
	for _, h := range resourceAt(t, s, p).Headers {
		if strings.EqualFold(h.Name, "ETag") {
			etag, n = h.Value, n+1
		}
	}
	if n != 1 {
		t.Fatalf("%s carries %d ETags", p, n)
	}
	return etag
}

// systemOf is the path of the BMC's system in s: the first captured ComputerSystem it owns.
func systemOf(t *testing.T, s *importer.Store) string {
	t.Helper()
	for _, res := range s.Resources() {
		var v struct {
			Type string `json:"@odata.type"`
		}
		isSystem := json.Unmarshal(res.Body, &v) == nil && strings.HasPrefix(v.Type, "#ComputerSystem.")
		if res.Controller == answerer.BMC && isSystem {
			return res.Path
		}
	}
	t.Fatal("the capture holds no system of the BMC's")
	return ""
}

func TestConditional(t *testing.T) {
	t.Parallel()
	probed := probedQuery(t)
	t.Run("T-REPLAY-046", func(t *testing.T) {
		check := func(t *testing.T, ref reference) {
			system := systemOf(t, ref.Store)
			r := replaying(t, ref.Store, ref.Table)
			p, ok := probeAnswers(t, ref.Store)["root-if-none-match"]
			if !ok {
				t.Fatalf("%s: the capture holds no conditional probe", ref.Name)
			}
			root := resourceAt(t, ref.Store, "/redfish/v1")
			etag := rootTag(t, ref.Store)
			matching := wire.Header{Name: "If-None-Match", Value: etag}
			for _, target := range []string{p.Target, "/redfish/v1", "/redfish/v1/"} {
				asCaptured(t, ref.Name+": GET "+target+" with the root's ETag", fetchWith(t, r, "GET", target, matching),
					*p.Answer)
			}
			// Anything but the captured probe's resource and tag is not conditional: the header is ignored.
			weak := "W/" + etag
			if strings.HasPrefix(etag, "W/") {
				weak = strings.TrimPrefix(etag, "W/")
			}
			for _, v := range []string{"1", `W/"1"`, `"0000000000"`, "*", weak, `"0000000000", ` + etag} {
				asCaptured(t, ref.Name+": GET the root with If-None-Match "+v,
					fetchWith(t, r, "GET", "/redfish/v1", wire.Header{Name: "If-None-Match", Value: v}), root)
			}
			asCaptured(t, ref.Name+": GET the root with two If-None-Match", fetchWith(t, r, "GET", "/redfish/v1", matching,
				matching), root)
			if got := fetchWith(t, r, "GET", "/redfish/v1?$select=Id", matching); got.Status == 304 {
				t.Errorf("%s: a conditional read with a query answered 304", ref.Name)
			}
			asCaptured(t, ref.Name+": GET "+system+" with the root's ETag", fetchWith(t, r, "GET", system, matching),
				resourceAt(t, ref.Store, system))
			asCaptured(t, ref.Name+": GET "+system+" with its own ETag", fetchWith(t, r, "GET", system,
				wire.Header{Name: "If-None-Match", Value: tagAt(t, ref.Store, system)}), resourceAt(t, ref.Store, system))
		}
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			ref := machineReference(t, m)
			check(t, ref)
			// The root's ETag is written as its controller's file says: that many digits, quoted.
			var digits int
			for _, res := range m.Expanded(t).Resources {
				if res.Path == "/redfish/v1" {
					digits = m.Machine.Styles[res.Style].ETag.Digits
				}
			}
			if tag := strings.Trim(rootTag(t, ref.Store), `"`); digits == 0 || len(tag) != digits {
				t.Errorf("the root's ETag %s has %d digits, the machine file says %d", tag, len(tag), digits)
			}
		})
		check(t, probed)
		// Another resource captured with the root's very tag is still no conditional read.
		dir := qryProbedDir(t)
		plain := qryImport(t, dir)
		own, root := tagAt(t, plain, qrySystem), rootTag(t, plain)
		lines := filepath.Join(dir, "requests.jsonl")
		data, err := os.ReadFile(lines)
		if err != nil || !bytes.Contains(data, []byte(strings.Trim(own, `"`))) {
			t.Fatalf("the capture's request lines do not carry %s's ETag: %v", qrySystem, err)
		}
		_ = os.Chmod(lines, 0o600)
		// Only the header's quoted tag changes: the body's digest begins with the same digits.
		data = bytes.ReplaceAll(data, []byte(`\"`+strings.Trim(own, `"`)+`\"`), []byte(`\"`+strings.Trim(root, `"`)+`\"`))
		testkit.Must(t, os.WriteFile(lines, data, 0o600))
		same := replaying(t, qryImport(t, dir), qryServed(t))
		asCaptured(t, "GET "+qrySystem+" carrying the root's tag", fetchWith(t, same, "GET", qrySystem,
			wire.Header{Name: "If-None-Match", Value: root}), resourceAt(t, same.store, qrySystem))
		// The tag a read must carry is the one the probe sent, not the resource's own.
		sentDir := qryProbedDir(t)
		resent := filepath.Join(sentDir, "requests.jsonl")
		raw, err := os.ReadFile(resent)
		testkit.Must(t, err)
		sentTag := regexp.MustCompile(`\["If-None-Match","[^\]]*\]`)
		sentLines := bytes.Split(raw, []byte("\n"))
		edited := 0
		for i, line := range sentLines {
			if bytes.Contains(line, []byte(`"phase":"probe"`)) {
				edited += len(sentTag.FindAll(line, -1))
				sentLines[i] = sentTag.ReplaceAll(line, []byte(`["If-None-Match","\"tytoother\""]`))
			}
		}
		_ = os.Chmod(resent, 0o600)
		if err := os.WriteFile(resent, bytes.Join(sentLines, []byte("\n")), 0o600); err != nil || edited != 1 {
			t.Fatalf("the conditional probe's tag edited %d times: %v", edited, err)
		}
		other := replaying(t, qryImport(t, sentDir), qryServed(t))
		sent := probeAnswers(t, other.store)["root-if-none-match"]
		asCaptured(t, "GET the root with the tag the probe sent", fetchWith(t, other, "GET", "/redfish/v1",
			wire.Header{Name: "If-None-Match", Value: `"tytoother"`}), *sent.Answer)
		asCaptured(t, "GET the root with its ETag, which the probe did not send", fetchWith(t, other, "GET", "/redfish/v1",
			wire.Header{Name: "If-None-Match", Value: rootTag(t, other.store)}), resourceAt(t, other.store, "/redfish/v1"))
		// A capture with no conditional probe answers no conditional read.
		bare := replaying(t, qryRaw(t), qryServed(t))
		asCaptured(t, "no probe: GET the root with its ETag", fetchWith(t, bare, "GET", "/redfish/v1",
			wire.Header{Name: "If-None-Match", Value: rootTag(t, bare.store)}), resourceAt(t, bare.store, "/redfish/v1"))
	})
}
