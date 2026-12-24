// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/local"
)

// resolved is the start of tree at bundle, naming no capture, against the roost crafted with changes.
func resolved(t *testing.T, tree, bundle string, changes ...machines.Change) (*admission.Resolved, error) {
	t.Helper()
	return admission.Resolve(openRoost(t, machines.Crafted(t, changes...)), admission.Request{Platform: tree, Bundle: bundle})
}

func TestResolveReference(t *testing.T) {
	t.Parallel()
	t.Run("a start that names no capture serves the one its BMC set's reference names, with its switches", func(t *testing.T) {
		for bundle, level := range map[string]string{"b1": "L1", "b2": "L2"} {
			got, err := resolved(t, "levels", bundle)
			if err != nil {
				t.Fatal(err)
			}
			if img, ok := got.Store().Image(); !ok || img.Version != level {
				t.Errorf("at %s the capture's image is %+v (%v), want level %s", bundle, img, ok, level)
			}
		}
	})
	t.Run("a start that names no capture and no tree is refused as a capture, as it was", func(t *testing.T) {
		_, err := startOn(t, admission.Request{})
		wantKind(t, "no capture", err, admission.KindCapture, "")
	})
	t.Run("a capture a start names takes the place of the reference's", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Platform: "levels", Bundle: "b2",
			Capture: &admission.Capture{Machine: "levels", On: []string{"l2"}}})
		if err != nil || got.Platform() == nil {
			t.Fatalf("an override at the same switches: %v", err)
		}
	})
	const set = "platforms/levels/controllers/bmc/L2.yaml"
	for _, c := range []struct {
		name    string
		changes []machines.Change
	}{
		{"a machine the roost lacks", []machines.Change{machines.Replace(set, "machine: levels", "machine: gone")}},
		{"a machine of another tree", []machines.Change{machines.Replace(set, "machine: levels", "machine: relay")}},
		{"a switch the machine lacks", []machines.Change{machines.Replace(set, "on: [l2]", "on: [l9]")}},
	} {
		t.Run(c.name+" is refused as a reference, naming the tree whose set names it", func(t *testing.T) {
			_, err := resolved(t, "levels", "b2", c.changes...)
			r := wantKind(t, c.name, err, admission.KindReference, "platforms/levels")
			if r.Kind.Exit() != exit.Policy {
				t.Errorf("the reference refusal exits %d, want policy", r.Kind.Exit())
			}
		})
	}
	t.Run("the same machine named by an override is refused as a capture, not as a reference", func(t *testing.T) {
		_, err := startOn(t, admission.Request{Platform: "levels", Bundle: "b2", Capture: &admission.Capture{Machine: "gone"}})
		wantKind(t, "an override", err, admission.KindCapture, "machines/gone.yaml")
	})
}

func TestResolveOwnStart(t *testing.T) {
	t.Parallel()
	standIn := machines.Replace("platforms/levels/controllers/bmc/L2.yaml", "captures: [{machine: levels, on: [l2]}]",
		"templatesFrom: bmc/L1")
	r := openRoost(t, machines.Crafted(t, standIn))
	ch, err := r.Checked()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("each start a check of the roost makes of a tree is taken as a start naming no capture takes it", func(t *testing.T) {
		for _, s := range ch.Starts() {
			if s.Tree != "levels" {
				continue
			}
			_, named := admission.Resolve(r, admission.For(s))
			_, own := admission.Resolve(r, admission.Request{Platform: s.Tree, Bundle: s.Bundle})
			if named != nil || own != nil {
				t.Errorf("%s %v: as the check starts it %v, naming no capture %v", s.Bundle, s.On, named, own)
			}
		}
	})
	t.Run("a capture the start names that is not the reference's is held to the set's own key", func(t *testing.T) {
		_, err := admission.Resolve(r, admission.Request{Platform: "levels", Bundle: "b1",
			Capture: &admission.Capture{Machine: "levels", On: []string{"l2"}}})
		wantKind(t, "the capture at L2 on the set at L1", err, admission.KindKey, "machines/levels.yaml")
	})
}

