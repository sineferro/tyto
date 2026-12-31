// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// SlowPlatform is the platform of SlowRoost whose BMC takes a minute of the node's clock to answer a query.
const SlowPlatform = "riser"

// SlowRoost is a copy of tyto's test roost with such a platform.
func SlowRoost(t *testing.T, roost string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "roost")
	if err := os.CopyFS(dir, os.DirFS(roost)); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "families/riser.yaml")
	was, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(was), "\ndefaults:\n", `
defaults:
  queries:
    all: {value: {status: 400, form: redfish, messageId: QueryNotSupportedOnResource}, from: manual}
    allAfter: {value: 1m, from: manual}
`, 1)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil { //nolint:gosec // the test's own directory
		t.Fatal(err)
	}
	return dir
}

// RestoresBehindARequest runs how a restore waits for a request that the node has under way, until its clock is moved on. occupy
// has a request come that is answered after a minute of the node's clock, and returns once it is under way.
func RestoresBehindARequest(t *testing.T, start Rig, occupy func(d time.Duration)) {
	r := &rig{t, start}
	full, saved := r.fullWidth(), need(r, r.Node.Snapshot)
	r.do(r.width(0), scale(0))
	occupy(time.Minute)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	restored := make(chan error, 1)
	go func() { restored <- r.Node.Restore(ctx, saved) }()
	for range 10 {
		r.Pass(20 * time.Millisecond)
		r.holds(map[string]string{r.linkKey(): "0"})
	}
	r.do(nodeapi.Act{Name: "clock-advance", Body: map[string]string{"by": "1m"}})
	if err := <-restored; err != nil {
		r.Fatal(err)
	}
	r.holds(map[string]string{r.linkKey(): strconv.Itoa(full)})
}
