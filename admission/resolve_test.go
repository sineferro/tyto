// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/local"
)

// openRoost is the roost at dir, closed with the test.
func openRoost(t *testing.T, dir string) *roostdir.Roost {
	t.Helper()
	r, err := roostdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// ownRoost is tyto's own test roost.
func ownRoost(t *testing.T) *roostdir.Roost { return openRoost(t, machines.Own(t)) }

// startOn is the resolution of req against tyto's own test roost.
func startOn(t *testing.T, req admission.Request) (*admission.Resolved, error) {
	t.Helper()
	return admission.Resolve(ownRoost(t), req)
}

// wantKind fails the test unless err is the refusal of kind, naming the layout path where.
func wantKind(t *testing.T, what string, err error, kind admission.Kind, where string) *admission.Refusal {
	t.Helper()
	var r *admission.Refusal
	if !errors.As(err, &r) || r.Kind != kind {
		t.Fatalf("%s: err = %v, want a refusal of kind %q", what, err, kind)
	}
	if r.Where != where {
		t.Errorf("%s: the refusal names %q, want %q", what, r.Where, where)
	}
	return r
}

func TestResolveCapture(t *testing.T) {
	t.Parallel()
	dir := nodetest.RootDump(t)
	t.Run("a capture directory resolves to what the importer imports, on the profile the family selects", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Capture: &admission.Capture{Dir: dir}, Family: "plain"})
		if err != nil {
			t.Fatal(err)
		}
		table := local.TestRoost(t)
		want, _, err := importer.Import(dir, importer.Options{Family: "plain", Families: table})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Store().Resources(), want.Resources()) || got.Store().Family() != "plain" {
			t.Errorf("the store is not the importer's")
		}
		p, ok := table.Select(profile.Key{Family: "plain"})
		sel := got.Profile()
		if sel.Family != "plain" || !reflect.DeepEqual(sel.Profile, p) || (sel.Why == "") != ok {
			t.Errorf("selected %q, %q for %v, want the family's defaults", sel.Family, sel.Why, ok)
		}
		if got.Platform() != nil || got.Pinned() || len(got.Relays()) != 0 {
			t.Errorf("a replay holds a platform %v, a pin %v or relays %v", got.Platform(), got.Pinned(), got.Relays())
		}
	})
	t.Run("a request with no capture, an empty one, or one of two forms, is refused", func(t *testing.T) {
		for name, req := range map[string]admission.Request{"none": {}, "empty": {Capture: &admission.Capture{}},
			"both forms":              {Capture: &admission.Capture{Dir: dir, Machine: "relay"}},
			"switches on a directory": {Capture: &admission.Capture{Dir: dir, On: []string{"early"}}, Family: "plain"},
			"no such directory":       {Capture: &admission.Capture{Dir: filepath.Join(dir, "none")}, Family: "plain"}} {
			_, err := startOn(t, req)
			wantKind(t, name, err, admission.KindCapture, "")
		}
	})
	t.Run("a machine the roost lacks, or a machine with no roost, is a capture refused", func(t *testing.T) {
		_, err := startOn(t, admission.Request{Capture: &admission.Capture{Machine: "absent"}})
		wantKind(t, "no such machine", err, admission.KindCapture, "machines/absent.yaml")
		_, err = admission.Resolve(nil, admission.Request{Capture: &admission.Capture{Machine: "relay"}})
		wantKind(t, "no roost", err, admission.KindCapture, "machines/relay.yaml")
	})
}

func TestResolveMachine(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	t.Run("a roost machine resolves to the importer's store of its expansion", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Platform: "relay",
			Capture: &admission.Capture{Machine: "relay"}})
		if err != nil {
			t.Fatal(err)
		}
		want, _, err := importer.ImportRecords(machines.Records(m.Expanded(t)),
			importer.Options{Family: m.Machine.Family, Families: m.Families(t)})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Store().Resources(), want.Resources()) || got.Platform() == nil {
			t.Errorf("the store is not the importer's of the machine's records, or no platform was loaded")
		}
	})
	t.Run("the machine's switches are turned on in its capture", func(t *testing.T) {
		on, err := startOn(t, admission.Request{Capture: &admission.Capture{Machine: "relay", On: []string{"early"}}})
		if err != nil {
			t.Fatal(err)
		}
		off, err := startOn(t, admission.Request{Capture: &admission.Capture{Machine: "relay"}})
		if err != nil {
			t.Fatal(err)
		}
		if reflect.DeepEqual(on.Store().Resources(), off.Store().Resources()) {
			t.Error("a switch turned on leaves the capture as it was")
		}
	})
	t.Run("a switch the machine lacks is a capture refused", func(t *testing.T) {
		_, err := startOn(t, admission.Request{Capture: &admission.Capture{Machine: "relay",
			On: []string{"absent"}}})
		wantKind(t, "a switch the machine lacks", err, admission.KindCapture, "machines/relay.yaml")
	})
}

