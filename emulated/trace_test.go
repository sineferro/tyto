// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

func TestTracesMissing(t *testing.T) {
	if Traces(clock.NewDriven(time.Unix(0, 0)), filepath.Join(t.TempDir(), "none"), UnansweredEvent, false, time.Second) {
		t.Error("a program that is not there lists the event")
	}
}

func TestTraceI2C(t *testing.T) {
	for name, traced := range map[string]bool{"a controller asked to trace": true, "a node's controller": false} {
		t.Run(name+" runs the emulator with the trace it is to", func(t *testing.T) {
			p := qemutest.NewProgram(t)
			img := filepath.Join(t.TempDir(), "image")
			if err := os.WriteFile(img, emutest.Image(), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := Open(Config{QEMU: p.Path, NoSandbox: qemutest.NoSandbox, Directory: filepath.Join(p.Root, "bmc"),
				Image: img,
				Recipe: &platform.Recipe{Machine: platform.RecipeMachine{Type: "ast2600-evb"},
					Storage: []platform.RecipeStorage{{As: "flash", Index: indexed(0), Size: 32 << 10,
						Pieces: []platform.RecipePiece{{}}}},
					Network: []platform.RecipePort{{Port: "eth0", Serves: true}}, Ready: platform.RecipeReady{Within: time.Hour}},
				MACs: map[string][6]byte{"eth0": {2}}, TraceI2C: traced,
				Clock: clock.NewDriven(time.Unix(0, 0))})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer c.Close()
			args := p.Next().Args // the proof of the command line, which every run is given
			given := 0
			for i, a := range args {
				if a == "-trace" && args[i+1] == "i2c_start_unanswered,file=i2c.trace" {
					given++
				}
			}
			want := 0
			if traced {
				want = 1
			}
			if given != want || !traced && slices.Contains(args, "-trace") {
				t.Errorf("args %q", args)
			}
		})
	}
}
