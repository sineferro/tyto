// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package emulated

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// A release build has no hooks: a controller refuses a request before its run, runs, is lost and closes as it would with
// none set.
func TestReleaseRunsWithoutHooks(t *testing.T) {
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(img, emutest.Image(), 0o600); err != nil {
		t.Fatal(err)
	}
	words := make(chan Word, 4)
	rec := &platform.Recipe{Machine: platform.RecipeMachine{Type: "ast2600-evb"},
		Storage: []platform.RecipeStorage{{As: "flash", Index: indexed(0), Size: 32 << 10, Pieces: []platform.RecipePiece{{}}}},
		Network: []platform.RecipePort{{Port: "eth0", Serves: true}}, KCS: 1, Ready: platform.RecipeReady{Within: time.Hour}}
	c, err := Open(Config{QEMU: p.Path, Directory: filepath.Join(p.Root, "bmc"), Image: img, Recipe: rec,
		MACs: at(macOne), Clock: clock.NewDriven(time.Unix(0, 0)),
		Tell: func(w Word) { words <- w }})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(c.Close)
	if _, err := c.Ask(context.Background(), ipmi.Request{NetFn: 6, Command: 1}, false); !errors.Is(err, ErrNotRunning) {
		t.Errorf("a request before the run: %v", err)
	}
	p.Next() // the proof of the command line
	c.Start()
	f := p.Next()
	f.Await("cont")
	f.Die()
	select {
	case w := <-words:
		if w.Kind != Lost {
			t.Errorf("told %+v", w)
		}
	case <-time.After(qemutest.Failsafe):
		t.Fatal("no word told")
	}
	c.Close()
}
