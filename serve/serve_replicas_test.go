// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/inventory"
	"github.com/sineferro/tyto/node/nodetest"
)

// refusedWithCode runs tyto serve with args and checks it exits code, naming want, having printed no address.
func refusedWithCode(t *testing.T, dir string, code int, want string, args ...string) {
	t.Helper()
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	if got, stdout, stderr := ranServe(t, dir, args...); got != code || stdout != "" || !strings.Contains(stderr, want) {
		t.Errorf("%q: exit %d, stdout %q, stderr %q; want %d and a message naming %q", args, got, stdout, stderr, code, want)
	}
}

func TestServeCount(t *testing.T) {
	load := rootDump(t)
	local := []string{"--replay", "x", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback()}
	for _, n := range []string{"0", "65", "two"} {
		refusedWithCode(t, load, 2, "--count", append(local, "--count", n)...)
	}
	refusedWithCode(t, load, 2, "65535", "--replay", "x", "--count", "2", "--addr", "127.0.0.1:65535", "--admin-addr",
		testkit.Loopback())
	refusedWithCode(t, load, 2, "--inventory", append(local, "--inventory", "")...)
	refusedWithCode(t, load, 2, "--deployment-id", append(local, "--deployment-id", "")...)
	refusedWithCode(t, load, 2, "--inventory", append(local, "--inventory", filepath.Join(t.TempDir(), "no", "dir"))...)
	refusedWithCode(t, load, 2, "--deployment-id", append(local, "--node-number", "2")...)
	for _, c := range [][2]string{{"0", "1"}, {"65", "1"}, {"64", "2"}, {"two", "1"}} {
		refusedWithCode(t, load, 2, "--node-number", append(local, "--deployment-id", "lab", "--node-number", c[0],
			"--count", c[1])...)
	}

	t.Run("each node listens on its own addresses and only the unnamed deployment is warned of", func(t *testing.T) {
		for _, named := range []bool{false, true} {
			args := append([]string{"--count", "3"}, local...)
			if named {
				args = append(args, "--deployment-id", "lab")
			}
			rf, admin, stderr := launchedNodes(t, load, 3, args...)
			seen := map[string]bool{}
			for _, a := range append(rf, admin...) {
				seen[a] = true
			}
			if len(seen) != 6 {
				t.Errorf("three nodes listen on %v and %v, want six addresses", rf, admin)
			}
			for i := range 3 {
				if block := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin[i])); string(block["mode"]) != `{"run":"R-replay"}` {
					t.Errorf("node %d's operator listener serves %s", i+1, block)
				}
			}
			if warned := strings.Contains(stderr.String(), "no deployment id"); warned == named {
				t.Errorf("deployment named %v: warned %v; stderr %q", named, warned, stderr.String())
			}
		}
	})
}

// nicAnswers is a capture of a service root, two systems and the MACs of a BMC and a host.
func nicAnswers() answers {
	return answers{
		"/redfish/v1": captured200(`{"@odata.id":"/redfish/v1","Systems":{"@odata.id":"/redfish/v1/Systems"}}`),
		"/redfish/v1/Systems/1": captured200(`{"@odata.type":"#ComputerSystem.v1_29_0.ComputerSystem",` +
			`"@odata.id":"/redfish/v1/Systems/1","SerialNumber":"SN-SYS-0001","UUID":"3F2A7C1E-5B4D-4E8A-9C61-7D20E4B5A332"}`),
		"/redfish/v1/Systems/2": captured200(`{"@odata.type":"#ComputerSystem.v1_29_0.ComputerSystem",` +
			`"@odata.id":"/redfish/v1/Systems/2","SerialNumber":"SN-SYS-0002","UUID":"3F2A7C1E-5B4D-4E8A-9C61-7D20E4B5A333"}`),
		"/redfish/v1/Systems/1/EthernetInterfaces/1": captured200(`{"@odata.type":"#EthernetInterface.v1_12_0.` +
			`EthernetInterface","@odata.id":"/redfish/v1/Systems/1/EthernetInterfaces/1","MACAddress":"02:5A:3C:AA:BB:CC"}`),
		"/redfish/v1/Managers/1/EthernetInterfaces/1": captured200(`{"@odata.type":"#EthernetInterface.v1_12_0.` +
			`EthernetInterface","@odata.id":"/redfish/v1/Managers/1/EthernetInterfaces/1","MACAddress":"02:5A:3C:AA:BB:CD"}`),
		"/redfish/v1/Chassis/1/EthernetInterfaces/1": captured200(`{"@odata.type":"#EthernetInterface.v1_12_0.` +
			`EthernetInterface","@odata.id":"/redfish/v1/Chassis/1/EthernetInterfaces/1","MACAddress":"02:5A:3C:AA:BB:CE"}`),
		"/redfish/v1/Managers/1/EthernetInterfaces/2": captured200(`{"@odata.type":"#EthernetInterface.v1_12_0.` +
			`EthernetInterface","@odata.id":"/redfish/v1/Managers/1/EthernetInterfaces/2","MACAddress":""}`),
	}
}

