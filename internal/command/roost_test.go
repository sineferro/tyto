// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/internal/roostcheck"
	"github.com/sineferro/tyto/testing/local"
)

func TestRoost(t *testing.T) {
	ran := func(args ...string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Main(args, &out, &errs)
		return code, out.String(), errs.String()
	}
	t.Run("init then check, of the directory named or the working one, exit 0 with the digest alone", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "r")
		if code, stdout, stderr := ran("roost", "init", dir); code != 0 || stdout != "" || stderr != "" {
			t.Errorf("roost init: exit %d, stdout %q, stderr %q; want 0 and nothing", code, stdout, stderr)
		}
		code, stdout, stderr := ran("roost", "check", dir)
		if code != 0 || stdout != provenanceOf(t, dir, "") || stderr != "" {
			t.Errorf("roost check: exit %d, stdout %q, stderr %q; want 0 and the digest alone", code, stdout, stderr)
		}
		t.Chdir(dir)
		if code, _, stderr := ran("roost", "check"); code != 0 {
			t.Errorf("roost check in the roost: exit %d, stderr %q; want 0", code, stderr)
		}
	})
	t.Run("check and compare read the roost that DIR, --roost or the variable names, in that order", func(t *testing.T) {
		dir, other := filepath.Join(t.TempDir(), "r"), t.TempDir()
		if code, _, _ := ran("roost", "init", dir); code != 0 {
			t.Fatal("roost init failed")
		}
		t.Chdir(other)
		const none = "the roost has no set that lists captures, so there is nothing to compare"
		for _, c := range []struct {
			variable       string
			args           []string
			check, compare string
		}{
			{"", nil, "roost.yaml is missing", "roost.yaml is missing"},
			{dir, nil, "", none},
			{other, []string{"--roost", dir}, "", none},
			{other, []string{dir}, "", none},
			{"", []string{dir, "--roost", other}, "DIR and --roost name different directories: give one",
				"DIR and --roost name different directories: give one"},
		} {
			t.Setenv("TYTO_ROOST", c.variable)
			for command, want := range map[string]string{"check": c.check, "compare": c.compare} {
				if want != "" {
					want = "tyto roost " + command + ": " + want + "\n"
				}
				if _, _, stderr := ran(append([]string{"roost", command}, c.args...)...); stderr != want {
					t.Errorf("%s %q with TYTO_ROOST=%q: stderr %q; want %q", command, c.args, c.variable, stderr, want)
				}
			}
		}
	})
	t.Run("a roost refused exits 4, naming why", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "r")
		if code, _, _ := ran("roost", "init", dir); code != 0 {
			t.Fatal("roost init failed")
		}
		if err := os.WriteFile(filepath.Join(dir, "families", "plain.yaml"), []byte("HUNTER2: x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		const want = "tyto roost check: profile: family plain.yaml has an unknown version: /apiVersion: left out, " +
			"where roost/v1 is read\n"
		if code, stdout, stderr := ran("roost", "check", dir); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
		const unmarked = "tyto roost check: roost.yaml is missing\n"
		if code, _, stderr := ran("roost", "check", t.TempDir()); code != 4 || stderr != unmarked {
			t.Errorf("a directory with no marker: exit %d, stderr %q; want 4 and %q", code, stderr, unmarked)
		}
	})
	t.Run("a directory that is not there or cannot be used, and a bad argument or flag, exit 2", func(t *testing.T) {
		held := t.TempDir()
		if err := os.WriteFile(filepath.Join(held, "HUNTER2"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		args := func(path string) string {
			return "tyto " + path + ": a flag or an argument is unknown or malformed: see tyto " + path + " --help\n"
		}
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"roost", "check", filepath.Join(t.TempDir(), "HUNTER2")},
				"tyto roost check: the directory is not there, or is not a directory\n"},
			{[]string{"roost", "init", held}, "tyto roost init: the directory is not empty\n"},
			{[]string{"roost", "init", filepath.Join(t.TempDir(), "HUNTER2", "r")},
				"tyto roost init: the directory cannot be made\n"},
			{[]string{"roost", "init"}, "tyto roost init: init takes one directory\n"},
			{[]string{"roost", "init", "a", "b"}, args("roost init")},
			{[]string{"roost", "check", "a", "b"}, args("roost check")},
			{[]string{"roost", "HUNTER2"}, args("roost")},
			{[]string{"roost", "check", "--HUNTER2"}, args("roost check")},
			{[]string{"roost", "--HUNTER2"}, args("roost")},
		} {
			if code, stdout, stderr := ran(c.args...); code != 2 || stdout != "" || stderr != c.want {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 2 and %q", c.args, code, stdout, stderr, c.want)
			}
		}
	})
	t.Run("roost and each subcommand print their help naming tyto once, exit 0", func(t *testing.T) {
		for usage, args := range map[string][]string{
			"tyto roost [flags]":               {"roost"},
			"tyto roost init DIR [flags]":      {"roost", "init", "--help"},
			"tyto roost check [DIR] [flags]":   {"help", "roost", "check"},
			"tyto roost compare [DIR] [flags]": {"roost", "compare", "--help"},
		} {
			code, stdout, stderr := ran(args...)
			if code != 0 || stderr != "" || !strings.Contains(stdout, "Usage:\n  "+usage+"\n") ||
				strings.Contains(stdout, "tyto tyto") || !strings.Contains(stdout, "Exit codes:") {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 0 and the usage %q", args, code, stdout, stderr, usage)
			}
		}
	})
}

