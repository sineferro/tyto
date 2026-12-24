// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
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
		// This image's console names no line its power service lacks. The service ends at once, before systemd takes it as
		// started or after, which the load decides: its unit failed to start, or was started again.
		power := func(u string) bool { return strings.Contains(u, "Power Control") }
		if !r.Answered() || !slices.ContainsFunc(slices.Concat(r.failed, r.startedAgain), power) {
			t.Errorf("the report:\n%s", text(r))
		}
	})
}
