// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
)

// recoloured is table with each value whose source is from taken as from to instead.
func recoloured(table profile.Table, from, to profile.From) profile.Table {
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Struct:
			if f := v.FieldByName("From"); f.IsValid() && f.Type() == reflect.TypeFor[profile.From]() && f.CanSet() &&
				f.String() == string(from) {
				f.SetString(string(to))
			}
			for i := range v.NumField() {
				if v.Field(i).CanSet() {
					walk(v.Field(i))
				}
			}
		case reflect.Slice:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Map:
			for _, k := range v.MapKeys() {
				e := reflect.New(v.Type().Elem()).Elem()
				e.Set(v.MapIndex(k))
				walk(e)
				v.SetMapIndex(k, e)
			}
		}
	}
	walk(reflect.ValueOf(&table).Elem())
	return table
}

// TestModelValidity is the run's validity, in the status and the report header.
func TestModelValidity(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-291", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay", "divergences"}, func(t *testing.T, m *machines.M) {
			bundle := m.Bundles(t)[0]
			pl := m.PlatformAt(t, bundle)
			sensor, _ := m.Sensor(t, pl)
			cfg := modelledCfg(t, m, bundle)
			r := modelServed(t, cfg)
			pin := pinJSON(string(answerer.BMC), sensor, "/Reading", "", "", pinnedReading)
			if code := pinAt(t, r.n, "set", pin); code != 204 {
				t.Fatalf("pin = %d", code)
			}
			r.clk.Advance(90 * time.Second)
			block := statusBlock(t, r.n)
			header, err := json.Marshal(r.n.Validity())
			if err != nil {
				t.Fatal(err)
			}
			var fromHeader map[string]json.RawMessage
			if err := json.Unmarshal(header, &fromHeader); err != nil {
				t.Fatal(err)
			}
			for _, row := range []string{"mode", "pins", "uncalibrated", "fixtures", "divergences", "source"} {
				if len(block[row]) == 0 || string(block[row]) == "[]" {
					t.Errorf("%s: status lists %s, want it present and listed", row, block[row])
				}
			}
			if len(block) != len(fromHeader) {
				t.Errorf("status holds %d rows and the report header %d", len(block), len(fromHeader))
			}
			for row, raw := range fromHeader {
				if string(block[row]) != string(raw) {
					t.Errorf("%s: status %s, report header %s; want them alike", row, block[row], raw)
				}
			}
			var v operator.Validity
			if err := json.Unmarshal(header, &v); err != nil {
				t.Fatal(err)
			}
			res, err := cfg.Resolved(t)
			if err != nil {
				t.Fatal(err)
			}
			taken := res.Taken()
			if taken.IsZero() {
				t.Fatal("the capture has no time it was taken")
			}
			for id := range pl.Sets {
				level := pl.Bundle.Controllers[id]
				if !slices.ContainsFunc(v.Fixtures, func(f operator.Fixture) bool {
					return f.Controller == id && f.Level == level && f.Taken.Equal(taken) &&
						f.Age == epoch.Add(90*time.Second).Sub(taken).String()
				}) {
					t.Errorf("fixtures %+v, want %s's level, when its capture was taken and its age", v.Fixtures, id)
				}
			}
			emulating := cfg
			emulating.Profiles = recoloured(cfg.Profiles, profile.Manual, profile.Emulated)
			if !slices.ContainsFunc(modelServed(t, emulating).n.Validity().Source, func(s operator.Sourced) bool {
				return s.From == string(profile.Emulated)
			}) {
				t.Error("with the family's values stated by hand, none is listed as emulated")
			}
			emulating.Profiles = recoloured(emulating.Profiles, profile.Emulated, profile.Capture)
			for _, s := range modelServed(t, emulating).n.Validity().Source {
				if s.From == string(profile.Emulated) {
					t.Errorf("with nothing emulated, source lists %+v as emulated", s)
				}
			}
		})
	})
}

