// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/clients"
)

// built is a tool built by shell steps: one that counts its builds, and copies the script it is given.
const built = `apiVersion: roost/v1
kind: Tool
build:
  steps:
    - [sh, -c, 'echo b >> "$1"', sh, "{install}/builds"]
    - [cp, "{src}/tool.sh", "{install}/tool"]
  exe: tool
  timeout: 1m
run:
  argv: ["{args}", "{auth}"]
  auth: {basic: [--login-file, "{login-file}"]}
output: text
`

// counter is the step of built that counts its builds, which the tests swap for another.
const counter = `'echo b >> "$1"', sh, "{install}/builds"`

const script = "#!/bin/sh\necho hello\n"

// installFrom installs the tool called name that the roost at dir holds.
func installFrom(dir, name, cache string) (clients.Tool, error) {
	return clients.InstallTool(context.Background(), dir, name, cache)
}

var cacheKey = regexp.MustCompile(`^[0-9a-f]{32}$`)

// cached lists what the cache holds: the keys of its builds, and anything else, which a build must not leave.
func cached(t testing.TB, cache string) (keys, other []string) {
	t.Helper()
	es, err := os.ReadDir(cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if strings.HasSuffix(e.Name(), ".lock") {
			continue
		}
		if cacheKey.MatchString(e.Name()) {
			keys = append(keys, e.Name())
		} else {
			other = append(other, e.Name())
		}
	}
	return keys, other
}

// builds is how many times the build in cache/key ran.
func builds(t testing.TB, cache, key string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(cache, key, "install", "builds"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "b\n")
}