// A start reads its machines through the request's reader where it gives one, and a level move of it through the same
// reader; with none it reads them from their files.
func TestResolveMachineRead(t *testing.T) {
	t.Parallel()
	r := ownRoost(t)
	var read []string
	req := admission.Request{Platform: "levels", Bundle: "b2", Capture: &admission.Capture{Machine: "levels", On: []string{"l2"}},
		Machine: func(name string) (*machinefile.Machine, error) {
			read = append(read, name)
			return r.Machine(name)
		}}
	if _, err := admission.Resolve(r, req); err != nil || !slices.Equal(read, []string{"levels"}) {
		t.Fatalf("a start read %v, %v; want its machine through the reader", read, err)
	}
	if _, err := admission.LevelOf(r, req)("b1"); err != nil || len(read) != 2 {
		t.Fatalf("a level move read %v, %v; want its machine through the start's reader", read, err)
	}
	refused := errors.New("not read")
	req.Machine = func(string) (*machinefile.Machine, error) { return nil, refused }
	_, err := admission.Resolve(r, req)
	wantKind(t, "a machine its reader refuses", err, admission.KindReference, "platforms/levels")
	req.Machine = nil
	if _, err := admission.Resolve(r, req); err != nil {
		t.Errorf("a start with no reader: %v, want its machine read from its file", err)
	}
}

func TestResolvePin(t *testing.T) {
	t.Parallel()
	dir := nodetest.RootDump(t)
	t.Run("a replay is pinned when it asks", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Capture: &admission.Capture{Dir: dir}, Family: "plain", Pin: true})
		if err != nil || !got.Pinned() {
			t.Fatalf("Resolve = %v, %v; want a pinned start", got, err)
		}
	})
	t.Run("a modelled start cannot pin, whatever else is wrong with it", func(t *testing.T) {
		for _, tree := range []string{"relay", "no-such-tree"} {
			_, err := startOn(t, admission.Request{Platform: tree, Bundle: "b1", Pin: true,
				Capture: &admission.Capture{Machine: "relay"}})
			r := wantKind(t, tree, err, admission.KindPin, "")
			if r.Kind.Exit() != exit.Usage {
				t.Errorf("pin exits %d, want usage", r.Kind.Exit())
			}
		}
	})
}

func TestResolveBundle(t *testing.T) {
	t.Parallel()
	t.Run("a tree of one bundle resolves with none named, a tree of several is refused", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Platform: "relay", Capture: &admission.Capture{Machine: "relay"}})
		if err != nil || got.Platform() == nil {
			t.Fatalf("one bundle: %v, %v", got, err)
		}
		_, err = startOn(t, admission.Request{Platform: "levels", Capture: &admission.Capture{Machine: "levels"}})
		r := wantKind(t, "two bundles", err, admission.KindBundle, "platforms/levels")
		if r.Kind.Exit() != exit.Usage {
			t.Errorf("bundle exits %d, want usage", r.Kind.Exit())
		}
	})
	t.Run("a bundle named is the one loaded, and one the tree lacks is refused", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Platform: "levels", Bundle: "b2"})
		if err != nil {
			t.Fatal(err)
		}
		pl, err := ownRoost(t).Platform("levels", "b2")
		if err != nil || got.Platform().Bundle.Controllers["bmc"] != pl.Bundle.Controllers["bmc"] {
			t.Errorf("the platform is not the tree at b2")
		}
		_, err = startOn(t, admission.Request{Platform: "levels", Bundle: "b9",
			Capture: &admission.Capture{Machine: "levels"}})
		wantKind(t, "no such bundle", err, admission.KindPlatform, "platforms/levels")
	})
}