func TestRoostCheckScenarios(t *testing.T) {
	const head = "apiVersion: roost/v1\nkind: Scenario\nsteps:\n"
	const step = "  - bundle: {bundle: b1}\n"
	ran := func(args ...string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Main(args, &out, &errs)
		return code, out.String(), errs.String()
	}
	check := func(t *testing.T, body string) (int, string, string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "r")
		if code, _, _ := ran("roost", "init", dir); code != 0 {
			t.Fatal("roost init failed")
		}
		if err := os.Mkdir(filepath.Join(dir, "scenarios"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "scenarios", "s1.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return ran("roost", "check", dir)
	}
	t.Run("a roost whose scenario is valid checks, exit 0 with the digest alone", func(t *testing.T) {
		code, stdout, stderr := check(t, head+step)
		if rest, named := afterDigest(stdout); code != 0 || !named || rest != "" || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the digest alone", code, stdout, stderr)
		}
	})
	for _, c := range []struct{ name, body, want string }{
		{"a scenario with a field tyto does not know", head + step + "HUNTER2: x\n",
			"tyto roost check: scenarios/s1.yaml has an unknown field: line 5: /HUNTER2: the keys here are apiVersion, " +
				"checks, kind, machines, needs, require, roles, schedule, start, steps, with; a later release may read more\n"},
		{"a scenario with an act that is no operation id", head + "  - operator: {act: HUNTER2, body: {}}\n",
			"tyto roost check: scenarios/s1.yaml is not a valid scenario: " +
				"line 4: /steps/0/operator/act: an act that is not an operation id\n"},
		{"a scenario no machine runs, with an act the operator API lacks",
			head + "  - operator: {act: no-such-act, body: {a: HUNTER2}}\n",
			"tyto roost check: scenarios/s1.yaml step 0 is refused: the operator API does not take it: " +
				"it has no such act; a later release may\n"},
		{"a scenario with a placeholder outside the set", head + "  - bundle: {bundle: \"{HUNTER2}\"}\n",
			"tyto roost check: scenarios/s1.yaml is not a valid scenario: line 4: /steps/0/bundle/bundle: a " +
				"placeholder that is no parameter and no role of the scenario\n"},
		{"a scenario naming a role no family has", "apiVersion: roost/v1\nkind: Scenario\nroles: [HUNTER2]\nsteps:\n" + step,
			"tyto roost check: scenarios/s1.yaml names a role no family has: /roles/0\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, stdout, stderr := check(t, c.body); code != 4 || stdout != "" || stderr != c.want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, c.want)
			}
		})
	}
}

