// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/serve"
	"github.com/sineferro/tyto/testing/gopin"
)

// TestGoIPMI runs the tests of the module that holds libhootl's rmcp, roost's ipmi and view/ipmi to go-ipmi, in place, since
// they read this one. They are skipped, as unfetched says, where their modules cannot be fetched, which only their build needs.
//
// The module replaces this one by the tree, so a bump of a dependency here asks it for newer indirect versions. Go runs
// on a copy of its go.mod and go.sum and may raise those, leaving the tree as it is; go-ipmi itself stays at the version
// the module pins.
func TestGoIPMI(t *testing.T) {
	modfile := filepath.Join(t.TempDir(), "go.mod")
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join("goipmi", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(modfile), name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	served := []string{"GOIPMI_USER=" + ipmiAccount.UserName, "GOIPMI_PASSWORD=" + ipmiAccount.Password}
	run := func(name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "go", append([]string{name}, args...)...)
		cmd.Dir = "goipmi"
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
		cmd.Env = append(cmd.Env, served...)
		out, err := cmd.Output()
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			return nil, fmt.Errorf("go %s: %w\n%s%s", name, err, out, failed.Stderr)
		}
		return out, err
	}
	const module = "github.com/bougou/go-ipmi"
	// go mod edit reads the file and resolves nothing, so it needs no network.
	edited, err := run("mod", "edit", "-json", "-modfile="+modfile)
	if err != nil {
		t.Fatal(err)
	}
	var pin struct {
		Require []struct{ Path, Version string }
	}
	if err := json.Unmarshal(edited, &pin); err != nil {
		t.Fatal(err)
	}
	var pinned string
	for _, r := range pin.Require {
		if r.Path == module {
			pinned = r.Version
		}
	}
	if pinned == "" {
		t.Fatalf("goipmi/go.mod does not require %s", module)
	}
	if _, err := run("test", "-modfile="+modfile, "-c", "-o", filepath.Join(t.TempDir(), "goipmi.test"), "."); err != nil {
		if gopin.Unreachable(err) {
			unfetched(t, "go-ipmi", err)
		}
		t.Fatal(err)
	}
	listed, err := run("list", "-modfile="+modfile, "-m", "-f", "{{.Version}}", module)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(listed)); got != pinned {
		t.Fatalf("go-ipmi moved from the pin %s to %s", pinned, got)
	}
	hootl, err := run("list", "-modfile="+modfile, "-m", "-f", "{{.Dir}}", "github.com/sineferro/libhootl")
	if err != nil {
		t.Fatal(err)
	}
	exchanges := filepath.Join(strings.TrimSpace(string(hootl)), "net", "rmcp", "testdata", "goipmi.jsonl")
	at, admin := ipmiNode(t)
	served = append(served, "GOIPMI_NODE="+at, "GOIPMI_ADMIN="+admin, "GOIPMI_EXCHANGES="+exchanges)
	if _, err := run("test", "-modfile="+modfile, "-count=1", "."); err != nil {
		t.Error(err)
	}
	// The module skips the login where it is told of no node, so the node says whether it was made.
	_, log := nodetest.AdminGet(t, nodetest.TCPAdmin(admin), "/admin/v1/requests", nodetest.AdminSecret)
	type row struct{ IPMI struct{ Session uint32 } }
	var rows []row
	if err := json.Unmarshal(log, &rows); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rows, func(r row) bool { return r.IPMI.Session != 0 }) {
		t.Errorf("go-ipmi ran no command in a session of the node: %s", log)
	}
}

// ipmiRecords are sensor data records that go-ipmi is to find and to read: a temperature of 50 degrees, over one of its
// thresholds, the power of the host, a sensor of no reading, and the locators of a board and of the controller. The board and
// the controller have a FRU inventory device each, and serial over LAN is the console of the host.
const ipmiRecords = `ipmi:
  sel: {log: events}
  sol: {bitRate: 115200}
  sdr:
    - id: 1
      full:
        {owner: 0x20, number: 0x30, type: 1, eventType: 1, deassertionMask: 0x3000, readingMask: 0x18, units: {base: 1}, m: 5,
        capabilities: {thresholdAccess: 1, hysteresisSupport: 1}, positiveHysteresis: 4, resultExponent: -1,
        thresholds: {upperNonCritical: 90, upperCritical: 110}, idString: Board Temp}
      reading: {value: 100}
    - id: 2
      compact: {owner: 0x20, number: 0x41, type: 0x22, eventType: 0x6f, readingMask: 0x41, idString: Host Power}
      reading: {source: host.power, states: {"on": 1, "off": 0x40}}
    - id: 3
      compact: {owner: 0x20, number: 0x60, type: 7, eventType: 0x6f, readingMask: 1, idString: Spare}
    - id: 4
      fruLocator: {accessAddress: 0x20, device: 1, logical: true, deviceType: 0x10, entity: {id: 7, instance: 1}, idString: Board}
    - id: 5
      controllerLocator: {address: 0x20, sensorDevice: true, entity: {id: 6, instance: 1}, idString: Controller}
  fru:
    - id: 0
      product: {name: {value: Node}, version: {source: "/redfish/v1/Systems/1#/Name"}, custom: [{source: host.power}]}
    - id: 1
      chassis: {type: 0x17, serialNumber: {value: CHS-0001}}
      board:
        {manufactured: 2026-01-02T03:04:00Z, manufacturer: {value: Synthetic}, productName: {value: Board},
        serialNumber: {value: BRD-0001}, partNumber: {value: BRD-200}}
      multiRecords: [{type: 0xc0, data: "010203"}]
`

