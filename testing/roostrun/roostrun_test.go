// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
)

// copied is a copy of the hand-written roost, which a test may change: the scenarios and the replay machine of
// testdata/base, and the levels machine of the test roost.
func copied(t *testing.T) string { return machines.WithLevels(t, filepath.Join("testdata", "base")) }

// ran is Run on the roost at dir with the options, and the results in the order they came.
func ran(t *testing.T, o Options) ([]Result, error) {
	t.Helper()
	var out []Result
	err := Run(t.Context(), o, func(r Result) { out = append(out, r) })
	return out, err
}

// one is the result of the scenario on the machine; the run must hold exactly one.
func one(t *testing.T, rs []Result, name, machine string) Result {
	t.Helper()
	var got []Result
	for _, r := range rs {
		if r.Scenario == name && r.Machine == machine {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%d results for %s on %q, want one: %v", len(got), name, machine, rs)
	}
	return got[0]
}

func want(t *testing.T, r Result, status Status, why string) {
	t.Helper()
	if r.Status != status || r.Why != why {
		t.Errorf("%s on %s = %v %q, want %v %q", r.Scenario, r.Machine, r.Status, r.Why, status, why)
	}
}

func TestStatuses(t *testing.T) {
	rs, err := ran(t, Options{Roost: copied(t), Scenarios: []string{"holds", "wrong-value", "needs-missing", "no-start",
		"require-met", "require-unmet", "level", "captured-moved", "start-b2"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("a scenario that holds passes, on a modelled machine and on one that replays", func(t *testing.T) {
		want(t, one(t, rs, "holds", "levels"), Pass, "")
		want(t, one(t, rs, "holds", "replay"), Pass, "")
	})
	t.Run("a wrong value fails, and the why holds no value the node answered", func(t *testing.T) {
		r := one(t, rs, "wrong-value", "levels")
		want(t, r, Fail, "step 0 request 0 check 0: equals")
		for _, v := range []string{"LEVELS-SYSTEM", "SENTINEL-EXPECTED"} {
			if strings.Contains(r.Why, v) {
				t.Errorf("the why %q holds %s", r.Why, v)
			}
		}
	})
	t.Run("a machine lacking a need is n/a", func(t *testing.T) {
		want(t, one(t, rs, "needs-missing", "levels"), NotApplicable, "needs or roles")
		want(t, one(t, rs, "level", "replay"), NotApplicable, "needs or roles")
	})
	t.Run("a require that is met runs the scenario, and one unmet is n/a", func(t *testing.T) {
		want(t, one(t, rs, "require-met", "levels"), Pass, "")
		want(t, one(t, rs, "require-unmet", "levels"), NotApplicable, "require (equals)")
	})
	t.Run("several bundles and no start is a failure, not a guess", func(t *testing.T) {
		want(t, one(t, rs, "no-start", "levels"), Fail, "no start bundle")
	})
	t.Run("a bundle step moves the node, and a pointer the model writes is no change of the capture", func(t *testing.T) {
		want(t, one(t, rs, "level", "levels"), Pass, "")
	})
	t.Run("a start on a bundle serves the machine on the switches its capture there turns on", func(t *testing.T) {
		want(t, one(t, rs, "start-b2", "levels"), Pass, "")
	})
	t.Run("a pointer the model does not write, moved, is a change of the capture", func(t *testing.T) {
		want(t, one(t, rs, "captured-moved", "levels"), Fail, "step 1 request 1 check 0: captured")
	})
}

func TestStart(t *testing.T) {
	dir := copied(t)
	s, err := os.ReadFile(filepath.Join(dir, "scenarios", "holds.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(string(s), "{bundle: b1}", "{bundle: b9}", 1)
	if moved == string(s) || os.WriteFile(filepath.Join(dir, "scenarios", "holds.yaml"), []byte(moved), 0o600) != nil {
		t.Fatal("the scenario could not be changed")
	}
	rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"holds"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("a start the machine cannot make is a failure of that machine alone", func(t *testing.T) {
		want(t, one(t, rs, "holds", "levels"), Fail, "start does not resolve")
		want(t, one(t, rs, "holds", "replay"), Pass, "")
	})
	t.Run("a node that cannot be made is a run that could not be made, its cause in fixed words", func(t *testing.T) {
		was := newNode
		t.Cleanup(func() { newNode = was })
		dir := copied(t)
		const quoted = "bytes-of-the-roost"
		for err, cause := range map[error]string{
			errors.New(quoted):                                                               "node: other",
			fmt.Errorf("%w: %s", node.ErrListen, quoted):                                     "node: cannot listen",
			fmt.Errorf("%w: %s", node.ErrAddr, quoted):                                       "node: config refused",
			admission.Refuse(admission.KindModel, errors.New(quoted)):                        "node: refused model",
			&os.PathError{Op: "mkdir", Path: quoted, Err: syscall.ENOSPC}:                    "node: no space",
			&os.SyscallError{Syscall: "socket", Err: syscall.EMFILE}:                         "node: no descriptors",
			errors.Join(errors.New(quoted), &net.OpError{Op: "listen", Err: syscall.ENFILE}): "node: no descriptors",
		} {
			newNode = func(*admission.Resolved, node.Config, clock.Clock) (*node.Node, error) { return nil, err }
			rs, rerr := ran(t, Options{Roost: dir, Scenarios: []string{"holds"}})
			if rerr != nil {
				t.Fatal(rerr)
			}
			want(t, one(t, rs, "holds", "levels"), Fail, "run could not be made ("+cause+")")
		}
	})
}

func TestSelection(t *testing.T) {
	dir := copied(t)
	t.Run("a scenario the roost lacks is absent, with no machine", func(t *testing.T) {
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"nosuch", "holds"}})
		if err != nil {
			t.Fatal(err)
		}
		if got := one(t, rs, "nosuch", ""); got.Status != Absent || got.Why != "" {
			t.Errorf("nosuch = %+v", got)
		}
		want(t, one(t, rs, "holds", "levels"), Pass, "")
	})
	t.Run("names run only those: a scenario the list omits is not run, though it would fail", func(t *testing.T) {
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"holds"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if r.Scenario != "holds" {
				t.Errorf("ran %s", r.Scenario)
			}
		}
		if len(rs) != 2 {
			t.Errorf("%d results, want one for each machine", len(rs))
		}
	})
	t.Run("no names runs every scenario of the roost, in name order, each on its machines in name order", func(t *testing.T) {
		reg := NewRegistry()
		reg.install["redfishtool"] = func(context.Context) (scenario.Client, func(), error) {
			return nil, nil, clients.ErrUnfetched
		}
		rs, err := ran(t, Options{Roost: dir, Tools: reg})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "wrong-value", "levels"), Fail, "step 0 request 0 check 0: equals")
		var keys []string
		for _, r := range rs {
			keys = append(keys, r.Scenario+"/"+r.Machine)
		}
		if !slices.IsSorted(keys) {
			t.Errorf("not in name order: %v", keys)
		}
		if len(rs) != 12*2 {
			t.Errorf("%d results, want 12 scenarios on 2 machines", len(rs))
		}
	})
	t.Run("a name given twice runs once", func(t *testing.T) {
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"holds", "holds"}})
		if err != nil || len(rs) != 2 {
			t.Errorf("%d results, %v; want 2", len(rs), err)
		}
	})
}