func TestResolveTo(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-322", func(t *testing.T) {
		to := admission.To(ownRoost(t), admission.Request{Platform: "levels"})
		t.Run("each bundle resolves to its own level and the capture that level's set references", func(t *testing.T) {
			for bundle, level := range map[string]string{"b1": "L1", "b2": "L2"} {
				got, err := to(bundle)
				if err != nil || got.Platform().Bundle.Controllers["bmc"] != level || got.Bundle() != bundle {
					t.Fatalf("to %s = %v, %v, want the tree at %s", bundle, got, err, level)
				}
				want, err := startOn(t, admission.Request{Platform: "levels", Bundle: bundle})
				if err != nil || !reflect.DeepEqual(got.Store().Resources(), want.Store().Resources()) {
					t.Errorf("to %s serves a capture other than the reference's: %v", bundle, err)
				}
			}
		})
		t.Run("one answer serves calls for several bundles at once, as the nodes of a start share it", func(t *testing.T) {
			var wg sync.WaitGroup
			begin := make(chan struct{})
			for range 4 {
				for _, bundle := range []string{"b1", "b2"} {
					wg.Go(func() {
						<-begin
						if got, err := to(bundle); err != nil || got.Bundle() != bundle {
							t.Errorf("to %s among others = %v, %v, want the tree at %s", bundle, got, err, bundle)
						}
					})
				}
			}
			close(begin)
			wg.Wait()
		})
		t.Run("a start is at the bundle it names, the tree's only one where it names none, and a replay at none",
			func(t *testing.T) {
				for _, c := range []struct {
					req  admission.Request
					want string
				}{{admission.Request{Platform: "levels", Bundle: "b2"}, "b2"}, {admission.Request{Platform: "relay"}, "b1"},
					{admission.Request{Capture: &admission.Capture{Machine: "plain"}}, ""}} {
					got, err := startOn(t, c.req)
					if err != nil {
						t.Fatal(err)
					}
					if got.Bundle() != c.want {
						t.Errorf("%+v is at %q, want %q", c.req, got.Bundle(), c.want)
					}
				}
			})
		t.Run("a bundle the tree lacks is ErrNoBundle, and no other refusal is", func(t *testing.T) {
			if _, err := to("b9"); !errors.Is(err, admission.ErrNoBundle) {
				t.Errorf("to b9 = %v, want ErrNoBundle", err)
			}
			broken := admission.To(ownRoost(t), admission.Request{Platform: "levels", Pin: true})
			if _, err := broken("b1"); err == nil || errors.Is(err, admission.ErrNoBundle) {
				t.Errorf("to b1 with pins on a platform = %v, want a refusal that is no missing bundle", err)
			}
		})
		t.Run("a request with no platform tree has no bundle to move to", func(t *testing.T) {
			if _, err := admission.To(ownRoost(t), admission.Request{})("b1"); err == nil {
				t.Error("a replay moved to a bundle")
			}
		})
		t.Run("a start of the roost levels to each bundle's own capture; a capture of its own or no tree has no level",
			func(t *testing.T) {
				r := ownRoost(t)
				for _, req := range []admission.Request{{Capture: &admission.Capture{Machine: "plain"}},
					{Platform: "levels", Capture: &admission.Capture{Dir: t.TempDir()}}} {
					if admission.LevelOf(r, req) != nil {
						t.Errorf("%+v levels, want no level", req)
					}
				}
				level := admission.LevelOf(r, admission.Request{Platform: "levels", Bundle: "b2",
					Capture: &admission.Capture{Machine: "levels", On: []string{"l2"}}})
				if level == nil {
					t.Fatal("a machine's start on a tree has no level")
				}
				got, err := level("b1")
				want, werr := startOn(t, admission.Request{Platform: "levels", Bundle: "b1"})
				if err != nil || werr != nil || !reflect.DeepEqual(got.Store().Resources(), want.Store().Resources()) {
					t.Errorf("level b1 = %v, %v; want the capture b1's set references", err, werr)
				}
			})
	})
}

