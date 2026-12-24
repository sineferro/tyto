// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/testing/roostrun"
)

// base is a copy of the roostrun tests' hand-written roost.
func base(t *testing.T) string {
	return machines.WithLevels(t, filepath.Join("..", "..", "..", "testing", "roostrun", "testdata", "base"))
}

// gaterun runs the command with args, and gives its exit code and what it wrote.
func gaterun(t *testing.T, args ...string) (code int, out, errs string) {
	t.Helper()
	var o, e bytes.Buffer
	code = run(t.Context(), args, &o, &e)
	return code, o.String(), e.String()
}

type line struct {
	Scenario string `json:"scenario"`
	Machine  string `json:"machine"`
	Status   string `json:"status"`
	Why      string `json:"why"`
	Own      *bool  `json:"own"`
}

// digest is the content digest of the roost at dir.
func digest(t *testing.T, dir string) string {
	t.Helper()
	r, err := roostdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	d, err := r.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// header is the line a text run on the roost at dir begins with.
func header(t *testing.T, dir string) string {
	return "scenarios: roost " + digest(t, dir) + "\n"
}

// lines are the result lines of a JSON run's output on the roost at dir, which must end in the count of them and the
// roost's digest.
func lines(t *testing.T, dir, out string) []line {
	t.Helper()
	all := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if count := fmt.Sprintf(`{"results":%d,"roost":"%s"}`, len(all)-1, digest(t, dir)); all[len(all)-1] != count {
		t.Fatalf("the output ends %q, want %q", all[len(all)-1], count)
	}
	var got []line
	for _, l := range all[:len(all)-1] {
		var x line
		d := json.NewDecoder(strings.NewReader(l))
		d.DisallowUnknownFields()
		if err := d.Decode(&x); err != nil || d.More() {
			t.Fatalf("%q is not a result line: %v", l, err)
		}
		got = append(got, x)
	}
	return got
}

func TestJSON(t *testing.T) {
	dir := base(t)
	code, out, errs := gaterun(t, "-roost", dir, "-json", "holds", "wrong-value", "nosuch")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d with %q: a run with failures is still a run", code, errs)
	}
	got := lines(t, dir, out)
	if len(got) != 5 {
		t.Fatalf("%d lines, want 2 machines for each of two scenarios and one absent:\n%s", len(got), out)
	}
	if x := got[0]; x.Scenario != "holds" || x.Machine != "levels" || x.Status != "pass" || x.Own == nil {
		t.Errorf("first line %+v", x)
	}
	if x := got[2]; x.Scenario != "nosuch" || x.Status != "absent" || x.Machine != "" || x.Own != nil {
		t.Errorf("absent line %+v", x)
	}
	if x := got[3]; x.Scenario != "wrong-value" || x.Status != "fail" || x.Why == "" {
		t.Errorf("failing line %+v", x)
	}
}