func TestOwn(t *testing.T) {
	dir := copied(t)
	theirs, err := os.ReadFile(filepath.Join("..", "roost", "scenarios", "status-fault.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, "scenarios", name+".yaml"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("status-fault", theirs)
	put("status-fault-varied", theirs)
	put("pin-targets", theirs)
	rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"status-fault", "holds", "pin-targets", "nosuch"}})
	if err != nil {
		t.Fatal(err)
	}
	if one(t, rs, "status-fault", "levels").Own {
		t.Error("a byte copy of the test roost's scenario is its own")
	}
	if !one(t, rs, "holds", "levels").Own {
		t.Error("a scenario the test roost lacks is not the roost's own")
	}
	if !one(t, rs, "pin-targets", "levels").Own {
		t.Error("a different file of the same name is not the roost's own")
	}
	if one(t, rs, "nosuch", "").Own {
		t.Error("an absent scenario is not the roost's own")
	}
}

func TestRoost(t *testing.T) {
	t.Run("a roost that does not open is the roost's error", func(t *testing.T) {
		_, err := ran(t, Options{Roost: filepath.Join(t.TempDir(), "nosuch")})
		if !errors.Is(err, ErrRoost) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a roost with no machine is the roost's error", func(t *testing.T) {
		dir := copied(t)
		for _, m := range []string{"levels", "replay"} {
			if err := os.Remove(filepath.Join(dir, "machines", m+".yaml")); err != nil {
				t.Fatal(err)
			}
		}
		_, err := ran(t, Options{Roost: dir})
		if !errors.Is(err, ErrRoost) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a run the context ends is no scenario's failure, and no roost's", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := Run(ctx, Options{Roost: copied(t), Scenarios: []string{"holds"}}, func(Result) {})
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRoost) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestClients(t *testing.T) {
	dir := copied(t)
	t.Run("a built-in client that cannot be fetched is pending", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"uses-redfishtool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "uses-redfishtool", "levels"), Pending, "client unfetched")
		want(t, one(t, rs, "uses-redfishtool", "replay"), NotApplicable, "needs or roles")
	})
	t.Run("a client the harness lacks is a failure: unavailable", func(t *testing.T) {
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"uses-nosuch"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "uses-nosuch", "levels"), Fail, "unavailable")
	})
	t.Run("a client the harness lacks fails, though a client named before it cannot be fetched", func(t *testing.T) {
		mixed := copied(t)
		b, err := os.ReadFile(filepath.Join(mixed, "scenarios", "uses-nosuch.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		const first = "  - {client: {name: stub, auth: basic, args: [x], expect: {exit: 0}}}\n"
		both := strings.Replace(string(b), "steps:\n", "steps:\n"+first, 1)
		if both == string(b) || os.WriteFile(filepath.Join(mixed, "scenarios", "both.yaml"), []byte(both), 0o600) != nil {
			t.Fatal("the scenario could not be made")
		}
		reg := NewRegistry()
		reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) { return nil, nil, clients.ErrUnfetched }
		rs, err := ran(t, Options{Roost: mixed, Scenarios: []string{"both", "uses-stub"}, Tools: reg})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "both", "levels"), Fail, "unavailable")
		want(t, one(t, rs, "uses-stub", "levels"), Pending, "client unfetched")
	})
	t.Run("an install that fails otherwise is a failure, not a pend", func(t *testing.T) {
		reg := NewRegistry()
		reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) {
			return nil, nil, errors.New("pip said no")
		}
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"uses-stub"}, Tools: reg})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "uses-stub", "levels"), Fail, "client install failed")
	})
	t.Run("a machine a scenario is n/a on installs nothing for it", func(t *testing.T) {
		reg := NewRegistry()
		tried := 0
		reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) {
			tried++
			return nil, nil, errors.New("no")
		}
		if _, err := ran(t, Options{Roost: dir, Scenarios: []string{"uses-stub"}, Tools: reg}); err != nil {
			t.Fatal(err)
		}
		if tried != 1 {
			t.Errorf("the install ran %d times, want once: for the one machine the scenario applies to", tried)
		}
	})
}

