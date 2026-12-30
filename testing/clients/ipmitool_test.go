// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// Where the machines of the test roost show what ipmitool tells of.
const (
	toolSystem  = "/redfish/v1/Systems/1"
	toolManager = "/redfish/v1/Managers/1"
	toolChassis = "/redfish/v1/Chassis/1"
)

// TestIpmitool has ipmitool, the one that TYTO_TEST_IPMITOOL names or else the one on PATH, run against nodes of the test
// roost, and holds what it prints to what the node shows elsewhere.
func TestIpmitool(t *testing.T) {
	tool, named := os.LookupEnv("TYTO_TEST_IPMITOOL")
	if !named {
		tool = "ipmitool"
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("TYTO_TEST_IPMITOOL is not set, and PATH has no ipmitool: %v", err)
		}
	}
	if err := exec.CommandContext(t.Context(), tool, "-V").Run(); err != nil {
		t.Fatalf("ipmitool does not run: %v", err)
	}
	t.Run("T-IPMI-090", func(t *testing.T) {
		t.Run("a login", func(t *testing.T) {
			n := servedTo(t, tool, "stored")
			for _, suite := range [][]string{{"-C", "3"}, {"-C", "17"}, nil} {
				session := n.prints(t, append(suite, "session", "info", "active")...)
				if got := labelled(session, "privilege level"); !strings.EqualFold(got, ipmiAccount.RoleID) {
					t.Errorf("with %q a session of the level %q, want that of the account, %s", suite, got, ipmiAccount.RoleID)
				}
			}
			n.refuses(t, controller.Account{UserName: ipmiAccount.UserName, Password: "not-the-password"}, "mc", "info")
		})
		t.Run("the controller", func(t *testing.T) {
			n := servedTo(t, tool, "counted")
			shown := strings.NewReplacer("v", "", "-", ".").Replace(
				shownAt[struct{ FirmwareVersion string }](t, n, toolManager).FirmwareVersion)
			if got := labelled(n.prints(t, "mc", "info"), "Firmware Revision"); got != shown {
				t.Errorf("mc info has the firmware %q, want Redfish's, %q", got, shown)
			}
		})
		t.Run("the power", func(t *testing.T) {
			n := servedTo(t, tool, "stored")
			n.wantPower(t, "On")
			for _, want := range []string{"Off", "On"} {
				n.prints(t, "chassis", "power", strings.ToLower(want))
				n.passes(t, "host power delay")
				n.wantPower(t, want)
			}
		})
		t.Run("the boot device", func(t *testing.T) {
			n := servedTo(t, tool, "desync")
			n.prints(t, "chassis", "bootdev", "pxe", "options=efiboot")
			type override struct {
				Enabled string `json:"BootSourceOverrideEnabled"`
				Mode    string `json:"BootSourceOverrideMode"`
				Target  string `json:"BootSourceOverrideTarget"`
			}
			if got := shownAt[struct{ Boot override }](t, n, toolSystem).Boot; got != (override{"Once", "UEFI", "Pxe"}) {
				t.Errorf("Redfish shows the override %+v, want PXE over UEFI, once", got)
			}
		})
		t.Run("a user it makes", func(t *testing.T) {
			n := servedTo(t, tool, "stored")
			made := controller.Account{UserName: "made", Password: "made-pw-0123"}
			n.prints(t, "user", "set", "name", "3", made.UserName)
			cmd := n.command(t, ipmiAccount, "user", "set", "password", "3")
			cmd.Stdin = strings.NewReader(strings.Repeat(made.Password+"\n", 2))
			if err := cmd.Run(); err != nil {
				t.Fatalf("user set password: %v", err)
			}
			n.prints(t, "channel", "setaccess", "1", "3", "ipmi=on", "privilege=3")
			n.refuses(t, made, "-L", "OPERATOR", "mc", "info")
			n.prints(t, "user", "enable", "3")
			if _, err := n.run(t, made, "-L", "OPERATOR", "mc", "info"); err != nil {
				t.Errorf("the user made logs in as an operator with %v", err)
			}
			n.refuses(t, made, "-L", "ADMINISTRATOR", "mc", "info")
			got := nodetest.RedfishDo(t, n, http.MethodGet, toolSystem, "", "Authorization", nodetest.BasicOf(made))
			if got.Status != http.StatusOK {
				t.Errorf("the user made reads Redfish with %d, want 200", got.Status)
			}
		})
		t.Run("the sensors", func(t *testing.T) {
			n := servedTo(t, tool, "counted")
			// Values that the records and Redfish can give exactly, and none that the sensors start with.
			nodetest.Operated(t, n, "hold", `{"signal": "card1.temp0", "value": "45.5"}`)
			nodetest.Operated(t, n, "hold", `{"signal": "chassis.inlet0", "value": "24.6"}`)
			for _, list := range []string{"sdr", "sensor"} {
				printed := n.prints(t, list, "list")
				for _, at := range []string{"CardTemp", "Inlet"} {
					s := shownAt[struct {
						Name    string
						Reading float64
					}](t, n, toolChassis+"/Sensors/"+at)
					read, _, _ := strings.Cut(columns(printed, s.Name)[1], " ")
					if got, err := strconv.ParseFloat(read, 64); err != nil || got != s.Reading {
						t.Errorf("%s list has %s at %q, want Redfish's reading, %v", list, s.Name, read, s.Reading)
					}
				}
			}
		})
		t.Run("the FRU devices", func(t *testing.T) {
			n := servedTo(t, tool, "counted")
			type part struct{ PartNumber, SerialNumber, AssetTag string }
			chassis, card := shownAt[part](t, n, toolChassis), shownAt[part](t, n, toolChassis+"/PCIeDevices/Card1")
			n.wantLabels(t, map[string]string{"Chassis Part Number": chassis.PartNumber, "Chassis Serial": chassis.SerialNumber,
				"Product Asset Tag": chassis.AssetTag}, "fru", "print")
			n.wantLabels(t, map[string]string{"Board Part Number": card.PartNumber, "Board Serial": card.SerialNumber},
				"fru", "print", "1")
		})
		t.Run("the event log", func(t *testing.T) {
			n := servedTo(t, tool, "stored")
			for _, power := range []string{"off", "on", "off"} {
				n.prints(t, "chassis", "power", power)
				n.passes(t, "host power delay")
			}
			entries := n.entries(t)
			if len(entries) != 2 {
				t.Fatalf("Redfish lists %d entries, want one for each time that the host went off", len(entries))
			}
			n.wantLabels(t, map[string]string{"Entries": strconv.Itoa(len(entries))}, "sel", "info")
			listed := n.prints(t, "sel", "elist")
			for _, e := range entries {
				id, err := strconv.ParseUint(e.ID, 10, 16)
				testkit.Must(t, err)
				row := columns(listed, strconv.FormatUint(id, 16))
				if got, want := row[1]+" "+row[2], e.Created.UTC().Format(toolTime+" MST"); got != want {
					t.Errorf("sel elist has the record %s at %q, want Redfish's %q", e.ID, got, want)
				}
			}
			n.prints(t, "sel", "clear")
			if got := n.entries(t); len(got) != 0 {
				t.Errorf("after sel clear Redfish lists %d entries", len(got))
			}
			if got := n.prints(t, "sel", "elist"); strings.Contains(got, "|") {
				t.Errorf("after sel clear sel elist prints %q", got)
			}
		})
		t.Run("the clock", func(t *testing.T) {
			n := servedTo(t, tool, "stored")
			set := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
			n.prints(t, "sel", "time", "set", set.Format(toolTime))
			if got := n.redfish(t, toolManager).Header.Get("Date"); got != set.Format(http.TimeFormat) {
				t.Errorf("Redfish answers with the Date %q, want the time set, %s", got, set)
			}
		})
		t.Run("the LAN configuration", func(t *testing.T) {
			n := servedTo(t, tool, "counted")
			nic := shownAt[struct {
				MACAddress    string
				IPv4Addresses []struct{ Address, SubnetMask, AddressOrigin, Gateway string }
			}](t, n, toolManager+"/EthernetInterfaces/1")
			ip := nic.IPv4Addresses[0]
			n.wantLabels(t, map[string]string{"IP Address": ip.Address, "Subnet Mask": ip.SubnetMask,
				"IP Address Source": ip.AddressOrigin + " Address", "Default Gateway IP": ip.Gateway,
				"MAC Address": strings.ToLower(nic.MACAddress)}, "lan", "print")
		})
		t.Run("serial over LAN", func(t *testing.T) { wantConsole(t, servedTo(t, tool, "stored")) })
		t.Run("a cold reset", func(t *testing.T) {
			n := servedTo(t, tool, "stored")
			n.prints(t, "mc", "reset", "cold")
			const requests = "/admin/v1/ipmi-requests"
			before := nodetest.AdminRead(t, n, requests)
			n.refuses(t, ipmiAccount, "mc", "info")
			if after := nodetest.AdminRead(t, n, requests); after != before {
				t.Errorf("as the controller boots it answered a request: %s", strings.TrimPrefix(after, before))
			}
			n.passes(t, "controller boot")
			n.prints(t, "mc", "info")
		})
	})
}

