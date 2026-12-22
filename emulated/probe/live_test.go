// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated/emutest"
)

// The public SDK image as downloaded, with no file for it: skipped where the environment names no emulator and image.
func TestLiveProbe(t *testing.T) {
	t.Run("T-EMUC-095", func(t *testing.T) {
		qemu, image := os.Getenv("TYTO_TEST_QEMU_ARM"), os.Getenv("TYTO_TEST_BMC_IMAGE")
		if qemu == "" || image == "" {
			t.Skip("TYTO_TEST_QEMU_ARM and TYTO_TEST_BMC_IMAGE name the ARM system emulator and the firmware image")
		}
		r, err := Run(context.Background(), Config{QEMU: qemu, Image: image, Machine: "ast2600-evb", Within: 10 * time.Minute,
			Clock: clock.Real(), Console: emutest.Record(t, "bmc")})
		if err != nil {
			t.Fatal(err)
		}
		if !r.Answered() || !slices.Contains(r.Missing, "POWER_OUT") {
			t.Errorf("the report:\n%s", text(r))
		}
	})
}
