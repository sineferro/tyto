// SPDX-License-Identifier: BSD-3-Clause

package main_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// release is the release binary, built once for the tests that read it in a directory TestMain removes.
var release struct {
	once     sync.Once
	dir, bin string
	out      []byte
	err      error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if release.dir != "" {
		_ = os.RemoveAll(release.dir)
	}
	os.Exit(code)
}

// releaseBin builds the binary as make dist does, once. A cold build takes minutes on a loaded runner, where it
// competes with every other test process, so it is bounded by the test binary's own deadline rather than a fixed bound,
// and not by the first caller's context, whose end would cancel it for the next.
func releaseBin(t *testing.T) string {
	t.Helper()
	release.once.Do(func() {
		ctx := context.Background()
		if d, ok := t.Deadline(); ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, d.Add(-10*time.Second))
			defer cancel()
		}
		if release.dir, release.err = os.MkdirTemp("", "tyto-release-"); release.err != nil {
			return
		}
		release.bin = filepath.Join(release.dir, "tyto")
		release.out, release.err = buildCmd(ctx, release.bin).CombinedOutput()
	})
	if release.err != nil {
		t.Fatalf("go build: %v\n%s", release.err, release.out)
	}
	return release.bin
}

// stamp is the version that the binary is built with.
const stamp = "v0.0.0-0a1b2c3"

// buildCmd is the build of the binary into bin, as make dist builds it, with tags added.
func buildCmd(ctx context.Context, bin string, tags ...string) *exec.Cmd {
	args := append([]string{"build", "-trimpath", "-ldflags", "-X main.stamped=" + stamp, "-o", bin}, tags...)
	cmd := exec.CommandContext(ctx, "go", append(args, ".")...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=readonly", "GOWORK=off")
	return cmd
}

const moduleList = "scripts/release-modules.txt"

// checked is what the check of a program to ship says of bin, which has to be of version and link the modules of list.
func checked(t *testing.T, list, bin, version string) (string, error) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "go", "tool", "release", "check", "--modules", list, bin, version).
		CombinedOutput()
	return string(out), err
}

// The binary to ship passes the check that its build makes: it links the modules of the list, no more and no fewer, and says
// its version. What the capture tools write names the roost in it.
func TestReleaseBinary(t *testing.T) {
	bin := releaseBin(t)
	has, err := os.ReadFile(moduleList)
	if err != nil {
		t.Fatal(err)
	}
	other := func(text string) string {
		file := filepath.Join(t.TempDir(), "modules.txt")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	const struck = "github.com/graph-gophers/graphql-go"
	short := strings.Replace(string(has), struck+"\n", "", 1)
	for _, c := range []struct{ name, list, version, says string }{
		{"as it is", moduleList, stamp, ""},
		{"another version", moduleList, "v0.0.0-3c2b1a0", "does not hold the version"},
		{"a module struck from the list", other(short), stamp, "links " + struck + ", which"},
		{"a line that is stale", other(string(has) + "example.org/gone\n"), stamp, "lists example.org/gone, which"},
	} {
		if out, err := checked(t, c.list, bin, c.version); (err == nil) != (c.says == "") || !strings.Contains(out, c.says) {
			t.Errorf("%s: %v\n%s", c.name, err, out)
		}
	}
	if out, err := exec.CommandContext(t.Context(), "scripts/check-mark.sh", bin).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// The release build links neither the scenario runner, nor any test code, of roost's module and libhootl's either, nor a client
// library that the harness alone uses, with the test hooks or without. The probe of a package that does link them proves the
// probe sees them.
func TestReleaseLinksNoTestCode(t *testing.T) {
	const mod = "github.com/sineferro/tyto/"
	linked := func(pkg string, tags ...string) (test, libs []string) {
		t.Helper()
		args := append([]string{"list", "-deps"}, tags...)
		out, err := exec.CommandContext(t.Context(), "go", append(args, pkg)...).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pkg, err)
		}
		for _, p := range strings.Fields(string(out)) {
			switch {
			case p == mod+"scenario" || strings.HasPrefix(p, mod+"scenario/") || strings.HasPrefix(p, mod+"testing/") ||
				strings.HasPrefix(p, "github.com/sineferro/roost/testing/") ||
				strings.HasPrefix(p, "github.com/sineferro/libhootl/") && strings.HasSuffix(p, "test"):
				test = append(test, p)
			case strings.HasPrefix(p, "github.com/stmcginnis/gofish") || strings.HasPrefix(p, "github.com/bmc-toolbox/"):
				libs = append(libs, p)
			}
		}
		return test, libs
	}
	if test, libs := linked("."); len(test) != 0 || len(libs) != 0 {
		t.Errorf("the release build links %v and %v", test, libs)
	}
	// The hooks build links the hooks themselves, and no client.
	if _, libs := linked(".", "-tags", "testhooks"); len(libs) != 0 {
		t.Errorf("the hooks build links %v", libs)
	}
	test, libs := linked("./testing/clients")
	if !slices.Contains(test, mod+"scenario") {
		t.Errorf("the probe missed the runner that the client harness links: %v", test)
	}
	if test, _ := linked("./internal/dev/gaterun"); !slices.Contains(test, "github.com/sineferro/roost/testing/machines") {
		t.Errorf("the probe missed the roost module's test support that the scenario runner's command links: %v", test)
	}
	if test, _ := linked("./testing/roostrun"); !slices.Contains(test, "github.com/sineferro/libhootl/net/rmcp/rmcptest") {
		t.Errorf("the probe missed libhootl's test support that the scenario runner links: %v", test)
	}
	if !slices.Contains(libs, "github.com/stmcginnis/gofish") {
		t.Errorf("the probe missed the Go client that the client harness links: %v", libs)
	}
}