// wantConsole has the host of n and a user at its console write to each other.
func wantConsole(t *testing.T, n toolNode) {
	t.Helper()
	cmd := n.command(t, ipmiAccount, "sol", "activate")
	in, err := cmd.StdinPipe()
	testkit.Must(t, err)
	out, err := cmd.StdoutPipe()
	testkit.Must(t, err)
	said, err := cmd.StderrPipe()
	testkit.Must(t, err)
	testkit.Must(t, cmd.Start())
	// With the console open the tool looks for a terminal and says at once that it has none. That the console is open it says in
	// a buffer, which comes with the first output.
	until(t, said, "tcgetattr")
	// More than the threshold, so that it is sent while the node's clock stands.
	prompt := strings.Repeat("login: ", 30)
	nodetest.Operated(t, n, "console-write", fmt.Sprintf(`{"computer": "host", "text": %q}`, prompt))
	until(t, out, prompt)
	_, err = io.WriteString(in, "root\r~.")
	testkit.Must(t, err)
	if _, err := io.Copy(io.Discard, out); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("sol activate ended by ~. with %v", err)
	}
	var typed struct{ Text string }
	testkit.Must(t, json.Unmarshal([]byte(nodetest.AdminWant(t, n, 200, "POST", "/admin/v1/machine/console",
		`{"computer": "host"}`)), &typed))
	if typed.Text != "root\r" {
		t.Errorf("the host read %q from its console, want what was typed", typed.Text)
	}
}