func TestToolBuildCache(t *testing.T) {
	src := map[string]string{"tool.sh": script, "sub/data.txt": "one"}
	dir, cache := makeRoost(t, "probe", built, src), filepath.Join(t.TempDir(), "cache")
	first, err := installFrom(dir, "probe", cache)
	if err != nil {
		t.Fatal(err)
	}
	ran, err := first.Run(context.Background(), basic, "x")
	if err != nil || string(ran.Out) != "hello\n" || ran.Exit != 0 {
		t.Fatalf("Run = %+v, %v", ran, err)
	}
	keys, other := cached(t, cache)
	if len(keys) != 1 || len(other) != 0 || builds(t, cache, keys[0]) != 1 {
		t.Fatalf("after one build: keys %v, other %v", keys, other)
	}
	if fi, err := os.Stat(filepath.Join(cache, keys[0], "install", "tool")); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("the installed tool: %v, %v", fi, err)
	}

	t.Run("the same inputs hit", func(t *testing.T) {
		again, err := installFrom(dir, "probe", cache)
		if err != nil {
			t.Fatal(err)
		}
		if ran, err := again.Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "hello\n" {
			t.Fatalf("Run = %+v, %v", ran, err)
		}
		if k, o := cached(t, cache); len(k) != 1 || len(o) != 0 || builds(t, cache, k[0]) != 1 {
			t.Fatalf("a hit rebuilt: keys %v, other %v", k, o)
		}
	})

	for _, tc := range []struct {
		name  string
		write func()
	}{
		{"one changed source byte", func() { writeTool(t, dir, "probe", built, map[string]string{"sub/data.txt": "two"}) }},
		{"a changed tool file", func() {
			writeTool(t, dir, "probe", strings.Replace(built, "timeout: 1m", "timeout: 2m", 1), nil)
		}},
		{"a new source file", func() { writeTool(t, dir, "probe", built, map[string]string{"sub/new.txt": ""}) }},
		{"a source file made executable", func() {
			if err := os.Chmod(filepath.Join(dir, "tools", "probe", "sub", "new.txt"), 0o750); err != nil {
				t.Fatal(err)
			}
		}},
		{"a source file moved so its bytes and its name read alike", func() {
			if err := os.Rename(filepath.Join(dir, "tools", "probe", "sub", "new.txt"),
				filepath.Join(dir, "tools", "probe", "sub", "new2.txt")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name+" rebuilds", func(t *testing.T) {
			before, _ := cached(t, cache)
			tc.write()
			if _, err := installFrom(dir, "probe", cache); err != nil {
				t.Fatal(err)
			}
			after, other := cached(t, cache)
			if len(after) != len(before)+1 || len(other) != 0 {
				t.Fatalf("keys %v before, %v after, other %v", before, after, other)
			}
		})
	}
}

func TestToolBuildKeyIsUnambiguous(t *testing.T) {
	for _, tc := range []struct {
		name       string
		docA, docB string
		srcA, srcB map[string]string
	}{
		{"the end of the tool file and the start of a path", built, built + "#",
			map[string]string{"tool.sh": script, "#a": ""}, map[string]string{"tool.sh": script, "a": ""}},
		{"a file's end and the next file", built, built,
			map[string]string{"tool.sh": script, "a": "b", "c": ""}, map[string]string{"tool.sh": script, "a": "b\x01c\x01\x00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := filepath.Join(t.TempDir(), "cache")
			for _, side := range []struct {
				doc string
				src map[string]string
			}{{tc.docA, tc.srcA}, {tc.docB, tc.srcB}} {
				if _, err := installFrom(makeRoost(t, "probe", side.doc, side.src), "probe", cache); err != nil {
					t.Fatal(err)
				}
			}
			if k, _ := cached(t, cache); len(k) != 2 {
				t.Fatalf("inputs that read alike share a key: %v", k)
			}
		})
	}
}

func TestToolBuildFailures(t *testing.T) {
	failing := strings.Replace(built, counter, `'echo BUILD-OUTPUT-MARKER; echo BUILD-ERR-MARKER >&2; exit 1', sh`, 1)
	for _, tc := range []struct {
		name string
		doc  string
		src  map[string]string
		want error
	}{
		{"a failing step", failing, map[string]string{"tool.sh": script}, clients.ErrToolBuild},
		{"an executable that is no executable", strings.Replace(built, "{src}/tool.sh", "{src}/plain.txt", 1),
			map[string]string{"tool.sh": script, "plain.txt": script}, clients.ErrToolNoExe},
		{"a step past the build timeout", strings.Replace(strings.Replace(built, counter, `'sleep 60', sh`, 1),
			"timeout: 1m", "timeout: 300ms", 1), map[string]string{"tool.sh": script}, clients.ErrToolBuild},
		{"no executable made", strings.Replace(built, "exe: tool", "exe: other", 1), map[string]string{"tool.sh": script},
			clients.ErrToolNoExe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cache := makeRoost(t, "probe", tc.doc, tc.src), filepath.Join(t.TempDir(), "cache")
			_, err := installFrom(dir, "probe", cache)
			if !errors.Is(err, tc.want) {
				t.Fatalf("InstallTool = %v, want %v", err, tc.want)
			}
			if !strings.Contains(err.Error(), `"probe"`) || strings.Contains(err.Error(), "MARKER") {
				t.Errorf("the error does not name the tool, or holds build output: %v", err)
			}
			if k, o := cached(t, cache); len(k) != 0 || len(o) != 0 {
				if len(o) != 1 || !strings.HasSuffix(o[0], ".build.log") || len(k) != 0 {
					t.Errorf("the cache holds %v and %v", k, o)
				}
			}
		})
	}
}

func TestToolBuildEndedByTheCaller(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	// the step opens the gate, which tells the test it is under way, and then waits for good
	blocked := strings.Replace(built, counter, `'echo > "$1"; exec sleep 3600', sh, "`+gate+`"`, 1)
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		mid  bool
		want error
	}{
		{"cancelled before", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, false, context.Canceled},
		{"cancelled during the build", func() (context.Context, context.CancelFunc) {
			return context.WithCancel(context.Background())
		}, true, context.Canceled},
		{"past the caller's deadline", func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Unix(0, 0))
		}, false, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := makeRoost(t, "probe", blocked, map[string]string{"tool.sh": script})
			cache := filepath.Join(t.TempDir(), "cache")
			ctx, cancel := tc.ctx()
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := clients.InstallTool(ctx, dir, "probe", cache)
				done <- err
			}()
			if tc.mid {
				f, err := os.Open(gate)
				if err != nil {
					t.Fatal(err)
				}
				f.Close()
				cancel()
			}
			var err error
			select {
			case err = <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("the install never ended")
			}
			if !errors.Is(err, tc.want) || errors.Is(err, clients.ErrToolBuild) {
				t.Fatalf("InstallTool = %v, want %v", err, tc.want)
			}
			if k, o := cached(t, cache); len(k) != 0 || len(o) != 0 {
				t.Errorf("the cache holds %v and %v", k, o)
			}
		})
	}
}

