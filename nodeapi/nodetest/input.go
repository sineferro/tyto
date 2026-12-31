// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/nodeapi"
)

// Input is the signal that takes a value from outside on the platform levels of InputRoost.
const Input = "shelf.load"

// InputRoost is a copy of tyto's test roost in which platform levels can be a shelf, which gives what Input is while its computer
// is on and draws 20 W more, and a tray, which draws 500 W and with its computer off 20 W.
func InputRoost(t *testing.T, tyto, roost string) string {
	t.Helper()
	return changed(t, tyto, roost, "levels", "\ncomponents:\n", `
signals:
  `+Input+`: {from: 300, input: true}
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

// TakesInput runs how a node takes a value for a signal from outside, on a rig whose node was given none yet.
func TakesInput(t *testing.T, start Rig, signal string) {
	r, key := &rig{t, start}, "i:"+signal
	give := func(signal, value string) nodeapi.Act {
		return nodeapi.Act{Name: "machine-input", Body: map[string]string{"signal": signal, "value": value}}
	}
	m, none := need(r, r.Node.Machine), need(r, r.Node.Snapshot)
	if v, there := m.State[key]; there {
		r.Errorf("it holds %+v before it was given anything", v)
	}
	r.do(give(signal, "1234"), give(signal, "1234"), give(signal, "0"))
	if got, _ := r.changed(m.Seq, key); len(got) != 2 || got[0] != "1234" || got[1] != "0" {
		r.Errorf("its changes show %q, want each value once", got)
	}
	r.refused("what is no signal", r.Node.Do(r.Context(), give("no.signal", "1")), 400, "invalid")
	r.refused("what is no plain number", r.Node.Do(r.Context(), give(signal, "1e3")), 400, "invalid")
	r.do(loss(r.Feed), give(signal, "500"))
	r.holds(map[string]string{key: "500"})
	if err := r.Node.Restore(r.Context(), none); err != nil {
		r.Fatal(err)
	}
	if v, there := need(r, r.Node.Machine).State[key]; there {
		r.Errorf("it holds %+v after a restore from before it was given anything", v)
	}
}