func TestRoostCheckTools(t *testing.T) {
	const tool = "apiVersion: roost/v1\nkind: Tool\nbuild:\n  steps: [[no-such-command-here, \"{install}/x\"]]\n  exe: x\n" +
		"run:\n  argv: [\"{auth}\", \"{args}\"]\n  auth: {basic: [--login-file, \"{login-file}\"]}\noutput: json\n"
	const scenario = "apiVersion: roost/v1\nkind: Scenario\nsteps:\n  - client: {tool: t, auth: basic, args: [x]}\n"
	check := func(t *testing.T, files map[string]string) (int, string, string) {
		t.Helper()
		t.Setenv("PATH", "")
		dir := filepath.Join(t.TempDir(), "r")
		var out, errs bytes.Buffer
		if code := Main([]string{"roost", "init", dir}, &out, &errs); code != 0 {
			t.Fatal("roost init failed")
		}
		for name, body := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		code := Main([]string{"roost", "check", dir}, &out, &errs)
		return code, out.String(), errs.String()
	}
	t.Run("a roost of a tool and a scenario that runs it checks, and runs no build", func(t *testing.T) {
		code, stdout, stderr := check(t, map[string]string{"tools/t.yaml": tool, "scenarios/s.yaml": scenario})
		if rest, named := afterDigest(stdout); code != 0 || !named || rest != "" || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the digest alone", code, stdout, stderr)
		}
	})
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a tool with a field tyto does not know", map[string]string{"tools/t.yaml": tool + "HUNTER2: x\n"},
			"tyto roost check: tools/t.yaml has an unknown field: line 10: /HUNTER2: the keys here are apiVersion, " +
				"build, kind, output, prebuilt, run; a later release may read more\n"},
		{"a tool with a placeholder outside the set",
			map[string]string{"tools/t.yaml": strings.Replace(tool, "{args}", "{HUNTER2}", 1)},
			"tyto roost check: tools/t.yaml is not a valid tool: line 7: /run/argv/1: a placeholder that has no " +
				"value here\n"},
		{"a scenario that names a tool the roost lacks", map[string]string{"scenarios/s.yaml": scenario},
			"tyto roost check: scenarios/s.yaml names a tool the roost does not have: /steps/0/client\n"},
		{"a source directory no tool names", map[string]string{"tools/t.yaml": tool, "tools/HUNTER2/x": "x"},
			"tyto roost check: tools/HUNTER2 is a tool source directory no tool names\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, stdout, stderr := check(t, c.files); code != 4 || stdout != "" || stderr != c.want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, c.want)
			}
		})
	}
}

// madeUp are the notices of the test roost as it is, as folded tells them.
var madeUp = strings.Join(local.Remarks, "\n") + "\n"

// folded is the digest's line taken from stdout and the rest folded, and whether there was such a line.
func folded(stdout string) (string, bool) {
	rest, named := afterDigest(stdout)
	return strings.Join(local.Fold(strings.Split(rest, "\n")), "\n"), named
}