func TestToolBuildLogIsKept(t *testing.T) {
	for _, tc := range []struct {
		name, step string
		size       int
	}{
		{"within its bound", `'echo BUILD-OUTPUT-MARKER >&2; exit 1', sh`, len("BUILD-OUTPUT-MARKER\n")},
		{"cut at its bound", `'echo BUILD-OUTPUT-MARKER >&2; head -c 5000000 /dev/zero; exit 1', sh`, 4 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := strings.Replace(built, counter, tc.step, 1)
			dir, cache := makeRoost(t, "probe", doc, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
			_, buildErr := installFrom(dir, "probe", cache)
			if !errors.Is(buildErr, clients.ErrToolBuild) {
				t.Fatal(buildErr)
			}
			_, other := cached(t, cache)
			if len(other) != 1 {
				t.Fatalf("the cache holds %v", other)
			}
			log, err := os.ReadFile(filepath.Join(cache, other[0]))
			if err != nil || !strings.HasPrefix(string(log), "BUILD-OUTPUT-MARKER\n") || len(log) != tc.size {
				t.Fatalf("the log holds %d bytes, %v", len(log), err)
			}
			if !strings.Contains(buildErr.Error(), other[0]) {
				t.Errorf("the error does not name the log %s: %v", other[0], buildErr)
			}
		})
	}
}