func TestText(t *testing.T) {
	t.Run("a scenario that passed on no machine is exit 2", func(t *testing.T) {
		dir := base(t)
		code, out, _ := gaterun(t, "-roost", dir, "holds", "require-unmet")
		want := header(t, dir) + "scenarios: holds levels pass\nscenarios: holds replay pass\n" +
			"scenarios: require-unmet levels n/a: require (equals)\nscenarios: require-unmet replay n/a: require (equals)\n"
		if code != 2 || out != want+"scenarios: require-unmet passed on no machine\n" {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("a scenario that passes somewhere, and is n/a elsewhere, is clean", func(t *testing.T) {
		dir := base(t)
		code, out, _ := gaterun(t, "-roost", dir, "level")
		if code != 0 || out != header(t, dir)+"scenarios: level levels pass\nscenarios: level replay n/a: needs or roles\n" {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("a failure is exit 2, with its why", func(t *testing.T) {
		code, out, _ := gaterun(t, "-roost", base(t), "wrong-value")
		if code != 2 || !strings.Contains(out, "scenarios: wrong-value levels fail: step 0 request 0 check 0: equals\n") {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("a pending scenario is exit 2, though it failed nowhere", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		dir := base(t)
		code, out, _ := gaterun(t, "-roost", dir, "uses-redfishtool")
		want := header(t, dir) + "scenarios: uses-redfishtool levels pending: client unfetched\n" +
			"scenarios: uses-redfishtool replay n/a: needs or roles\n"
		if code != 2 || out != want {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
	t.Run("an absent scenario is exit 2", func(t *testing.T) {
		dir := base(t)
		code, out, _ := gaterun(t, "-roost", dir, "nosuch")
		if code != 2 || out != header(t, dir)+"scenarios: nosuch absent\n" {
			t.Errorf("exit %d, output\n%s", code, out)
		}
	})
}

func TestUsage(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"no roost", []string{"-json"}},
		{"a roost that is not there", []string{"-roost", filepath.Join(t.TempDir(), "nosuch")}},
		{"a roost that is not there, in JSON", []string{"-json", "-roost", filepath.Join(t.TempDir(), "nosuch")}},
		{"a name with a slash", []string{"-roost", base(t), "a/b"}},
		{"a name with a leading dot", []string{"-roost", base(t), ".hidden"}},
		{"an unknown flag", []string{"-roost", base(t), "-nosuch"}},
		{"a revision with a space", []string{"-roost", base(t), "-roost-revision", "HUNTER2 two"}},
		{"a revision past 128 bytes", []string{"-roost", base(t), "-roost-revision", strings.Repeat("r", 129)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errs := gaterun(t, c.args...)
			if code != 2 || out != "" || errs == "" {
				t.Errorf("exit %d with output %q and %q, want 2, none and a word on stderr", code, out, errs)
			}
			if c.args[0] == "-json" && len(c.args) == 1 && !strings.Contains(errs, "-roost") {
				t.Errorf("stderr %q does not name -roost", errs)
			}
		})
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestInternal(t *testing.T) {
	t.Run("results that cannot be written are exit 1", func(t *testing.T) {
		if code := run(t.Context(), []string{"-roost", base(t), "-json", "holds"}, failing{}, &bytes.Buffer{}); code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
	})
	t.Run("a run the context ends is exit 1, and its lines have no count", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var out bytes.Buffer
		if code := run(ctx, []string{"-roost", base(t), "-json", "holds"}, &out, &bytes.Buffer{}); code != 1 ||
			strings.Contains(out.String(), "results") {
			t.Errorf("exit %d with %q, want 1 and no count", code, out.String())
		}
	})
}

func TestProvenance(t *testing.T) {
	t.Run("T-ROOST-070", func(t *testing.T) {
		dir := base(t)
		first := digest(t, dir)
		for _, c := range []struct {
			name, revision, count, header string
		}{
			{"with no revision", "", `{"results":1,"roost":"` + first + `"}`, "scenarios: roost " + first},
			{"with a revision", "v1-2-gabc", `{"results":1,"roost":"` + first + `","revision":"v1-2-gabc"}`,
				"scenarios: roost " + first + " revision v1-2-gabc"},
		} {
			t.Run(c.name, func(t *testing.T) {
				args := []string{"-roost", dir}
				if c.revision != "" {
					args = append(args, "-roost-revision", c.revision)
				}
				code, out, _ := gaterun(t, append(args, "-json", "nosuch")...)
				if code != 0 || !strings.HasSuffix(out, "\n"+c.count+"\n") {
					t.Errorf("JSON: exit %d, output %q; want 0 and the count %s", code, out, c.count)
				}
				code, out, _ = gaterun(t, append(args, "nosuch")...)
				if code != 2 || out != c.header+"\nscenarios: nosuch absent\n" {
					t.Errorf("text: exit %d, output %q; want 2 and the header %s", code, out, c.header)
				}
			})
		}
		t.Run("the make targets label a roost from git only where it is a work tree of its own", func(t *testing.T) {
			makefile, err := filepath.Abs(filepath.Join("..", "..", "..", "Makefile"))
			if err != nil {
				t.Fatal(err)
			}
			label := func(t *testing.T, dir string) string {
				t.Helper()
				out, err := exec.Command("make", "-s", "-f", makefile, "--eval",
					"zzlabel: ; @echo '[$(call ROOST_REVISION,"+dir+")]'", "zzlabel").Output()
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(out))
			}
			own := filepath.Join(t.TempDir(), "own")
			if err := os.MkdirAll(filepath.Join(own, "inner"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(own, "roost.yaml"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			commit := []string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "commit", "-qm", "x"}
			for _, args := range [][]string{{"init", "-q"}, {"add", "."}, commit} {
				if err := exec.Command("git", append([]string{"-C", own}, args...)...).Run(); err != nil {
					t.Fatal(err)
				}
			}
			if got := label(t, own); !regexp.MustCompile(`^\[[0-9a-f]{40}\]$`).MatchString(got) {
				t.Errorf("a roost that is its own work tree is labelled %s, want its commit", got)
			}
			for _, dir := range []string{filepath.Join(own, "inner"), filepath.Join("..", "..", "..", "testing", "roost"),
				t.TempDir()} {
				if got := label(t, dir); got != "[]" {
					t.Errorf("%s is labelled %s, want none", dir, got)
				}
			}
		})
		t.Run("an edit between runs moves the digest", func(t *testing.T) {
			f, err := os.OpenFile(filepath.Join(dir, "scenarios", "holds.yaml"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString("# edited\n"); err != nil {
				t.Fatal(err)
			}
			f.Close()
			code, out, _ := gaterun(t, "-roost", dir, "nosuch")
			if code != 2 || out == "scenarios: roost "+first+"\nscenarios: nosuch absent\n" ||
				out != header(t, dir)+"scenarios: nosuch absent\n" {
				t.Errorf("exit %d, output %q; want 2 and a digest other than %s", code, out, first)
			}
		})
	})
}

func TestServedCaptures(t *testing.T) {
	t.Run("T-ROOST-075", func(t *testing.T) {
		const set = "platforms/levels/controllers/bmc/"
		dir := base(t)
		for file, edit := range map[string][2]string{"L1.yaml": {"captures: [{machine: levels}]", "captures: [{sanitized: lv1}]"},
			"L2.yaml": {"captures: [{machine: levels, on: [l2]}]", "captures: [{sanitized: lv2}]"}} {
			if err := machines.Replace(set+file, edit[0], edit[1])(dir); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []machines.Change{machines.Captured("levels", "lv1", "levels"),
			machines.CapturedOn("levels", "lv2", "levels", "l2")} {
			if err := c(dir); err != nil {
				t.Fatal(err)
			}
		}
		r, err := roostdir.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		lv2, err := r.CaptureDigest("lv2")
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		at := digest(t, dir)
		for _, c := range []struct {
			name      string
			scenarios []string
			count     string
			text      string
		}{
			{"a run names the captures its nodes served, a move's among them, and not those of the sets it started at",
				[]string{"level", "holds"}, `,"captures":[{"name":"lv2","digest":"` + lv2 + `"}]`,
				"scenarios: served lv2 " + lv2 + "\n"},
			{"a run whose nodes served their machines' files alone names none", []string{"holds"}, "", ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				code, out, _ := gaterun(t, append([]string{"-roost", dir, "-json"}, c.scenarios...)...)
				count := fmt.Sprintf(`{"results":%d,"roost":"%s"%s}`, 2*len(c.scenarios), at, c.count)
				if code != 0 || !strings.HasSuffix(out, "\n"+count+"\n") {
					t.Errorf("JSON: exit %d, output %q; want 0 and the count %s", code, out, count)
				}
				_, out, _ = gaterun(t, append([]string{"-roost", dir}, c.scenarios...)...)
				if !strings.HasSuffix(out, "\n"+c.text) || strings.Count(out, " served ") != strings.Count(c.text, " served ") {
					t.Errorf("text: output %q; want it to end in %q", out, c.text)
				}
			})
		}
		t.Run("a run that served more captures than a report may name is exit 1, with no count", func(t *testing.T) {
			was := roostrun.MaxCaptures
			t.Cleanup(func() { roostrun.MaxCaptures = was })
			roostrun.MaxCaptures = 1
			if code, out, _ := gaterun(t, "-roost", dir, "-json", "level"); code != 0 || !strings.Contains(out, `"results"`) {
				t.Errorf("at the bound: exit %d, output %q; want 0 and the count", code, out)
			}
			roostrun.MaxCaptures = 0
			code, out, errs := gaterun(t, "-roost", dir, "-json", "level")
			if code != 1 || strings.Contains(out, `"results"`) || !strings.Contains(errs, "captures") {
				t.Errorf("past it: exit %d, output %q, errors %q; want 1, no count and the reason", code, out, errs)
			}
		})
	})
}

// A run on a virtual machine needs the program of QEMU: one that is not named, or is not there, is refused before anything
// is booted, built or run.
func TestVM(t *testing.T) {
	t.Run("the program of the VM", func(t *testing.T) {
		dir := base(t)
		plain := filepath.Join(t.TempDir(), "plain")
		if err := os.WriteFile(plain, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, program := range map[string]string{
			"none named":                "",
			"a file that is not there":  filepath.Join(t.TempDir(), "qemu-system-nothing"),
			"a directory":               t.TempDir(),
			"a file that is not to run": plain,
		} {
			t.Run(name+" is a usage error that boots nothing", func(t *testing.T) {
				code, out, errs := gaterun(t, "-roost", dir, "-vm", program, "holds")
				if code != 2 || out != "" || !strings.Contains(errs, "gaterun: -vm ") {
					t.Errorf("exit %d, output %q, errors %q; want exit 2, nothing run, and the flag named", code, out, errs)
				}
			})
		}
	})
}

// A run is bounded in time where -timeout says: one that outlasts it ends as a run that could not go on, saying why.
func TestTimeout(t *testing.T) {
	dir := base(t)
	t.Run("a bound below zero is a usage error that runs nothing", func(t *testing.T) {
		code, out, errs := gaterun(t, "-roost", dir, "-timeout", "-1s", "holds")
		if code != 2 || out != "" || !strings.Contains(errs, "gaterun: -timeout ") {
			t.Errorf("exit %d, output %q, errors %q; want exit 2, nothing run, and the flag named", code, out, errs)
		}
	})
	t.Run("a run that outlasts its bound ends with exit 1, saying so", func(t *testing.T) {
		code, _, errs := gaterun(t, "-roost", dir, "-timeout", "1ns", "holds")
		if code != 1 || !strings.Contains(errs, "gaterun: the run outlasted -timeout") {
			t.Errorf("exit %d, errors %q; want exit 1 and the bound named", code, errs)
		}
	})
	t.Run("a run within its bound is as one with none", func(t *testing.T) {
		if code, _, errs := gaterun(t, "-roost", dir, "-timeout", "10m", "holds"); code != 0 {
			t.Errorf("exit %d, errors %q; want 0", code, errs)
		}
	})
}

// emulatedArgs are the flags of a run whose nodes emulate their BMC: a program and an image that are there, and a
// directory of settings holding the file settings and the overlay files over the roost.
func emulatedArgs(t *testing.T, settings string, overlay map[string]string) (args []string, qemu, image, setup string) {
	t.Helper()
	tmp := t.TempDir()
	qemu, image, setup = filepath.Join(tmp, "qemu"), filepath.Join(tmp, "image"), filepath.Join(tmp, "setup")
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(qemu, "#!/bin/sh\nexit 1\n", 0o700)
	write(image, "not a firmware", 0o600)
	write(filepath.Join(setup, "settings.yaml"), settings, 0o600)
	if err := os.MkdirAll(filepath.Join(setup, "roost"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range overlay {
		write(filepath.Join(setup, "roost", filepath.FromSlash(name)), body, 0o600)
	}
	return []string{"-emulate", qemu, "-image", image, "-emulation", setup}, qemu, image, setup
}

const settings = "user: root\npassword: firmware-password\nroles: {system: /redfish/v1/Systems/1}\n"

// testRoost is the repository's test roost, the one roost an emulated run takes.
var testRoost = filepath.Join("..", "..", "..", "testing", "roost")

func TestEmulate(t *testing.T) {
	recipe := map[string]string{"platforms/host/emulation/bmc.yaml": emutest.Recipe(strings.Repeat("0", 64))}
	t.Run("the settings' overlay gives the platform its emulation file, and the roost stays as it was", func(t *testing.T) {
		was := digest(t, testRoost)
		args, _, _, _ := emulatedArgs(t, settings, recipe)
		code, out, errs := gaterun(t, append(args, "-roost", testRoost, "connection-faults")...)
		if code != 2 || !strings.Contains(out, "scenarios: connection-faults host fail: run could not be made (node: other)\n") ||
			!strings.Contains(out, "scenarios: connection-faults levels n/a: no emulation\n") {
			t.Errorf("exit %d, output\n%s%s", code, out, errs)
		}
		if digest(t, testRoost) != was {
			t.Error("the run changed the roost")
		}
		image := fmt.Sprintf("%x", sha256.Sum256([]byte("not a firmware")))
		head, _, _ := strings.Cut(out, "\n")
		overlay := regexp.MustCompile(`^scenarios: roost (sha256:[0-9a-f]{64}) image sha256:` + image +
			` overlay (sha256:[0-9a-f]{64})$`).FindStringSubmatch(head)
		if overlay == nil || overlay[1] != was || overlay[2] == was {
			t.Errorf("the header %q names not the roost, the image and the copy the run served", head)
		}
	})
	t.Run("without an emulation file the machine is n/a", func(t *testing.T) {
		args, _, _, _ := emulatedArgs(t, settings, nil)
		code, out, errs := gaterun(t, append(args, "-roost", testRoost, "connection-faults")...)
		if code != 2 || !strings.Contains(out, "scenarios: connection-faults host n/a: no emulation\n") {
			t.Errorf("exit %d, output\n%s%s", code, out, errs)
		}
	})
	t.Run("a roost other than the test roost is refused, and nothing is copied", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		args, _, _, _ := emulatedArgs(t, settings, recipe)
		code, out, errs := gaterun(t, append(args, "-roost", base(t), "holds")...)
		if code != 2 || out != "" || !strings.Contains(errs, "only on tyto's test roost") {
			t.Errorf("exit %d with output %q and %q", code, out, errs)
		}
		if copies, _ := filepath.Glob(filepath.Join(tmp, copyPrefix+"*")); len(copies) != 0 {
			t.Errorf("the refused run left %v", copies)
		}
	})
	good := func() (string, []string, string, string, string) {
		args, qemu, image, setup := emulatedArgs(t, settings, nil)
		return base(t), args, qemu, image, setup
	}
	for name, c := range map[string]struct {
		args func() []string
		says string
	}{
		"the emulator alone": {func() []string {
			dir, _, qemu, _, _ := good()
			return []string{"-roost", dir, "-emulate", qemu}
		}, "are given together"},
		"an image and settings with no emulator": {func() []string {
			dir, _, _, image, setup := good()
			return []string{"-roost", dir, "-image", image, "-emulation", setup}
		}, "are given together"},
		"an image that is a directory": {func() []string {
			dir, args, _, image, _ := good()
			return append([]string{"-roost", dir}, append(args, "-image", filepath.Dir(image))...)
		}, "-image names the firmware image"},
		"no image": {func() []string {
			dir, _, qemu, _, setup := good()
			return []string{"-roost", dir, "-emulate", qemu, "-emulation", setup}
		}, "are given together"},
		"no settings": {func() []string {
			dir, _, qemu, image, _ := good()
			return []string{"-roost", dir, "-emulate", qemu, "-image", image}
		}, "are given together"},
		"an image with no emulator": {func() []string {
			dir, _, _, image, _ := good()
			return []string{"-roost", dir, "-image", image}
		}, "are given together"},
		"settings with no emulator": {func() []string {
			dir, _, _, _, setup := good()
			return []string{"-roost", dir, "-emulation", setup}
		}, "are given together"},
		"with a host in a VM": {func() []string {
			dir, args, qemu, _, _ := good()
			return append([]string{"-roost", dir, "-vm", qemu}, args...)
		}, "are given together"},
		"a program that cannot be run": {func() []string {
			dir, args, _, image, _ := good()
			return append([]string{"-roost", dir}, append(args, "-emulate", image)...)
		}, "-emulate names the program"},
		"an image that is not there": {func() []string {
			dir, args, _, image, _ := good()
			return append([]string{"-roost", dir}, append(args, "-image", image+".absent")...)
		}, "-image names the firmware image"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errs := gaterun(t, append(c.args(), "holds")...)
			if code != 2 || out != "" || !strings.Contains(errs, c.says) {
				t.Errorf("exit %d with output %q and %q", code, out, errs)
			}
		})
	}
	for name, c := range map[string]struct {
		settings string
		overlay  map[string]string
	}{
		"more than their bound":               {settings + "#" + strings.Repeat("x", 4<<10), nil},
		"an alias":                            {"user: &u root\npassword: *u\nroles: {system: /s}\n", nil},
		"no user":                             {"password: p\nroles: {system: /s}\n", nil},
		"no password":                         {"user: u\nroles: {system: /s}\n", nil},
		"no system role":                      {"user: u\npassword: p\nroles: {manager: /m}\n", nil},
		"an unknown field":                    {settings + "extra: 1\n", nil},
		"not YAML":                            {"{", nil},
		"an overlay over a file of the roost": {settings, map[string]string{"roost.yaml": "x"}},
	} {
		t.Run("settings with "+name+" are refused", func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			args, _, _, _ := emulatedArgs(t, c.settings, c.overlay)
			code, out, errs := gaterun(t, append(args, "-roost", testRoost, "connection-faults")...)
			want := errSettings.Error()
			if c.overlay != nil {
				want = "could not be copied"
			}
			if code != 2 || out != "" || !strings.Contains(errs, want) {
				t.Errorf("exit %d with output %q and %q", code, out, errs)
			}
			noCopy(t, tmp)
		})
	}
	t.Run("a machine over the roost that no set names is refused as a roost check refuses it", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		loose, err := os.ReadFile(filepath.Join(testRoost, "machines", "host-on.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		args, _, _, _ := emulatedArgs(t, settings, map[string]string{"machines/loose.yaml": string(loose)})
		code, out, errs := gaterun(t, append(args, "-roost", testRoost, "connection-faults")...)
		if code != 2 || out != "" || !strings.Contains(errs, "machines/loose.yaml "+roostdir.ErrUnreferenced.Error()) {
			t.Errorf("exit %d with output %q and %q", code, out, errs)
		}
		noCopy(t, tmp)
	})
	t.Run("a directory of settings with no settings.yaml is refused", func(t *testing.T) {
		args, _, _, setup := emulatedArgs(t, settings, nil)
		if err := os.Remove(filepath.Join(setup, "settings.yaml")); err != nil {
			t.Fatal(err)
		}
		code, out, errs := gaterun(t, append(args, "-roost", testRoost, "connection-faults")...)
		if code != 2 || out != "" || !strings.Contains(errs, errSettings.Error()) {
			t.Errorf("exit %d with output %q and %q", code, out, errs)
		}
	})
	t.Run("an image that cannot be read is refused, and nothing is left", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads any file")
		}
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		args, _, image, _ := emulatedArgs(t, settings, nil)
		if err := os.Chmod(image, 0); err != nil {
			t.Fatal(err)
		}
		code, out, errs := gaterun(t, append(args, "-roost", testRoost, "connection-faults")...)
		if code != 2 || out != "" || !strings.Contains(errs, "cannot be read") {
			t.Errorf("exit %d with output %q and %q", code, out, errs)
		}
		noCopy(t, tmp)
	})
	t.Run("the emulator is given the image, sandboxed where it can be", func(t *testing.T) {
		// Short, for the controller's directory is under it and holds the names of sockets.
		tmp, err := os.MkdirTemp("", "gr-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })
		t.Setenv("TMPDIR", tmp)
		file := map[string]string{"platforms/host/emulation/bmc.yaml": emutest.Recipe(
			fmt.Sprintf("%x", sha256.Sum256(emutest.Image())))}
		args, qemu, image, _ := emulatedArgs(t, settings, file)
		if err := os.WriteFile(image, emutest.Image(), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(qemu, []byte("#!/bin/sh\necho \"$@\" >>\"$0.ran\"\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, _, errs := gaterun(t, append(args, "-roost", testRoost, "connection-faults")...)
		got, err := os.ReadFile(qemu + ".ran")
		if err != nil {
			t.Fatalf("the program of -emulate was not run: %v\n%s", err, errs)
		}
		if runtime.GOOS == "linux" && !strings.Contains(string(got), "-sandbox") {
			t.Errorf("the emulator ran with %s", got)
		}
		noCopy(t, tmp)
	})
}

// noCopy requires that no copy of a roost is left under dir.
func noCopy(t *testing.T, dir string) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(dir, copyPrefix+"*")); len(left) != 0 {
		t.Errorf("the run left %v", left)
	}
}

// The settings of the repository's emulated scenarios give the SDK image's recipe to a platform of the test roost.
func TestRepoEmulation(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	served, err := machines.Prepare(testRoost)
	if err != nil {
		t.Fatal(err)
	}
	composed, emu, err := emulationOf(t.Context(), t.TempDir(), served, filepath.Join(root, "testing", "emulation"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(composed)
	r, err := roostdir.Open(composed)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	o, err := r.Machine("host")
	if err != nil {
		t.Fatal(err)
	}
	rs, err := admission.Resolve(r, admission.For(roostdir.Launch{Tree: o.Platform, Bundle: "b1", Machine: "host"}))
	if err != nil {
		t.Fatal(err)
	}
	file := rs.Platform().Emulation["bmc"]
	if file == nil || emu.User == "" || emu.Roles["system"] == "" {
		t.Fatalf("the platform has the file %v, and the settings are %+v", file, emu)
	}
	sdk, err := os.ReadFile(filepath.Join(root, "emulated", "testdata", "sdk.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	recipe, ok := file.For("L1")
	if !ok || len(recipe.Images) != 1 || !strings.Contains(string(sdk), recipe.Images[0].SHA256) {
		t.Errorf("the recipe is not the SDK image's: %+v", recipe)
	}
}

// The repository's test roost has a host that is on, which the requires of the IPMI scenarios that run on an emulated BMC
// take, and differs from the roost's host in nothing else.
func TestRepoEmulationHostOn(t *testing.T) {
	setup := filepath.Join("..", "..", "..", "testing", "emulation")
	t.Run("the IPMI requires hold on it and not on the host that is off", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		args, _, _, _ := emulatedArgs(t, settings, nil)
		args[len(args)-1] = setup
		_, out, errs := gaterun(t, append(args, "-roost", testRoost, "ipmi-power", "ipmi-boot")...)
		for _, name := range []string{"ipmi-power", "ipmi-boot"} {
			// The image is not the SDK's, so a node that a require let through cannot be made.
			if !strings.Contains(out, "scenarios: "+name+" host-on fail: run could not be made (node: other)\n") ||
				!strings.Contains(out, "scenarios: "+name+" host n/a: require (equals)\n") {
				t.Errorf("output\n%s%s", out, errs)
			}
		}
	})
	t.Run("it is the host with its computer on", func(t *testing.T) {
		read := func(path string) string {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			_, body, _ := strings.Cut(string(data), "\napiVersion:")
			return body
		}
		want := read(filepath.Join(testRoost, "machines", "host.yaml"))
		for off, on := range map[string]string{`PowerState: "Off"`: `PowerState: "On"`,
			"BootProgress: {LastState: None}": "BootProgress: {LastState: OSRunning}"} {
			want = strings.Replace(want, off, on, 1)
		}
		if got := read(filepath.Join(testRoost, "machines", "host-on.yaml")); got != want || got == "" {
			t.Error("host-on.yaml and host.yaml differ in more than the power state and the boot progress")
		}
	})
}

// The copy of an emulated run is named by its process, and a copy whose process has ended is removed at the next run.
func TestEmulationCopy(t *testing.T) {
	parent := t.TempDir()
	served, err := machines.Prepare(testRoost)
	if err != nil {
		t.Fatal(err)
	}
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(parent, fmt.Sprintf("%s%d-x", copyPrefix, ended.Process.Pid))
	live := filepath.Join(parent, fmt.Sprintf("%s%d-y", copyPrefix, os.Getpid()))
	other := filepath.Join(parent, fmt.Sprintf("unrelated-%d", ended.Process.Pid))
	// A process this one may not signal, such as another user's, has not ended.
	others := filepath.Join(parent, copyPrefix+"1-z")
	for _, d := range []string{stale, live, other, others} {
		if err := os.MkdirAll(filepath.Join(d, "machines"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, _, setup := func() (a, b, c string) { _, a, b, c = emulatedArgs(t, settings, nil); return }()
	composed, emu, err := emulationOf(t.Context(), parent, served, setup)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%s%d-", copyPrefix, os.Getpid()); filepath.Dir(composed) != parent ||
		!strings.HasPrefix(filepath.Base(composed), want) {
		t.Errorf("the copy is %s, want one under %s named %s...", composed, parent, want)
	}
	if emu.User != "root" || emu.Password != "firmware-password" || emu.Roles["system"] != "/redfish/v1/Systems/1" {
		t.Errorf("the settings were read as %+v", emu)
	}
	for d, want := range map[string]bool{stale: false, live: true, other: true, others: true} {
		if _, err := os.Stat(d); (err == nil) != want {
			t.Errorf("%s stands = %v, want %v", filepath.Base(d), err == nil, want)
		}
	}
}