// roost check also holds each machine to the platform tree that models it and to its family's profile, as serve would at
// a node's start.
func TestRoostCheckModels(t *testing.T) {
	ran := func(dir string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Main([]string{"roost", "check", dir}, &out, &errs)
		return code, out.String(), errs.String()
	}
	t.Run("tyto's own roost checks, exit 0 with the digest and what is made up in it", func(t *testing.T) {
		code, stdout, stderr := ran(machines.Own(t))
		if rest, named := folded(stdout); code != 0 || !named || rest != madeUp || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0, the digest and %q", code, stdout, stderr, madeUp)
		}
	})
	t.Run("a rule file holding a rule base also gives is a notice on stdout, exit 0", func(t *testing.T) {
		want := "sanitizer/acme.yaml holds a rule that base also gives\n" + madeUp
		file := "apiVersion: roost/v1\nkind: SanitizerRules\nrevision: 1\n" +
			"properties:\n  - {property: SerialNumber, action: replace, class: name}\n"
		code, stdout, stderr := ran(machines.Crafted(t, machines.Write("sanitizer/acme.yaml", file)))
		if rest, named := folded(stdout); code != 0 || !named || rest != want || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, want)
		}
	})
	t.Run("a machine its platform tree cannot model is refused, exit 4, naming the machine and the step", func(t *testing.T) {
		const want = "tyto roost check: machines/stage.yaml is refused: the platform cannot model the capture: " +
			"a set's capabilities do not build over the capture\n"
		dir := machines.Crafted(t, machines.Replace("platforms/stage/hardware.yaml", "regions: [power, boot-progress]",
			"regions: [power]"))
		if code, stdout, stderr := ran(dir); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
	})
	t.Run("a log whose service the capture holds without its Entries is refused, exit 4, naming the log and the Entries",
		func(t *testing.T) {
			const want = "tyto roost check: machines/uplevels.yaml is refused: the platform cannot model the capture: " +
				"/capabilities/event-log/logs/sel/service: the capture does not hold the Entries of the log service\n"
			dir := machines.Crafted(t, machines.Replace("machines/uplevels.yaml",
				`Entries: {"@odata.id": /redfish/v1/Systems/Self/LogServices/Log1/Entries}`,
				`Entries: {"@odata.id": /redfish/v1/Systems/Self/LogServices/Log1/Elsewhere}`))
			if code, stdout, stderr := ran(dir); code != 4 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
			}
		})
	t.Run("a join a tree cannot honour is refused, exit 4, naming the tree and not the machine", func(t *testing.T) {
		const want = "tyto roost check: platforms/relay: platform: topology.yaml names something that does not exist: line 7: " +
			"/joins/0/readiness: host-boot-complete, from a controller that powers no computer with a boot progress\n"
		dir := machines.Crafted(t, machines.Replace("platforms/relay/hardware.yaml", "regions: [power, boot-progress]",
			"regions: [power]"))
		if code, stdout, stderr := ran(dir); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
	})
	t.Run("a hardware word the machine does not take is refused, naming its place and what is taken there", func(t *testing.T) {
		const hw, canary = "platforms/relay/hardware.yaml", "zq9canary"
		const refused = "tyto roost check: platforms/relay: platform: hardware.yaml is not valid platform data: "
		for why, c := range map[string]struct{ old, new string }{
			"line 44: /statechart/host/parentEvents/zq9canary: none of " + strings.Join(platform.Events, ", "): {
				"standby: propagate, host-reset: propagate,",
				"standby: propagate, " + canary + ": propagate,"},
			"line 36: /firmwareRules/bios.fw/realisedBy: none of " + strings.Join(platform.ResetClasses, ", "): {
				"bios.fw: {realisedBy: host-reset}",
				"bios.fw: {realisedBy: " + canary + "}"},
			"line 23: /power/constraints/psu-min/for: none of " + strings.Join(platform.Requests, ", "): {"for: power-on}",
				"for: " + canary + "}"},
		} {
			code, stdout, stderr := ran(machines.Crafted(t, machines.Replace(hw, c.old, c.new)))
			if code != 4 || stdout != "" || stderr != refused+why+"\n" {
				t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, refused+why+"\n")
			}
		}
	})
	t.Run("a machine whose family gives an unanswerable write form is refused alike, naming the machine", func(t *testing.T) {
		const want = "tyto roost check: machines/boot.yaml is refused: " +
			"the family's profile gives no form for a write the node must answer\n"
		const unknown = "  writes:\n    limit: {value: {status: 400, form: redfish, messageId: NoSuchMessage}, from: manual}\n"
		dir := machines.Crafted(t, machines.Replace("families/plain.yaml", "  writes:\n", unknown))
		if code, stdout, stderr := ran(dir); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
	})
	t.Run("a family whose listener cap is negative is refused as a profile, exit 4", func(t *testing.T) {
		const want = "tyto roost check: profile: family plain.yaml is not a valid family: line 8: " +
			"/defaults/listener/conns/value: " +
			"a number that is neither decimal digits nor 0x and hexadecimal digits\n"
		dir := machines.Crafted(t, machines.Replace("families/plain.yaml", "defaults:\n  writes:\n",
			"defaults:\n  listener: {conns: {value: -1, from: manual}}\n  writes:\n"))
		if code, stdout, stderr := ran(dir); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
	})
}

