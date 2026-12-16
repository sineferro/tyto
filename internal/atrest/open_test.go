// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package atrest_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/testkit"
)

// Off UTC across midnight and off the second, with hour, minute and second distinct and the hour past 12,
// so the name shows a field swapped or a 12-hour clock.
var started = time.Date(2026, 12, 2, 0, 7, 9, 500_000_000, time.FixedZone("CET", 3600))

const stamp = "plat-20261201T230709Z"

var suffix = strings.TrimPrefix(stamp, "plat")

// isolate keeps the user's home, git configuration and repository out of every git the test runs.
func isolate(t *testing.T) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for d := tmp; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			t.Fatalf("the temporary directory %s lies in the git work tree %s; set TMPDIR outside any", tmp, d)
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CEILING_DIRECTORIES", tmp)
	t.Setenv("LC_ALL", "C")
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_NAMESPACE",
		"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func plainDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func gitInit(t *testing.T, dir, ignore string) {
	t.Helper()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	write(t, filepath.Join(dir, ".gitignore"), ignore)
}

// workTree makes a git work tree that ignores captures/raw/ and ignored/, with a tracked/ directory.
func workTree(t *testing.T) string {
	t.Helper()
	dir := plainDir(t)
	gitInit(t, dir, "/captures/raw/\n/ignored/\n")
	for _, sub := range []string{"tracked", "ignored", "sub/deeper"} {
		mkdir(t, filepath.Join(dir, sub))
	}
	return dir
}

// enteredWorkTree is a workTree made the working directory.
func enteredWorkTree(t *testing.T) string {
	t.Helper()
	repo := workTree(t)
	t.Chdir(repo)
	return repo
}

func write(t *testing.T, path, data string) {
	t.Helper()
	testkit.Must(t, os.WriteFile(path, []byte(data), 0o600))
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	testkit.Must(t, os.MkdirAll(path, 0o700))
}

func symlink(t *testing.T, to, at string) {
	t.Helper()
	testkit.Must(t, os.Symlink(to, at))
}

// gitWrapper puts first on PATH a git that runs script, in which $git is the real one.
func gitWrapper(t *testing.T, script string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	body := fmt.Appendf(nil, "#!/bin/sh\ngit='%s'\n%s\n", real, script)
	testkit.Must(t, os.WriteFile(filepath.Join(dir, "git"), body, 0o700))
	t.Setenv("PATH", dir+string(filepath.ListSeparator)+os.Getenv("PATH"))
}

// chmod sets a mode the test's cleanup could not remove the tree under, and puts it back.
func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root is not held back by modes")
	}
	testkit.Must(t, os.Chmod(path, mode))
	t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
}

// listing is every path below dir with its mode, and each directory's modification time, so a test sees
// what Open created, even what it then removed.
func listing(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		rel, _ := filepath.Rel(dir, p)
		if err != nil {
			out = append(out, rel+" unreadable")
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		entry := rel + " " + info.Mode().String()
		if info.IsDir() {
			entry += " " + info.ModTime().String()
		}
		out = append(out, entry)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func checkPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Errorf("%s: mode %v, want %v", path, info.Mode().Perm(), want)
	}
}

func checkMade(t *testing.T, d atrest.Dir, err error, want string) {
	t.Helper()
	if err != nil {
		t.Fatalf("Open for %s: %v", want, err)
	}
	if d.Path != want {
		t.Fatalf("Path %q, want %q", d.Path, want)
	}
	info, err := os.Lstat(d.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("%s: mode %v, want a directory 0700", d.Path, info.Mode())
	}
	if entries, err := os.ReadDir(d.Path); err != nil || len(entries) != 0 {
		t.Errorf("%s holds %v (%v); Open writes nothing into it", d.Path, entries, err)
	}
}

func checkRefused(t *testing.T, dir, out, label string, want exit.Kind) error {
	t.Helper()
	before := listing(t, dir)
	_, err := atrest.Open("", out, label, started)
	var e *exit.Error
	if !errors.As(err, &e) || e.Kind != want {
		wd, _ := os.Getwd()
		t.Fatalf("Open(%q, %q) from %s = %v, want an error of kind %d", out, label, wd, err, want)
	}
	if after := listing(t, dir); !slices.Equal(after, before) {
		t.Errorf("a refused Open changed the tree:\n%v\nthen\n%v", before, after)
	}
	return err
}

