// SPDX-License-Identifier: BSD-3-Clause

package machines_test

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/machines"
)

// asked names the needs TestAsked runs with, in a child run.
const asked = "MACHINES_TEST_ASKED"

// sampled makes TestAsked run Sample in place of Each.
const sampled = "MACHINES_TEST_SAMPLED"

// TestAsked is a case the child runs: Each with the needs asked, each machine's name logged.
func TestAsked(t *testing.T) {
	t.Parallel()
	needs, ok := os.LookupEnv(asked)
	if !ok {
		t.Skip("run as a child of TestEach")
	}
	each := machines.Each
	if _, ok := os.LookupEnv(sampled); ok {
		each = machines.Sample
	}
	each(t, strings.Fields(needs), func(t *testing.T, m *machines.M) { t.Logf("ran: %s", m.Name) })
}

// child runs TestAsked in a new process with needs, and returns its output and exit code.
func child(t *testing.T, needs string, extra ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAsked$", "-test.v", "-test.count=1")
	cmd.Env = append(append(os.Environ(), asked+"="+needs), extra...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return string(out), 0
}

// ran is the machines a child's case ran on, in order, and those it listed n/a.
func ran(out string) (on, na []string) {
	for _, m := range regexp.MustCompile(`(ran|n/a): (\S+)`).FindAllStringSubmatch(out, -1) {
		if m[1] == "ran" {
			on = append(on, m[2])
		} else {
			na = append(na, m[2])
		}
	}
	return on, na
}

var own = []string{"boot", "counted", "desync", "enumerated", "forms", "host-on", "host", "integrity", "kept-target", "levels",
	"media", "pair",
	"plain", "public-rackmount1", "refuse", "relay", "riser-default", "riser", "stage", "stepped", "stored",
	"surface", "update", "uplevels"}

func TestEach(t *testing.T) {
	t.Parallel()
	t.Run("a case runs on every machine it needs nothing of", func(t *testing.T) {
		out, code := child(t, "")
		if on, na := ran(out); code != 0 || !slices.Equal(on, own) || len(na) != 0 {
			t.Errorf("exit %d, ran on %v, n/a %v; want 0 and all of %v", code, on, na, own)
		}
	})
	t.Run("a case runs on the machines whose platform trees switch on the capabilities it needs", func(t *testing.T) {
		out, code := child(t, "staged-settings reset")
		if on, _ := ran(out); code != 0 || !slices.Equal(on, []string{"enumerated", "refuse", "relay", "stage"}) {
			t.Errorf("exit %d, ran on %v; want enumerated, refuse, relay and stage", code, on)
		}
	})
	t.Run("a case runs on the machines with all it needs, the rest listed n/a", func(t *testing.T) {
		out, code := child(t, "relay ports")
		on, na := ran(out)
		if code != 0 || !slices.Equal(on, []string{"relay"}) || len(na) != len(own)-1 || !slices.Contains(na, "plain") {
			t.Errorf("exit %d, ran on %v, n/a %v; want relay alone, the rest n/a", code, on, na)
		}
		if !strings.Contains(out, "machine=relay") {
			t.Errorf("no subtest named for the machine:\n%s", out)
		}
	})
	t.Run("a case no machine has the needs of fails, on no machine", func(t *testing.T) {
		out, code := child(t, "plain reset")
		if on, _ := ran(out); code == 0 || len(on) != 0 || !strings.Contains(out, "no machine has [plain reset]") {
			t.Errorf("exit %d, ran on %v; want a failure naming the needs:\n%s", code, on, out)
		}
	})
}

func TestSample(t *testing.T) {
	t.Parallel()
	sample := func(needs string) (string, int) { return child(t, needs, sampled+"=1") }
	t.Run("a case runs on the first machine of each family, and no other is listed", func(t *testing.T) {
		out, code := sample("platform")
		if on, na := ran(out); code != 0 || !slices.Equal(on, []string{"boot", "counted", "host-on", "levels", "pair", "relay",
			"riser-default"}) ||
			len(na) != 0 {
			t.Errorf("exit %d, ran on %v, n/a %v; want 0, boot, counted, host-on, levels, pair, relay and riser-default, "+
				"none listed",
				code, on, na)
		}
	})
	t.Run("a family's first is its first machine with the needs", func(t *testing.T) {
		out, code := sample("staged-settings")
		if on, _ := ran(out); code != 0 || !slices.Equal(on, []string{"enumerated", "relay"}) {
			t.Errorf("exit %d, ran on %v; want enumerated and relay", code, on)
		}
	})
	t.Run("a case one family alone meets runs on its first machine alone", func(t *testing.T) {
		out, code := sample("relays")
		if on, _ := ran(out); code != 0 || !slices.Equal(on, []string{"pair"}) {
			t.Errorf("exit %d, ran on %v; want pair alone", code, on)
		}
	})
	t.Run("a case no machine has the needs of fails, on no machine", func(t *testing.T) {
		out, code := sample("plain reset")
		if on, _ := ran(out); code == 0 || len(on) != 0 || !strings.Contains(out, "no machine has [plain reset]") {
			t.Errorf("exit %d, ran on %v; want a failure naming the needs:\n%s", code, on, out)
		}
	})
}