// stub is a client that notes where it was sent and does as its field says.
type stub struct {
	addr  *string
	panic bool
}

// noted guards what the stubs and hooks of the tests note, which pairs running together note at once.
var noted sync.Mutex

func (s stub) Run(_ context.Context, c scenario.Call, _ ...string) (scenario.Ran, error) {
	noted.Lock()
	*s.addr = c.Addr
	noted.Unlock()
	if s.panic {
		panic("the client fell over")
	}
	return scenario.Ran{}, nil
}

func listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		c.Close()
	}
	return err == nil
}

func TestCleanup(t *testing.T) {
	for _, c := range []struct {
		name   string
		panics bool
	}{
		{"after a run, nothing listens where it served, and what its clients made is gone", false},
		{"after a client panics, the same", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var addr string
			var served []string
			tmp := t.TempDir()
			wasRegistry, wasNode := newRegistry, newNode
			t.Cleanup(func() { newRegistry, newNode = wasRegistry, wasNode })
			newRegistry = func() *Registry {
				reg := wasRegistry()
				reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) {
					dir, err := os.MkdirTemp(tmp, "made-")
					return stub{&addr, c.panics}, func() { os.RemoveAll(dir) }, err
				}
				return reg
			}
			newNode = func(rs *admission.Resolved, cfg node.Config, clk clock.Clock) (*node.Node, error) {
				n, err := wasNode(rs, cfg, clk)
				if err == nil {
					noted.Lock()
					served = append(served, n.RedfishAddr().String(), n.AdminAddr().String())
					noted.Unlock()
				}
				return n, err
			}
			func() {
				defer func() {
					if r := recover(); (r != nil) != c.panics {
						t.Errorf("recovered %v, panics = %v", r, c.panics)
					}
				}()
				_, _ = ran(t, Options{Roost: copied(t), Scenarios: []string{"uses-stub"}})
			}()
			if addr == "" || len(served) != 2 || served[0] != addr {
				t.Fatalf("the client ran on %q, the nodes served %v", addr, served)
			}
			for _, a := range served {
				if listening(a) {
					t.Errorf("%s still listens", a)
				}
			}
			if left, _ := os.ReadDir(tmp); len(left) != 0 {
				t.Errorf("%d directories left", len(left))
			}
		})
	}
}

