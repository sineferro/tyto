// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/scenario"
)

// gate is a client that holds each run it is given until its context ends.
type gate struct{ arrived chan string }

func (g *gate) Run(ctx context.Context, _ scenario.Call, args ...string) (scenario.Ran, error) {
	g.arrived <- args[len(args)-1]
	<-ctx.Done()
	return scenario.Ran{}, ctx.Err()
}

// crowd is a roost of n scenarios, p00 on, that each run the gate client on the one machine that has what they need, and
// the options that run them with it.
func crowd(t *testing.T, n int, g *gate) (Options, []string) {
	t.Helper()
	dir := copied(t)
	body, err := os.ReadFile(filepath.Join(dir, "scenarios", "uses-stub.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := range n {
		name := fmt.Sprintf("p%02d", i)
		names = append(names, name)
		one := strings.Replace(string(body), `"{root}"]`, `"{root}", `+name+`]`, 1)
		if err := os.WriteFile(filepath.Join(dir, "scenarios", name+".yaml"), []byte(one), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg := NewRegistry()
	reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) { return g, nil, nil }
	return Options{Roost: dir, Scenarios: names, Tools: reg}, names
}

// fakes are n pairs named p00 on, and the pair of a scenario the roost lacks, which a run holds no scenario for.
func fakes(n int) []pair {
	var out []pair
	for i := range n {
		out = append(out, pair{name: fmt.Sprintf("p%02d", i), s: &scenariofile.Scenario{}, m: &machine{name: "m"}})
	}
	return out
}

// tally notes the order the pairs of a run ended in.
type tally struct {
	mu   sync.Mutex
	ends []string
}

func (t *tally) note(name string) {
	t.mu.Lock()
	t.ends = append(t.ends, name)
	t.mu.Unlock()
}

func TestParallelOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 8
		work := append(fakes(n), pair{name: "zz-absent"})
		var ended tally
		release := map[string]chan struct{}{}
		for _, p := range work[:n] {
			release[p.name] = make(chan struct{})
		}
		do := func(_ context.Context, p pair) (Result, error) {
			<-release[p.name]
			ended.note(p.name)
			return Result{Scenario: p.name, Status: Pass}, nil
		}
		var got []string
		done := make(chan error)
		go func() {
			done <- runPairs(t.Context(), work, n, do, func(r Result) { got = append(got, r.Scenario) })
		}()
		synctest.Wait()
		for i := n - 1; i >= 0; i-- {
			close(release[work[i].name])
			synctest.Wait()
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		want := slices.Sorted(slices.Values(ended.ends))
		if slices.Equal(ended.ends, want) {
			t.Fatalf("the pairs ended in name order %v: the test proves nothing", ended.ends)
		}
		want = append(want, "zz-absent")
		if !slices.Equal(got, want) {
			t.Errorf("results in order %v, want %v", got, want)
		}
	})
}

func TestParallelFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ran atomic.Int32
		do := func(_ context.Context, p pair) (Result, error) {
			ran.Add(1)
			if p.name == "p03" {
				return Result{Scenario: p.name, Status: Fail, Why: "no"}, nil
			}
			return Result{Scenario: p.name, Status: Pass}, nil
		}
		var got []Result
		if err := runPairs(t.Context(), fakes(8), 4, do, func(r Result) { got = append(got, r) }); err != nil {
			t.Fatal(err)
		}
		if ran.Load() != 8 || len(got) != 8 {
			t.Fatalf("%d pairs ran and %d results came, want 8 of each", ran.Load(), len(got))
		}
		for _, r := range got {
			if (r.Status == Fail) != (r.Scenario == "p03") {
				t.Errorf("%s = %v: a failure of another pair tainted it, or its own was lost", r.Scenario, r.Status)
			}
		}
	})
}

