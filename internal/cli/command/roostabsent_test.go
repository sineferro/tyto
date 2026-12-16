// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/testing/machines"
)

// roost check lists each set whose sanitized capture the checkout does not hold, and takes the roost where nothing else
// fails.
func TestRoostCheckAbsentCapture(t *testing.T) {
	const set = "platforms/stage/controllers/bmc/L1.yaml"
	ran := func(dir string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Main([]string{"roost", "check", dir}, &out, &errs)
		return code, out.String(), errs.String()
	}
	absent := func(more ...machines.Change) string {
		changes := []machines.Change{machines.Captured("stage", "stagecap", "plain"),
			machines.Replace(set, "captures: [{machine: stage}]", "captures: [{sanitized: stagecap}]"),
			machines.Remove("machines/stage.yaml")}
		dir := machines.Crafted(t, append(changes, more...)...)
		if err := os.RemoveAll(filepath.Join(dir, "captures", "sanitized", "stagecap")); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("an absent capture is listed on stdout, one line for its set, and the exit is 0", func(t *testing.T) {
		const want = set + " names a capture this checkout does not hold\n"
		code, stdout, stderr := ran(absent())
		if rest, named := afterDigest(stdout); code != 0 || !named || rest != want || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0, %q and nothing", code, stdout, stderr, want)
		}
	})
	t.Run("another failure beside it is refused, exit 4", func(t *testing.T) {
		const want = "tyto roost check: platforms/stored is refused: " +
			"the capture holds no answer of a controller whose set the tree selects\n"
		dir := absent(machines.NoBMC("stored")...)
		if code, _, stderr := ran(dir); code != 4 || stderr != want {
			t.Errorf("exit %d, stderr %q; want 4 and %q", code, stderr, want)
		}
	})
}