func TestServeInventory(t *testing.T) {
	load := nodetest.DumpedAnswers(t, nicAnswers())
	t.Run("each node's record holds its address, an account that logs in, and what it serves", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "nodes.json")
		if err := os.WriteFile(path, []byte("stale and readable by all\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rf, admin, _ := launchedNodes(t, load, 2, "--replay", "x", "--count", "2", "--deployment-id", "inv",
			"--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--accounts", accountsFile(t,
				controller.Account{UserName: "watcher", Password: "watch-pw", RoleID: "ReadOnly"}, replayAccount),
			"--inventory", path)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("the inventory has mode %v, want 0600", fi.Mode().Perm())
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got []inventory.Record
		if err := json.Unmarshal(b, &got); err != nil || len(got) != 2 {
			t.Fatalf("the inventory %q holds %d records (%v), want two", b, len(got), err)
		}
		serials := map[string]bool{}
		for i, r := range got {
			if r.Node != i+1 || r.Redfish != rf[i] || r.User != replayAccount.UserName ||
				r.Password != replayAccount.Password {
				t.Errorf("record %d = node %d at %s as %s, want node %d at %s as %s", i, r.Node, r.Redfish, r.User, i+1,
					rf[i], replayAccount.UserName)
			}
			if r.API != admin[i] || r.APITLS {
				t.Errorf("record %d has the operator API at %s, over TLS %t; want %s in the clear", i, r.API, r.APITLS, admin[i])
			}
			token := loginAt(t, r.Redfish, controller.Account{UserName: r.User, Password: r.Password})
			fetched := func(path string) map[string]string {
				status, body := getWith(t, r.Redfish, path, token)
				if status != 200 {
					t.Fatalf("node %d: GET %s = %d", i+1, path, status)
				}
				return leaves(t, []byte(body))
			}
			if len(r.Systems) != 2 {
				t.Fatalf("node %d lists systems %+v, want two", i+1, r.Systems)
			}
			for _, sys := range r.Systems {
				served := fetched(sys.Path)
				if sys.Serial != served["/SerialNumber"] || sys.UUID != served["/UUID"] || sys.Serial == "" ||
					strings.HasPrefix(sys.Serial, "SN-SYS-") {
					t.Errorf("node %d lists %+v, but serves %s with serial %q and UUID %q, its own", i+1, sys, sys.Path,
						served["/SerialNumber"], served["/UUID"])
				}
				serials[sys.Serial] = true
			}
			want := map[string]string{"/redfish/v1/Systems/1/EthernetInterfaces/1": "host",
				"/redfish/v1/Managers/1/EthernetInterfaces/1": "bmc"}
			if len(r.MACs) != len(want) {
				t.Errorf("node %d lists MACs %+v, want the host's and the BMC's", i+1, r.MACs)
			}
			for _, m := range r.MACs {
				if want[m.Path] != m.Role || m.MAC != fetched(m.Path)["/MACAddress"] {
					t.Errorf("node %d lists %+v; want role %q and the MAC it serves", i+1, m, want[m.Path])
				}
			}
		}
		if len(serials) != 4 {
			t.Errorf("the two nodes list serials %v, want four of their own", serials)
		}
	})
	t.Run("an inventory of a generated account is removed where the addresses cannot be written", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		path := filepath.Join(t.TempDir(), "nodes.json")
		ctx, cancel := context.WithTimeout(context.Background(), failsafe)
		defer cancel()
		err := invoked(ctx, Env{Stdout: unwritable{}, Stderr: io.Discard, Clock: clock.NewDriven(epoch)},
			capturedAs(replayed([]string{"--replay", "x", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(),
				"--inventory", path}, load))...)
		if err == nil {
			t.Fatal("serve went on to serve with its addresses unwritten")
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the inventory is left behind (%v), want it removed", err)
		}
	})
	t.Run("a FIFO or a file with another link is not written to", func(t *testing.T) {
		dir := t.TempDir()
		fifo := filepath.Join(dir, "fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		refusedWithCode(t, load, 2, "--inventory", "--replay", "x", "--addr", testkit.Loopback(), "--admin-addr",
			testkit.Loopback(), "--inventory", fifo)
		kept := filepath.Join(dir, "kept")
		if err := os.WriteFile(kept, []byte("kept"), 0o600); err != nil {
			t.Fatal(err)
		}
		linked := filepath.Join(dir, "linked")
		if err := os.Link(kept, linked); err != nil {
			t.Fatal(err)
		}
		refusedWithCode(t, load, 2, "--inventory", "--replay", "x", "--addr", testkit.Loopback(), "--admin-addr",
			testkit.Loopback(), "--inventory", linked)
		if b, err := os.ReadFile(kept); err != nil || string(b) != "kept" {
			t.Errorf("the other link reads %q, %v; want it untouched", b, err)
		}
		if names, _ := filepath.Glob(filepath.Join(dir, ".*")); len(names) != 0 {
			t.Errorf("refusals left %v behind", names)
		}
	})
	t.Run("a symbolic link is not written through", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "elsewhere")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "nodes.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		refusedWithCode(t, load, 2, "--inventory", "--replay", "x", "--addr", testkit.Loopback(), "--admin-addr",
			testkit.Loopback(), "--inventory", link)
		if b, err := os.ReadFile(target); err != nil || len(b) != 0 {
			t.Errorf("the link's target holds %q, %v; want it untouched", b, err)
		}
	})
}