func TestValidity(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-213", func(t *testing.T) {
		for _, c := range []struct {
			admin, exposure string
		}{{"0.0.0.0:0", "true"}, {testkit.Loopback(), "false"}} {
			n := serving(t, rootCfg(t, c.admin))
			block := statusBlock(t, n)
			if string(block["exposure"]) != c.exposure || string(block["mode"]) != `{"run":"R-replay"}` {
				t.Errorf("admin on %s: status block %s, want exposure %s and mode R-replay", c.admin, block, c.exposure)
			}
			want := operator.Validity{Mode: operator.Mode{Run: "R-replay"}, Exposure: c.exposure == "true"}
			if got := n.Validity(); got.Exposure != want.Exposure || got.Mode != want.Mode {
				t.Errorf("admin on %s: the report header block is %+v, want %+v", c.admin, got, want)
			}
		}
	})
	t.Run("an admin socket is not exposed and only its owner may open it", func(t *testing.T) {
		sock := filepath.Join(socketDir(t), "a.sock")
		n := serving(t, rootCfg(t, "unix:"+sock))
		if block := statusBlock(t, n); string(block["exposure"]) != "false" {
			t.Errorf("admin on a unix socket: exposure %s, want false", block["exposure"])
		}
		fi, err := os.Stat(sock)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 || fi.Mode().Type() != os.ModeSocket {
			t.Errorf("the socket is %v, want a socket of mode 0600", fi.Mode())
		}
	})
	t.Run("source lists each profile value in use that no capture supplied, and only those", func(t *testing.T) {
		m := machines.Named(t, "relay")
		table := m.Families(t)
		sourced := func(table profile.Table) (map[string]string, []operator.Sourced) {
			s := importedAs(t, m.Crawl(t, fixtures.CrawlDir), m.Machine.Family, table)
			n := replaying(t, s, table).n
			var rows []operator.Sourced
			if err := json.Unmarshal(statusBlock(t, n)["source"], &rows); err != nil {
				t.Fatal(err)
			}
			names := map[string]string{}
			for _, r := range rows {
				names[r.Name] = r.From
			}
			if got := n.Validity().Source; !reflect.DeepEqual(got, rows) {
				t.Errorf("the report header's source is %+v, want status's %+v", got, rows)
			}
			return names, rows
		}
		names, rows := sourced(table)
		if names["relay date skew"] != string(profile.Manual) || names["relayed error envelope"] != string(profile.Manual) ||
			names["not-found form"] != "provisional" {
			t.Errorf("source %+v, want the relay's skew and error envelope as the family gives them, and the baseline's "+
				"not-found form", rows)
		}
		// A value the capture supplies is no longer listed.
		table = profiledAs(table, m.Machine.Family, func(fam *profile.Profile) {
			fam.Errors.NotFound.From = profile.Capture
			fam.Relays = maps.Clone(fam.Relays)
			for k, rl := range fam.Relays {
				rl.Skew.From = profile.Capture
				fam.Relays[k] = rl
			}
		})
		names, rows = sourced(table)
		if _, ok := names["not-found form"]; ok {
			t.Errorf("source lists the not-found form, which the capture supplied: %+v", rows)
		}
		if _, ok := names["relay date skew"]; ok {
			t.Errorf("source lists the relay's date skew, which the capture supplied: %+v", rows)
		}
		if names["relayed error envelope"] != string(profile.Manual) {
			t.Errorf("source %+v lost the relay's error envelope, which no capture supplied", rows)
		}
	})
	t.Run("a capture with no relay lists none of the relay's values", func(t *testing.T) {
		n := replayMachine(t, machines.Named(t, "relay"), fixtures.CrawlDir, "early").n
		if len(n.Validity().Source) == 0 {
			t.Fatal("source lists nothing")
		}
		for _, r := range n.Validity().Source {
			if strings.HasPrefix(r.Name, "relay") {
				t.Errorf("source lists %+v with nothing relayed", r)
			}
		}
	})
	t.Run("status carries the import's warnings in fixed words and its count of unknown answers", func(t *testing.T) {
		cfg := rootCfg(t, testkit.Loopback())
		block := statusBlock(t, serving(t, cfg))
		if string(block["warnings"]) != `["importer: the bodies give no platform key"]` || string(block["unknown"]) != "1" {
			t.Errorf("warnings %s, unknown %s; want the no-key warning and the root's unknown fingerprint", block["warnings"],
				block["unknown"])
		}
		m := machines.Named(t, "levels")
		cfg.Capture = importedAs(t, m.Crawl(t, fixtures.CrawlDir), m.Machine.Family, cfg.Profiles)
		res, err := cfg.Resolved(t)
		testkit.Must(t, err)
		block = statusBlock(t, serving(t, cfg))
		unknown := res.Report().Unknown
		if string(block["warnings"]) != "[]" || string(block["unknown"]) != strconv.Itoa(unknown) {
			t.Errorf("warnings %s, unknown %s; want none and the import's %d", block["warnings"], block["unknown"], unknown)
		}
	})
	t.Run("the not-found page is listed only when the profile's is the one served", func(t *testing.T) {
		names := func(n *node.Node) map[string]bool {
			out := map[string]bool{}
			for _, r := range n.Validity().Source {
				out[r.Name] = true
			}
			return out
		}
		cfg := rootCfg(t, testkit.Loopback())
		cfg.Capture = importedAs(t, rootDump(t), "levels", cfg.Profiles)
		if got := names(serving(t, cfg)); !got["not-found page"] || !got["uncaptured slash form"] {
			t.Errorf("a capture with no page of its own lists %v, want the profile's page and the slash form", got)
		}
		r := replayMachine(t, machines.Named(t, "levels"), fixtures.CaptureDirPasses)
		if got := names(r.n); got["not-found page"] || !got["uncaptured slash form"] {
			t.Errorf("a capture with its own page lists %v, want no profile page and the slash form", got)
		}
	})
	t.Run("status is refused without the token", func(t *testing.T) {
		n := serving(t, rootCfg(t, testkit.Loopback()))
		code, b := adminGet(t, n, "/admin/v1/status", "not-the-token")
		if code != 401 || strings.Contains(string(b), "exposure") {
			t.Errorf("status with a wrong token = %d %q, want 401 and no block", code, b)
		}
	})
}

