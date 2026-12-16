// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestExitOrder(t *testing.T) {
	// causes set what makes each code on a run that has stopped.
	causes := map[int]func(s *server){
		3:  func(s *server) { s.tried, s.reached = 1, 0 },
		4:  func(s *server) { s.policy = true },
		5:  func(s *server) { s.listenErr = true },
		10: func(s *server) { s.gaps = 1 },
		11: func(s *server) { s.authLimit = true },
		12: func(s *server) { s.pinHeld = true },
		13: func(s *server) { s.cutSeqs = []int{1} },
	}
	order := []int{5, 12, 13, 4, 11, 3, 10}
	t.Run("of any two causes the run exits with the one first in 5, 12, 13, 4, 11, 3, 10", func(t *testing.T) {
		for i, a := range order {
			for _, b := range order[i:] {
				s := &server{}
				causes[a](s)
				causes[b](s)
				if code, _ := s.finish(nil); code != a {
					t.Errorf("causes %d and %d: exit %d, want %d", a, b, code, a)
				}
			}
		}
	})
	t.Run("with none the run exits 0, and a drain that ended with requests still in flight is 13", func(t *testing.T) {
		if code, err := (&server{}).finish(nil); code != 0 || err != nil {
			t.Errorf("exit %d (%v), want 0", code, err)
		}
		if code, _ := (&server{cutting: true}).finish(nil); code != 13 {
			t.Errorf("exit %d, want 13", code)
		}
	})
}

// unserved is the server of a proxy under the limits, which listens no more, and its trace's directory.
func unserved(t *testing.T, lim Limits) (*server, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "out")
	at := time.Date(2030, 6, 3, 9, 0, 0, 0, time.UTC)
	out, err := atrest.Open("", dir, "leveller", at)
	testkit.Must(t, err)
	up, _ := url.Parse("https://127.0.0.1:1")
	p := &Proxy{Listen: testkit.Loopback(), Upstream: up, Label: "leveller", Out: out, Intent: IntentWrite,
		Clock: clock.NewDriven(at), Limits: lim}
	s, err := p.newServer()
	testkit.Must(t, err)
	_ = s.ln.Close()
	return s, dir
}

// A body as long as the default cap is no test of it: one the disk falls behind on is cut short of the cap.
func TestDefaultLimits(t *testing.T) {
	for _, c := range []struct{ given, want Limits }{
		{Limits{}, Limits{Body: 64 << 20, Stored: 4 << 30}},
		{Limits{Body: 1}, Limits{Body: 1, Stored: 4 << 30}},
		{Limits{Stored: 1}, Limits{Body: 64 << 20, Stored: 1}},
	} {
		s, _ := unserved(t, c.given)
		if s.lim != c.want {
			t.Errorf("given %+v, the run is held to %+v, want %+v", c.given, s.lim, c.want)
		}
		_, _ = s.shutdown()
	}
}

func TestStopCut(t *testing.T) {
	t.Run("the stop line names at most 512 cut requests and counts the rest", func(t *testing.T) {
		for _, n := range []int{trace.MaxCut, trace.MaxCut + 1} {
			s, dir := unserved(t, Limits{})
			for i := range n {
				s.cutSeqs = append(s.cutSeqs, n-i)
			}
			s.stopAt = s.start
			if code, _ := s.shutdown(); code != 13 {
				t.Errorf("%d cut: exit %d, want 13", n, code)
			}
			f, err := os.Open(filepath.Join(dir, trace.File))
			testkit.Must(t, err)
			tr, err := trace.Read(f, trace.DefaultLimits)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			want := make([]int, min(n, trace.MaxCut))
			for i := range want {
				want[i] = i + 1
			}
			if tr.Stop == nil || !slices.Equal(tr.Stop.Cut, want) || tr.Stop.CutMore != n-len(want) {
				t.Errorf("%d cut: stop %s, want seqs 1 to %d and %d more", n, fmt.Sprint(tr.Stop), len(want), n-len(want))
			}
		}
	})
}