func TestResolvePlatform(t *testing.T) {
	t.Parallel()
	t.Run("a tree that does not load is refused for its tree, with the platform's own reason", func(t *testing.T) {
		dir := machines.Crafted(t, machines.Replace("platforms/relay/topology.yaml", "mode: redirect", "mode: tunnel"))
		_, err := admission.Resolve(openRoost(t, dir), admission.Request{Platform: "relay",
			Capture: &admission.Capture{Machine: "relay"}})
		r := wantKind(t, "a bad topology", err, admission.KindPlatform, "platforms/relay")
		if r.Where != "platforms/relay" || !errors.Is(err, platform.ErrMalformed) {
			t.Errorf("refused at %q, platform malformed %v; want platforms/relay and the platform's reason",
				r.Where, errors.Is(err, platform.ErrMalformed))
		}
	})
	t.Run("a tree the roost lacks, or a platform with no roost, is refused", func(t *testing.T) {
		_, err := startOn(t, admission.Request{Platform: "absent", Bundle: "b1",
			Capture: &admission.Capture{Machine: "relay"}})
		wantKind(t, "no such tree", err, admission.KindPlatform, "platforms/absent")
		_, err = admission.Resolve(nil, admission.Request{Platform: "relay", Bundle: "b1",
			Capture: &admission.Capture{Machine: "relay"}})
		wantKind(t, "no roost", err, admission.KindPlatform, "platforms/relay")
	})
	t.Run("families that do not load are refused for the roost", func(t *testing.T) {
		dir := machines.Crafted(t,
			machines.Write("families/bad.yaml", "apiVersion: tyto/v1\nkind: Family\nbaseline: none\n"))
		_, err := admission.Resolve(openRoost(t, dir), admission.Request{Capture: &admission.Capture{Machine: "relay"}})
		wantKind(t, "a bad family", err, admission.KindRoost, "families")
	})
}

func TestResolveFamily(t *testing.T) {
	t.Parallel()
	t.Run("the profile is the one the capture's image keys, and a key with none says why", func(t *testing.T) {
		table := local.TestRoost(t)
		for _, c := range []struct {
			image   string
			unknown bool
		}{{"IMG-ALPHA-STD-L1.bin", false}, {"IMG-ALPHA-STD-L9.bin", true}} {
			dir := nodetest.LevelsDump(t, c.image)
			got, err := startOn(t, admission.Request{Capture: &admission.Capture{Dir: dir}, Family: "levels"})
			if err != nil {
				t.Fatal(err)
			}
			img, _ := got.Store().Image()
			want, ok := table.Select(profile.Key{Family: "levels", Line: img.Line, Channel: img.Channel, Version: img.Version})
			sel := got.Profile()
			if !reflect.DeepEqual(sel.Profile, want) || (sel.Why != "") != c.unknown || ok == c.unknown {
				t.Errorf("image %s: validated %v, row %q; want the table's profile, unvalidated %v", c.image, ok, sel.Why,
					c.unknown)
			}
		}
	})
	t.Run("a capture of a family the roost does not hold is refused", func(t *testing.T) {
		_, err := admission.Resolve(nil, admission.Request{Capture: &admission.Capture{Dir: nodetest.RootDump(t)}})
		wantKind(t, "no family", err, admission.KindFamily, "")
	})
}

// early is the relay machine's capture in which no relayed controller answers.
var early = []string{"early"}

func TestResolveRelays(t *testing.T) {
	t.Parallel()
	t.Run("the relayed controller is listed with its join's readiness and the family's profile", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Platform: "relay", Capture: &admission.Capture{Machine: "relay"}})
		if err != nil {
			t.Fatal(err)
		}
		want := local.TestRoost(t).Defaults["relayed"].Relays["satellite"]
		rs := got.Relays()
		if len(rs) != 1 || rs[0].ID != "satellite" || rs[0].Readiness != platform.HostBootComplete ||
			rs[0].Profile.NotReadyMatch != want.NotReadyMatch || rs[0].Profile.NotReady != want.NotReady {
			t.Errorf("relays %+v, want satellite on host-boot-complete with the family's not-ready answer", rs)
		}
	})
	t.Run("a replay's relay answers always", func(t *testing.T) {
		got, err := startOn(t, admission.Request{Capture: &admission.Capture{Machine: "relay"}})
		if err != nil {
			t.Fatal(err)
		}
		if rs := got.Relays(); len(rs) != 1 || rs[0].Readiness != platform.Always {
			t.Errorf("relays %+v, want one that answers always", rs)
		}
	})
	t.Run("a dark capture, which no relayed controller answers, is admitted", func(t *testing.T) {
		for _, tree := range []string{"", "relay"} {
			got, err := startOn(t, admission.Request{Platform: tree, Capture: &admission.Capture{Machine: "relay", On: early}})
			if err != nil || len(got.Relays()) != 1 {
				t.Errorf("platform %q: %v, %v; want it admitted with its relay listed", tree, got, err)
			}
		}
	})
	t.Run("a relay is answered where the capture holds a resource it answered, and dark where it holds none", func(t *testing.T) {
		for _, c := range []struct {
			on   []string
			want bool
		}{{nil, true}, {early, false}} {
			got, err := startOn(t, admission.Request{Platform: "relay", Capture: &admission.Capture{Machine: "relay", On: c.on}})
			if err != nil {
				t.Fatal(err)
			}
			if rs := got.Relays(); len(rs) != 1 || rs[0].Answered != c.want {
				t.Errorf("switches %v: relays %+v, want the one listed with answered %v", c.on, rs, c.want)
			}
		}
	})
	t.Run("what the profile and the topology do not agree on is refused for its relays", func(t *testing.T) {
		for _, c := range machines.ModelCases() {
			if c.Machine != "relay" || c.Refusal != machines.Relays {
				continue
			}
			t.Run(c.Name, func(t *testing.T) {
				_, err := admission.Resolve(openRoost(t, machines.Crafted(t, c.Changes...)), admission.Request{Platform: "relay",
					Capture: &admission.Capture{Machine: "relay"}})
				wantKind(t, c.Name, err, admission.KindRelays, cmp.Or(c.Where, "machines/relay.yaml"))
			})
		}
	})
}