// exposedRelay is the changes that make the relay tree's relayed controller exposed on a network of its own, with the
// reference given, instead of joined: its family then relays nothing.
func exposedRelay(id, reference string) []machines.Change {
	const tree = "platforms/relay/"
	return []machines.Change{
		machines.Replace(tree+"topology.yaml", "  "+id+": {exposed: [], levels",
			"  "+id+": {family: relayed, exposed: [oob], levels"),
		machines.Replace(tree+"topology.yaml",
			"  - {from: bmc, to: "+id+", mode: redirect, readiness: host-boot-complete}\n", ""),
		machines.Replace(tree+"controllers/bmc/L1.yaml", ", levels: {"+id+": L1}", ""),
		machines.Replace(tree+"controllers/"+id+"/L1.yaml", "capturedIn: bmc/L1",
			"key: {image: {line: ALPHA, channel: STD, version: L1}}\n"+reference),
		machines.Cut("families/relayed.yaml", "  relays:\n", "  writes:\n"),
		machines.Replace("families/relayed.yaml", "  relays: {"+id+": {role: satmgr, pointer: /FirmwareVersion, "+
			"pattern: '^SAT-(?P<version>L[0-9]+)$'}}\n", ""),
	}
}

func TestResolveExposing(t *testing.T) {
	t.Parallel()
	first := append(machines.RelayedAs("aaa"), exposedRelay("aaa", "captures: [{machine: relay, on: [early]}]")...)
	t.Run("a check of the roost and a start naming no capture take the same exposed controller's reference", func(t *testing.T) {
		r := openRoost(t, machines.Crafted(t, first...))
		ch, err := r.Checked()
		if err != nil {
			t.Fatal(err)
		}
		var own []string
		for _, s := range ch.Starts() {
			if s.Tree == "relay" {
				own = append(own, s.Bundle+fmt.Sprint(s.On))
				_, err := admission.Resolve(r, admission.For(s))
				wantKind(t, "the check's start", err, admission.KindTemplates, "platforms/relay")
			}
		}
		if want := []string{"b1[early]"}; !slices.Equal(own, want) {
			t.Errorf("the check starts the relay tree at %v, want %v", own, want)
		}
		_, err = admission.Resolve(r, admission.Request{Platform: "relay", Bundle: "b1"})
		wantKind(t, "the start naming no capture", err, admission.KindTemplates, "platforms/relay")
	})
	t.Run("a tree whose exposed controller is not the capture's BMC is refused as templates", func(t *testing.T) {
		const stage = "platforms/stage/"
		_, err := resolved(t, "stage", "b1", machines.Rename(stage+"controllers/bmc", stage+"controllers/mc"),
			machines.Replace(stage+"hardware.yaml", "  bmc: {power: host}", "  mc: {power: host}"),
			machines.Replace(stage+"topology.yaml", "  bmc: {family", "  mc: {family"),
			machines.Replace(stage+"bundles/b1.yaml", "{bmc: L1}", "{mc: L1}"))
		wantKind(t, "an exposed mc", err, admission.KindTemplates, "platforms/stage")
	})
}

func TestResolveKey(t *testing.T) {
	t.Parallel()
	t.Run("a capture at the level the set holds is admitted, and at another is refused", func(t *testing.T) {
		if _, err := startOn(t, admission.Request{Platform: "levels", Bundle: "b2",
			Capture: &admission.Capture{Machine: "levels", On: []string{"l2"}}}); err != nil {
			t.Errorf("the capture at L2 on the set at L2: %v", err)
		}
		_, err := startOn(t, admission.Request{Platform: "levels", Bundle: "b2", Capture: &admission.Capture{Machine: "levels"}})
		r := wantKind(t, "the capture at L1 on the set at L2", err, admission.KindKey, "machines/levels.yaml")
		if r.Kind.Exit() != exit.Policy {
			t.Errorf("the key refusal exits %d, want policy", r.Kind.Exit())
		}
	})
	t.Run("a stand-in is held to the level of the set that holds the capture", func(t *testing.T) {
		if _, err := resolved(t, "media", "b2"); err != nil {
			t.Errorf("the stand-in at L2 of the capture at L1: %v", err)
		}
	})
	t.Run("a stand-in at another level is keyed by the set that holds the capture, not its own", func(t *testing.T) {
		got, err := resolved(t, "levels", "b2", machines.Replace("platforms/levels/controllers/bmc/L2.yaml",
			"captures: [{machine: levels, on: [l2]}]", "templatesFrom: bmc/L1"))
		if err != nil {
			t.Fatal(err)
		}
		if img, ok := got.Store().Image(); !ok || img.Version != "L1" {
			t.Errorf("the stand-in serves image %+v (%v), want the holder's at L1", img, ok)
		}
	})
	const l1 = "platforms/levels/controllers/bmc/L1.yaml"
	const keyed = "image: {line: ALPHA, channel: STD, version: L1}"
	image := func(key string) machines.Change { return machines.Replace(l1, keyed, "image: "+key) }
	t.Run("a set keyed by its image's line, channel and version is admitted where the image has them", func(t *testing.T) {
		if _, err := resolved(t, "levels", "b1"); err != nil {
			t.Errorf("the capture of image ALPHA STD L1: %v", err)
		}
	})
	t.Run("and refused where the image is of another line, channel or version, or the key leaves a part out", func(t *testing.T) {
		for _, f := range []string{"{line: BRAVO, channel: STD, version: L1}", "{line: ALPHA, channel: OEM, version: L1}",
			"{line: STD, channel: ALPHA, version: L1}", "{line: ALPHA, channel: STD, version: L2}", "{version: L1}",
			"{line: ALPHA, version: L1}", "{channel: STD, version: L1}"} {
			_, err := resolved(t, "levels", "b1", image(f))
			wantKind(t, f, err, admission.KindKey, "platforms/levels")
		}
	})
	t.Run("and refused where the set gives no key", func(t *testing.T) {
		_, err := resolved(t, "levels", "b1", machines.Replace(l1, "key: {"+keyed+"}\n", ""))
		wantKind(t, "no key", err, admission.KindKey, "platforms/levels")
	})
	t.Run("a capture of another family than the topology gives the BMC is refused", func(t *testing.T) {
		_, err := resolved(t, "boot", "b1", machines.Replace("platforms/boot/topology.yaml", "family: plain", "family: dmtf"))
		wantKind(t, "another family", err, admission.KindKey, "platforms/boot")
	})
	t.Run("a family that cannot tell its levels takes one own capture of the BMC, and refuses two", func(t *testing.T) {
		_, err := resolved(t, "media", "b2", machines.Replace("platforms/media/controllers/bmc/L2.yaml",
			"templatesFrom: bmc/L1", "captures: [{machine: media}]"))
		wantKind(t, "two own captures", err, admission.KindKey, "platforms/media")
	})
}