// until reads r until it has given text.
func until(t *testing.T, r io.Reader, text string) {
	t.Helper()
	var got []byte
	for b := make([]byte, 1<<10); !bytes.Contains(got, []byte(text)); {
		k, err := r.Read(b)
		got = append(got, b[:k]...)
		if err != nil {
			t.Fatalf("sol activate gave %q and %v, want %q", got, err, text)
		}
	}
}

// toolTime is how ipmitool writes and reads a time in the C locale.
const toolTime = "01/02/06 15:04:05"

// toolNode is a node whose clock stands, and the ipmitool that asks it.
type toolNode struct {
	nodetest.TCPAdmin
	web        net.Addr
	tool, home string
	options    []string
}

// RedfishAddr is where the node serves Redfish.
func (n toolNode) RedfishAddr() net.Addr { return n.web }

// servedTo serves a platform of the test roost to ipmitool until the test ends, with the one account ipmiAccount.
func servedTo(t *testing.T, tool, platform string) toolNode {
	t.Helper()
	dir, err := machines.OwnDir()
	testkit.Must(t, err)
	at := ipmiServed(t, clock.NewDriven(nodetest.Epoch), dir, platform)
	web, err := net.ResolveTCPAddr("tcp", at["redfish"])
	testkit.Must(t, err)
	host, port, err := net.SplitHostPort(at["ipmi"])
	testkit.Must(t, err)
	options := []string{"-I", "lanplus", "-H", host, "-p", port, "-E"}
	if platform == "counted" { // whose channel stops at that level
		options = append(options, "-L", "OPERATOR")
	}
	return toolNode{nodetest.TCPAdmin(at["admin"]), web, tool, t.TempDir(), options}
}

// command is ipmitool with args as the user a, not started. It has no terminal, so that it asks its input for a password.
func (n toolNode) command(t *testing.T, a controller.Account, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), nodetest.Failsafe)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, n.tool, slices.Concat(n.options, []string{"-U", a.UserName}, args)...)
	cmd.Env = []string{"HOME=" + n.home, "LC_ALL=C", "TZ=UTC", "IPMI_PASSWORD=" + a.Password}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

