// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

// staircase is levels objects nested, each holding first a closed object of width names, then the next level.
func staircase(levels, width int) []byte {
	var b strings.Builder
	for range levels {
		b.WriteString(`{"s":{`)
		for i := range width {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`"a` + strconv.Itoa(i) + `":0`)
		}
		b.WriteString(`},"n":`)
	}
	b.WriteString("0" + strings.Repeat("}", levels))
	return []byte(b.String())
}

// TestRefusedRoomByNames holds that what Refused keeps grows with the names open at once, not with the depth: once
// it has checked one object of many names, checking a staircase whose every level first closes one such grows its
// peak resident memory by less than half what the process held, where room kept at each depth grew it by three
// times that. It runs in a process of its own, so no other test's peak hides its own, and collects garbage as a release
// does, whatever the run around it is set to. The bound is relative, so it holds in a race build too.
func TestRefusedRoomByNames(t *testing.T) {
	if os.Getenv("TYTO_TEST_STAIRCASE") == "1" {
		one, many := staircase(1, 60000), staircase(48, 60000)
		var before, after syscall.Rusage
		for range 2 {
			if redfish.Refused(one) {
				t.Fatal("one level is refused")
			}
		}
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &before)
		if redfish.Refused(many) {
			t.Fatal("the staircase is refused")
		}
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &after)
		fmt.Printf("held %d grew %d\n", before.Maxrss, after.Maxrss-before.Maxrss)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRefusedRoomByNames$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TYTO_TEST_STAIRCASE=1", "GOGC=100")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the child failed: %v: %s", err, out)
	}
	var held, grew int64
	if _, err := fmt.Sscanf(string(out), "held %d grew %d", &held, &grew); err != nil || held <= 0 {
		t.Fatalf("the child said %q", out)
	}
	if 2*grew >= held {
		t.Errorf("checking the staircase grew peak memory by %d KiB on %d KiB held, want less than half", grew, held)
	}
}