func TestRegistry(t *testing.T) {
	t.Run("gofish alone installs nothing", func(t *testing.T) {
		reg := NewRegistry()
		got, err := reg.Client(t.Context(), "gofish")
		if err != nil || got != (clients.Gofish{}) {
			t.Fatalf("Client = %v, %v", got, err)
		}
		if len(reg.undo) != 0 {
			t.Error("gofish left something to remove")
		}
	})
	t.Run("no names are no clients", func(t *testing.T) {
		if got, err := built(t.Context(), NewRegistry(), nil); got != nil || err != nil {
			t.Errorf("built = %v, %v", got, err)
		}
	})
	t.Run("redfishtool tries to install, and without python3 is unfetched, the same each time", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		reg := NewRegistry()
		for range 2 {
			if _, err := reg.Client(t.Context(), "redfishtool"); !errors.Is(err, clients.ErrUnfetched) {
				t.Errorf("err = %v", err)
			}
		}
	})
	t.Run("a failed install leaves no directory behind", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		t.Setenv("PATH", t.TempDir())
		if _, err := NewRegistry().Client(t.Context(), "redfishtool"); err == nil {
			t.Fatal("the install worked")
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("%d entries left", len(left))
		}
	})
	t.Run("a name the harness lacks is unknown, before any client is installed", func(t *testing.T) {
		reg := NewRegistry()
		tried := 0
		reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) {
			tried++
			return nil, nil, clients.ErrUnfetched
		}
		if _, err := built(t.Context(), reg, []string{"stub", "nosuch"}); !errors.Is(err, errUnknown) || tried != 0 {
			t.Errorf("err = %v after %d installs, want unknown and none", err, tried)
		}
		if _, err := built(t.Context(), reg, []string{"stub", "gofish"}); !errors.Is(err, clients.ErrUnfetched) || tried != 1 {
			t.Errorf("err = %v after %d installs, want unfetched after one", err, tried)
		}
	})
	t.Run("bmclib's directory is removed on Close, whether its build worked or not", func(t *testing.T) {
		was := bmclibInstall
		t.Cleanup(func() { bmclibInstall = was })
		for _, fail := range []error{nil, errors.New("build said no")} {
			own := t.TempDir()
			bmclibInstall = func(context.Context) (clients.Bmclib, string, error) { return clients.Bmclib{}, own, fail }
			reg := NewRegistry()
			if _, err := reg.Client(t.Context(), "bmclib"); !errors.Is(err, fail) {
				t.Fatalf("err = %v, want %v", err, fail)
			}
			if _, err := os.Stat(own); err != nil {
				t.Fatalf("the directory is gone before Close: %v", err)
			}
			if err := reg.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(own); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("with %v, the directory is left: %v", fail, err)
			}
		}
	})
	t.Run("a bmclib that lives in the cache leaves nothing to remove", func(t *testing.T) {
		was := bmclibInstall
		t.Cleanup(func() { bmclibInstall = was })
		bmclibInstall = func(context.Context) (clients.Bmclib, string, error) { return clients.Bmclib{}, "", nil }
		reg := NewRegistry()
		if _, err := reg.Client(t.Context(), "bmclib"); err != nil || len(reg.undo) != 0 {
			t.Errorf("err = %v, %d to remove", err, len(reg.undo))
		}
	})
	t.Run("an install the context cut short is made again, not remembered", func(t *testing.T) {
		reg := NewRegistry()
		made := 0
		reg.install["stub"] = func(ctx context.Context) (scenario.Client, func(), error) {
			made++
			return nil, nil, ctx.Err()
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := reg.Client(ctx, "stub"); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if _, err := reg.Client(t.Context(), "stub"); err != nil || made != 2 {
			t.Errorf("err = %v after %d installs, want a second that worked", err, made)
		}
	})
	t.Run("an install is made once, and Close removes what it made", func(t *testing.T) {
		reg := NewRegistry()
		made, removed := 0, 0
		reg.install["stub"] = func(context.Context) (scenario.Client, func(), error) {
			made++
			return stub{new(string), false}, func() { removed++ }, nil
		}
		for range 3 {
			if _, err := reg.Client(t.Context(), "stub"); err != nil {
				t.Fatal(err)
			}
		}
		if made != 1 || removed != 0 {
			t.Fatalf("made %d, removed %d", made, removed)
		}
		if err := reg.Close(); err != nil || removed != 1 {
			t.Errorf("Close = %v, removed %d", err, removed)
		}
	})
}

