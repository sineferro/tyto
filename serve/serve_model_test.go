// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/node/nodetest"
)

// relayModel is the machine the model cases serve: its capture, platform tree and first bundle, and the roost whose
// families it is of.
type relayModel struct {
	platform, bundle, roost, family, dump string
}

func modelled(t *testing.T) relayModel { return modelledFrom(t, machines.Named(t, "relay")) }

// modelledFrom is the model cases' machine m.
func modelledFrom(t *testing.T, m *machines.M) relayModel {
	t.Helper()
	return relayModel{m.Machine.Platform, m.Bundles(t)[0], m.Roost, m.Machine.Family,
		m.Capture(t, fixtures.CrawlDir, m.Tree(t))}
}

// line is the command line that models mo's capture, with the settings in extra after it.
func (mo relayModel) line(extra ...string) []string {
	return append([]string{"--replay", mo.dump, "--roost", mo.roost, "--family", mo.family, "--addr", testkit.Loopback(),
		"--admin-addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback()}, extra...)
}

// alone is the command line that models mo's platform on its own capture, with the settings in extra after it.
func (mo relayModel) alone(extra ...string) []string {
	return append([]string{"--roost", mo.roost, "--platform", mo.platform, "--addr", testkit.Loopback(), "--admin-addr",
		testkit.Loopback(), "--ipmi-addr", testkit.Loopback()}, extra...)
}

// listening is a node's two addresses, as the wire helpers take them.
type listening struct{ redfish, admin string }

func (l listening) RedfishAddr() net.Addr { return nodetest.TCPAdmin(l.redfish).AdminAddr() }
func (l listening) AdminAddr() net.Addr   { return nodetest.TCPAdmin(l.admin).AdminAddr() }

func TestServeLevel(t *testing.T) {
	t.Run("T-MODEL-323", func(t *testing.T) {
		lv := modelledFrom(t, machines.Named(t, "levels"))
		t.Setenv("TYTO_TEST_FAMILY", "")
		t.Run("a node serving a platform moves to another of its bundles, on its own addresses", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", lv.alone("--bundle", "b1")...)
			n := listening{redfish, admin}
			if got := adminRead(t, n, "/admin/v1/status"); !strings.Contains(got, `"level":"L1"`) {
				t.Fatalf("status at b1 = %.300s, want the L1 fixture", got)
			}
			nodetest.AdminWant(t, n, 400, "POST", "/admin/v1/level", `{"bundle":"b9"}`)
			nodetest.AdminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := adminRead(t, n, "/admin/v1/status"); !strings.Contains(got, `"level":"L2"`) {
				t.Errorf("status after the act = %.300s, want the L2 fixture", got)
			}
		})
		t.Run("a node serving a capture of its own has no such act, modelled or not", func(t *testing.T) {
			for name, line := range map[string][]string{"replayed": lv.line(), "modelled": lv.line("--platform", lv.platform,
				"--bundle", "b1")} {
				redfish, admin, _ := launched(t, "", line...)
				code, _ := nodetest.AdminSend(t, listening{redfish, admin}, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				if code != 404 {
					t.Errorf("%s: level = %d, want 404", name, code)
				}
			}
		})
	})
}

func TestServeModel(t *testing.T) {
	t.Run("--platform alone serves the tree's own capture, modelled", func(t *testing.T) {
		mo := modelled(t)
		t.Setenv("TYTO_TEST_FAMILY", "") // the helper adds no family to a line that names none
		_, admin, _ := launched(t, "", mo.alone()...)
		if mode := string(nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["mode"]); mode != `{"run":"L0"}` {
			t.Errorf("mode %s, want {\"run\":\"L0\"}", mode)
		}
	})
	t.Run("--platform models the capture on the platform's machine, and without it the capture is replayed", func(t *testing.T) {
		mo := modelled(t)
		for name, c := range map[string]struct {
			extra []string
			mode  string
		}{
			"a platform and its bundle": {[]string{"--platform", mo.platform, "--bundle", mo.bundle}, `{"run":"L0"}`},
			"a platform of one bundle":  {[]string{"--platform", mo.platform}, `{"run":"L0"}`},
			"neither":                   {nil, `{"run":"R-replay"}`},
		} {
			_, admin, _ := launched(t, "", mo.line(c.extra...)...)
			if mode := string(nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["mode"]); mode != c.mode {
				t.Errorf("%s: mode %s, want %s", name, mode, c.mode)
			}
		}
		_, admin, _ := launched(t, "", mo.line("--platform", mo.platform)...)
		if body := adminRead(t, nodetest.TCPAdmin(admin), "/admin/v1/snapshot"); !strings.Contains(body, `"format":1`) {
			t.Errorf("snapshot %.200s, want the modelled node's", body)
		}
	})
	t.Run("a model is refused with what it cannot serve, and a line naming no platform or capture it loads", func(t *testing.T) {
		mo := modelled(t)
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		conf := filepath.Join(t.TempDir(), "serve.yaml")
		testkit.Must(t, os.WriteFile(conf, []byte("model: "+mo.platform+"\n"), 0o600))
		levels := modelledFrom(t, machines.Named(t, "levels"))
		unroosted := slices.DeleteFunc(mo.line("--platform", mo.platform), func(a string) bool {
			return a == mo.roost || a == "--roost"
		})
		for name, c := range map[string]struct {
			args []string
			code int
			want string
		}{
			"--model":                      {mo.line("--model", mo.platform, "--bundle", mo.bundle), 2, "unknown or malformed"},
			"model in the settings file":   {mo.line("--config", conf), 2, "config file: line 1: an unknown key"},
			"a bundle and no platform":     {mo.line("--bundle", mo.bundle), 2, "--platform"},
			"a platform and no roost":      {unroosted, 2, "--roost"},
			"a family and no capture":      {mo.alone("--family", mo.family), 2, "--family"},
			"neither a capture nor a tree": {[]string{"--addr", testkit.Loopback()}, 2, "--replay"},
			"two bundles and none named":   {levels.line("--platform", levels.platform), 2, "name one"},
			"a platform the roost lacks":   {mo.line("--platform", "none"), 4, "the platform tree does not load"},
			"a bundle the platform lacks":  {mo.line("--platform", mo.platform, "--bundle", "b9"), 4, "does not load"},
		} {
			t.Run(name, func(t *testing.T) {
				got, stdout, stderr := ranServe(t, "", c.args...)
				if got != c.code || stdout != "" || !strings.Contains(stderr, c.want) {
					t.Errorf("exit %d, stdout %q, stderr %q; want %d and %q", got, stdout, stderr, c.code, c.want)
				}
			})
		}
	})
}

func TestRefusedNode(t *testing.T) {
	t.Parallel()
	const canary = "zq9canary"
	t.Run("each refusal of a node exits as its kind does, in its kind's words alone", func(t *testing.T) {
		for _, c := range []struct {
			kind  admission.Kind
			exit  exit.Kind
			words string
		}{
			{admission.KindFamily, exit.Policy, "the capture's family is not among the profiles"},
			{admission.KindRelays, exit.Policy,
				"the family's profile relays a controller the node does not serve, or none the capture relays"},
			{admission.KindLimits, exit.Policy,
				"the family's profile has a negative limit, or a surface trigger or load step waits for more connections " +
					"or sessions than it allows"},
			{blueprint.KindWrites, exit.Policy, "the family's profile gives no form for a write the node must answer"},
			{admission.KindModel, exit.Policy, "the platform cannot model the capture"},
			{blueprint.KindPin, exit.Usage, "a modelled node judges writes as its family does, so it cannot pin them"},
			{admission.KindReference, exit.Policy, "a capture the platform tree lists does not hold"},
			{admission.KindKey, exit.Policy, "the capture is not the one the tree's sets are keyed by"},
			{admission.KindTemplates, exit.Policy,
				"the capture holds no answer of a controller whose set the tree selects"},
			{admission.KindTags, exit.Policy, "a capture's tags do not hold"},
			{admission.KindUsers, exit.Policy,
				"the tree's bundles that serve IPMI differ in the ipmi.users of their family"},
		} {
			got := fmt.Errorf("context: %w", admission.Refuse(c.kind, errors.New(canary)))
			err := refusedNode(got, true)
			if exit.Code(err) != int(c.exit) || err.Error() != c.words {
				t.Errorf("%s: exit %d, words %q; want %d and %q", c.kind, exit.Code(err), err.Error(), c.exit, c.words)
			}
		}
	})
	t.Run("an error that is no refusal is left as it is, and ends the run as an internal error", func(t *testing.T) {
		if err := refusedNode(errors.New(canary), true); exit.Code(err) != 5 {
			t.Errorf("exit %d, want 5", exit.Code(err))
		}
	})
	t.Run("an emulator that did not start is told of --no-sandbox where it ran sandboxed, and only then", func(t *testing.T) {
		for _, sandboxed := range []bool{true, false} {
			err := refusedNode(errors.Join(node.ErrEmulated, emulated.ErrStart), sandboxed)
			if exit.Code(err) != 2 || strings.Contains(err.Error(), "--no-sandbox") != sandboxed {
				t.Errorf("sandboxed %v: %v", sandboxed, err)
			}
		}
	})
	t.Run("a program that did not greet in time is told as late, and not of --no-sandbox", func(t *testing.T) {
		emulator := refusedNode(errors.Join(node.ErrEmulated, emulated.ErrLate), true)
		for _, err := range []error{emulator, hostRefused(vm.ErrLate, true)} {
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), "within a minute") ||
				strings.Contains(err.Error(), "--no-sandbox") {
				t.Errorf("the exit is %v (%d)", err, exit.Code(err))
			}
		}
	})
	t.Run("an emulator that could not forward the IPMI service is told so", func(t *testing.T) {
		err := refusedNode(errors.Join(node.ErrEmulated, emulated.ErrForward), true)
		if exit.Code(err) != 2 || !strings.Contains(err.Error(), "could not forward the IPMI service") {
			t.Errorf("the exit is %v (%d)", err, exit.Code(err))
		}
	})
	t.Run("a node that cannot bind names the flag at fault alone", func(t *testing.T) {
		for listener, flag := range map[string]string{node.RedfishListener: "--addr", node.AdminListener: "--admin-addr",
			node.IPMIListener: "--ipmi-addr"} {
			err := refusedNode(&node.ListenError{Listener: listener}, true)
			if exit.Code(err) != 2 || err.Error() != "cannot listen on "+flag {
				t.Errorf("the exit of a node that cannot listen for %s is %v (%d)", listener, err, exit.Code(err))
			}
		}
	})
}