func TestResolveRelayedLevels(t *testing.T) {
	t.Parallel()
	const bmc, rule = "platforms/relay/controllers/bmc/L1.yaml", "families/relayed.yaml"
	t.Run("T-MODEL-239", func(t *testing.T) {
		t.Run("a relayed controller that answers at the level the reference records is admitted", func(t *testing.T) {
			if _, err := resolved(t, "relay", "b1"); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("one that answers at another level is refused", func(t *testing.T) {
			_, err := resolved(t, "relay", "b1", machines.Replace("machines/relay.yaml", "FirmwareVersion: SAT-L1",
				"FirmwareVersion: SAT-L2"))
			wantKind(t, "another level", err, admission.KindKey, "platforms/relay")
		})
		t.Run("one that answers a member its rule does not read is refused", func(t *testing.T) {
			_, err := resolved(t, "relay", "b1", machines.Replace("machines/relay.yaml", "FirmwareVersion: SAT-L1",
				"FirmwareVersion: SAT-x"))
			wantKind(t, "a name no pattern cuts", err, admission.KindKey, "platforms/relay")
		})
		t.Run("one that answers and is not among the reference's levels is refused", func(t *testing.T) {
			_, err := resolved(t, "relay", "b1", machines.Replace(bmc, ", levels: {satellite: L1}", ""))
			wantKind(t, "an unrecorded relay", err, admission.KindKey, "platforms/relay")
		})
		t.Run("a level recorded for a controller the family has no rule for is refused", func(t *testing.T) {
			_, err := resolved(t, "relay", "b1", machines.Replace(rule, "  relays: {satellite: {role: satmgr, pointer: "+
				"/FirmwareVersion, pattern: '^SAT-(?P<version>L[0-9]+)$'}}\n", ""))
			wantKind(t, "a level with no rule", err, admission.KindKey, "platforms/relay")
		})
	})
	t.Run("T-MODEL-240", func(t *testing.T) {
		t.Run("one that does not answer is admitted unchecked", func(t *testing.T) {
			got, err := startOn(t, admission.Request{Platform: "relay", Bundle: "b1",
				Capture: &admission.Capture{Machine: "relay", On: []string{"early"}}})
			if err != nil || got.Platform() == nil {
				t.Fatalf("the relay dark: %v", err)
			}
		})
	})
}

func TestResolveTemplates(t *testing.T) {
	t.Parallel()
	exposed := exposedRelay("satellite", "captures: [{machine: relay}]")
	t.Run("an exposed controller other than the BMC that answers is refused for its relays, before its templates",
		func(t *testing.T) {
			_, err := resolved(t, "relay", "b1", exposed...)
			wantKind(t, "an exposed controller that answers", err, admission.KindRelays, "machines/relay.yaml")
		})
	t.Run("one that does not answer leaves its set no templates, and is refused", func(t *testing.T) {
		_, err := admission.Resolve(openRoost(t, machines.Crafted(t, exposed...)), admission.Request{Platform: "relay",
			Bundle: "b1", Capture: &admission.Capture{Machine: "relay", On: []string{"early"}}})
		r := wantKind(t, "a dark exposed controller", err, admission.KindTemplates, "machines/relay.yaml")
		if r.Kind.Exit() != exit.Policy {
			t.Errorf("the templates refusal exits %d, want policy", r.Kind.Exit())
		}
	})
}

func TestResolveTaken(t *testing.T) {
	t.Parallel()
	t.Run("a machine's capture was taken at the epoch", func(t *testing.T) {
		got, err := resolved(t, "levels", "b1")
		if err != nil {
			t.Fatal(err)
		}
		if want := time.Unix(0, 0).UTC(); !got.Taken().Equal(want) {
			t.Errorf("Taken = %v, want %v", got.Taken(), want)
		}
	})
	t.Run("a capture directory's was taken when its run began", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Capture: &admission.Capture{Dir: nodetest.RootDump(t)}, Family: "plain"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Taken().IsZero() || got.Taken().Equal(time.Unix(0, 0)) {
			t.Errorf("Taken = %v, want the start of the capture's run", got.Taken())
		}
	})
}

// The key a run listed unvalidated names has a fixed place for each part, so that a family whose key has fewer parts
// is still read unambiguously.
func TestUnvalidatedKeyPositions(t *testing.T) {
	t.Parallel()
	const family = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n" +
		"roles: {sys: /redfish/v1/Systems/Self, ch: /redfish/v1/Chassis/Self, " +
		"img: /redfish/v1/UpdateService/FirmwareInventory/Active}\n" +
		"fingerprint: {controllers: {bmc: {etag: 16, charset: true, pragma: false}}}\n" +
		"key: {image: {role: img, pointer: /Version, pattern: '%s'}, model: {role: sys, pointer: /Model}, " +
		"board: {role: ch, pointer: /Model}}\n"
	for _, c := range []struct{ pattern, image, want string }{
		{`IMG-(?P<version>L[0-9]+)\.bin`, "IMG-L9.bin", "f - - L9"},
		{`IMG-(?P<channel>[A-Z]+)-(?P<version>L[0-9]+)\.bin`, "IMG-STD-L9.bin", "f - STD L9"},
		{`IMG-(?P<line>[A-Z]+)-(?P<version>L[0-9]+)\.bin`, "IMG-STD-L9.bin", "f STD - L9"},
	} {
		text := strings.Replace(family, "%s", c.pattern, 1)
		res, err := admitted.Resolved(machines.Crafted(t, machines.Write("families/f.yaml", text)), admission.Request{
			Capture: &admission.Capture{Dir: nodetest.LevelsDump(t, c.image)}, Family: "f"})
		testkit.Must(t, err)
		if sel := res.Profile(); sel.Why == "" || sel.Key != c.want {
			t.Errorf("pattern %s: the unvalidated key is %q (%q), want %q", c.pattern, sel.Key, sel.Why, c.want)
		}
	}
}

// A closing slash, on the captured path or the row's, decides nothing about the host's power.
func TestHostOff(t *testing.T) {
	const system = "/redfish/v1/Systems/1"
	table := local.TestRoost(t)
	on := func(row string, systems map[string]string) bool {
		t.Helper()
		recs := []answerer.Record{{Path: "/redfish/v1", Status: 200, Body: []byte(`{"@odata.id":"/redfish/v1"}`)}}
		for path, power := range systems {
			recs = append(recs, answerer.Record{Path: path, Status: 200, Body: []byte(`{"PowerState":"` + power + `"}`)})
		}
		s, _, err := importer.ImportRecords(recs, importer.Options{Family: "plain", Families: table})
		if err != nil {
			t.Fatal(err)
		}
		return admission.HostOff(&platform.Platform{Sets: map[string]*platform.Set{"bmc": {ControllerSet: platform.ControllerSet{
			Stated: []platform.StatedRow{{At: row + "#/PowerState", Source: "host.power"}}}}}}, s)
	}
	for _, captured := range []string{system, system + "/"} {
		for _, row := range []string{system, system + "/"} {
			if !on(row, map[string]string{captured: "Off"}) || on(row, map[string]string{captured: "On"}) {
				t.Errorf("row %s, captured %s: want the host off only where it reads Off", row, captured)
			}
		}
	}
	if on(system, map[string]string{system: "On", system + "/": "Off"}) {
		t.Error("where both forms were captured, the one without the slash is not the one read")
	}
}
