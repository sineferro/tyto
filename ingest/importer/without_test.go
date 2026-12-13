// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

// probedPaths are the paths of the probes whose answer is a query's, with their query.
func probedPaths(ps []importer.Probe) []string {
	var out []string
	for _, p := range ps {
		if p.Answer != nil && p.Answer.Query != "" {
			out = append(out, p.Answer.Path+"?"+p.Answer.Query)
		}
	}
	return out
}

func TestWithoutQueries(t *testing.T) {
	ran := 0
	machines.Each(t, []string{"ports"}, func(t *testing.T, m *machines.M) {
		// The crawl probes a Ports expand only of a processor that is a GPU, which a machine that has ports may lack.
		if !gpuPorts(t, m) {
			t.Skip("the machine has no GPU that links its Ports")
		}
		ran++
		s, _ := capturedStore(t, m, fixtures.CaptureDirPasses)
		withoutQueries(t, s)
	})
	if ran == 0 {
		t.Error("no machine has a GPU that links its Ports, so nothing was compared")
	}
}

// gpuPorts says whether the machine serves a processor that is a GPU and links its Ports.
func gpuPorts(t *testing.T, m *machines.M) bool {
	for _, r := range m.Expanded(t).Serve() {
		var p struct {
			Type          string `json:"@odata.type"`
			ProcessorType string
			Ports         struct {
				ID string `json:"@odata.id"`
			}
		}
		if json.Unmarshal(r.Body, &p) == nil && strings.HasPrefix(p.Type, "#Processor.") && p.ProcessorType == "GPU" &&
			p.Ports.ID != "" {
			return true
		}
	}
	return false
}

func portsExpand(path, query string) bool {
	return strings.HasSuffix(path, "/Ports") && strings.HasPrefix(query, "$expand=")
}

func withoutQueries(t *testing.T, s *importer.Store) {
	t.Helper()
	ports := portsExpand
	t.Run("the query answers named, and the probes that captured them, are dropped", func(t *testing.T) {
		var kept []importer.Resource
		dropped := 0
		for _, q := range s.Queries() {
			if ports(q.Path, q.Query) {
				dropped++
				continue
			}
			kept = append(kept, q)
		}
		if dropped == 0 || len(kept) == 0 {
			t.Fatalf("the capture holds %d Ports expands and %d other query answers, want some of each", dropped, len(kept))
		}
		got := s.WithoutQueries(ports)
		if !reflect.DeepEqual(got.Queries(), kept) {
			t.Errorf("%d query answers kept, want the %d not named", len(got.Queries()), len(kept))
		}
		for _, q := range s.Queries() {
			if _, ok := got.Query(q.Path, q.Query); ok == ports(q.Path, q.Query) {
				t.Errorf("%s?%s: kept %v", q.Path, q.Query, ok)
			}
		}
		var want []string
		for _, p := range probedPaths(s.Probes()) {
			path, query, _ := strings.Cut(p, "?")
			if !ports(path, query) {
				want = append(want, p)
			}
		}
		if got := probedPaths(got.Probes()); !reflect.DeepEqual(got, want) || len(got) == len(probedPaths(s.Probes())) {
			t.Errorf("probes answered by a query %q, want %q", got, want)
		}
		if len(got.Probes()) != len(s.Probes())-dropped {
			t.Errorf("%d probes, want the %d less the dropped %d", len(got.Probes()), len(s.Probes()), dropped)
		}
		if !reflect.DeepEqual(got.Resources(), s.Resources()) || !reflect.DeepEqual(got.Failures(), s.Failures()) {
			t.Error("the resources or failures changed")
		}
		if _, ok := s.Query(kept[0].Path, kept[0].Query); !ok || len(s.Queries()) != len(kept)+dropped {
			t.Error("the store it was taken from changed")
		}
	})
}