// A family that gives no form for a write the node must answer is refused as the input, by the words of its kind.
func TestServeModelRefusals(t *testing.T) {
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	run := func(t *testing.T, mo relayModel, extra ...string) (int, string, string) {
		return ranServe(t, "", mo.line(append([]string{"--platform", mo.platform, "--bundle", mo.bundle}, extra...)...)...)
	}
	t.Run("a family with no form for a write the model must answer exits as the input refused", func(t *testing.T) {
		for _, c := range machines.ModelCases() {
			if c.Refusal != machines.Writes {
				continue
			}
			m := machines.CraftedNamed(t, c.Machine, c.Changes...)
			const want = "tyto serve: the family's profile gives no form for a write the node must answer\n"
			if code, stdout, stderr := run(t, modelledFrom(t, m)); code != 4 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
			}
			return
		}
		t.Fatal("no case of a family with no write form")
	})
	t.Run("a model with pinned writes is refused by the node, as a usage error", func(t *testing.T) {
		const want = "tyto serve: a modelled node judges writes as its family does, so it cannot pin them\n"
		if code, stdout, stderr := run(t, modelled(t), "--replay-writes", "pin"); code != 2 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, want)
		}
	})
}

func TestServeGraphQL(t *testing.T) {
	mo := modelled(t)
	t.Setenv("TYTO_TEST_FAMILY", "") // the platform's own capture
	const question = `{"query":"{machine {structureDigest}}"}`
	for _, c := range []struct {
		flags  []string
		status int
	}{{nil, 200}, {[]string{"--graphql"}, 200}, {[]string{"--graphql=false"}, 404}} {
		redfish, admin, _ := launched(t, "", mo.alone(c.flags...)...)
		nodetest.AdminWant(t, listening{redfish, admin}, c.status, "POST", "/admin/v1/graphql", question)
	}
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	const want = "tyto serve: --graphql is true or false\n"
	if code, stdout, stderr := ranServe(t, "", mo.alone("--graphql=no")...); code != 2 || stdout != "" || stderr != want {
		t.Errorf("--graphql=no: exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, want)
	}
}

func TestServeAlarms(t *testing.T) {
	mo := modelled(t)
	t.Setenv("TYTO_TEST_FAMILY", "") // the platform's own capture
	for _, off := range []bool{false, true} {
		var flags []string
		if off {
			flags = []string{"--alarms=off"}
		}
		redfish, admin, _ := launched(t, "", mo.alone(flags...)...)
		status := nodetest.AdminWant(t, listening{redfish, admin}, 200, "GET", "/admin/v1/status", "")
		if got := strings.Contains(status, `{"kind":"alarms-off"}`); got != off {
			t.Errorf("with %q the status says that the alarms are off: %v, want %v", flags, got, off)
		}
	}
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	const want = "tyto serve: --alarms is on or off\n"
	if code, stdout, stderr := ranServe(t, "", mo.alone("--alarms=no")...); code != 2 || stdout != "" || stderr != want {
		t.Errorf("--alarms=no: exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, want)
	}
}