func TestOpen(t *testing.T) {
	isolate(t)
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })

	t.Run("the default under the work tree's root, from the root and from below it", func(t *testing.T) {
		for _, from := range []string{".", filepath.Join("sub", "deeper")} {
			repo := workTree(t)
			t.Chdir(filepath.Join(repo, from))
			d, err := atrest.Open("", "", "plat", started)
			checkMade(t, d, err, filepath.Join(repo, "captures", "raw", stamp))
			for _, parent := range []string{"captures", filepath.Join("captures", "raw")} {
				checkPerm(t, filepath.Join(repo, parent), 0o700)
			}
		}
	})
	t.Run("the default under the working directory outside a work tree", func(t *testing.T) {
		dir := plainDir(t)
		t.Chdir(dir)
		d, err := atrest.Open("", "", "plat", started)
		checkMade(t, d, err, filepath.Join(dir, "captures", "raw", stamp))
	})
	t.Run("a working directory reached through a symlink, resolved", func(t *testing.T) {
		dir := plainDir(t)
		mkdir(t, filepath.Join(dir, "real"))
		symlink(t, filepath.Join(dir, "real"), filepath.Join(dir, "link"))
		t.Chdir(filepath.Join(dir, "link"))
		d, err := atrest.Open("", "", "plat", started)
		checkMade(t, d, err, filepath.Join(dir, "real", "captures", "raw", stamp))
		d, err = atrest.Open("", "out", "plat", started)
		checkMade(t, d, err, filepath.Join(dir, "real", "out"))

		repo := workTree(t)
		symlink(t, filepath.Join(repo, "sub"), filepath.Join(dir, "into"))
		t.Chdir(filepath.Join(dir, "into"))
		d, err = atrest.Open("", "", "plat", started)
		checkMade(t, d, err, filepath.Join(repo, "captures", "raw", stamp))
	})
	t.Run("an out git ignores, given relative, its existing parents left as they were", func(t *testing.T) {
		repo := enteredWorkTree(t)
		testkit.Must(t, os.Chmod(filepath.Join(repo, "ignored"), 0o755))
		d, err := atrest.Open("", filepath.Join("ignored", "run", "one"), "plat", started)
		checkMade(t, d, err, filepath.Join(repo, "ignored", "run", "one"))
		checkPerm(t, filepath.Join(repo, "ignored", "run"), 0o700)
		checkPerm(t, filepath.Join(repo, "ignored"), 0o755)
	})
	for name, c := range map[string]struct {
		from  string
		setup func(t *testing.T, repo string) map[string]string // out to the directory made
	}{
		"an out only a directory pattern ignores, below a directory git does not ignore": {setup: func(t *testing.T,
			repo string) map[string]string {
			write(t, filepath.Join(repo, ".gitignore"), "/fresh/\n/sub/deeper/out/\n")
			return map[string]string{"fresh": filepath.Join(repo, "fresh"),
				"sub/deeper/out": filepath.Join(repo, "sub/deeper/out")}
		}},
		"a .. after a symlink goes to the parent of its target": {setup: func(t *testing.T, repo string) map[string]string {
			mkdir(t, filepath.Join(repo, "ignored", "deep", "inner"))
			symlink(t, filepath.Join(repo, "ignored", "deep", "inner"), filepath.Join(repo, "ignored", "hop"))
			return map[string]string{"ignored/hop/../made": filepath.Join(repo, "ignored", "deep", "made")}
		}},
		"a relative symlink, and a chain of two, followed from where each lies": {from: "sub",
			setup: func(t *testing.T, repo string) map[string]string {
				mkdir(t, filepath.Join(repo, "ignored", "deep"))
				symlink(t, "deep", filepath.Join(repo, "ignored", "rel"))
				symlink(t, "rel", filepath.Join(repo, "ignored", "chain"))
				ignored := filepath.Join(repo, "ignored")
				return map[string]string{filepath.Join(ignored, "rel", "one"): filepath.Join(ignored, "deep", "one"),
					filepath.Join(ignored, "chain", "two"): filepath.Join(ignored, "deep", "two")}
			}},
		"an out outside any work tree": {setup: func(t *testing.T, _ string) map[string]string {
			out := filepath.Join(plainDir(t), "out")
			return map[string]string{out: out}
		}},
		"an out reached through a symlink, judged where it leads": {setup: func(t *testing.T, repo string) map[string]string {
			symlink(t, filepath.Join(repo, "ignored"), filepath.Join(repo, "tracked", "link"))
			return map[string]string{"tracked/link/out": filepath.Join(repo, "ignored", "out")}
		}},
		"an out in a nested work tree, judged by it, below a colon or named with a trailing newline": {setup: func(t *testing.T,
			repo string) map[string]string {
			made := map[string]string{}
			for _, at := range []string{"tracked/inner", "tracked/a:b/inner", "tracked/inner\n"} {
				mkdir(t, filepath.Join(repo, at))
				gitInit(t, filepath.Join(repo, at), "/out/\n")
				made[at+"/out"] = filepath.Join(repo, at, "out")
			}
			return made
		}},
		"a link to /, and a .. there that stays there": {setup: func(t *testing.T, repo string) map[string]string {
			elsewhere := plainDir(t)
			symlink(t, "/", filepath.Join(repo, "ignored", "root"))
			return map[string]string{filepath.Join("ignored", "root", elsewhere, "one"): filepath.Join(elsewhere, "one"),
				"ignored/root/.." + elsewhere + "/two": filepath.Join(elsewhere, "two")}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			repo := workTree(t)
			made := c.setup(t, repo)
			t.Chdir(filepath.Join(repo, c.from))
			for out, want := range made {
				d, err := atrest.Open("", out, "plat", started)
				checkMade(t, d, err, want)
			}
		})
	}
	for umask, want := range map[int]os.FileMode{0o400: 0o300} {
		t.Run(fmt.Sprintf("a umask of %#o is honoured, never widened", umask), func(t *testing.T) {
			dir := plainDir(t)
			syscall.Umask(umask)
			t.Cleanup(func() { syscall.Umask(0) })
			d, err := atrest.Open("", filepath.Join(dir, "out"), "plat", started)
			if err != nil {
				t.Fatal(err)
			}
			checkPerm(t, d.Path, want)
		})
	}
	for name, noGit := range map[string]func(t *testing.T){
		"none on PATH": func(t *testing.T) { t.Setenv("PATH", t.TempDir()) },
		"PATH unset": func(t *testing.T) {
			t.Setenv("PATH", "")
			os.Unsetenv("PATH")
		},
		"the only git on PATH not executable": func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "git"), "#!/bin/sh\nexit 0\n")
			t.Setenv("PATH", dir)
		},
	} {
		t.Run("with no usable git, "+name+", refuses in a work tree and makes outside any, looked for on each call",
			func(t *testing.T) {
				repo := enteredWorkTree(t)
				d, err := atrest.Open("", filepath.Join("ignored", "first"), "plat", started)
				checkMade(t, d, err, filepath.Join(repo, "ignored", "first"))
				noGit(t)
				for _, out := range []string{filepath.Join("ignored", "out"), ""} {
					checkRefused(t, repo, out, "plat", exit.Usage)
				}
				dir := plainDir(t)
				t.Chdir(dir)
				d, err = atrest.Open("", "", "plat", started)
				checkMade(t, d, err, filepath.Join(dir, "captures", "raw", stamp))
				d, err = atrest.Open("", filepath.Join(dir, "out"), "plat", started)
				checkMade(t, d, err, filepath.Join(dir, "out"))
			})
	}

	t.Run("refuses an out judged by its own work tree, whatever the working directory", func(t *testing.T) {
		repo := workTree(t)
		inner := filepath.Join(repo, "ignored", "inner")
		mkdir(t, inner)
		gitInit(t, inner, "")
		tracked := filepath.Join(repo, "tracked", "out")
		for from, out := range map[string]string{
			plainDir(t):                           tracked,
			filepath.Join(workTree(t), "ignored"): tracked,
			repo:                                  filepath.Join("ignored", "inner", "out"),
		} {
			t.Chdir(from)
			checkRefused(t, repo, out, "plat", exit.Usage)
		}
	})
	for _, code := range []int{128, 2} {
		for _, sub := range []string{"rev-parse", "check-ignore"} {
			t.Run(fmt.Sprintf("a git %s that exits %d is an internal error that keeps git's first line", sub, code),
				func(t *testing.T) {
					repo := enteredWorkTree(t)
					gitWrapper(t, fmt.Sprintf(`[ "$1" = %s ] || exec "$git" "$@"
printf 'first reason\nsecond line\n' >&2
exit %d`, sub, code))
					err := checkRefused(t, repo, filepath.Join("ignored", "out"), "plat", exit.Internal)
					if msg := err.Error(); !strings.Contains(msg, "first reason") || strings.Contains(msg, "second line") {
						t.Errorf("error %q; want git's first line and no more", msg)
					}
				})
		}
	}
	t.Run("a git found through the working directory is an internal error", func(t *testing.T) {
		repo := enteredWorkTree(t)
		testkit.Must(t, os.WriteFile(filepath.Join(repo, "git"), []byte("#!/bin/sh\nexit 0\n"), 0o700))
		t.Setenv("PATH", "."+string(filepath.ListSeparator)+os.Getenv("PATH"))
		checkRefused(t, repo, filepath.Join("tracked", "out"), "plat", exit.Internal)
	})
	for name, dotgit := range map[string]func(t *testing.T, path string){
		"a .git file that points nowhere": func(t *testing.T, path string) { write(t, path, "gitdir: nowhere\n") },
		"an empty .git directory":         mkdir,
	} {
		t.Run("a work tree git will not read is an internal error: "+name, func(t *testing.T) {
			dir := plainDir(t)
			dotgit(t, filepath.Join(dir, ".git"))
			t.Chdir(dir)
			for _, out := range []string{"out", ""} {
				if err := checkRefused(t, dir, out, "plat", exit.Internal); !strings.Contains(err.Error(), "fatal:") {
					t.Errorf("error %q; want git's reason", err)
				}
			}
		})
	}
	t.Run("a work tree whose core.worktree is elsewhere is an internal error naming both", func(t *testing.T) {
		dir := plainDir(t)
		gitInit(t, dir, "*\n")
		elsewhere := plainDir(t)
		config := exec.Command("git", "-C", dir, "config", "core.worktree", elsewhere)
		if out, err := config.CombinedOutput(); err != nil {
			t.Fatalf("git config: %v: %s", err, out)
		}
		t.Chdir(dir)
		for _, out := range []string{"out", ""} {
			msg := checkRefused(t, dir, out, "plat", exit.Internal).Error()
			if !strings.Contains(msg, dir) || !strings.Contains(msg, elsewhere) {
				t.Errorf("error %q; want it to name %s and %s", msg, dir, elsewhere)
			}
		}
	})

	t.Run("an empty .git directory inside a work tree is an internal error, git not let climb to the outer tree",
		func(t *testing.T) {
			repo := enteredWorkTree(t)
			mkdir(t, filepath.Join(repo, "ignored", "inner", ".git"))
			err := checkRefused(t, repo, filepath.Join("ignored", "inner", "out"), "plat", exit.Internal)
			if !strings.Contains(err.Error(), "fatal:") {
				t.Errorf("error %q; want git's reason", err)
			}
		})
	t.Run("an empty .git directory below a colon, where git climbs past it, is an internal error", func(t *testing.T) {
		repo := enteredWorkTree(t)
		mkdir(t, filepath.Join(repo, "ignored", "a:b", "inner", ".git"))
		checkRefused(t, repo, filepath.Join("ignored", "a:b", "inner", "out"), "plat", exit.Internal)
	})
	t.Run("a .git entry too long to look at is taken as there, so git is asked and fails", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("the lengths are Linux's PATH_MAX")
		}
		dir := plainDir(t)
		deep := dir
		for len(deep) < 4093-256 {
			deep = filepath.Join(deep, strings.Repeat("d", 255))
		}
		deep = filepath.Join(deep, strings.Repeat("d", 4093-len(deep)-1))
		mkdir(t, deep)
		checkRefused(t, dir, filepath.Join(deep, "x"), "plat", exit.Internal)
	})
	t.Run("a work tree whose .git is a file naming its repository", func(t *testing.T) {
		repo := workTree(t)
		linked := plainDir(t)
		write(t, filepath.Join(linked, ".git"), "gitdir: "+filepath.Join(repo, ".git")+"\n")
		write(t, filepath.Join(linked, ".gitignore"), "/out/\n")
		t.Chdir(linked)
		d, err := atrest.Open("", "out", "plat", started)
		checkMade(t, d, err, filepath.Join(linked, "out"))
		checkRefused(t, linked, "other", "plat", exit.Usage)
	})

	for name, hostile := range map[string]func(t *testing.T, other, excludes string){
		"GIT_DIR at another repository": func(t *testing.T, other, _ string) {
			t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
		},
		"GIT_CONFIG_COUNT with its key and value naming an excludes file": func(t *testing.T, _, excludes string) {
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "core.excludesFile")
			t.Setenv("GIT_CONFIG_VALUE_0", excludes)
		},
	} {
		t.Run("git judges the work tree found, whatever "+name, func(t *testing.T) {
			repo := enteredWorkTree(t)
			other := plainDir(t)
			gitInit(t, other, "")
			mkdir(t, filepath.Join(other, ".git", "info"))
			write(t, filepath.Join(other, ".git", "info", "exclude"), "*\n")
			excludes := filepath.Join(plainDir(t), "all")
			write(t, excludes, "*\n")
			hostile(t, other, excludes)
			checkRefused(t, repo, filepath.Join("tracked", "out"), "plat", exit.Usage)
		})
	}
	t.Run("git sees none of the variables that pick a repository or inject configuration", func(t *testing.T) {
		repo := enteredWorkTree(t)
		for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_NAMESPACE",
			"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_12"} {
			t.Setenv(k, "x")
		}
		gitWrapper(t, `picked='^GIT_(DIR|WORK_TREE|INDEX_FILE|COMMON_DIR|NAMESPACE)='
injected='^GIT_CONFIG_(PARAMETERS|COUNT|KEY_[0-9]+|VALUE_[0-9]+)='
env | grep -Eq -e "$picked" -e "$injected" && exit 2
exec "$git" "$@"`)
		d, err := atrest.Open("", filepath.Join("ignored", "out"), "plat", started)
		checkMade(t, d, err, filepath.Join(repo, "ignored", "out"))
	})
	t.Run("the user's global git configuration still counts", func(t *testing.T) {
		repo := enteredWorkTree(t)
		global := filepath.Join(plainDir(t), "config")
		write(t, global, "[core]\n\texcludesFile = "+filepath.Join(filepath.Dir(global), "all")+"\n")
		write(t, filepath.Join(filepath.Dir(global), "all"), "*\n")
		t.Setenv("GIT_CONFIG_GLOBAL", global)
		d, err := atrest.Open("", filepath.Join("tracked", "out"), "plat", started)
		checkMade(t, d, err, filepath.Join(repo, "tracked", "out"))
	})

	for name, c := range map[string]struct {
		before, after string
		want          exit.Kind
	}{
		"moved, a link into the tracked tree left in its place": {"d", "ln -s ../tracked d", exit.Internal},
		"moved, a link to where it went left in its place":      {"d", "ln -s moved d", exit.Internal},
		"moved, another of its path left in its place":          {"d", "mkdir -p d/x/y", exit.Internal},
		"missing, a link into the tracked tree made there":      {"", "ln -s ../tracked d", exit.Usage},
	} {
		t.Run("the directory judged, "+name+" after the check, makes nothing elsewhere", func(t *testing.T) {
			repo := enteredWorkTree(t)
			if c.before != "" {
				mkdir(t, filepath.Join(repo, "ignored", c.before))
			}
			gitWrapper(t, `[ "$1" = check-ignore ] || exec "$git" "$@"
"$git" "$@"; code=$?
cd ignored && { [ ! -d d ] || mv d moved; } && `+c.after+`
exit $code`)
			tracked := listing(t, filepath.Join(repo, "tracked"))
			_, err := atrest.Open("", filepath.Join("ignored", "d", "x", "y"), "plat", started)
			var e *exit.Error
			if !errors.As(err, &e) || e.Kind != c.want {
				t.Fatalf("Open = %v, want an error of kind %d", err, c.want)
			}
			if after := listing(t, filepath.Join(repo, "tracked")); !slices.Equal(after, tracked) {
				t.Errorf("the tracked tree went from %v to %v", tracked, after)
			}
			if c.before != "" {
				left, err := os.ReadDir(filepath.Join(repo, "ignored", "moved", "x"))
				if err != nil || len(left) != 0 {
					t.Errorf("moved/x holds %v (%v); want the parent kept and empty", left, err)
				}
			}
		})
	}

	t.Run("a parent another made during the check survives a later failure", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root is not held back by modes")
		}
		repo := enteredWorkTree(t)
		gitWrapper(t, `[ "$1" = check-ignore ] || exec "$git" "$@"
"$git" "$@"; code=$?
mkdir ignored/d && chmod 500 ignored/d
exit $code`)
		if _, err := atrest.Open("", filepath.Join("ignored", "d", "x"), "plat", started); exit.Code(err) != 2 {
			t.Fatalf("Open = %v; want a usage error", err)
		}
		if info, err := os.Lstat(filepath.Join(repo, "ignored", "d")); err != nil || !info.IsDir() {
			t.Fatalf("the parent another made is gone: %v", err)
		}
	})

	t.Run("of parallel Opens of one default, one makes it and the rest find it exists", func(t *testing.T) {
		for range 10 {
			enteredWorkTree(t)
			errs := make([]error, 8)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Go(func() { _, errs[i] = atrest.Open("", "", "plat", started) })
			}
			wg.Wait()
			made := 0
			for _, err := range errs {
				switch exit.Code(err) {
				case 0:
					made++
				case 2:
				default:
					t.Errorf("a parallel Open = %v; want it made or a usage error", err)
				}
			}
			if made != 1 {
				t.Fatalf("%d parallel Opens made the directory; want 1", made)
			}
		}
	})
	// The wrapper runs once git has judged the path and before the directories are made: the window another run's
	// Open makes its own directory in.
	for name, c := range map[string]struct {
		out, plant string
		exists     bool
	}{
		"a directory made by another at the final element is reported as existing": {"d/x", "mkdir ignored/d/x", true},
		"a file made by another at the final element is reported as existing":      {"d/x", ": > ignored/d/x", true},
		"a file in place of an intermediate element is not reported as existing":   {"d/e/x", ": > ignored/d/e", false},
		"a parent that cannot be written is not reported as existing":              {"d/x", "chmod 500 ignored/d", false},
	} {
		t.Run("between the check and the make, "+name, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root is not held back by modes")
			}
			repo := enteredWorkTree(t)
			mkdir(t, filepath.Join(repo, "ignored", "d"))
			t.Cleanup(func() { os.Chmod(filepath.Join(repo, "ignored", "d"), 0o700) })
			gitWrapper(t, `[ "$1" = check-ignore ] || exec "$git" "$@"
"$git" "$@"; code=$?
`+c.plant+` 2>/dev/null
exit $code`)
			_, err := atrest.Open("", filepath.Join("ignored", c.out), "plat", started)
			var e *exit.Error
			if !errors.As(err, &e) || e.Kind != exit.Usage {
				t.Fatalf("Open = %v, want a usage error", err)
			}
			if got := errors.Is(err, atrest.ErrExists); got != c.exists {
				t.Errorf("Open = %v; errors.Is ErrExists = %v, want %v", err, got, c.exists)
			}
		})
	}
	t.Run("a failure takes back only the directory it made last, never the parents", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root is not held back by modes")
		}
		repo := enteredWorkTree(t)
		// A umask that leaves the owner no write access makes the parent unusable, so the next element fails.
		syscall.Umask(0o300)
		t.Cleanup(func() { syscall.Umask(0) })
		_, err := atrest.Open("", filepath.Join("ignored", "a", "b"), "plat", started)
		if exit.Code(err) != 2 {
			t.Fatalf("Open = %v; want a usage error", err)
		}
		if _, err := os.Lstat(filepath.Join(repo, "ignored", "a")); err != nil {
			t.Errorf("the parent made for a failed Open was taken away, as one a parallel run may be using: %v", err)
		}
	})
	t.Run("parallel Opens below the same missing parents all make theirs", func(t *testing.T) {
		enteredWorkTree(t)
		errs := make([]error, 8)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { _, errs[i] = atrest.Open("", "", fmt.Sprint("plat", i), started) })
		}
		wg.Wait()
		testkit.Must(t, errors.Join(errs...))
	})

	t.Run("names the work tree's limits allow", func(t *testing.T) {
		repo := enteredWorkTree(t)
		for out, want := range map[string]string{
			"ignored/./a/./b/":                    filepath.Join(repo, "ignored", "a", "b"),
			"ignored/c/.":                         filepath.Join(repo, "ignored", "c"),
			"ignored/new\nline":                   filepath.Join(repo, "ignored", "new\nline"),
			"ignored/" + strings.Repeat("n", 255): filepath.Join(repo, "ignored", strings.Repeat("n", 255)),
		} {
			d, err := atrest.Open("", out, "plat", started)
			checkMade(t, d, err, want)
		}
		for _, label := range []string{"new\nline", strings.Repeat("l", 255-len(suffix))} {
			d, err := atrest.Open("", "", label, started)
			checkMade(t, d, err, filepath.Join(repo, "captures", "raw", label+suffix))
		}
	})
	for links, want := range map[int]exit.Kind{40: exit.OK, 41: exit.Usage} {
		t.Run(fmt.Sprintf("a chain of %d links", links), func(t *testing.T) {
			repo := enteredWorkTree(t)
			mkdir(t, filepath.Join(repo, "ignored", "deep"))
			to := "deep"
			for i := range links {
				symlink(t, to, filepath.Join(repo, "ignored", fmt.Sprint("l", i)))
				to = fmt.Sprint("l", i)
			}
			out := filepath.Join("ignored", to, "out")
			if want != exit.OK {
				checkRefused(t, repo, out, "plat", want)
				return
			}
			d, err := atrest.Open("", out, "plat", started)
			checkMade(t, d, err, filepath.Join(repo, "ignored", "deep", "out"))
		})
	}

	t.Run("a working directory that is gone is an internal error", func(t *testing.T) {
		dir := plainDir(t)
		gone := filepath.Join(dir, "gone")
		mkdir(t, gone)
		t.Chdir(gone)
		testkit.Must(t, os.Remove(gone))
		for _, out := range []string{"", "out"} {
			checkRefused(t, dir, out, "plat", exit.Internal)
		}
	})
	for name, locked := range map[string]string{"the working directory": "", "a directory above it": ".."} {
		t.Run("refuses when "+name+" cannot be read", func(t *testing.T) {
			dir := plainDir(t)
			wd := filepath.Join(dir, "a", "b")
			mkdir(t, wd)
			t.Chdir(wd)
			chmod(t, filepath.Join(wd, locked), 0)
			for _, out := range []string{"", "out"} {
				checkRefused(t, dir, out, "plat", exit.Usage)
			}
		})
	}
	for name, c := range map[string]struct {
		mode  os.FileMode
		named string
	}{"write-only": {0o300, "shut"}, "closed": {0, "shut/a"}} {
		t.Run("refuses an out in a "+name+" directory, naming the path it could not make or open", func(t *testing.T) {
			repo := enteredWorkTree(t)
			mkdir(t, filepath.Join(repo, "ignored", "shut"))
			chmod(t, filepath.Join(repo, "ignored", "shut"), c.mode)
			err := checkRefused(t, repo, filepath.Join("ignored", "shut", "a", "b"), "plat", exit.Usage)
			if want := filepath.Join(repo, "ignored", c.named) + ":"; !strings.Contains(err.Error(), want) {
				t.Errorf("error %q; want it to name %s", err, want)
			}
		})
	}
	t.Run("refuses a label too long for its default, with and without its parents there", func(t *testing.T) {
		repo := enteredWorkTree(t)
		label := strings.Repeat("l", 256-len(suffix))
		checkRefused(t, repo, "", label, exit.Usage)
		mkdir(t, filepath.Join(repo, "captures", "raw"))
		checkRefused(t, repo, "", label, exit.Usage)
	})

	for name, c := range map[string]struct {
		out, label string
		setup      func(t *testing.T, repo string)
	}{
		"an out git does not ignore": {out: "tracked/run", label: "plat"},
		"a default git does not ignore": {label: "plat", setup: func(t *testing.T, repo string) {
			write(t, filepath.Join(repo, ".gitignore"), "/ignored/\n")
		}},
		"an out that exists": {out: "ignored", label: "plat"},
		"an out that is a file": {out: "ignored/file", label: "plat", setup: func(t *testing.T, repo string) {
			write(t, filepath.Join(repo, "ignored", "file"), "x\n")
		}},
		"a default that exists": {label: "plat", setup: func(t *testing.T, repo string) {
			mkdir(t, filepath.Join(repo, "captures", "raw", stamp))
		}},
		"an empty label":                {},
		"the label .":                   {label: "."},
		"the label ..":                  {label: ".."},
		"a label with a slash":          {label: "a/b"},
		"a label with a NUL":            {label: "a\x00b"},
		"a bad label with an out given": {out: "ignored/x"},
		"a .. in the part that does not exist": {out: "ignored/deep/missing/../x", label: "plat",
			setup: func(t *testing.T, repo string) { mkdir(t, filepath.Join(repo, "ignored", "deep")) }},
		"a .. after a file": {out: "ignored/file/../x", label: "plat", setup: func(t *testing.T, repo string) {
			write(t, filepath.Join(repo, "ignored", "file"), "x\n")
		}},
		"an out below a file": {out: "ignored/file/a/b", label: "plat", setup: func(t *testing.T, repo string) {
			write(t, filepath.Join(repo, "ignored", "file"), "x\n")
		}},
		"a .. after a symlink that leads into the tracked tree": {out: "ignored/hop/../x", label: "plat",
			setup: func(t *testing.T, repo string) {
				mkdir(t, filepath.Join(repo, "tracked", "inner"))
				symlink(t, filepath.Join(repo, "tracked", "inner"), filepath.Join(repo, "ignored", "hop"))
			}},
		"an out through a dangling link": {out: "ignored/dangling/out", label: "plat",
			setup: func(t *testing.T, repo string) {
				symlink(t, "nowhere", filepath.Join(repo, "ignored", "dangling"))
			}},
		"an out under .git": {out: ".git/x", label: "plat"},
		"an out whose name holds a newline after a part git ignores": {out: "tracked/ig\nnored", label: "plat",
			setup: func(t *testing.T, repo string) { write(t, filepath.Join(repo, ".gitignore"), "/tracked/ig\n") }},
		"a NUL in a later element of out":  {out: "ignored/missing/a\x00b", label: "plat"},
		"an element of out over 255 bytes": {out: "ignored/" + strings.Repeat("n", 256), label: "plat"},
		"a link to an element over 255 bytes": {out: "ignored/long/x", label: "plat", setup: func(t *testing.T, repo string) {
			symlink(t, strings.Repeat("n", 256), filepath.Join(repo, "ignored", "long"))
		}},
		"an out through a looping link": {out: "ignored/loop/out", label: "plat", setup: func(t *testing.T, repo string) {
			symlink(t, "loop", filepath.Join(repo, "ignored", "loop"))
		}},
		"an out a symlink leads into the tracked tree": {out: "ignored/back/out", label: "plat",
			setup: func(t *testing.T, repo string) {
				symlink(t, filepath.Join(repo, "tracked"), filepath.Join(repo, "ignored", "back"))
			}},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			repo := enteredWorkTree(t)
			if c.setup != nil {
				c.setup(t, repo)
			}
			checkRefused(t, repo, c.out, c.label, exit.Usage)
		})
	}
}