func TestToolBuildEnvironment(t *testing.T) {
	doc := strings.Replace(built, counter, `'env > "$1"; echo b >> "$1"', sh, "{install}/builds"`, 1)
	dir, cache := makeRoost(t, "probe", doc, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
	for _, kv := range [][2]string{{"TYTO_ROOST", "a"}, {"TYTO_KEY", "b"}, {"TYTO_USER", "c"}, {"TYTO_PASSWORD", "d"},
		{"TYTO_ADMIN_TOKEN", "e"}, {"TYTO_ADMIN_READ_TOKEN", "g"}, {"TYTO_TEST_ANYTHING", "f"}, {"ROOST_ROOST", "a"},
		{"ROOST_KEY", "b"}, {"ROOST_USER", "c"}, {"ROOST_PASSWORD", "d"}, {"GOWORK", "/no/go.work"},
		{"TYTO_OTHER", "kept"}, {"SITE_PROXY", "kept"}} {
		t.Setenv(kv[0], kv[1])
	}
	if _, err := installFrom(dir, "probe", cache); err != nil {
		t.Fatal(err)
	}
	keys, _ := cached(t, cache)
	b, err := os.ReadFile(filepath.Join(cache, keys[0], "install", "builds"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	for _, gone := range []string{"TYTO_ROOST=", "TYTO_KEY=", "TYTO_USER=", "TYTO_PASSWORD=", "TYTO_ADMIN_TOKEN=",
		"TYTO_ADMIN_READ_TOKEN=", "TYTO_TEST_ANYTHING=", "ROOST_ROOST=", "ROOST_KEY=", "ROOST_USER=", "ROOST_PASSWORD=",
		"GOWORK=/no/go.work"} {
		if contains(lines, gone) {
			t.Errorf("the build saw %s", gone)
		}
	}
	for _, kept := range []string{"TYTO_OTHER=kept", "SITE_PROXY=kept", "PATH=", "GOWORK=off"} {
		if !contains(lines, kept) {
			t.Errorf("the build lacks %s", kept)
		}
	}
}

func TestToolBuildSources(t *testing.T) {
	for _, tc := range []struct {
		name  string
		make  func(dir string) error
		fails bool
	}{
		{"a link is refused", func(dir string) error { return os.Symlink("/etc/hostname", filepath.Join(dir, "link")) }, true},
		{"a FIFO is refused", func(dir string) error { return syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600) }, true},
		{"files at the entry bound", func(dir string) error { return files(dir, 8191) }, false},
		{"files past the entry bound", func(dir string) error { return files(dir, 8192) }, true},
		{"directories at the depth bound", func(dir string) error { return nest(dir, 32) }, false},
		{"directories past the depth bound", func(dir string) error { return nest(dir, 33) }, true},
		{"files at the byte bound", func(dir string) error { return grow(dir, 64<<20) }, false},
		{"files past the byte bound", func(dir string) error { return grow(dir, 64<<20+1) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cache := makeRoost(t, "probe", built, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
			if err := tc.make(filepath.Join(dir, "tools", "probe")); err != nil {
				t.Fatal(err)
			}
			_, err := installFrom(dir, "probe", cache)
			if tc.fails != errors.Is(err, clients.ErrToolSource) || !tc.fails && err != nil {
				t.Fatalf("InstallTool = %v, want a refusal: %v", err, tc.fails)
			}
		})
	}
	t.Run("a named source directory the roost lacks is refused", func(t *testing.T) {
		dir := makeRoost(t, "probe", strings.Replace(built, "build:\n", "build:\n  src: nowhere\n", 1), nil)
		if _, err := installFrom(dir, "probe", t.TempDir()); !errors.Is(err, clients.ErrToolSource) {
			t.Fatalf("InstallTool = %v, want %v", err, clients.ErrToolSource)
		}
	})
	t.Run("a source directory by name is copied", func(t *testing.T) {
		doc := strings.Replace(built, "build:\n", "build:\n  src: shared\n", 1)
		dir := makeRoost(t, "probe", doc, nil)
		if err := os.MkdirAll(filepath.Join(dir, "tools", "shared"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tools", "shared", "tool.sh"), []byte(script), 0o750); err != nil {
			t.Fatal(err)
		}
		tool, err := installFrom(dir, "probe", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if ran, err := tool.Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "hello\n" {
			t.Fatalf("Run = %+v, %v", ran, err)
		}
	})
	t.Run("a build without sources gets an empty directory", func(t *testing.T) {
		doc := strings.Replace(built, `[cp, "{src}/tool.sh", "{install}/tool"]`, `[sh, -c,
			'test -z "$(ls -A)" && printf "#!/bin/sh\necho empty\n" > "$1" && chmod 700 "$1"', sh, "{install}/tool"]`, 1)
		tool, err := installFrom(makeRoost(t, "probe", doc, nil), "probe", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if ran, err := tool.Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "empty\n" {
			t.Fatalf("Run = %+v, %v", ran, err)
		}
	})
}

func TestToolFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		want error
	}{
		{"at its bound", 64 << 10, nil},
		{"past its bound", 64<<10 + 1, clients.ErrToolSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := built + "#" + strings.Repeat("x", tc.size-len(built)-2) + "\n"
			dir := makeRoost(t, "probe", doc, map[string]string{"tool.sh": script})
			if _, err := installFrom(dir, "probe", t.TempDir()); !errors.Is(err, tc.want) || tc.want == nil && err != nil {
				t.Fatalf("InstallTool = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("a tool the roost lacks", func(t *testing.T) {
		dir := makeRoost(t, "probe", built, map[string]string{"tool.sh": script})
		if _, err := installFrom(dir, "other", t.TempDir()); !errors.Is(err, clients.ErrToolFile) {
			t.Fatalf("InstallTool = %v, want %v", err, clients.ErrToolFile)
		}
	})
	t.Run("a tool file that is no valid tool", func(t *testing.T) {
		dir := makeRoost(t, "probe", strings.Replace(built, "kind: Tool", "kind: Machine", 1), nil)
		if _, err := installFrom(dir, "probe", t.TempDir()); !errors.Is(err, clients.ErrToolFile) {
			t.Fatalf("InstallTool = %v, want %v", err, clients.ErrToolFile)
		}
	})
	t.Run("a name outside the tools", func(t *testing.T) {
		dir := makeRoost(t, "probe", built, map[string]string{"tool.sh": script})
		if _, err := installFrom(dir, "../tools/probe", t.TempDir()); !errors.Is(err, clients.ErrToolFile) {
			t.Fatalf("InstallTool = %v, want %v", err, clients.ErrToolFile)
		}
	})
}

func TestToolBuildWithGo(t *testing.T) {
	src := map[string]string{
		"go.mod":  "module built\n\ngo 1.27\n",
		"main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"built by go\") }\n",
	}
	doc := strings.Replace(built, `- [sh, -c, 'echo b >> "$1"', sh, "{install}/builds"]
    - [cp, "{src}/tool.sh", "{install}/tool"]`, `- [go, build, -trimpath, -o, "{install}/tool", .]`, 1)
	dir, cache := makeRoost(t, "probe", doc, src), filepath.Join(t.TempDir(), "cache")
	if err := os.WriteFile(filepath.Join(filepath.Dir(cache), "go.work"), []byte("go 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool, err := installFrom(dir, "probe", cache)
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := tool.Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "built by go\n" {
		t.Fatalf("Run = %+v, %v", ran, err)
	}
}

func TestToolBuildRace(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	// the first build tells the test it is under way, then waits on the gate until the test has started the second
	// install and closes the gate
	doc := strings.Replace(built, counter, `'echo > "$2"; cat "$2" > /dev/null; echo b >> "$1"', sh, "{install}/builds", "`+
		gate+`"`, 1)
	dir, cache := makeRoost(t, "probe", doc, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	tools := make([]clients.Tool, 2)
	wg.Go(func() { tools[0], errs[0] = installFrom(dir, "probe", cache) })
	in, err := os.Open(gate)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, in)
	in.Close()
	wg.Go(func() { tools[1], errs[1] = installFrom(dir, "probe", cache) })
	out, err := os.OpenFile(gate, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	out.Close()
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if ran, err := tools[i].Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "hello\n" {
			t.Fatalf("Run = %+v, %v", ran, err)
		}
	}
	if k, o := cached(t, cache); len(k) != 1 || len(o) != 0 || builds(t, cache, k[0]) != 1 {
		t.Fatalf("the cache holds %v and %v", k, o)
	}
}

func TestToolBuildInstallPath(t *testing.T) {
	// the tool the build makes runs another by the absolute path the build was given for its install
	doc := strings.Replace(built, `[cp, "{src}/tool.sh", "{install}/tool"]`, `[sh, -c, 'cp tool.sh "$1/real" && `+
		`printf "#!/bin/sh\nexec %s/real\n" "$1" > "$1/tool" && chmod 700 "$1/tool"', sh, "{install}"]`, 1)
	dir, cache := makeRoost(t, "probe", doc, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
	for _, what := range []string{"built", "from the cache"} {
		tool, err := installFrom(dir, "probe", cache)
		if err != nil {
			t.Fatal(err)
		}
		if ran, err := tool.Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "hello\n" {
			t.Fatalf("%s: Run = %+v, %v", what, ran, err)
		}
	}
	if k, _ := cached(t, cache); len(k) != 1 || builds(t, cache, k[0]) != 1 {
		t.Fatalf("keys %v", k)
	}
}

func TestToolBuildInterrupted(t *testing.T) {
	dir, cache := makeRoost(t, "probe", built, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
	if _, err := installFrom(dir, "probe", cache); err != nil {
		t.Fatal(err)
	}
	k, _ := cached(t, cache)
	entry := filepath.Join(cache, k[0])
	t.Run("a complete entry is used", func(t *testing.T) {
		tool, err := installFrom(dir, "probe", cache)
		if err != nil {
			t.Fatal(err)
		}
		if ran, err := tool.Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "hello\n" ||
			builds(t, cache, k[0]) != 1 {
			t.Fatalf("Run = %+v, %v", ran, err)
		}
	})
	t.Run("an entry without its stamp is built again, and never used", func(t *testing.T) {
		if err := os.Remove(filepath.Join(entry, "complete")); err != nil {
			t.Fatal(err)
		}
		//nolint:gosec // the test's own script, as an interrupted build might leave it
		if err := os.WriteFile(filepath.Join(entry, "install", "tool"), []byte("#!/bin/sh\necho STALE\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		tool, err := installFrom(dir, "probe", cache)
		if err != nil {
			t.Fatal(err)
		}
		if ran, err := tool.Run(context.Background(), basic, "x"); err != nil || string(ran.Out) != "hello\n" {
			t.Fatalf("Run = %+v, %v", ran, err)
		}
		if n := builds(t, cache, k[0]); n != 1 {
			t.Errorf("the rebuilt entry counts %d builds, want a fresh one", n)
		}
		if _, err := os.Stat(filepath.Join(entry, "complete")); err != nil {
			t.Errorf("the rebuilt entry has no stamp: %v", err)
		}
	})
}

func TestToolBuildEntry(t *testing.T) {
	// the step leaves a directory in the sources that its owner can neither read nor change
	doc := strings.Replace(built, counter, `'mkdir -p ro/in && touch ro/in/f && chmod 500 ro/in && chmod 0 ro', sh`, 1)
	dir, cache := makeRoost(t, "probe", doc, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
	t.Cleanup(func() { _ = clients.RemoveTree(cache) }) // a failed case may leave the step's directory locked
	if _, err := installFrom(dir, "probe", cache); err != nil {
		t.Fatal(err)
	}
	k, o := cached(t, cache)
	if len(k) != 1 || len(o) != 0 {
		t.Fatalf("the cache holds %v and %v", k, o)
	}
	if es, _ := os.ReadDir(filepath.Join(cache, k[0])); len(es) != 2 || es[0].Name() != "complete" || es[1].Name() != "install" {
		t.Errorf("the entry holds %v, want its stamp and its install alone", es)
	}
	t.Run("and so does a failed one", func(t *testing.T) {
		failing := strings.Replace(doc, "chmod 0 ro'", "chmod 0 ro; exit 1'", 1)
		dir, cache := makeRoost(t, "probe", failing, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
		t.Cleanup(func() { _ = clients.RemoveTree(cache) })
		if _, err := installFrom(dir, "probe", cache); !errors.Is(err, clients.ErrToolBuild) {
			t.Fatal(err)
		}
		if k, o := cached(t, cache); len(k) != 0 || len(o) != 1 || !strings.HasSuffix(o[0], ".build.log") {
			t.Fatalf("the cache holds %v and %v", k, o)
		}
	})
}

func TestToolPrebuilt(t *testing.T) {
	path, sum := prebuilt(t)
	ctx := context.Background()
	prebuiltRoost := func(path, sum string) string { return makeRoost(t, "probe", prebuiltYAML(path, sum, standard), nil) }
	t.Run("a matching hash runs", func(t *testing.T) {
		tool, err := clients.InstallTool(ctx, prebuiltRoost(path, sum), "probe", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if r := dump(t, tool, basic, "dump"); r.Argv[0] != "dump" {
			t.Fatalf("argv = %q", r.Argv)
		}
	})
	t.Run("a mismatch is refused", func(t *testing.T) {
		_, err := clients.InstallTool(ctx, prebuiltRoost(path, strings.Repeat("0", 64)), "probe", t.TempDir())
		if !errors.Is(err, clients.ErrToolPin) || !strings.Contains(err.Error(), `"probe"`) ||
			strings.Contains(err.Error(), path) {
			t.Fatalf("InstallTool = %v, want %v", err, clients.ErrToolPin)
		}
	})
	t.Run("a missing file is refused", func(t *testing.T) {
		gone := filepath.Join(t.TempDir(), "gone")
		_, err := clients.InstallTool(ctx, prebuiltRoost(gone, sum), "probe", t.TempDir())
		if !errors.Is(err, clients.ErrToolNoExe) {
			t.Fatalf("InstallTool = %v, want %v", err, clients.ErrToolNoExe)
		}
	})
	t.Run("a file changed after the install is refused at the next run", func(t *testing.T) {
		own, ownSum := prebuilt(t)
		tool, err := clients.InstallTool(ctx, prebuiltRoost(own, ownSum), "probe", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dump(t, tool, basic, "dump")
		b, err := os.ReadFile(own)
		if err != nil {
			t.Fatal(err)
		}
		// a new file renamed over the old, as an upgrade does: the old one may still be busy being run
		next := own + ".next"
		if err := os.WriteFile(next, append(b, 'x'), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, own); err != nil {
			t.Fatal(err)
		}
		ran, err := tool.Run(ctx, basic, "dump")
		if !errors.Is(err, clients.ErrToolPin) || ran.Out != nil {
			t.Fatalf("Run = %+v, %v; want %v", ran, err, clients.ErrToolPin)
		}
	})
}

// files makes n empty files in dir.
func files(dir string, n int) error {
	for i := range n {
		if err := os.WriteFile(filepath.Join(dir, "f"+strconv.Itoa(i)), nil, 0o640); err != nil {
			return err
		}
	}
	return nil
}

// nest makes n directories, each in the last, in dir.
func nest(dir string, n int) error {
	return os.MkdirAll(filepath.Join(dir, strings.Repeat("d/", n)), 0o750)
}

// grow makes the script of dir n bytes long.
func grow(dir string, n int64) error { return os.Truncate(filepath.Join(dir, "tool.sh"), n) }
