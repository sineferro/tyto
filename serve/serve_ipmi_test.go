// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/roostcheck"
)

// A node whose platform serves IPMI prints its address and puts it in its record, and one of any other does neither.
func TestServeIPMI(t *testing.T) {
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	for _, c := range []struct {
		platform string
		served   bool
	}{{"surface", true}, {"relay", false}} {
		t.Run(c.platform, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "nodes.json")
			out, w := io.Pipe()
			ctx, cancel := context.WithTimeout(context.Background(), failsafe)
			done := make(chan error, 1)
			args := []string{"--roost", machines.Named(t, c.platform).Roost, "--platform", c.platform, "--count", "2", "--addr",
				testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback(), "--accounts",
				accountsFile(t, replayAccount), "--inventory", path}
			go func() {
				done <- invoked(ctx, Env{Stdout: w, Stderr: io.Discard, Clock: clock.NewDriven(epoch)}, args...)
				w.Close()
			}()
			var names, ipmi []string
			sc := bufio.NewScanner(out)
			want := []string{"redfish", "admin", "redfish", "admin"}
			if c.served {
				want = []string{"redfish", "admin", "ipmi", "redfish", "admin", "ipmi"}
			}
			for len(names) < len(want) && sc.Scan() {
				name, addr, _ := strings.Cut(sc.Text(), " ")
				names = append(names, name)
				if name == "ipmi" {
					ipmi = append(ipmi, addr)
				}
				if name != want[len(names)-1] {
					break
				}
			}
			if !slices.Equal(names, want) {
				t.Errorf("serve printed the addresses of %q, want %q", names, want)
			}
			for _, addr := range ipmi {
				conn, err := net.Dial("udp", addr)
				testkit.Must(t, err)
				cl := rmcptest.New(conn, clock.NewDriven(time.Unix(0, 0)), []byte("serve"))
				if _, err := cl.Ping(ctx); err != nil {
					t.Errorf("a ping of %s: %v", addr, err)
				}
				cl.Close()
			}
			b, err := os.ReadFile(path)
			testkit.Must(t, err)
			var records []map[string]any
			testkit.Must(t, json.Unmarshal(b, &records))
			var listed []string
			for _, r := range records {
				if at, ok := r["ipmi"]; ok {
					listed = append(listed, fmt.Sprint(at))
				}
			}
			if len(records) != 2 || !slices.Equal(listed, ipmi) {
				t.Errorf("the records of %d nodes list IPMI at %q, want %q", len(records), listed, ipmi)
			}
			cancel()
			rest, _ := io.ReadAll(out)
			if err := <-done; err != nil || len(rest) != 0 {
				t.Errorf("serve ended with %v, having printed %q more", err, rest)
			}
		})
	}
	t.Run("the second node's port is the next, where there is one", func(t *testing.T) {
		t.Setenv("TYTO_TEST_FAMILY", "")
		refusedWithCode(t, "", 2, "65535", "--roost", machines.Named(t, "surface").Roost, "--platform", "surface", "--count",
			"2", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--ipmi-addr", "127.0.0.1:65535")
	})
}

// Bundles that serve IPMI and differ in whose its users are, which no move could take from one to the other, are refused by
// their names before a node starts.
func TestIPMIUsersDiffer(t *testing.T) {
	const last = "withoutDateTime: true}, from: manual}\n"
	const set = "platforms/levels/controllers/bmc/"
	dir := machines.Crafted(t, machines.Replace(set+"L1.yaml", "stated:", "ipmi: {}\nstated:"),
		machines.Replace(set+"L2.yaml", "stated:", "ipmi: {}\nstated:"),
		machines.Replace("families/levels.yaml", last, last+"      ipmi: {users: {value: split, from: manual}}\n"))
	const checked = "roost: platforms/levels has bundles that serve IPMI and differ in the ipmi.users of their family: " +
		"b1 joined, b2 split, b3 split"
	if _, err := roostcheck.CheckRoost(t.Context(), dir); err == nil || err.Error() != checked {
		t.Errorf("CheckRoost = %v, want %q", err, checked)
	}
	const want = "platforms/levels is refused: the tree's bundles that serve IPMI differ in the ipmi.users of their family: " +
		"b1 joined, b2 split, b3 split"
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	t.Setenv("TYTO_TEST_FAMILY", "")
	refusedWithCode(t, "", 4, want, "--roost", dir, "--platform", "levels", "--bundle", "b1", "--addr", testkit.Loopback(),
		"--admin-addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback())
}