func TestResolveRelaysOfAReplay(t *testing.T) {
	t.Parallel()
	noRelays := machines.Cut("families/relayed.yaml", "  relays:\n", "  writes:\n")
	t.Run("a relayed controller the family does not relay is refused with no platform to say so", func(t *testing.T) {
		_, err := admission.Resolve(openRoost(t, machines.Crafted(t, noRelays)), admission.Request{
			Capture: &admission.Capture{Machine: "relay"}})
		wantKind(t, "a family that relays none", err, admission.KindRelays, "machines/relay.yaml")
	})
	t.Run("the same family, where no relayed controller answered, is served", func(t *testing.T) {
		_, err := admission.Resolve(openRoost(t, machines.Crafted(t, noRelays)), admission.Request{
			Capture: &admission.Capture{Machine: "relay", On: early}})
		if err != nil {
			t.Errorf("a dark capture of a family that relays none: %v", err)
		}
	})
}

// A profile whose relays are not controllers the family's fingerprint names, or not the BMC's, is refused for its relays: of
// a capture taken while the relay is dark, which holds no relayed answer to say so, as of one that holds relayed answers, in
// fixed words that name neither key.
func TestResolveRelayKeys(t *testing.T) {
	t.Parallel()
	const keyed = "  relays:\n    satellite:"
	keyedAs := func(t *testing.T, key string) *roostdir.Roost {
		return openRoost(t, machines.Crafted(t, machines.Replace("families/relayed.yaml", keyed, "  relays:\n    "+key+":")))
	}
	for _, c := range []struct {
		name string
		key  string
		want admission.Kind
	}{
		{"the fingerprint's own key", "satellite", ""},
		{"a key no fingerprint names", "other", admission.KindRelays},
		{"the BMC's key", "bmc", admission.KindRelays},
	} {
		t.Run("a dark capture: "+c.name, func(t *testing.T) {
			_, err := admission.Resolve(keyedAs(t, c.key),
				admission.Request{Capture: &admission.Capture{Machine: "relay", On: early}})
			if c.want == "" {
				if err != nil {
					t.Errorf("a dark capture on the key %q: %v, want it admitted", c.key, err)
				}
				return
			}
			wantKind(t, c.name, err, c.want, "machines/relay.yaml")
		})
	}
	t.Run("a capture whose relayed answers the profile's relays do not hold is refused in fixed words", func(t *testing.T) {
		_, err := admission.Resolve(keyedAs(t, "other"), admission.Request{Capture: &admission.Capture{Machine: "relay"}})
		wantKind(t, "a relay under another key", err, admission.KindRelays, "machines/relay.yaml")
		if strings.Contains(err.Error(), "other") || strings.Contains(err.Error(), "satellite") {
			t.Errorf("the refusal reads %q, want fixed words naming neither id", err)
		}
	})
}