// heldElsewhere takes a lock on dir, exclusive or shared, through a description of its own, as another process would.
func heldElsewhere(t *testing.T, dir string, exclusive bool) *os.File {
	t.Helper()
	f, err := atrest.Lock(clock.Real(), dir, exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// counted is a driven clock that tells when a timer is first armed on it, so a test sees a wait however brief.
type counted struct {
	*clock.Driven
	once  sync.Once
	armed chan struct{}
}

func onClock() *counted {
	return &counted{Driven: clock.NewDriven(started), armed: make(chan struct{})}
}

func (c *counted) NewTimer(dt time.Duration) clock.Timer {
	tm := c.Driven.NewTimer(dt)
	c.once.Do(func() { close(c.armed) })
	return tm
}

// asked runs Lock on dir as another goroutine, on the clock clk, and hands back what it returns.
func asked(clk clock.Clock, dir string, exclusive bool) <-chan error {
	got := make(chan error, 1)
	go func() {
		f, err := atrest.Lock(clk, dir, exclusive)
		if f != nil {
			f.Close()
		}
		got <- err
	}()
	return got
}

// waiting returns once Lock has armed its timer on c, failing if it returned first.
func waiting(t *testing.T, c *counted, got <-chan error) {
	t.Helper()
	select {
	case err := <-got:
		t.Fatalf("a held lock gave %v before any wait on the clock", err)
	case <-c.armed:
	}
}

func TestLock(t *testing.T) {
	const patience = time.Second
	for _, c := range []struct {
		name      string
		held, ask *bool
	}{
		{"an exclusive lock no one holds", nil, new(true)},
		{"a shared lock no one holds", nil, new(false)},
		{"a shared lock beside another", new(false), new(false)},
	} {
		t.Run(c.name+" is taken without a wait", func(t *testing.T) {
			dir := t.TempDir()
			if c.held != nil {
				heldElsewhere(t, dir, *c.held)
			}
			clk := onClock()
			select {
			case err := <-asked(clk, dir, *c.ask):
				if err != nil {
					t.Fatalf("an unheld lock was refused: %v", err)
				}
			case <-clk.armed:
				t.Fatal("an unheld lock was waited on")
			}
			select {
			case <-clk.armed:
				t.Error("an unheld lock armed a timer")
			default:
			}
		})
	}
	for _, c := range []struct{ held, ask bool }{{true, false}, {true, true}, {false, true}} {
		t.Run(fmt.Sprintf("exclusive %v behind exclusive %v: a lock let go of while it waits is taken", c.ask, c.held),
			func(t *testing.T) {
				dir := t.TempDir()
				other := heldElsewhere(t, dir, c.held)
				clk := onClock()
				got := asked(clk, dir, c.ask)
				waiting(t, clk, got)
				other.Close()
				if err := <-got; err != nil {
					t.Fatalf("a lock let go of while it waited was refused: %v", err)
				}
				if n := clk.Waiters(); n != 0 {
					t.Errorf("a lock taken left %d timers armed", n)
				}
			})
	}
	for _, exclusive := range []bool{false, true} {
		t.Run(fmt.Sprintf("exclusive %v: a lock another holds for a second is refused", exclusive), func(t *testing.T) {
			dir := t.TempDir()
			heldElsewhere(t, dir, true)
			clk := onClock()
			got := asked(clk, dir, exclusive)
			waiting(t, clk, got)
			clk.Advance(patience - time.Nanosecond)
			if clk.Waiters() != 1 {
				t.Fatal("a held lock was given up on before a second")
			}
			clk.Advance(time.Nanosecond)
			if err := <-got; !errors.Is(err, syscall.EWOULDBLOCK) {
				t.Fatalf("a held lock gave %v, want it refused as held", err)
			}
		})
	}
}
