// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
)

const (
	model     = "MOD-K7-LX-AB123" // with its configuration suffix, a pseudonym in a sanitized capture
	label     = "MOD-K7-LX"
	board     = "BRD-X99-PB"
	imageName = "fw-kestrel-2b-STD-4.12.7+a.img"
	bmcPath   = root + "/UpdateService/FirmwareInventory/BMC"
)

var reference = importer.Key{Model: model, Board: board, Line: "kestrel-2b", Channel: "STD", Version: "4.12.7"}

// keyed are the three bodies the key is read from, given as JSON values; an empty one is left out.
func keyed(systemModel, chassisModel, imageName string) []rec {
	var recs []rec
	if systemModel != "" {
		recs = append(recs, native(root+"/Systems/1", `{"Id": "1", "Model": `+systemModel+`}`))
	}
	if chassisModel != "" {
		recs = append(recs, native(root+"/Chassis/1", `{"Id": "1", "Model": `+chassisModel+`}`))
	}
	if imageName != "" {
		recs = append(recs, native(bmcPath, `{"Id": "BMC", "Oem": {"Vendor": {"ImageName": `+imageName+`}}}`))
	}
	return recs
}

func quoted(s string) string { return fmt.Sprintf("%q", s) }

func referenceTree() []rec { return keyed(quoted(model), quoted(board), quoted(imageName)) }

func warnings(rep importer.Report, kind importer.WarningKind) []importer.Warning {
	var out []importer.Warning
	for _, w := range rep.Warnings {
		if w.Kind == kind {
			out = append(out, w)
		}
	}
	return out
}

// withName is an image name of the grammar whose build tail pads it to n bytes.
func withName(n int) string {
	const head, rest = "fw-kestrel-2b-STD-4.12.7+a", ".img"
	return head + strings.Repeat("0", n-len(head)-len(rest)) + rest
}

// withFamily is an image name of the grammar whose family token is n bytes.
func withFamily(n int) string {
	return "fw-x" + strings.Repeat("9", n-1) + "-STD-4.12.7.img"
}

func slashed(recs []rec) []rec {
	out := slices.Clone(recs)
	for i := range out {
		out[i].path += "/"
	}
	return out
}

