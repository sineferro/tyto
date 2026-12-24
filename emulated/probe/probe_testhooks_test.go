// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package probe

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated"
)

func TestRunSilenceAtStop(t *testing.T) {
	t.Run("the silence is told as of the end, not of the emulator's stop", func(t *testing.T) {
		was := stopRun
		t.Cleanup(func() { stopRun = was })
		for _, c := range []struct {
			name string
			stop func(b *bench)
			want time.Duration
		}{
			{"a stop that takes time", func(b *bench) { b.clk.Advance(2 * time.Second) }, short},
			{"bytes the console writes as it stops", func(b *bench) {
				b.clk.Advance(time.Second)
				b.write("stopping")
			}, 0},
		} {
			b := newBench(t)
			b.cfg.Within = short
			b.noPins()
			b.start()
			b.write(banner)
			stopRun = func(ctl *emulated.Controller) {
				c.stop(b)
				was(ctl)
			}
			if r := b.expire(); !r.wrote || r.silent != c.want {
				t.Errorf("%s: wrote %t, silent %v, want %v", c.name, r.wrote, r.silent, c.want)
			}
		}
	})
}
