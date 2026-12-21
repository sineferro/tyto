// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
)

// wantSettled requires the machine to say whether it has come to rest.
func wantSettled(t testing.TB, m *machine.Core, want bool, why string) {
	t.Helper()
	if got, _ := m.Settled(); got != want {
		t.Errorf("settled is %v, want %v %s", got, want, why)
	}
}

// A machine is settled once no transition is scheduled and no backed computer that is on is still booting.
func TestSettled(t *testing.T) {
	t.Run("a machine comes to rest", func(t *testing.T) {
		t.Run("a machine with nothing in hand is settled", func(t *testing.T) {
			m, _, _ := backed(t, nil)
			wantSettled(t, m, true, "of a machine at rest")
		})
		t.Run("a scheduled transition makes it unsettled, and the end of it settles it", func(t *testing.T) {
			onFor := map[string]machine.Delays{"host": {On: time.Second}}
			m, clk := driven(t, rigOpts{state: standby(), delays: onFor, hosts: none(machine.OSHonours)})
			applied(t, m, hostOn)
			wantSettled(t, m, false, "with the power-on delay pending")
			clk.Advance(time.Second)
			wantSettled(t, m, false, "with the POST of a host the timers run still walking")
			clk.Advance(time.Hour - time.Second)
			wantSettled(t, m, true, "after the power-on and the POST ended")
		})
		t.Run("a graceful shutdown the OS takes its time over is a scheduled transition too", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			wantSettled(t, m, true, "of a host that booted")
			applied(t, m, shutdown)
			wantSettled(t, m, false, "with the OS's answer due")
			clk.Advance(shutdownFor)
			wantSettled(t, m, true, "once the OS has turned the host off")
		})
		t.Run("a backed host is unsettled until its guest hands over, and settled at boot complete", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hostOn)
			wantSettled(t, m, false, "as the host powers on")
			clk.Advance(time.Hour)
			wantSettled(t, m, false, "with the POST walked and the guest's firmware not yet handed over")
			applied(t, m, found)
			wantSettled(t, m, true, "at the handover")
		})
		t.Run("a backed host with its boot progress short of its end is unsettled whatever is scheduled", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hang(cpuInit), hostOn)
			clk.Advance(time.Hour)
			wantBoot(t, m, cpuInit, "of a POST that hangs")
			wantSettled(t, m, false, "with the progress short of its end and nothing to take it there")
			applied(t, m, hostOff)
			wantSettled(t, m, true, "once the host is off")
		})
		t.Run("a backed host that found nothing to boot is settled at the no-boot state", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, nowhere)
			wantBoot(t, m, noBoot, "of a boot that found nothing")
			wantSettled(t, m, true, "at the host's no-boot state")
		})
		t.Run("the channel closes at the machine's next change", func(t *testing.T) {
			m, _, _ := backed(t, nil)
			_, changed := m.Settled()
			if changed == nil {
				t.Fatal("no channel to wait on")
			}
			select {
			case <-changed:
				t.Fatal("the channel was closed before anything changed")
			default:
			}
			applied(t, m, hostOn)
			select {
			case <-changed:
			default:
				t.Fatal("the channel stayed open through a change")
			}
		})
		t.Run("the channel closes when the machine leaves its rest with nothing shown", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			seq := m.View().Seq()
			_, changed := m.Settled()
			applied(t, m, shutdown)
			if m.View().Seq() != seq {
				t.Fatal("the shutdown showed a change, which this case is not about")
			}
			select {
			case <-changed:
			default:
				t.Fatal("the channel stayed open as the machine left its rest")
			}
			wantSettled(t, m, false, "with the OS's answer due")
		})
	})
}