// The release build reads the process environment in five places only: the command line entry, which hands it on as
// a list, the git runner, the emulator's and a host program's, which pass it to a child, and what tells how tyto ended, whose
// switches are of the environment alone. Everything else is given what it reads, so a variable no setting names is never read.
func TestReleaseReadsNoEnvironment(t *testing.T) {
	const org = "github.com/sineferro/"
	allowed := []string{"roost/internal/atrest", "roost/internal/record", "tyto/internal/command",
		"tyto/internal/qemu", "tyto/machine/software", "libhootl/process/watch"}
	reads := regexp.MustCompile(`\bos\.(Getenv|LookupEnv|Environ|ExpandEnv|Expand)\(|\bsyscall\.Getenv\(`)
	list := func(pkg string) []string {
		out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{.ImportPath}} {{.Dir}} {{.GoFiles}}",
			pkg).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pkg, err)
		}
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	var read []string
	for _, line := range list(".") {
		path, rest, _ := strings.Cut(line, " ")
		dir, files, _ := strings.Cut(rest, " [")
		if !strings.HasPrefix(path, org) || slices.Contains(allowed, strings.TrimPrefix(path, org)) {
			continue
		}
		for _, f := range strings.Fields(strings.TrimSuffix(files, "]")) {
			src, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				t.Fatal(err)
			}
			if reads.Match(src) {
				read = append(read, path+"/"+f)
			}
		}
	}
	if len(read) != 0 {
		t.Errorf("the release build reads the environment in %v", read)
	}
	if !slices.ContainsFunc(list("."), func(l string) bool { return strings.HasPrefix(l, org+"roost/internal/atrest ") }) {
		t.Error("the probe missed a package that is allowed to read it")
	}
}

// The release binary holds no test hook, and the build with the hooks does: what each package keeps a hook in, and the
// variables a package's own tests replace, are reachable from a test build alone.
func TestReleaseHasNoHook(t *testing.T) {
	nm := func(bin string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "go", "tool", "nm", bin).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	// The hooks build is the release build's flavour, so that it compiles only what the tag changes.
	bin := filepath.Join(t.TempDir(), "tyto")
	if out, err := buildCmd(t.Context(), bin, "-tags", "testhooks").CombinedOutput(); err != nil {
		t.Fatalf("go build -tags testhooks: %v\n%s", err, out)
	}
	if out, err := checked(t, moduleList, bin, stamp); err == nil || !strings.Contains(out, "built with the tags testhooks") {
		t.Errorf("the check of a binary to ship lets the hooks build pass: %v\n%s", err, out)
	}
	released, hooked := nm(releaseBin(t)), nm(bin)
	// A release build may hold a function of the same name, so only a data symbol is a variable that can be written.
	variable := func(syms, name string) bool {
		return regexp.MustCompile(`(?m) [BbDdRr] github\.com/sineferro/` + regexp.QuoteMeta(name) + `$`).MatchString(syms)
	}
	// One variable of each package that holds hooks: the hooks build holds every one, so that a name gone stale is seen.
	for _, name := range []string{
		"roost/capture.killing",
		"roost/internal/trace.granting", "roost/internal/record.flushing", "roost/sanitize.stepping",
		"roost/program/version.overridden",
		"roost/characterize.stepping", "tyto/compare.passing",
		"roost/start/quantity.bound", "tyto/node.crashing", "tyto/node/board.relaying", "tyto/view/https.heldHook",
	} {
		if variable(released, name) {
			t.Errorf("the release binary holds the variable %s", name)
		}
		if !variable(hooked, name) {
			t.Errorf("the hooks build lacks the variable %s, so the probe sees nothing", name)
		}
	}
	for _, name := range []string{
		"roost/format/machinefile.parse", "roost/characterize.decodeBody", "roost/characterize.maxRoostEntries",
		"roost/start/quantity.maxPlaces", "roost/start/quantity.maxTries",
		"roost/start/quantity.maxTotal", "roost/start/quantity.maxTotalBytes",
		"roost/start/quantity.literalIndex", "roost/start/importer.defaults",
		"roost/start/importer.maxRootLinks", "roost/start/importer.maxRootBytes",
		"roost/start/importer.toolBounds",
		"tyto/ingest/replica.draw",
		"tyto/emulated/probe.open", "tyto/emulated/probe.stopRun", "tyto/emulated/probe.askOver",
		"tyto/internal/command.probeRun", "tyto/internal/command.checkRoost",
	} {
		if variable(released, name) {
			t.Errorf("the release binary holds the variable %s", name)
		}
	}
	// The constant is in neither build.
	if !variable(hooked, "roost/characterize.decodeBody") {
		t.Error("the hooks build lacks the variable characterize.decodeBody, so the probe sees nothing")
	}
}

// The release binary plays the reaper of a host's program, which package software runs it as.
func TestReleaseReapsHostProgram(t *testing.T) {
	orders, guard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer orders.Close()
	defer guard.Close()
	cmd := exec.CommandContext(t.Context(), releaseBin(t), "--host-software-reaper", "/usr/bin/env")
	cmd.Env = []string{"RUN=by the reaper"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{orders, os.Stderr}
	if out, err := cmd.Output(); err != nil || string(out) != "RUN=by the reaper\n" {
		t.Errorf("the program wrote %q, and its reaper ended with %v", out, err)
	}
}