// ipmiLAN are LAN parameters that go-ipmi is to read, and an address that it is to set, at a place that the set keeps.
const ipmiLAN = `  lan:
    address: {at: "/redfish/v1/Systems/1#/HostName", settable: true}
    source: {value: Static}
    mac: {value: "02:00:5E:00:00:11"}
    vlan: {value: 42}
`

// ipmiLog is the model of an event log that go-ipmi is to read, add to and clear, and ipmiLogged the log as captured, empty.
const (
	ipmiLog = `  event-log:
    logs:
      events:
        service: "{system}/LogServices/Log"
        capacity: 8
        full: wrap
        entries:
          cleared:
            on: [{event: log-cleared}]
            entryType: SEL
            severity: OK
            message: Log cleared
            event: {generator: "0x0020", sensorType: Event Logging Disabled, sensorNumber: 81, eventType: 111,
              direction: assert, data: "02"}
`
	ipmiLogged = `
resources:
  - path: /redfish/v1/Systems/1/LogServices/Log
    style: bmc
    allow: GET
    build: LogService
    version: v1_9_0
    body: {Name: Log, Entries: {"@odata.id": /redfish/v1/Systems/1/LogServices/Log/Entries}}
  - path: /redfish/v1/Systems/1/LogServices/Log/Entries
    style: bmc
    allow: GET
    collection: {type: LogEntryCollection, name: Entries, members: []}
`
)

// ipmiNode serves the node of a platform that serves IPMI, until the test ends, with the one account ipmiAccount, and gives
// its IPMI and its operator address.
func ipmiNode(t *testing.T) (ipmi, admin string) {
	t.Helper()
	const bmc = "platforms/boot/controllers/bmc/L1.yaml"
	m := machines.CraftedNamed(t, "boot",
		machines.Replace("families/plain.yaml", "\ndefaults:\n", "\ndefaults:\n"+
			"  ipmi: {lockout: {value: true, from: manual}, badPasswords: {value: true, from: manual}}\n"),
		machines.Replace(bmc, "stated:\n", ipmiLog+ipmiRecords+ipmiLAN+"stated:\n"),
		machines.Replace(bmc, "  password-keeps-sessions: {}\n", "  password-keeps-sessions: {}\n"+
			"  stored-settings: {pointers: [{pointer: /HostName, kind: string}]}\n"),
		machines.Replace("machines/boot.yaml", "\nresources:\n", ipmiLogged),
		machines.Replace("machines/boot.yaml", "      Name: System\n", "      Name: System\n      HostName: 192.0.2.10\n"+
			"      Log: {\"@odata.id\": /redfish/v1/Systems/1/LogServices/Log}\n"))
	records := filepath.Join(t.TempDir(), "records")
	admin = ipmiServed(t, clock.Real(), m.Roost, m.Machine.Platform, "--inventory", records)["admin"]
	b, err := os.ReadFile(records)
	testkit.Must(t, err)
	var nodes []struct{ IPMI string }
	if err := json.Unmarshal(b, &nodes); err != nil || len(nodes) != 1 || nodes[0].IPMI == "" {
		t.Fatalf("the records of the one node give no address for IPMI: %v", err)
	}
	return nodes[0].IPMI, admin
}

// ipmiServed serves a platform of the roost at dir on clk as tyto serve does with the flags given, until the test ends, with
// the one account ipmiAccount, and gives the addresses that it prints: redfish, admin and ipmi.
func ipmiServed(t *testing.T, clk clock.Clock, dir, platform string, flags ...string) map[string]string {
	t.Helper()
	accounts := filepath.Join(t.TempDir(), "accounts")
	line := strings.Join([]string{ipmiAccount.UserName, ipmiAccount.Password, ipmiAccount.RoleID}, ":") + "\n"
	testkit.Must(t, os.WriteFile(accounts, []byte(line), 0o600))
	set, _, err := cli.Parse(serve.Flags, append([]string{"--roost", dir, "--platform", platform, "--accounts", accounts,
		"--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback()}, flags...))
	testkit.Must(t, err)
	t.Setenv("TYTO_ADMIN_TOKEN", nodetest.AdminSecret)
	ctx, cancel := context.WithCancel(context.Background())
	out, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := serve.Main(ctx, serve.Env{Stdout: w, Stderr: io.Discard, Getenv: os.LookupEnv, Clock: clk}, set)
		w.Close()
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		out.Close()
		if err := <-done; err != nil {
			t.Errorf("the node ended with %v", err)
		}
	})
	at := map[string]string{}
	for sc := bufio.NewScanner(out); at["ipmi"] == "" && sc.Scan(); {
		name, addr, _ := strings.Cut(sc.Text(), " ")
		at[name] = addr
	}
	go func() { _, _ = io.Copy(io.Discard, out) }()
	return at
}

var ipmiAccount = controller.Account{UserName: "console-test", Password: "not-a-secret", RoleID: "Administrator"}