// run is what ipmitool prints with args as the user a, and its error with what it says beside.
func (n toolNode) run(t *testing.T, a controller.Account, args ...string) (string, error) {
	t.Helper()
	out, err := n.command(t, a, args...).Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		err = fmt.Errorf("%w: %s", err, failed.Stderr)
	}
	return string(out), err
}

// prints is run as ipmiAccount, which must succeed.
func (n toolNode) prints(t *testing.T, args ...string) string {
	t.Helper()
	out, err := n.run(t, ipmiAccount, args...)
	if err != nil {
		t.Fatalf("ipmitool %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// refuses fails unless ipmitool gets no session as a.
func (n toolNode) refuses(t *testing.T, a controller.Account, args ...string) {
	t.Helper()
	_, err := n.run(t, a, append([]string{"-R", "1", "-N", "1"}, args...)...)
	if err == nil || !strings.Contains(err.Error(), "Unable to establish") {
		t.Errorf("ipmitool %s as %s ends with %v, want no session", strings.Join(args, " "), a.UserName, err)
	}
}

// wantLabels fails unless ipmitool with args prints want, by label.
func (n toolNode) wantLabels(t *testing.T, want map[string]string, args ...string) {
	t.Helper()
	printed := n.prints(t, args...)
	for label, shown := range want {
		if got := labelled(printed, label); got != shown || shown == "" {
			t.Errorf("%s has the %s %q, want what the node shows, %q", strings.Join(args, " "), label, got, shown)
		}
	}
}

// wantPower fails unless Redfish and ipmitool both have the host's power at want.
func (n toolNode) wantPower(t *testing.T, want string) {
	t.Helper()
	if got := shownAt[struct{ PowerState string }](t, n, toolSystem).PowerState; got != want {
		t.Errorf("Redfish has the power %q, want %q", got, want)
	}
	if got := n.prints(t, "chassis", "power", "status"); got != "Chassis Power is "+strings.ToLower(want)+"\n" {
		t.Errorf("chassis power status prints %q, want it %s", got, want)
	}
}

// passes has the time go by that the node's status gives as name.
func (n toolNode) passes(t *testing.T, name string) {
	t.Helper()
	nodetest.AdvancedBy(t, n, nodetest.ListedRows(t, n)[name][1])
}

// redfish is the answer to a GET of at.
func (n toolNode) redfish(t *testing.T, at string) nodetest.Reply {
	t.Helper()
	got := nodetest.RedfishDo(t, n, http.MethodGet, at, "", "Authorization", nodetest.BasicOf(ipmiAccount))
	if got.Status != http.StatusOK {
		t.Fatalf("GET %s = %d", at, got.Status)
	}
	return got
}

// logged is an entry of a log as Redfish shows it.
type logged struct {
	ID      string `json:"Id"`
	Created time.Time
}

// entries are those of the stored machine's log.
func (n toolNode) entries(t *testing.T) []logged {
	t.Helper()
	const at = toolManager + "/LogServices/System/Entries"
	var out []logged
	for _, m := range shownAt[struct {
		Members []struct {
			At string `json:"@odata.id"`
		}
	}](t, n, at).Members {
		out = append(out, shownAt[logged](t, n, m.At))
	}
	return out
}

// shownAt is the resource that Redfish shows at a path.
func shownAt[T any](t *testing.T, n toolNode, at string) T {
	t.Helper()
	var v T
	testkit.Must(t, json.Unmarshal([]byte(n.redfish(t, at).Body), &v))
	return v
}

// labelled is what follows label and a colon in a line that ipmitool printed, empty where none has the label.
func labelled(printed, label string) string {
	for line := range strings.Lines(printed) {
		if name, value, _ := strings.Cut(line, ":"); strings.TrimSpace(name) == label {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// columns are those of the row that ipmitool printed of name, and three empty ones where there is none.
func columns(printed, name string) []string {
	for line := range strings.Lines(printed) {
		row := strings.Split(line, "|")
		for i := range row {
			row[i] = strings.TrimSpace(row[i])
		}
		if row[0] == name && len(row) > 2 {
			return row
		}
	}
	return make([]string, 3)
}