func TestResolveJoin(t *testing.T) {
	t.Parallel()
	var cases []machines.ModelCase
	for _, c := range machines.ModelCases() {
		if c.Refusal == machines.Join {
			cases = append(cases, c)
		}
	}
	if len(cases) == 0 {
		t.Fatal("no crafted case reaches a join refusal")
	}
	t.Run("a relay that opens with the host needs a BMC that powers a computer that boots", func(t *testing.T) {
		for _, c := range cases {
			_, err := admission.Resolve(openRoost(t, machines.Crafted(t, c.Changes...)), admission.Request{Platform: "relay",
				Capture: &admission.Capture{Machine: "relay"}})
			wantKind(t, c.Name, err, admission.KindJoin, "platforms/relay")
		}
	})
	t.Run("a relay that always answers is no matter of the host, and nor is a replay", func(t *testing.T) {
		noBoot := machines.Replace("platforms/relay/hardware.yaml", "regions: [power, boot-progress]", "regions: [power]")
		always := machines.Replace("platforms/relay/topology.yaml", "readiness: host-boot-complete", "readiness: always")
		_, err := admission.Resolve(openRoost(t, machines.Crafted(t, noBoot, always)), admission.Request{Platform: "relay",
			Capture: &admission.Capture{Machine: "relay"}})
		if err != nil {
			t.Errorf("an always relay on a tree that does not boot: %v", err)
		}
		_, err = admission.Resolve(openRoost(t, machines.Crafted(t, noBoot)),
			admission.Request{Capture: &admission.Capture{Machine: "relay"}})
		if err != nil {
			t.Errorf("a replay on a tree that does not boot: %v", err)
		}
	})
}

func TestFor(t *testing.T) {
	t.Parallel()
	t.Run("a start of the roost is the request that models its machine on its bundle", func(t *testing.T) {
		got := admission.For(roostdir.Launch{Tree: "levels", Bundle: "b2", Machine: "levels", On: []string{"l2"}})
		want := admission.Request{Platform: "levels", Bundle: "b2",
			Capture: &admission.Capture{Machine: "levels", On: []string{"l2"}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("For = %+v, want %+v", got, want)
		}
	})
	t.Run("every start the test roost declares resolves or is refused for what it is", func(t *testing.T) {
		r := ownRoost(t)
		ch, err := r.Checked()
		if err != nil {
			t.Fatal(err)
		}
		starts := ch.Starts()
		if len(starts) == 0 || !slices.ContainsFunc(starts, func(s roostdir.Launch) bool { return s.Machine == "relay" }) {
			t.Fatalf("starts %v", starts)
		}
		for _, s := range starts {
			if _, err := admission.Resolve(r, admission.For(s)); err != nil {
				if _, ok := admission.KindOf(err); !ok {
					t.Errorf("%v: %v", s, err)
				}
			}
		}
	})
}

func TestResolveFamiliesReadAgain(t *testing.T) {
	t.Parallel()
	dir := machines.Crafted(t)
	r := openRoost(t, dir)
	req := admission.Request{Capture: &admission.Capture{Machine: "relay"}}
	if _, err := admission.Resolve(r, req); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "families", "relayed.yaml"), []byte("kind: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := admission.Resolve(r, req)
	wantKind(t, "a roost open whose family broke since its last start", err, admission.KindRoost, "families")
}

// A start given the files of its tree starts on that tree in place of the one the roost holds: on the tree's copy, and
// on none where the copy lacks the bundle the roost holds.
func TestResolveTree(t *testing.T) {
	t.Parallel()
	dir := machines.Own(t)
	r := openRoost(t, dir)
	req := admission.Request{Platform: "levels", Bundle: "b2", Capture: &admission.Capture{Machine: "levels", On: []string{"l2"}}}
	other := t.TempDir()
	if err := os.CopyFS(other, os.DirFS(filepath.Join(dir, "platforms", "levels"))); err != nil {
		t.Fatal(err)
	}
	req.Tree = os.DirFS(other)
	if res, err := admission.Resolve(r, req); err != nil || res.Bundle() != "b2" {
		t.Fatalf("a start given its tree: %v, want it on that tree at its bundle", err)
	}
	if err := os.Remove(filepath.Join(other, "bundles", "b2.yaml")); err != nil {
		t.Fatal(err)
	}
	_, err := admission.Resolve(r, req)
	wantKind(t, "a start given a tree that lacks the bundle the roost holds", err, admission.KindPlatform, "platforms/levels")
}
