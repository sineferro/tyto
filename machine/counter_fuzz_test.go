// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"testing/fstest"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
)

// tableRows is the counter table of the test roost's counted platform, which the fuzzer writes in its place.
var tableRows = regexp.MustCompile(`(?m)^counters:\n(  .*\n)*`)

// FuzzCounterTable holds the platform's counter checks to the machine: whatever the table's rows say, a platform that
// loads builds a machine, refused only for a reset on an event its part never goes through, which the machine alone
// can tell.
func FuzzCounterTable(f *testing.F) {
	dir := filepath.Join("..", "testing", "roost", "platforms", "counted")
	files := fstest.MapFS{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		files[name] = &fstest.MapFile{Data: body, Mode: 0o644}
		return err
	})
	if err != nil {
		f.Fatal(err)
	}
	hardware := string(files["hardware.yaml"].Data)
	if !tableRows.MatchString(hardware) {
		f.Fatal("the counted platform has no counter table to write over")
	}
	for _, seed := range []string{
		"  volatile: {signals: [\"card*.errors*\"], lives: machine, resetOn: [power-off]}\n",
		"  link: {signals: [\"card*.retrains*\"], lives: machine, resetOn: [perst, reseat]}\n",
		"  x: {signals: [\"chassis.*\"], lives: machine}\n", "  x: {signals: [\"card1.*\"], lives: bmc}\n",
		"  x: {signals: [chassis.uptime0], lives: machine, resetOn: [reseat]}\n",
		"  x: {signals: [chassis.uptime0], lives: machine, resetOn: [controller-reset, host-reset]}\n",
		"  x: {signals: [card1.errors0], lives: machine, resetOn: [brownout]}\n",
		"  x: {signals: [card1.errors0, \"card1.e*\"], lives: bmc, resetOn: [ac-cycle, ac-restore]}\n"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, rows string) {
		tree := fstest.MapFS{}
		for name, file := range files {
			tree[name] = file
		}
		tree["hardware.yaml"] = &fstest.MapFile{Data: []byte(tableRows.ReplaceAllLiteralString(hardware, "counters:\n"+rows)),
			Mode: 0o644}
		p, err := platform.Load(tree, platform.Selection{Bundle: "b1"})
		if err != nil {
			return
		}
		dark := map[machine.Key]machine.Value{machine.UnitPower: {Text: machine.ACOff, Validity: machine.Valid}}
		m, err := machine.New(machine.Config{SKU: p.Hardware.SKU, Hardware: &p.Hardware, State: dark,
			Clock: clock.NewDriven(epoch), History: 8})
		if m != nil {
			m.Stop()
		}
		if err != nil && !errors.Is(err, machine.ErrNeverReset) {
			t.Fatalf("the loaded table builds no machine: %v", err)
		}
	})
}