func TestServeDeployment(t *testing.T) {
	t.Run("--deployment-id draws the node's identity: the same id the same one, another id another", func(t *testing.T) {
		m := machines.Named(t, "plain")
		dump := m.Capture(t, fixtures.CrawlDir, m.Tree(t))
		t.Setenv("TYTO_TEST_FAMILY", m.Machine.Family)
		serial := func(deployment string) string {
			addr, _, _ := launched(t, dump, "--replay", "x", "--roost", m.Roost, "--deployment-id", deployment, "--addr",
				testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--accounts", accountsFile(t, replayAccount))
			status, body := getWith(t, addr, m.System(), loginAt(t, addr, replayAccount))
			if status != 200 {
				t.Fatalf("deployment %s: GET the system = %d", deployment, status)
			}
			return leaves(t, []byte(body))["/SerialNumber"]
		}
		a, again, b := serial("lab-a"), serial("lab-a"), serial("lab-b")
		if a == "" || a != again || a == b || a == m.Machine.Identity[0].Value {
			t.Errorf("serials %q, %q and %q; want lab-a's twice and lab-b's apart, none the capture's own", a, again, b)
		}
	})
}

// A node started alone under its number is the one that a run of the whole deployment serves there, and none beside it.
func TestServeNodeNumber(t *testing.T) {
	m := machines.Named(t, "plain")
	dump := m.Capture(t, fixtures.CrawlDir, m.Tree(t))
	t.Setenv("TYTO_TEST_FAMILY", m.Machine.Family)
	served := func(n int, args ...string) (serials []string, nodes []inventory.Record) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "nodes.json")
		rf, _, _ := launchedNodes(t, dump, n, append(args, "--replay", "x", "--roost", m.Roost, "--deployment-id", "rack",
			"--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--accounts", accountsFile(t, replayAccount),
			"--count", strconv.Itoa(n), "--inventory", path)...)
		for _, addr := range rf {
			_, body := getWith(t, addr, m.System(), loginAt(t, addr, replayAccount))
			serials = append(serials, leaves(t, []byte(body))["/SerialNumber"])
		}
		b, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(b, &nodes) != nil {
			t.Fatalf("the inventory cannot be read: %v", err)
		}
		return serials, nodes
	}
	all, _ := served(3)
	alone, _ := served(1, "--node-number", "3")
	last, listed := served(2, "--node-number", "2")
	if all[0] == all[2] || !slices.Equal(alone, all[2:]) || !slices.Equal(last, all[1:]) {
		t.Errorf("three nodes have the serials %q, the third alone %q, and the last two %q", all, alone, last)
	}
	if len(listed) != 2 || listed[0].Node != 2 || listed[1].Node != 3 {
		t.Errorf("the inventory of the last two is %+v, want nodes 2 and 3", listed)
	}
}