func TestLine(t *testing.T) {
	rs := []Result{
		{Scenario: "gofish", Machine: "plain", Status: Pass},
		{Scenario: "gofish-boot", Machine: "boot", Status: Fail, Why: "step 3 request 0 check 1: equals"},
		{Scenario: "bmclib-power", Machine: "pair", Status: Pending, Why: "client unfetched"},
		{Scenario: "x", Status: Absent},
	}
	var got bytes.Buffer
	for _, r := range rs {
		got.Write(Line(r))
	}
	got.Write(Count(len(rs), "", "", nil))
	golden, err := os.ReadFile(filepath.Join("testdata", "scenario-results.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), golden) {
		t.Errorf("the lines are\n%s\nthe fixture is\n%s", got.Bytes(), golden)
	}
	t.Run("the fixture is strict JSON, one closed object a line, with the fields of a line, then the count", func(t *testing.T) {
		ls := bytes.Split(bytes.TrimSuffix(golden, []byte("\n")), []byte("\n"))
		for _, l := range ls[:len(ls)-1] {
			if _, err := strictLine(l); err != nil {
				t.Errorf("%s: %v", l, err)
			}
		}
		if last := string(ls[len(ls)-1]); last != `{"results":4}` {
			t.Errorf("the last line is %q, want the count", last)
		}
	})
	t.Run("a count is the number, in its one field", func(t *testing.T) {
		for n, want := range map[int]string{0: "{\"results\":0}\n", 65535: "{\"results\":65535}\n"} {
			if got := string(Count(n, "", "", nil)); got != want {
				t.Errorf("Count(%d) = %q, want %q", n, got, want)
			}
		}
	})
	t.Run("a line with a field it does not hold is refused", func(t *testing.T) {
		if _, err := strictLine([]byte(`{"scenario":"a","status":"pass","extra":1}`)); err == nil {
			t.Error("an unknown field was read")
		}
	})
	t.Run("n/a and own are spelled as the reader has them", func(t *testing.T) {
		r := Result{Scenario: "relevel", Machine: "plain", Status: NotApplicable, Why: "needs or roles", Own: true}
		got := string(Line(r))
		const line = `{"scenario":"relevel","machine":"plain","status":"n/a","why":"needs or roles","own":true}` + "\n"
		if got != line {
			t.Errorf("line = %q", got)
		}
	})
	t.Run("a why is printable ASCII of at most 1024 bytes", func(t *testing.T) {
		l := Line(Result{Scenario: "a", Machine: "m", Status: Fail, Why: "<a&b>\n\xff\u00e9" + strings.Repeat("y", 2000)})
		w, err := strictLine(l)
		if !bytes.Contains(l, []byte("<a&b>")) {
			t.Errorf("the why is escaped: %.80s", l)
		}
		odd := strings.ContainsFunc(w.Why, func(r rune) bool { return r < 0x20 || r > 0x7e })
		if err != nil || !strings.HasPrefix(w.Why, "<a&b>???") || len(w.Why) != maxWhy || odd {
			t.Errorf("why = %q, %v", w.Why, err)
		}
	})
	t.Run("an absent line holds no machine and no own", func(t *testing.T) {
		if got := string(Line(Result{Scenario: "x", Status: Absent})); got != "{\"scenario\":\"x\",\"status\":\"absent\"}\n" {
			t.Errorf("line = %q", got)
		}
	})
}

// strictLine is a line read as its reader must: closed, and of the one shape.
func strictLine(b []byte) (wire, error) {
	var w wire
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&w); err != nil {
		return w, err
	}
	if d.More() {
		return w, errors.New("more than one value")
	}
	return w, nil
}

func FuzzLine(f *testing.F) {
	f.Add("gofish", "plain", "step 3 request 0 check 1: equals", true, 1)
	f.Add("x", "", "", false, 5)
	f.Add("a\nb", "<m>&", "\"q\"\u2028", true, 2)
	f.Fuzz(func(t *testing.T, name, machine, why string, own bool, status int) {
		r := Result{Scenario: name, Machine: machine, Status: Status(status%5 + 1), Why: why, Own: own}
		l := Line(r)
		if bytes.Count(l, []byte("\n")) != 1 || l[len(l)-1] != '\n' {
			t.Fatalf("not one line: %q", l)
		}
		w, err := strictLine(l)
		if err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		if w.Status != r.Status.String() || (r.Status != Absent && (w.Own == nil || *w.Own != own)) {
			t.Fatalf("%q does not hold %+v", l, r)
		}
		if len(w.Why) > maxWhy || strings.ContainsFunc(w.Why, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
			t.Fatalf("why %q is not printable ASCII within the bound", w.Why)
		}
	})
}
