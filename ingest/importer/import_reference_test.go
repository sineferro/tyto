// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Isolated(m.Run)) }

// errClass names a refusal by its sentinel alone, so refusals count and compare by class, whatever their words.
func errClass(err error) string {
	for _, e := range []error{importer.ErrUnsanitized, importer.ErrVersion, importer.ErrLimit, importer.ErrMalformed} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return "an error of no import class"
}

// inventory is what an input holds after the drop rules, counted by class, read through the format readers alone.
type inventory struct {
	resources, failures, fragments, slashed, sessions int
	relayed, stubs                                    map[string]bool // relay-named paths answered with its Pragma, and without
}

func keyOf(p string) string {
	if p == root+"/" {
		return root
	}
	return strings.TrimSuffix(p, "/")
}

func takeInventory(t *testing.T, path, relayName string) inventory {
	t.Helper()
	inv := inventory{relayed: map[string]bool{}, stubs: map[string]bool{}}
	last := map[string]int{}
	add := func(p string, status int, headers []answerer.Header) {
		switch {
		case strings.Contains(p, "#"):
			inv.fragments++
			return
		case strings.HasPrefix(p, root+"/SessionService/Sessions/"):
			inv.sessions++
			return
		case strings.HasSuffix(p, "/"):
			inv.slashed++
		}
		last[keyOf(p)] = status
		if status/100 == 2 && relayName != "" && strings.Contains(p, relayName) {
			pragma := false
			for _, h := range headers {
				pragma = pragma || strings.EqualFold(h.Name, "Pragma")
			}
			inv.relayed[p], inv.stubs[p] = pragma, !pragma
		}
	}
	d, err := capdir.OpenCapture(path, capdir.DefaultTotal)
	if err != nil {
		t.Fatalf("the capture directory does not read: %v", err)
	}
	defer d.Close()
	headers := func(r capdir.Request) []answerer.Header {
		var h []answerer.Header
		for _, x := range r.RespHeaders {
			h = append(h, answerer.Header{Name: x[0], Value: x[1]})
		}
		return h
	}
	// The capture reads the root in its session phase, so a crawl that read neither form leaves the root to that read.
	var sessionRoot *capdir.Request
	crawledRoot := false
	for _, r := range d.Requests {
		isRoot := strings.TrimSuffix(r.URL, "/") == root
		if r.Phase == "session" && r.Method == "GET" && isRoot && r.Status/100 == 2 {
			sessionRoot = &r
		}
		crawledRoot = crawledRoot || r.Phase == "crawl" && r.Status != 0 && isRoot
	}
	if sessionRoot != nil && !crawledRoot {
		add(sessionRoot.URL, sessionRoot.Status, headers(*sessionRoot))
	}
	for _, r := range d.Requests {
		if r.Phase != "crawl" || r.Status == 0 || strings.Contains(r.URL, "?") {
			continue
		}
		add(r.URL, r.Status, headers(r))
	}
	for p, ok := range inv.relayed {
		if !ok {
			delete(inv.relayed, p)
		}
	}
	for p, ok := range inv.stubs {
		if !ok {
			delete(inv.stubs, p)
		}
	}
	for _, status := range last {
		if status/100 == 2 {
			inv.resources++
		} else {
			inv.failures++
		}
	}
	return inv
}

// A sanitized capture of each machine is imported with every answer it holds after the
// drop rules, and each answer under the relayed controller's name is labelled by the Pragma mark its family's fingerprint
// gives: the relayed controller's when it carries it, the BMC's when it does not.
func TestReferenceCapture(t *testing.T) {
	t.Run("T-REPLAY-011", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			dir := fixtures.SanitizedTree(t, fixtures.CaptureDir, m.Tree(t), fixtures.Tree{Seed: 1, Now: when}).Dir
			table := m.Families(t)
			s, _, err := importer.Import(dir, importer.Options{Family: m.Machine.Family, Families: table})
			if err != nil || s == nil {
				t.Fatalf("the import was refused: %s", errClass(err))
			}
			judgeReference(t, dir, s, table, table.Rules[m.Machine.Family].RelayName() != "")
		})
	})
}

// judgeReference holds the store s of the capture at path to the inventory of its files, read apart from the importer.
// The inventory tells a relayed answer by the family's relay name, so named says whether the family has one: it fails a
// capture that holds no relayed answer where one is named, and one that holds any where none is.
func judgeReference(t *testing.T, path string, s *importer.Store, table profile.Table, named bool) {
	t.Helper()
	rules := table.Rules[s.Family()]
	want := takeInventory(t, path, rules.RelayName())
	t.Logf("the input holds %d resources and %d failures after the drop rules, %d relayed and %d generated answers; "+
		"%d fragments, %d slash forms and %d session records dropped", want.resources, want.failures,
		len(want.relayed), len(want.stubs), want.fragments, want.slashed, want.sessions)
	if n := len(s.Resources()); n != want.resources {
		t.Errorf("%d resources imported, the input holds %d", n, want.resources)
	}
	if n := len(s.Failures()); n != want.failures {
		t.Errorf("%d failures imported, the input holds %d", n, want.failures)
	}
	for _, c := range []struct {
		class string
		paths map[string]bool
		want  answerer.ID
	}{{"relayed", want.relayed, relayedBy(table, s.Family())}, {"generated", want.stubs, answerer.BMC}} {
		wrong := 0
		for p := range c.paths {
			r, ok := s.Resource(p)
			if kept, aliased := s.Alias(p); !ok && aliased {
				r, ok = s.Resource(kept)
			}
			if !ok || r.Controller != c.want {
				wrong++
			}
		}
		if wrong != 0 {
			t.Errorf("%d of %d %s answers not labelled %q", wrong, len(c.paths), c.class, c.want)
		}
	}
	if named && len(want.relayed) == 0 {
		t.Error("the input holds no relayed answer to check")
	}
	if !named && len(want.relayed) != 0 {
		t.Errorf("the input holds %d relayed answers, and the family names no relayed controller", len(want.relayed))
	}
}

// relayedBy is the controller the family relays: the one controller its fingerprint names besides the BMC.
func relayedBy(table profile.Table, family string) answerer.ID {
	out := answerer.Unknown
	for id := range table.Rules[family].Fingerprint.Controllers {
		if answerer.ID(id) != answerer.BMC {
			out = answerer.ID(id)
		}
	}
	return out
}