func TestPlatformKey(t *testing.T) {
	t.Run("T-REPLAY-216", func(t *testing.T) {
		t.Run("a label that agrees", func(t *testing.T) {
			s, rep := imported(t, crawlOf(t, label, markedFamily, referenceTree()...), importer.Options{})
			if k, ok := s.Key(); !ok || k != reference {
				t.Errorf("key %+v (derived %v), want %+v", k, ok, reference)
			}
			if len(rep.Warnings) != 0 {
				t.Errorf("warnings %v, want none", rep.Warnings)
			}
		})
		t.Run("a label that names another platform", func(t *testing.T) {
			const other = "MOD-K9-RX"
			s, rep := imported(t, crawlOf(t, other, markedFamily, referenceTree()...), importer.Options{})
			if k, ok := s.Key(); !ok || k != reference {
				t.Errorf("key %+v (derived %v), want the bodies' %+v", k, ok, reference)
			}
			w := warnings(rep, importer.LabelDisagrees)
			if len(w) != 1 || len(rep.Warnings) != 1 {
				t.Fatalf("warnings %+v, want one that the label disagrees", rep.Warnings)
			}
			if w[0].Label != other || w[0].Key != reference {
				t.Errorf("the warning names %q and %+v, want %q and %+v", w[0].Label, w[0].Key, other, reference)
			}
			for _, part := range []string{other, model, board, reference.Line, reference.Version} {
				if !strings.Contains(w[0].String(), part) {
					t.Errorf("the warning %q does not name %q", w[0].String(), part)
				}
			}
		})
		t.Run("the label given over the directory's", func(t *testing.T) {
			const other = "MOD-K9-RX"
			_, rep := imported(t, crawlOf(t, label, markedFamily, referenceTree()...),
				importer.Options{Label: other})
			if w := warnings(rep, importer.LabelDisagrees); len(w) != 1 || w[0].Label != other {
				t.Errorf("warnings %+v, want one naming the label given", rep.Warnings)
			}
			_, rep = imported(t, crawlOf(t, other, markedFamily, referenceTree()...), importer.Options{Label: label})
			if len(rep.Warnings) != 0 {
				t.Errorf("warnings %+v, want none: the label given agrees", rep.Warnings)
			}
		})
		long := func(n int) string { return "MOD-" + strings.Repeat("Q", n-4) }
		derived := func(model, board, image string) importer.Key {
			m := imageShape.FindStringSubmatch(image)
			return importer.Key{Model: model, Board: board, Line: m[1], Channel: m[2], Version: m[3]}
		}
		other := reference
		other.Channel, other.Version = "OEM", "5.0.2"
		for _, c := range []struct {
			name, label string
			tree        []rec
			want        importer.Key
		}{
			{"a model with a space", "MOD-K9-RX", keyed(quoted("MOD -K9-RX"), quoted(board), quoted(imageName)),
				derived("MOD -K9-RX", board, imageName)},
			{"a model with no suffix", label, keyed(quoted(label), quoted(board), quoted(imageName)),
				derived(label, board, imageName)},
			{"another channel and level", label, keyed(quoted(model), quoted(board),
				quoted("fw-kestrel-2b-OEM-5.0.2+b7.img")), other},
			{"a backup image beside the active one", label, append(referenceTree(), native(bmcPath+"_Backup",
				`{"Oem": {"Vendor": {"ImageName": "fw-kestrel-2b-OEM-5.0.2+b.img"}}}`)),
				reference},
			{"models on other members", label, append(referenceTree(),
				relayed(root+"/Systems/RELAY_Board_0", `{"Model": "Relay Board"}`),
				native(root+"/Chassis/2", `{"Model": "OTHERBOARD"}`)), reference},
			{"bodies served slashed alone", label, slashed(referenceTree()), reference},
			{"a model at its cap", "", keyed(quoted(long(64)), quoted(board), quoted(imageName)),
				derived(long(64), board, imageName)},
			{"a board at its cap", label, keyed(quoted(model), quoted(long(64)), quoted(imageName)),
				derived(model, long(64), imageName)},
			{"an image name at its cap", label, keyed(quoted(model), quoted(board), quoted(withName(255))),
				derived(model, board, withName(255))},
			{"an image family at its cap", label, keyed(quoted(model), quoted(board), quoted(withFamily(64))),
				derived(model, board, withFamily(64))},
			{"a label and the model's configuration tail", label, keyed(quoted(label+"-01-AB123"), quoted(board),
				quoted(imageName)), derived(label+"-01-AB123", board, imageName)},
			{"a label and the model, spaced", "MOD-K7 -LX", keyed(quoted(model), quoted(board), quoted(imageName)),
				reference},
		} {
			t.Run(c.name, func(t *testing.T) {
				opts := importer.Options{Family: markedFamily, Label: c.label}
				s, rep := fromRecs(t, opts, c.tree...)
				if k, ok := s.Key(); !ok || k != c.want {
					t.Errorf("key %+v (derived %v), want %+v", k, ok, c.want)
				}
				if len(rep.Warnings) != 0 {
					t.Errorf("warnings %v, want none", rep.Warnings)
				}
			})
		}
		// Each label but the empty one names another platform; one out of a token's shape, or past its cap, is not
		// shown.
		for _, c := range []struct {
			name, label string
			shown       bool
		}{
			{"a prefix inside a token", "MOD-K7-L", true},
			{"one token different", "MOD-K7-LZ", true},
			{"the board", board, true},
			{"in lower case", "mod-k7-lx", false},
			{"past its cap", long(65), false},
			{"out of a token's shape", "lab\x1b[2J" + canary, false},
		} {
			t.Run("a label "+c.name, func(t *testing.T) {
				opts := importer.Options{Family: markedFamily, Label: c.label}
				s, rep := fromRecs(t, opts, referenceTree()...)
				if k, ok := s.Key(); !ok || k != reference {
					t.Errorf("key %+v (derived %v), want %+v", k, ok, reference)
				}
				w := warnings(rep, importer.LabelDisagrees)
				want := ""
				if c.shown {
					want = c.label
				}
				if len(w) != 1 || len(rep.Warnings) != 1 || w[0].Label != want || w[0].Key != reference {
					t.Errorf("warnings %+v, want one that the label disagrees, naming %q", rep.Warnings, want)
				}
				if !c.shown && strings.Contains(w0(w).String(), c.label) {
					t.Errorf("the warning %q shows a label out of shape", w0(w).String())
				}
				noCanary(t, rep)
			})
		}
		t.Run("no label", func(t *testing.T) {
			s, rep := fromRecs(t, byMarked(), referenceTree()...)
			if _, ok := s.Key(); !ok || len(rep.Warnings) != 0 {
				t.Errorf("derived %v, warnings %+v; want the key and no warning", ok, rep.Warnings)
			}
		})
		deep := strings.Repeat("[", 100) + strings.Repeat("]", 100)
		for _, c := range []struct {
			name   string
			tree   []rec
			family string
		}{
			{"a model out of shape", keyed(quoted("MOD-K7<"+canary+">"), quoted(board), quoted(imageName)), ""},
			{"a model in lower case", keyed(quoted("mod-k7-lx"), quoted(board), quoted(imageName)), ""},
			{"a model past its cap", keyed(quoted(long(65)), quoted(board), quoted(imageName)), ""},
			{"a board past its cap", keyed(quoted(model), quoted(long(65)), quoted(imageName)), ""},
			{"an image name past its cap", keyed(quoted(model), quoted(board), quoted(withName(256))), ""},
			{"an image family past its cap", keyed(quoted(model), quoted(board), quoted(withFamily(65))), ""},
			{"no board", keyed(quoted(model), "", quoted(imageName)), ""},
			{"a board with a space, which only a model may have", keyed(quoted(model), quoted("BRD-X99 -PB"),
				quoted(imageName)), ""},
			{"a board that is no string", keyed(quoted(model), "7", quoted(imageName)), ""},
			{"an image name out of grammar", keyed(quoted(model), quoted(board), quoted("fw-"+canary+".img")), ""},
			{"a level out of shape", keyed(quoted(model), quoted(board),
				quoted("fw-kestrel-2b-STD-v4.img")), ""},
			{"a channel out of shape", keyed(quoted(model), quoted(board),
				quoted("fw-kestrel-2b-"+canary+"-4.12.7.img")), ""},
			{"no image name", keyed(quoted(model), quoted(board), ""), ""},
			{"a model nested past the walk's depth", keyed(deep, quoted(board), quoted(imageName)), ""},
			{"a model nested below the top", append(keyed("", quoted(board), quoted(imageName)),
				native(root+"/Systems/1", `{"Oem": {"Model": "`+model+`"}}`)), ""},
			{"a model in a failure", append(keyed("", quoted(board), quoted(imageName)),
				failed(root+"/Systems/1", 500, "application/json", `{"Model": "`+model+`", "error": {}}`)), ""},
			{"another family", referenceTree(), "other"},
		} {
			t.Run(c.name, func(t *testing.T) {
				opts := importer.Options{Family: cmp.Or(c.family, markedFamily), Label: label}
				s, rep := fromRecs(t, opts, c.tree...)
				if k, ok := s.Key(); ok || k != (importer.Key{}) {
					t.Errorf("key %+v derived from bodies that give none", k)
				}
				w := warnings(rep, importer.NoKey)
				if len(w) != 1 || len(rep.Warnings) != 1 || w[0].String() == "" || w[0].Key != (importer.Key{}) {
					t.Errorf("warnings %+v, want one alone, in fixed words, that no key could be derived", rep.Warnings)
				}
				noCanary(t, rep)
				control, _ := fromRecs(t, byMarked(), referenceTree()...)
				if _, ok := control.Key(); !ok {
					t.Error("the reference tree gave no key")
				}
			})
		}
	})
}