// The query rules the profile supplies without a capture are listed in run validity, the relay's as relayed.
func TestQueriesInValidity(t *testing.T) {
	t.Parallel()
	r := replaying(t, qryRaw(t), qryServed(t))
	id := relayedBy(r.Profile)
	queries := profile.Profile{Queries: r.Profile.Queries,
		Relays: map[string]profile.Relay{id: {Queries: relayOf(r.Profile).Queries}}}
	rows := queries.Sourced(profile.Scope{Relays: []string{id}})
	if len(rows) == 0 {
		t.Fatal("the shipped reference level lists no query rule as uncaptured")
	}
	listed := r.n.Validity().Source
	for _, row := range rows {
		want := operator.Sourced{Controller: cmp.Or(row.Controller, string(answerer.BMC)), Name: row.Name, Value: row.Value,
			From: string(row.From)}
		if !slices.Contains(listed, want) {
			t.Errorf("run validity does not list %+v", want)
		}
	}
}

// A node's run validity says no capture was taken in its combination of levels unless the primary capture was. A second
// entry that shows the combination does not clear it.
func TestValidityFollowsPrimary(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-314", func(t *testing.T) {
		const set = "platforms/pair/controllers/bmc/L2.yaml"
		const one = "captures: [{machine: pair, on: [dark-far], levels: {near: L1}}]"
		const dark, full = "{machine: pair, on: [dark-far], levels: {near: L1}}", "{machine: pair, levels: {near: L1, far: L1}}"
		unvalidated := func(list string) []operator.Unvalidated {
			t.Helper()
			res, err := admitted.Resolved(machines.Crafted(t, machines.Replace(set, one, "captures: "+list),
				machines.Replace("machines/pair.yaml", "Version: PAIR-ALPHA-STD-L1.img", "Version: PAIR-ALPHA-STD-L2.img")),
				admission.Request{Platform: "pair", Bundle: "b2"})
			if err != nil {
				t.Fatalf("Resolve = %v", err)
			}
			return servedOf(t, res, 1)[0].n.Validity().Unvalidated
		}
		if got := unvalidated("[" + dark + ", " + full + "]"); len(got) != 1 || got[0].Key != "bmc L2, far L1, near L1" ||
			got[0].Why != "no capture was taken in this combination" {
			t.Errorf("a primary that is not the combination, and a second entry that is: unvalidated %+v, want the one row", got)
		}
		if got := unvalidated("[" + full + ", " + dark + "]"); len(got) != 0 {
			t.Errorf("a primary that is the combination: unvalidated %+v, want none", got)
		}
	})
}
