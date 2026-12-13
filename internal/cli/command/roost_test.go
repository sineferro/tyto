// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/serve"
	"github.com/sineferro/tyto/testing/machines"
)

func TestRoost(t *testing.T) {
	ran := func(args ...string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Main(args, &out, &errs)
		return code, out.String(), errs.String()
	}
	t.Run("roost init then roost check, of the directory named or the working one, exit 0 in silence", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "r")
		for _, args := range [][]string{{"roost", "init", dir}, {"roost", "check", dir}} {
			if code, stdout, stderr := ran(args...); code != 0 || stdout != "" || stderr != "" {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want 0 and nothing", args, code, stdout, stderr)
			}
		}
		t.Chdir(dir)
		if code, _, stderr := ran("roost", "check"); code != 0 {
			t.Errorf("roost check in the roost: exit %d, stderr %q; want 0", code, stderr)
		}
	})
	t.Run("a roost refused exits 4, naming why in fixed words", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "r")
		if code, _, _ := ran("roost", "init", dir); code != 0 {
			t.Fatal("roost init failed")
		}
		if err := os.WriteFile(filepath.Join(dir, "families", "plain.yaml"), []byte("HUNTER2: x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		const want = "tyto roost check: profile: family plain.yaml has an unknown version\n"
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
			{[]string{"roost", "init"}, args("roost init")},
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
			"tyto roost [flags]":             {"roost"},
			"tyto roost init DIR [flags]":    {"roost", "init", "--help"},
			"tyto roost check [DIR] [flags]": {"help", "roost", "check"},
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
	const head = "apiVersion: tyto/v1\nkind: Scenario\nsteps:\n"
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
	t.Run("a roost whose scenario is valid checks, exit 0 in silence", func(t *testing.T) {
		if code, stdout, stderr := check(t, head+step); code != 0 || stdout != "" || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and nothing", code, stdout, stderr)
		}
	})
	for _, c := range []struct{ name, body, want string }{
		{"a scenario with a field tyto does not know", head + step + "HUNTER2: x\n",
			"tyto roost check: scenarios/s1.yaml has an unknown field\n"},
		{"a scenario with an act that is no operation id", head + "  - operator: {act: HUNTER2, body: {}}\n",
			"tyto roost check: scenarios/s1.yaml is not a valid scenario: an act that is not an operation id\n"},
		{"a scenario no machine runs, with an act the operator API lacks",
			head + "  - operator: {act: no-such-act, body: {a: HUNTER2}}\n",
			"tyto roost check: scenarios/s1.yaml step 0 is refused: names an act the operator API does not have, " +
				"a body it refuses, or a status it does not answer\n"},
		{"a scenario with a placeholder outside the set", head + "  - bundle: {bundle: \"{HUNTER2}\"}\n",
			"tyto roost check: scenarios/s1.yaml is not a valid scenario: a placeholder outside the closed set\n"},
		{"a scenario naming a role no family has", "apiVersion: tyto/v1\nkind: Scenario\nroles: [HUNTER2]\nsteps:\n" + step,
			"tyto roost check: scenarios/s1.yaml names a role no family has\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, stdout, stderr := check(t, c.body); code != 4 || stdout != "" || stderr != c.want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, c.want)
			}
		})
	}
}

func TestRoostCheckTools(t *testing.T) {
	const tool = "apiVersion: tyto/v1\nkind: Tool\nbuild:\n  steps: [[no-such-command-here, \"{install}/x\"]]\n  exe: x\n" +
		"run:\n  argv: [\"{auth}\", \"{args}\"]\n  auth: {basic: [--login-file, \"{login-file}\"]}\noutput: json\n"
	const scenario = "apiVersion: tyto/v1\nkind: Scenario\nsteps:\n  - client: {tool: t, auth: basic, args: [x]}\n"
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
		if code != 0 || stdout != "" || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and nothing", code, stdout, stderr)
		}
	})
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a tool with a field tyto does not know", map[string]string{"tools/t.yaml": tool + "HUNTER2: x\n"},
			"tyto roost check: tools/t.yaml has an unknown field\n"},
		{"a tool with a placeholder outside the set",
			map[string]string{"tools/t.yaml": strings.Replace(tool, "{args}", "{HUNTER2}", 1)},
			"tyto roost check: tools/t.yaml is not a valid tool: a placeholder outside the set or outside its place, or a " +
				"brace that is no placeholder\n"},
		{"a scenario that names a tool the roost lacks", map[string]string{"scenarios/s.yaml": scenario},
			"tyto roost check: scenarios/s.yaml names a tool the roost does not have\n"},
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