func TestRoostExit(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"no error", nil, 0},
		{"a refusal of policy exits as its kind", fmt.Errorf("roost: x %w", admission.Refuse(admission.KindModel, nil)), 4},
		{"a refusal of usage exits as its kind", fmt.Errorf("roost: x %w", admission.Refuse(admission.KindBundle, nil)), 2},
		{"a refusal of no kind is internal", fmt.Errorf("roost: x %w", admission.Refuse(admission.Kind{}, nil)), 5},
		{"a directory the caller must fix is a usage error", fmt.Errorf("roost: %w", roostdir.ErrNoDir), 2},
		{"anything else the roost refused is policy", errors.New("roost: a file is not valid"), 4},
		{"a check that failed of itself is internal", fmt.Errorf("x: %w", roostcheck.ErrInternal), 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := exit.Code(roostExit(c.err)); got != c.want {
				t.Errorf("exit %d for %v, want %d", got, c.err, c.want)
			}
		})
	}
}

// compared is tyto roost compare run on the roost at dir with args after it: the exit, standard output and standard error.
func compared(t *testing.T, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	code = Main(append([]string{"roost", "compare", dir}, args...), &out, &errs)
	return code, out.String(), errs.String()
}

// captureSets are the sets of the roost at dir whose files list captures, as <tree>/<controller>/<level>, sorted: read
// from the files, as the command does not.
func captureSets(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "platforms", "*", "controllers", "*", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte("\ncaptures:")) {
			rel, _ := filepath.Rel(filepath.Join(dir, "platforms"), strings.TrimSuffix(f, ".yaml"))
			out = append(out, strings.Replace(rel, "/controllers/", "/", 1))
		}
	}
	return out
}

