// SPDX-License-Identifier: BSD-3-Clause

package main_test

import (
	"bufio"
	"context"
	"debug/buildinfo"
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

// releaseBin builds the binary as the build workflow does, once. A cold build takes minutes on a loaded runner, where it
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

// buildCmd is the build of the binary into bin, as the build workflow builds it, with tags added.
func buildCmd(ctx context.Context, bin string, tags ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", append(append([]string{"build", "-trimpath"}, tags...), "-o", bin, ".")...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=readonly", "GOWORK=off")
	return cmd
}

// allowedModules reads the release binary's module allowlist: one path per line, # for comments.
func allowedModules(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(filepath.Join("scripts", "release-modules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		if l := strings.TrimSpace(s.Text()); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// offList are the modules the build information of bin names that allow does not.
func offList(t *testing.T, bin string, allow []string) []string {
	t.Helper()
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range info.Deps {
		if !slices.Contains(allow, m.Path) {
			out = append(out, m.Path)
		}
		if m.Replace != nil {
			out = append(out, m.Path+" (replaced)")
		}
	}
	return out
}

func TestReleaseModules(t *testing.T) {
	bin := releaseBin(t)
	allow := allowedModules(t)
	if off := offList(t, bin, allow); len(off) != 0 {
		t.Errorf("the release binary links modules off the allowlist: %v", off)
	}
	if off := offList(t, bin, allow[1:]); len(off) != 1 || off[0] != allow[0] {
		t.Errorf("a module struck from the allowlist not caught: %v", off)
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

// The release build reads the process environment in four places only: the command line entry, which hands it on as
// a list, and the git runner, the emulator's and a host program's, which pass it to a child. Everything else is given what
// it reads, so a variable no setting names is never read.
func TestReleaseReadsNoEnvironment(t *testing.T) {
	const org = "github.com/sineferro/"
	allowed := []string{"roost/internal/atrest", "tyto/internal/command", "tyto/internal/qemu", "tyto/machine/software"}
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
	if out, err := exec.CommandContext(t.Context(), "scripts/check-release-binary.sh", bin).CombinedOutput(); err == nil ||
		!strings.Contains(string(out), "built with the tags testhooks") {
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