func TestServePlace(t *testing.T) {
	const chassis = "/redfish/v1/Chassis/Self"
	t.Setenv("TYTO_TEST_FAMILY", "") // the helper adds no family to a line that names none
	m := machines.CraftedNamed(t, "levels", append(nodetest.WithAccounts("levels"),
		machines.Replace("machines/levels.yaml", "Model: LEVELS-BOARD}", "Model: LEVELS-BOARD, Slot: 8, Rack: R1}"),
		machines.Write("platforms/levels/placement.yaml", "apiVersion: roost/v1\nkind: Placement\nentries:\n"+
			"  slot: {type: integer, min: 1, max: 27, at: ["+chassis+"#/Slot]}\n"+
			"  rack: {type: string, min: 1, max: 8, at: ["+chassis+"#/Rack]}\n"))...)
	at := []string{"--roost", m.Roost, "--platform", "levels", "--bundle", "b1", "--addr", testkit.Loopback(), "--admin-addr",
		testkit.Loopback(), "--accounts", accountsFile(t, replayAccount)}
	path := filepath.Join(t.TempDir(), "nodes.json")
	rf, _, _ := launchedNodes(t, "", 1, append(at, "--place", "slot=12", "--inventory", path)...)
	_, body := getWith(t, rf[0], chassis, loginAt(t, rf[0], replayAccount))
	var shown struct {
		Slot int
		Rack string
	}
	if err := json.Unmarshal([]byte(body), &shown); err != nil || shown.Slot != 12 || shown.Rack != "R1" {
		t.Errorf("the chassis shows %+v (%v), want the slot 12 given and the captured rack R1", shown, err)
	}
	var nodes []inventory.Record
	if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &nodes) != nil || len(nodes) != 1 ||
		string(nodes[0].Places["slot"]) != "12" || string(nodes[0].Places["rack"]) != `"R1"` {
		t.Errorf("the inventory is %s (%v), want slot 12 of rack R1", b, err)
	}
	for place, want := range map[string]string{
		"row=1":          "--place row: the node's platform declares no such place",
		"slot=28":        "--place slot: the place takes an integer from 1 to 27",
		"rack=R12345678": "--place rack: the place takes 1 to 8 characters of printable ASCII, none of them a comma",
		"rack=R1,b":      "--place is name=value, once for each place, as slot=12,index=11; no value holds a comma",
		"slot":           "--place is name=value", "slot=1,slot=2": "--place is name=value", "": "--place is name=value",
	} {
		refusedWithCode(t, "", 2, want, append(at, "--place", place)...)
	}
}

// unwritable is a standard output that takes no write.
type unwritable struct{}

func (unwritable) Write([]byte) (int, error) { return 0, errors.New("PLANTED-STDOUT closed") }
