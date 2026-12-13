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

// The release build links neither the scenario runner, nor any test code, nor a client library that the harness alone
// uses, with the test hooks or without. The probe of a package that does link them proves the probe sees them.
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
			case p == mod+"scenario" || strings.HasPrefix(p, mod+"scenario/") || strings.HasPrefix(p, mod+"testing/"):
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
	if !slices.Contains(libs, "github.com/stmcginnis/gofish") {
		t.Errorf("the probe missed the Go client that the client harness links: %v", libs)
	}
}

// The release build reads the process environment in two places only: the command line entry, which hands it on as a
// list, and the git runner, which passes it to a child. Everything else is given what it reads, so a variable no
// setting names is never read.
func TestReleaseReadsNoEnvironment(t *testing.T) {
	const mod = "github.com/sineferro/tyto/"
	allowed := []string{"internal/atrest", "internal/cli/command"}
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
		if !strings.HasPrefix(path, mod) || slices.Contains(allowed, strings.TrimPrefix(path, mod)) {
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
	if !slices.ContainsFunc(list("."), func(l string) bool { return strings.HasPrefix(l, mod+"internal/atrest ") }) {
		t.Error("the probe missed a package that is allowed to read it")
	}
}

// The release binary holds no test hook, and the build with the hooks does: the hook that forces a node's start to be
// refused and the slot a test panics a node's units through are reachable from a test build alone.
func TestReleaseHasNoNodeHook(t *testing.T) {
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
	released, hooked := nm(releaseBin(t)), nm(bin)
	for _, symbol := range []string{"github.com/sineferro/tyto/testing/hooks.NodeStart",
		"github.com/sineferro/tyto/node.crashing"} {
		if strings.Contains(released, symbol) {
			t.Errorf("the release binary holds %s", symbol)
		}
		if !strings.Contains(hooked, symbol) {
			t.Errorf("the hooks build lacks %s, so the probe sees nothing", symbol)
		}
	}
}
