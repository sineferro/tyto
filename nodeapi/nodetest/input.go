// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// The signals that take a value from outside on the platform levels of InputRoost.
const (
	Input      = "shelf.load"
	InletInput = "shelf.inlet"
)

// InputRoost is a copy of tyto's test roost in which platform levels can be a shelf, which gives what Input is while its computer
// is on and draws 20 W more, and a tray, which draws 500 W and with its computer off 20 W.
func InputRoost(t *testing.T, tyto, roost string) string {
	t.Helper()
	return changed(t, tyto, roost, "levels", "\ncomponents:\n", `
signals:
  `+Input+`: {from: 300, input: true}
  `+InletInput+`: {from: 22, input: true}
  shelf.output: {from: "on(host.power, `+Input+`, 0)"}
  shelf.draw: {from: "sum(shelf.output, 20)"}
  tray.draw: {from: "on(host.power, 500, 20)"}
components:
  shelf: {kind: chassis}
  tray: {kind: chassis}
`)
}

// changed is a copy of tyto's test roost with the hardware of a platform changed, by pairs of an old text and a new one.
func changed(t *testing.T, tyto, roost, platform string, changes ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "roost")
	if err := os.CopyFS(dir, os.DirFS(roost)); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "platforms", platform, "hardware.yaml")
	was, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer(changes...).Replace(string(was))
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil { //nolint:gosec // the test's own directory
		t.Fatal(err)
	}
	checks := exec.CommandContext(t.Context(), tyto, "roost", "check", dir) //nolint:gosec // the program under test
	if out, err := checks.CombinedOutput(); err != nil {
		t.Fatalf("tyto refuses the roost: %v\n%s", err, out)
	}
	return dir
}

// TakesInputs runs how a node takes values for two signals from outside, one by one and at one instant, on a rig whose node was
// given none yet.
func TakesInputs(t *testing.T, start Rig, one, other string) {
	r, key, second := &rig{t, start}, "i:"+one, "i:"+other
	give := func(signal, value string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-input", Body: map[string]string{"signal": signal, "value": value}}
	}
	back := nodeapi.Act{Name: "machine-input", Body: map[string]string{"signal": one}}
	all := func(acts ...nodeapi.Act) nodeapi.Act {
		bodies := make([]any, len(acts))
		for i, a := range acts {
			bodies[i] = a.Body
		}
		return nodeapi.Act{Name: nodeapi.MachineInputs, Body: map[string]any{"inputs": bodies}}
	}
	m, none := need(r, r.Node.Machine), need(r, r.Node.Snapshot)
	holdsNone := func(when string) {
		r.Helper()
		if v, there := need(r, r.Node.Machine).State[key]; there {
			r.Errorf("%s it holds %+v", when, v)
		}
	}
	holdsNone("before it was given anything")
	r.do(back, give(one, "1234"), give(one, "1234"), give(one, "0"), back)
	if got, _ := r.changed(m.Seq, key); !slices.Equal(got, []string{"1234", "0", ""}) {
		r.Errorf("its changes show %q, want each value once and that it is gone", got)
	}
	holdsNone("after it was taken back")
	r.refused("what is no signal", r.Node.Do(r.Context(), give("no.signal", "1")), 400, "invalid")
	r.refused("what is no plain number", r.Node.Do(r.Context(), give(one, "1e3")), 400, "invalid")

	r.do(all(give(one, "7"), give(other, "8")))
	r.holds(map[string]string{key: "7", second: "8"})
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, m.Seq) })
	at := map[string]time.Time{}
	for _, one := range c.Changes {
		at[one.Key] = one.At
	}
	if !at[key].Equal(at[second]) {
		r.Errorf("two inputs of one act changed at %v and %v", at[key], at[second])
	}
	for what, a := range map[string]nodeapi.Act{
		"one that is no signal": all(give(one, "9"), give("no.signal", "1")),
		"one of no number":      all(give(other, "9"), give(one, "hot")),
		"one twice":             all(give(one, "9"), give(one, "10")),
	} {
		r.refused(what, r.Node.Do(r.Context(), a), 400, "invalid")
		r.refused(what+", scheduled", r.finishes(a), 400, "invalid")
	}
	r.refused("null, which is no taking back", r.Node.Do(r.Context(), nodeapi.Act{Name: "machine-input",
		Body: map[string]any{"signal": one, "value": nil}}), 400, "bad-body")
	r.refused("none", r.Node.Do(r.Context(), all()), 400, "bad-body")
	many := make([]nodeapi.Act, nodeapi.MaxInputs+1)
	for i := range many {
		many[i] = give("s"+strconv.Itoa(i), "1")
	}
	r.refused("one too many", r.Node.Do(r.Context(), all(many...)), 400, "bad-body")
	r.refused("as many as there may be", r.Node.Do(r.Context(), all(many[1:]...)), 400, "invalid") // it has none of them
	long := give(strings.Repeat("s", nodeapi.MaxInputsBody), "1")
	r.refused("a body that is too long", r.Node.Do(r.Context(), all(long)), 413, "")
	r.holds(map[string]string{key: "7", second: "8"})
	r.do(all(back, give(other, "9")))
	holdsNone("after it was taken back beside another")

	r.do(loss(r.Feed), give(one, "500"))
	r.holds(map[string]string{key: "500", second: "9"})
	if err := r.Node.Restore(r.Context(), none); err != nil {
		r.Fatal(err)
	}
	holdsNone("after a restore from before it was given anything")
}