func w0(w []importer.Warning) importer.Warning {
	if len(w) == 0 {
		return importer.Warning{}
	}
	return w[0]
}

// A label out of a token's shape never agrees, even with the model it would name once spaces are dropped: it is warned
// of, and not shown.
func TestLabelOutOfShape(t *testing.T) {
	for _, l := range []string{label + " ", " " + label, "0 "} {
		tree := referenceTree()
		if l == "0 " {
			tree = keyed(quoted("0 -0"), quoted("0"), quoted("fw-0-AAA-0.0.img"))
		}
		_, rep := fromRecs(t, importer.Options{Family: markedFamily, Label: l}, tree...)
		if w := warnings(rep, importer.LabelDisagrees); len(w) != 1 || w[0].Label != "" {
			t.Errorf("label %q: warnings %+v, want one that the label disagrees, not naming it", l, rep.Warnings)
		}
	}
}

const relayMgr = root + "/Managers/Board_0"

func TestRelayImage(t *testing.T) {
	held := func(path, version string) *importer.Store {
		recs := append(referenceTree(), relayed(path, `{"Id": "Board_0", "FirmwareVersion": `+quoted(version)+`}`))
		s, _ := imported(t, crawlOf(t, label, markedFamily, recs...), importer.Options{})
		return s
	}
	at := func(version string) *importer.Store { return held(relayMgr, version) }
	t.Run("a relayed controller's level is cut from the member its family's rule reads", func(t *testing.T) {
		img, ok := at("SAT-L2").RelayImage("satellite")
		if !ok || img != (importer.Image{Version: "L2"}) {
			t.Errorf("RelayImage = %+v, %v; want level L2", img, ok)
		}
	})
	t.Run("a member kept in its slashed form alone is read, as the BMC's image is", func(t *testing.T) {
		img, ok := held(relayMgr+"/", "SAT-L2").RelayImage("satellite")
		if !ok || img != (importer.Image{Version: "L2"}) {
			t.Errorf("RelayImage = %+v, %v; want level L2", img, ok)
		}
	})
	t.Run("a member the pattern does not match gives none", func(t *testing.T) {
		if img, ok := at("SAT-x").RelayImage("satellite"); ok {
			t.Errorf("RelayImage = %+v for a name the pattern refuses", img)
		}
	})
	t.Run("a controller the capture has no answer of gives none", func(t *testing.T) {
		s, _ := imported(t, crawlOf(t, label, markedFamily, referenceTree()...), importer.Options{})
		if img, ok := s.RelayImage("satellite"); ok {
			t.Errorf("RelayImage = %+v with no relayed answer", img)
		}
	})
	t.Run("a controller the family has no rule for gives none, the BMC included", func(t *testing.T) {
		for _, id := range []string{"bmc", "other", ""} {
			if img, ok := at("SAT-L2").RelayImage(id); ok {
				t.Errorf("RelayImage(%q) = %+v", id, img)
			}
		}
	})
	t.Run("the member is read from the relayed controller's answer, not from one the BMC gave", func(t *testing.T) {
		recs := append(referenceTree(), native(relayMgr, `{"Id": "Board_0", "FirmwareVersion": "SAT-L2"}`))
		s, _ := imported(t, crawlOf(t, label, markedFamily, recs...), importer.Options{})
		if img, ok := s.RelayImage("satellite"); ok {
			t.Errorf("RelayImage = %+v from a BMC answer", img)
		}
	})
}