// roost check also holds each machine to the platform tree that models it and to its family's profile, as serve would at
// a node's start.
func TestRoostCheckModels(t *testing.T) {
	ran := func(dir string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		code = Main([]string{"roost", "check", dir}, &out, &errs)
		return code, out.String(), errs.String()
	}
	t.Run("tyto's own roost checks, exit 0 in silence", func(t *testing.T) {
		if code, stdout, stderr := ran(machines.Own(t)); code != 0 || stdout != "" || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and nothing", code, stdout, stderr)
		}
	})
	t.Run("a rule file holding a rule base also gives is a notice on stdout, exit 0", func(t *testing.T) {
		const want = "sanitizer/acme.yaml holds a rule that base also gives\n"
		file := "apiVersion: tyto/v1\nkind: SanitizerRules\nrevision: 1\n" +
			"properties:\n  - {property: SerialNumber, action: replace, class: name}\n"
		if code, stdout, stderr := ran(machines.Crafted(t, machines.Write("sanitizer/acme.yaml", file))); code != 0 ||
			stdout != want || stderr != "" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, want)
		}
	})
	t.Run("a machine its platform tree cannot model is refused, exit 4, naming the machine", func(t *testing.T) {
		const want = "tyto roost check: machines/stage.yaml is refused: the platform cannot model the capture\n"
		dir := machines.Crafted(t, machines.Replace("platforms/stage/hardware.yaml", "regions: [power, boot-progress]",
			"regions: [power]"))
		if code, stdout, stderr := ran(dir); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
	})
	t.Run("a join a tree cannot honour is refused, exit 4, naming the tree and not the machine", func(t *testing.T) {
		const want = "tyto roost check: platforms/relay is refused: a join's readiness needs a host that boots\n"
		dir := machines.Crafted(t, machines.Replace("platforms/relay/hardware.yaml", "regions: [power, boot-progress]",
			"regions: [power]"))
		if code, stdout, stderr := ran(dir); code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
	})
	t.Run("a hardware word the machine does not take is refused, saying which kind, quoting none of it", func(t *testing.T) {
		const hw, canary = "platforms/relay/hardware.yaml", "zq9canary"
		const refused = "tyto roost check: machines/relay.yaml is refused: the platform cannot model the capture: "
		for why, c := range map[string]struct{ old, new string }{
			"a parent event or action no statechart takes": {"standby: propagate, host-reset: propagate,",
				"standby: propagate, " + canary + ": propagate,"},
			"a firmware rule realised by no reset class": {"bios.fw: {realisedBy: host-reset}",
				"bios.fw: {realisedBy: " + canary + "}"},
			"a power constraint for no request a computer makes": {"for: power-on}", "for: " + canary + "}"},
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
		const want = "tyto roost check: profile: family plain.yaml is not a valid family: a negative connection cap\n"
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
		{"a refusal of usage exits as its kind", fmt.Errorf("roost: x %w", admission.Refuse(admission.KindPin, nil)), 2},
		{"a refusal of no known kind is internal", fmt.Errorf("roost: x %w", admission.Refuse("other", nil)), 5},
		{"a directory the caller must fix is a usage error", fmt.Errorf("roost: %w", roost.ErrNoDir), 2},
		{"anything else the roost refused is policy", errors.New("roost: a file is not valid"), 4},
		{"a check that failed of itself is internal", fmt.Errorf("x: %w", serve.ErrInternal), 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := exit.Code(roostExit(c.err)); got != c.want {
				t.Errorf("exit %d for %v, want %d", got, c.err, c.want)
			}
		})
	}
}

// A check that fails of itself ends the command as an internal error, in fixed words that quote nothing of the failure.
func TestRoostCheckInternal(t *testing.T) {
	was := checkRoost
	t.Cleanup(func() { checkRoost = was })
	checkRoost = func(string) ([]string, error) { return nil, serve.ErrInternal }
	var out, errs bytes.Buffer
	if code := Main([]string{"roost", "check", t.TempDir()}, &out, &errs); code != 5 || out.String() != "" ||
		errs.String() != "tyto roost check: internal error\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 5 and the fixed words", code, out.String(), errs.String())
	}
}
