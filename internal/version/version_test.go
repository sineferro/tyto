// SPDX-License-Identifier: BSD-3-Clause

package version

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/testkit"
)

const rev = "ae546781f0c2d3b4a5968778695a4b3c2d1e0f9a"

func vcs(revision, modified string) []debug.BuildSetting {
	return []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: revision},
		{Key: "vcs.time", Value: "2026-11-25T10:00:00Z"}, {Key: "vcs.modified", Value: modified}}
}

// inRepo is the environment for git in the work tree at dir: no configuration but the repository's, no
// repository above it, and an identity of its own.
func inRepo(dir string) []string {
	return append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, inRepo(dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %q: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// stampIn runs the stamping script in dir, inside the repository at top, and says whether it succeeded.
func stampIn(t *testing.T, dir, top string) (string, bool) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "version.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.Dir, cmd.Env = dir, inRepo(top)
	out, err := cmd.Output()
	var failed *exec.ExitError
	if err != nil && !errors.As(err, &failed) {
		t.Fatalf("the stamping script: %v", err)
	}
	return string(out), err == nil
}

// stampOf is the stamp of the work tree at dir, which the script must give.
func stampOf(t *testing.T, dir string) string {
	t.Helper()
	out, ok := stampIn(t, dir, dir)
	if !ok {
		t.Errorf("the stamping script failed in %s", dir)
	}
	return out
}

// newRepo is a git work tree holding a module, its go.mod staged.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "src")
	testkit.Must(t, os.Mkdir(dir, 0o700))
	git(t, dir, "init", "-q")
	// git's short hash follows core.abbrev; the stamp's is seven whatever it says.
	git(t, dir, "config", "core.abbrev", "12")
	testkit.Must(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.invalid/m\n"), 0o600))
	git(t, dir, "add", "go.mod")
	return dir
}

func commit(t *testing.T, dir, content string) string {
	t.Helper()
	testkit.Must(t, os.WriteFile(filepath.Join(dir, "f"), []byte(content), 0o600))
	git(t, dir, "add", "f")
	git(t, dir, "commit", "-q", "-m", content)
	return git(t, dir, "rev-parse", "HEAD")[:7]
}

// built builds the tyto binary with ldflags, as a release build is: no test hooks.
func built(t *testing.T, ldflags ...string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tyto")
	args := append([]string{"build", "-tags=", "-o", bin}, ldflags...)
	cmd := exec.Command("go", append(args, "github.com/sineferro/tyto")...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func TestVersion(t *testing.T) {
	t.Run("T-CAP-253", func(t *testing.T) {
		t.Run("Go's build information when unstamped", func(t *testing.T) {
			for name, c := range map[string]struct {
				info *debug.BuildInfo
				want string
			}{
				"a VCS revision":          {&debug.BuildInfo{Settings: vcs(rev, "false")}, "ae54678"},
				"a modified VCS revision": {&debug.BuildInfo{Settings: vcs(rev, "true")}, "ae54678-dirty"},
				"a revision over a module": {&debug.BuildInfo{Main: debug.Module{Version: "v1.2.0"},
					Settings: vcs(rev, "false")}, "ae54678"},
				"a module version alone":       {&debug.BuildInfo{Main: debug.Module{Version: "v1.2.0"}}, "v1.2.0"},
				"a revision too short to cut":  {&debug.BuildInfo{Settings: vcs("ae546", "true")}, "unknown"},
				"a development module version": {&debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "unknown"},
				"no module version":            {&debug.BuildInfo{}, "unknown"},
				"no build information":         {nil, "unknown"},
			} {
				if got := fromBuild(c.info); got != c.want {
					t.Errorf("%s: version %q, want %q", name, got, c.want)
				}
			}
		})

		t.Run("the stamp from git", func(t *testing.T) {
			if _, err := exec.LookPath("git"); err != nil {
				t.Fatal("git is needed to stamp a build")
			}
			dir := newRepo(t)
			first := commit(t, dir, "one")
			if got := stampOf(t, dir); got != first+"\n" {
				t.Errorf("no tag reachable: stamp %q, want %q, the short hash alone", got, first+"\n")
			}
			git(t, dir, "tag", "v1.2.0")
			if got := stampOf(t, dir); got != "v1.2.0-"+first+"\n" {
				t.Errorf("on a lightweight tag: stamp %q, want %q", got, "v1.2.0-"+first+"\n")
			}
			second := commit(t, dir, "two")
			got := stampOf(t, dir)
			if got != "v1.2.0-"+second+"\n" {
				t.Errorf("past a tag: stamp %q, want %q, with no count and no g", got, "v1.2.0-"+second+"\n")
			}
			if !regexp.MustCompile(`^v1\.2\.0-[0-9a-f]{7}\n$`).MatchString(got) {
				t.Errorf("past a tag: stamp %q, want the tag and seven hex characters", got)
			}
			git(t, dir, "checkout", "-q", "-b", "side", "HEAD~1")
			git(t, dir, "tag", "v1.3.0", second)
			if got := stampOf(t, dir); got != "v1.2.0-"+first+"\n" {
				t.Errorf("with a later tag not reachable: stamp %q, want %q", got, "v1.2.0-"+first+"\n")
			}
			testkit.Must(t, os.WriteFile(filepath.Join(dir, "f"), []byte("changed"), 0o600))
			if got := stampOf(t, dir); got != "v1.2.0-"+first+"-dirty\n" {
				t.Errorf("a tracked file changed: stamp %q, want %q", got, "v1.2.0-"+first+"-dirty\n")
			}
			git(t, dir, "checkout", "-q", "--", "f")
			testkit.Must(t, os.WriteFile(filepath.Join(dir, "new.go"), nil, 0o600))
			if got := stampOf(t, dir); got != "v1.2.0-"+first+"-dirty\n" {
				t.Errorf("an untracked file: stamp %q, want %q", got, "v1.2.0-"+first+"-dirty\n")
			}
			git(t, dir, "config", "status.showUntrackedFiles", "no")
			if got := stampOf(t, dir); got != "v1.2.0-"+first+"-dirty\n" {
				t.Errorf("an untracked file the builder's git hides: stamp %q, want %q", got, "v1.2.0-"+first+"-dirty\n")
			}
		})

		t.Run("release tags alone name the stamp", func(t *testing.T) {
			dir := newRepo(t)
			first := commit(t, dir, "one")
			git(t, dir, "tag", "latest")
			git(t, dir, "tag", "v1.2.0")
			if got := stampOf(t, dir); got != "v1.2.0-"+first+"\n" {
				t.Errorf("tagged latest and v1.2.0: stamp %q, want %q", got, "v1.2.0-"+first+"\n")
			}
			second := commit(t, dir, "two")
			git(t, dir, "tag", "-a", "-m", "stable", "stable")
			if got := stampOf(t, dir); got != "v1.2.0-"+second+"\n" {
				t.Errorf("past v1.2.0, a newer annotated stable: stamp %q, want %q", got, "v1.2.0-"+second+"\n")
			}
			git(t, dir, "tag", "-a", "-m", "v1.3.0", "v1.3.0")
			if got := stampOf(t, dir); got != "v1.3.0-"+second+"\n" {
				t.Errorf("tagged stable and v1.3.0: stamp %q, want %q", got, "v1.3.0-"+second+"\n")
			}
		})

		t.Run("no stamp where git cannot name the module's own commit", func(t *testing.T) {
			empty := newRepo(t)
			if out, ok := stampIn(t, empty, empty); ok || out != "" {
				t.Errorf("a repository with no commit: stamp %q, ok %v; want the script to fail, printing nothing", out, ok)
			}
			broken := newRepo(t)
			commit(t, broken, "one")
			testkit.Must(t, os.WriteFile(filepath.Join(broken, ".git", "index"), []byte("not an index"), 0o600))
			if out, ok := stampIn(t, broken, broken); ok || out != "" {
				t.Errorf("a tree git cannot read the state of: stamp %q, ok %v; want the script to fail", out, ok)
			}
			outer := newRepo(t)
			commit(t, outer, "one")
			git(t, outer, "tag", "v1.2.0")
			inner := filepath.Join(outer, "unpacked")
			testkit.Must(t, os.Mkdir(inner, 0o700))
			testkit.Must(t, os.WriteFile(filepath.Join(inner, "go.mod"), []byte("module example.invalid/n\n"), 0o600))
			if out, ok := stampIn(t, inner, outer); ok || out != "" {
				t.Errorf("a module unpacked inside another repository: stamp %q, ok %v; want the script to fail", out, ok)
			}
			testkit.Must(t, os.Remove(filepath.Join(outer, "go.mod")))
			if out, ok := stampIn(t, outer, outer); ok || out != "" {
				t.Errorf("a repository holding no module at its top: stamp %q, ok %v; want the script to fail", out, ok)
			}
			git(t, outer, "checkout", "-q", "--", "go.mod")
			if out, ok := stampIn(t, outer, outer); !ok || out != "v1.2.0-"+git(t, outer, "rev-parse", "HEAD")[:7]+"-dirty\n" {
				t.Errorf("the outer repository's own module: stamp %q, ok %v; want it stamped, dirty", out, ok)
			}
		})

		t.Run("tyto --version", func(t *testing.T) {
			stamped := built(t, "-ldflags", "-X github.com/sineferro/tyto/internal/version.stamped=v1.2.0-ae54678")
			for name, c := range map[string]struct{ bin, want string }{
				"stamped":                            {stamped, "v1.2.0-ae54678\n"},
				"unstamped, with no VCS information": {built(t, "-buildvcs=false"), "unknown\n"},
			} {
				cmd := exec.Command(c.bin, "--version")
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				if err != nil || stdout.String() != c.want || stderr.Len() != 0 {
					t.Errorf("%s: %v, stdout %q, stderr %q; want exit 0, %q alone", name, err, stdout.String(),
						stderr.String(), c.want)
				}
			}
			var failed *exec.ExitError
			if out, err := exec.Command(stamped, "--versions").Output(); !errors.As(err, &failed) ||
				failed.ExitCode() != 2 || len(out) != 0 {
				t.Errorf("tyto --versions: %v, stdout %q; want exit 2, nothing", err, out)
			}
		})
	})
}