func TestParallelBound(t *testing.T) {
	for _, c := range []struct {
		name         string
		jobs, procs  int
		pairs, bound int
	}{
		{"jobs bound the pairs that run at once", 3, 0, 9, 3},
		{"without jobs, one for each processor", 0, 2, 6, 2},
		{"jobs above the pairs is as many as there are pairs", 50, 0, 4, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if c.procs > 0 {
					was := runtime.GOMAXPROCS(c.procs)
					t.Cleanup(func() { runtime.GOMAXPROCS(was) })
				}
				var live, most atomic.Int32
				release := make(chan struct{})
				do := func(context.Context, pair) (Result, error) {
					n := live.Add(1)
					for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
					}
					<-release
					live.Add(-1)
					return Result{}, nil
				}
				done := make(chan error)
				go func() { done <- runPairs(t.Context(), fakes(c.pairs), c.jobs, do, func(Result) {}) }()
				synctest.Wait()
				if got := live.Load(); got != int32(c.bound) {
					t.Errorf("%d pairs held at once, want %d", got, c.bound)
				}
				close(release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if got := most.Load(); got != int32(c.bound) {
					t.Errorf("%d pairs ran at once, want %d", got, c.bound)
				}
			})
		})
	}
}

func TestParallelCut(t *testing.T) {
	errBroke := errors.New("broke")
	for _, c := range []struct {
		name   string
		panics bool
	}{
		{"a panic of a later pair", true},
		{"an error of a later pair", false},
	} {
		t.Run(c.name+" cuts the run short, and is what it ends with, not the cancel it made", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var started atomic.Int32
				held := make(chan struct{})
				do := func(ctx context.Context, p pair) (Result, error) {
					started.Add(1)
					if p.name == "p00" {
						close(held)
						<-ctx.Done()
						return Result{}, ctx.Err()
					}
					<-held
					if c.panics {
						panic("the client fell over")
					}
					return Result{}, errBroke
				}
				var err error
				var raised any
				func() {
					defer func() { raised = recover() }()
					err = runPairs(t.Context(), fakes(6), 2, do, func(Result) { t.Error("a result of a cut run") })
				}()
				if started.Load() != 2 {
					t.Errorf("%d pairs started, want the two that were running", started.Load())
				}
				p, _ := raised.(*workerPanic)
				switch {
				case c.panics && (p == nil || !strings.Contains(p.Error(), "fell over") ||
					!strings.Contains(p.Error(), "goroutine")):
					t.Errorf("raised %v, want the panic with its stack", raised)
				case !c.panics && (raised != nil || !errors.Is(err, errBroke)):
					t.Errorf("raised %v and ended with %v, want the error", raised, err)
				}
			})
		})
	}
}

func TestParallelCancel(t *testing.T) {
	g := &gate{arrived: make(chan string, 16)}
	o, _ := crowd(t, 9, g)
	o.Jobs = 3
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error)
	go func() { done <- Run(ctx, o, func(Result) { t.Error("a result after a cancel") }) }()
	for range 3 {
		<-g.arrived
	}
	cancel()
	if err := <-done; err == nil {
		t.Error("a cancelled run ended without an error")
	}
	if len(g.arrived) != 0 {
		t.Errorf("%d pairs started after the cancel", len(g.arrived))
	}
}

// The pairs of a machine run together, in the order its machine first comes, and their results still come in the order
// of work.
func TestParallelByMachine(t *testing.T) {
	a, b := &machine{name: "a"}, &machine{name: "b"}
	var work []pair
	for i, m := range []*machine{a, b, a, b} {
		work = append(work, pair{name: fmt.Sprintf("p%d", i), s: &scenariofile.Scenario{}, m: m})
	}
	var ran, got []string
	do := func(_ context.Context, p pair) (Result, error) {
		ran = append(ran, p.m.name)
		return Result{Scenario: p.name, Status: Pass}, nil
	}
	if err := runPairs(t.Context(), work, 1, do, func(r Result) { got = append(got, r.Scenario) }); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "a", "b", "b"}; !slices.Equal(ran, want) {
		t.Errorf("pairs ran on %v, want %v", ran, want)
	}
	if want := []string{"p0", "p1", "p2", "p3"}; !slices.Equal(got, want) {
		t.Errorf("results in order %v, want %v", got, want)
	}
}

// A machine's pairs share one reading of it, which the last of them to end lets go.
func TestMachineHeldByItsPairs(t *testing.T) {
	w := worldAt(t, machines.Own(t))
	m := w.machines[0]
	m.pairs = 2
	first, err := m.read(w.r)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := m.read(w.r); err != nil || again != first {
		t.Fatalf("a second pair read the machine again: %v", err)
	}
	if m.ended(); m.o == nil {
		t.Fatal("the machine was let go with a pair of it still running")
	}
	if m.ended(); m.o != nil {
		t.Error("the machine is held after its last pair ended")
	}
}