func TestRoostCompare(t *testing.T) {
	t.Parallel()
	own := machines.Own(t)
	t.Run("T-ROOST-028", func(t *testing.T) {
		t.Parallel()
		sets := captureSets(t, own)
		code, stdout, stderr := compared(t, own)
		var want strings.Builder
		for _, s := range sets {
			want.WriteString(s + ": same\n")
		}
		if code != 0 || stdout != want.String() || stderr != "" || len(sets) < 18 {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and each of %q the same", code, stdout, stderr, sets)
		}
	})
	// A difference is planted where the model, not the capture, decides the answer, since the capture is what the node
	// serves and what it is held to alike.
	t.Run("T-ROOST-029", func(t *testing.T) {
		t.Parallel()
		const set = "pair/bmc/L1"
		dir := machines.Crafted(t, machines.Replace("platforms/pair/bundles/b1.yaml", `relay-controller.fw: "2.0"`,
			`relay-controller.fw: "HUNTER2"`))
		code, stdout, stderr := compared(t, dir, "--set", set)
		const want = "  /redfish/v1/UpdateService/FirmwareInventory/Near_0 value /Version\n"
		const words = "tyto roost compare: a set serves other than its capture holds\n"
		if code != 10 || !strings.HasPrefix(stdout, set+": ") || !strings.Contains(stdout, want) || stderr != words {
			t.Errorf("exit %d, stdout %q, stderr %q; want 10, %q and %q", code, stdout, stderr, want, words)
		}
		if strings.Contains(stdout+stderr, "HUNTER2") {
			t.Errorf("the output shows the planted value: %q %q", stdout, stderr)
		}
	})
	t.Run("T-ROOST-034", func(t *testing.T) {
		t.Parallel()
		// A set no bundle selects, which roost check never reads past the layout, still lists captures.
		body, err := os.ReadFile(filepath.Join(own, "platforms", "stage", "controllers", "bmc", "L1.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		dir := machines.Crafted(t, machines.Write("platforms/stage/controllers/bmc/L2.yaml", string(body)))
		if sets := captureSets(t, dir); !slices.Contains(sets, "stage/bmc/L2") {
			t.Fatalf("the crafted roost lists %q", sets)
		}
		code, stdout, stderr := compared(t, dir, "--set", "stage/bmc/L2,stage/bmc/L1,stage/bmc/L2")
		const out = "stage/bmc/L2: not compared: no bundle serves it\nstage/bmc/L1: same\n"
		const words = "tyto roost compare: a set was not compared\n"
		if code != 11 || stdout != out || stderr != words {
			t.Errorf("exit %d, stdout %q, stderr %q; want 11, each set once, %q and %q", code, stdout, stderr, out, words)
		}
	})
	t.Run("T-ROOST-035", func(t *testing.T) {
		t.Parallel()
		// Failures a strained BMC answered, more in a row than set off a capture's back-off and health check.
		var links, failures strings.Builder
		for i := range 6 {
			fmt.Fprintf(&links, ", Busy%d: {\"@odata.id\": /redfish/v1/Systems/1/Busy%d}", i, i)
			fmt.Fprintf(&failures, "  - {path: /redfish/v1/Systems/1/Busy%d, status: 503, form: empty}\n", i)
		}
		const oem = `Oem: {Synthetic: {BootOrder: {"@odata.id": /redfish/v1/Systems/1/Oem/Synthetic/BootOrder}`
		dir := machines.Crafted(t, machines.Replace("machines/boot.yaml", oem, oem+links.String()),
			machines.Replace("machines/boot.yaml", "\nanswers:\n", "\nfailures:\n"+failures.String()+"answers:\n"))
		if code, stdout, stderr := compared(t, dir, "--set", "boot/bmc/L1"); code != 0 || stdout != "boot/bmc/L1: same\n" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the set the same", code, stdout, stderr)
		}
	})
	t.Run("T-ROOST-036", func(t *testing.T) {
		t.Parallel()
		// More log entries than a capture reads by default.
		const entries = "/redfish/v1/Managers/1/LogServices/Log/Entries/"
		var members, resources strings.Builder
		for i := 8; i <= 25; i++ {
			fmt.Fprintf(&members, "        - %s%d\n", entries, i)
			fmt.Fprintf(&resources, "  - path: %s%d\n    style: bmc\n    allow: GET\n    build: LogEntry\n    version: v1_22_0\n"+
				"    body: {Name: Entry, EntryType: Event, Message: \"Entry %d\"}\n", entries, i, i)
		}
		last := "        - " + entries + "7\n"
		first := "  - path: " + entries + "1\n"
		dir := machines.Crafted(t, machines.Replace("machines/relay.yaml", last, last+members.String()),
			machines.Replace("machines/relay.yaml", first, resources.String()+first))
		if code, stdout, stderr := compared(t, dir, "--set", "relay/bmc/L1"); code != 0 || stdout != "relay/bmc/L1: same\n" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the set the same", code, stdout, stderr)
		}
	})
	t.Run("T-ROOST-037", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "r")
		if code := Main([]string{"roost", "init", dir}, io.Discard, io.Discard); code != 0 {
			t.Fatalf("roost init: exit %d", code)
		}
		const words = "tyto roost compare: the roost has no set that lists captures, so there is nothing to compare\n"
		if code, stdout, stderr := compared(t, dir); code != 2 || stdout != "" || stderr != words {
			t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, words)
		}
	})
	t.Run("T-ROOST-038", func(t *testing.T) {
		t.Parallel()
		// Bundles that serve the set otherwise, one listed before the first at the levels its primary shows and one after.
		b1, err := os.ReadFile(filepath.Join(own, "platforms", "pair", "bundles", "b1.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		other := strings.Replace(string(b1), `relay-controller.fw: "2.0"`, `relay-controller.fw: "9.9"`, 1)
		dir := machines.Crafted(t,
			machines.Replace("platforms/pair/topology.yaml", "far: {exposed: [], levels: [L1]}",
				"far: {exposed: [], levels: [L1, L2]}"),
			machines.Write("platforms/pair/controllers/far/L2.yaml",
				"apiVersion: roost/v1\nkind: ControllerSet\ntemplatesFrom: far/L1\n"),
			machines.Write("platforms/pair/bundles/a0.yaml", strings.Replace(other, "far: L1}", "far: L2}", 1)),
			machines.Write("platforms/pair/bundles/b3.yaml", other))
		if code, stdout, stderr := compared(t, dir, "--set", "pair/bmc/L1"); code != 0 || stdout != "pair/bmc/L1: same\n" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the set served at the first bundle at its levels the same",
				code, stdout, stderr)
		}
	})
	t.Run("T-ROOST-031", func(t *testing.T) {
		t.Parallel()
		for _, set := range []string{"HUNTER2/bmc/L1", "stage/bmc/L1,", "stage/bmc", "platforms/stage/controllers/bmc/L1.yaml"} {
			code, stdout, stderr := compared(t, own, "--set", set)
			if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "tyto roost compare: --set names ") ||
				strings.Contains(stderr, "HUNTER2") {
				t.Errorf("--set %q: exit %d, stdout %q, stderr %q; want 2 and a refusal of --set", set, code, stdout, stderr)
			}
		}
	})
	t.Run("T-ROOST-032", func(t *testing.T) {
		t.Parallel()
		// An act the operator API lacks is refused by roost check alone: the roost loads, and the set would serve.
		dir := machines.Crafted(t, machines.Replace("scenarios/client-ac-scheduled.yaml",
			"operator: {act: clock-advance, body: {by: 2m}}", "operator: {act: clock-rewind, body: {by: 2m}}"))
		const want = "tyto roost compare: scenarios/client-ac-scheduled.yaml step 2 is refused: the operator API " +
			"does not take it: it has no such act; a later release may\n"
		if code, stdout, stderr := compared(t, dir, "--set", "stage/bmc/L1"); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4, nothing served and %q", code, stdout, stderr, want)
		}
	})
	t.Run("T-ROOST-033", func(t *testing.T) {
		t.Parallel()
		dir := machines.Crafted(t, machines.Replace("platforms/stage/controllers/bmc/L1.yaml", "captures: [{machine: stage}]",
			"captures: [{sanitized: gone-1, unit: u1}, {machine: stage}]"))
		code, stdout, stderr := compared(t, dir, "--set", "stage/bmc/L1,pair/bmc/L1")
		const out = "stage/bmc/L1: not compared: its capture is not in this checkout\npair/bmc/L1: same\n"
		const words = "tyto roost compare: a set was not compared\n"
		if code != 11 || stdout != out || stderr != words {
			t.Errorf("exit %d, stdout %q, stderr %q; want 11, %q and %q", code, stdout, stderr, out, words)
		}
		// A set that differs outranks one not compared.
		dir = machines.Crafted(t, machines.Replace("platforms/stage/controllers/bmc/L1.yaml", "captures: [{machine: stage}]",
			"captures: [{sanitized: gone-1, unit: u1}, {machine: stage}]"), machines.Replace("platforms/pair/bundles/b1.yaml",
			`relay-controller.fw: "2.0"`, `relay-controller.fw: "HUNTER2"`))
		if code, _, _ := compared(t, dir, "--set", "stage/bmc/L1,pair/bmc/L1"); code != 10 {
			t.Errorf("a set not compared beside one that differs: exit %d, want 10", code)
		}
	})
}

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
		want := madeUp + set + " lists what is not in captures/sanitized: /captures/0\n"
		code, stdout, stderr := ran(absent())
		if rest, named := folded(stdout); code != 0 || !named || rest != want || stderr != "" {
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
