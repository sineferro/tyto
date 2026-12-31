// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
)

// liveRails are the rails on the analog inputs of the second board: the sensor its image reads each as, by its public
// configuration, and the volts that the rail is meant to have.
var liveRails = []struct {
	signal, sensor string
	volts          float64
}{
	{"scm.p12v", "SCM_P12V_VOLT_V", 12}, {"scm.p5v", "SCM_P5V_VOLT_V", 5}, {"scm.p3v3", "SCM_P3V3_VOLT_V", 3.3},
	{"scm.p2v5", "SCM_P2V5_VOLT_V", 2.5}, {"scm.p1v8", "SCM_P1V8_VOLT_V", 1.8}, {"scm.pgppa", "SCM_PGPPA_VOLT_V", 1.8},
	{"scm.p1v2", "SCM_P1V2_VOLT_V", 1.2}, {"scm.p3v-bat", "SCM_P3V_BAT_VOLT_V", 3}, {"scm.p1v0", "SCM_P1V0_VOLT_V", 1},
}

// playsADC is whether the emulator has a converter whose inputs can be set, which tells its properties when asked for help.
func playsADC(t *testing.T, qemu string) bool {
	t.Helper()
	//nolint:gosec // the program that the environment names
	said, _ := exec.CommandContext(t.Context(), qemu, "-device", "aspeed.adc.engine,help").Output()
	return strings.Contains(string(said), "vref=")
}

// liveAnalog has the image's own driver and sensors read the board's rails: each at its volts, with none in the log, and one
// that is taken out of its limits told of, there alone.
func liveAnalog(t *testing.T, f *liveBMC) {
	if !playsADC(t, os.Getenv(liveQEMU)) {
		t.Skipf("PENDING: the emulator that %s names has no analog inputs that can be set", liveQEMU)
	}
	paths := map[string]string{}
	f.await(t, "a reading of each rail", liveSettle, func() bool {
		for _, s := range f.sensors() {
			for _, r := range liveRails {
				if strings.HasSuffix(s.path, r.sensor) && math.Abs(s.reading-r.volts) <= r.volts/50 {
					paths[r.signal] = s.path
				}
			}
		}
		return len(paths) == len(liveRails)
	})
	quiet := func(when, but string) {
		t.Helper()
		for _, r := range liveRails {
			now, _ := f.sensor(paths[r.signal])
			t.Logf("%s: %s reads %v, health %q", when, r.sensor, now.reading, now.health)
			if r.signal != but && (now.health != "OK" || f.logged(r.sensor) != 0) {
				t.Errorf("%s: %s has the health %q and %d entries in the log", when, r.sensor, now.health, f.logged(r.sensor))
			}
		}
	}
	quiet("at rest", "")
	time.Sleep(30 * time.Second) // each sensor is polled many times over, and nothing is to come of it
	quiet("at rest, later", "")

	moved := liveRails[0]
	drive := func(volts float64, health string) {
		t.Helper()
		f.e.n.Machine().Do(machine.Command{From: byOperator(),
			Act: machine.SetSignal{Quantity: moved.signal, Text: strconv.FormatFloat(volts, 'f', -1, 64)}})
		f.await(t, moved.sensor+" to be "+health, liveSettle, func() bool {
			now, _ := f.sensor(paths[moved.signal])
			return now.health == health && math.Abs(now.reading-volts) <= volts/50
		})
	}
	drive(14, "Critical")
	f.await(t, "the alarm in the log", liveSettle, func() bool { return f.logged(moved.sensor) > 0 })
	quiet("with one rail too high", moved.signal)
	drive(moved.volts, "OK")
}
