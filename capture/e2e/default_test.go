// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/cli/roosttools"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// keyFile is a sanitize key private to its owner, outside any git work tree.
func keyFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sanitize.key")
	if err := os.WriteFile(p, []byte("tyto-sanitize-test-key-32-bytes!"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// gitRoost is a new roost that is a git work tree, as an operator's is.
func gitRoost(t *testing.T) string {
	t.Helper()
	dir := aRoost(t)
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return dir
}

// sanitizingArgs is a command line for a quick run that sanitizes: cliArgs without --raw, which invoked adds.
func sanitizingArgs(t *testing.T, target string, extra ...string) []string {
	t.Helper()
	return fileArgs(t, append([]string{"--target", target, "--insecure", "--label", "plat", "--pass2-delay", "0s"}, extra...),
		true)
}

// asDefault is tyto capture on exactly args, with no --raw, cancelled with ctx.
func asDefault(t *testing.T, ctx context.Context, args ...string) defaulted {
	t.Helper()
	return ends(t, startDefault(t, ctx, args...))
}

// startDefault starts tyto capture on exactly args, with no --raw, cancelled with ctx; the channel yields how it ended.
func startDefault(t *testing.T, ctx context.Context, args ...string) <-chan defaulted {
	t.Helper()
	stdin := devNull(t)
	done := make(chan defaulted, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		root := cli.New(tyto, "", roosttools.Tools(), os.Environ())
		code := cli.Run(ctx, root, append([]string{"capture"}, args...), stdin, &stdout, &stderr)
		done <- defaulted{code, stdout.String(), stderr.String()}
	}()
	return done
}

// ends is how the run done yields ended, failing the test if it does not end.
func ends(t *testing.T, done <-chan defaulted) defaulted {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(wallLimit(t)):
		t.Fatal("tyto capture did not end")
	}
	return defaulted{}
}

// rawIn is the one raw output under the roost's captures/raw, and the names beside it.
func rawIn(t *testing.T, roostDir string) (string, []string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(roostDir, "captures", "raw"))
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`^plat-[0-9]{8}T[0-9]{6}Z$`)
	var raw string
	var all []string
	for _, e := range entries {
		all = append(all, e.Name())
		if name.MatchString(e.Name()) {
			if raw != "" {
				t.Fatalf("two raw outputs under %s: %v", roostDir, all)
			}
			raw = filepath.Join(roostDir, "captures", "raw", e.Name())
		}
	}
	if raw == "" {
		t.Fatalf("no raw output under %s: %v", roostDir, entries)
	}
	return raw, all
}

// rawKept holds when the raw output reads back as a capture, marked, with the planted value in it, so a test that
// finds it nowhere else looks at a capture that has it.
func rawKept(t *testing.T, raw string) *capdir.Dir {
	t.Helper()
	marked(t, raw)
	d, err := capdir.Open(raw)
	if err != nil {
		t.Fatalf("the raw output does not read back: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func holds(t *testing.T, dir, s string) bool {
	t.Helper()
	for _, data := range treeOf(t, dir) {
		if strings.Contains(data, s) {
			return true
		}
	}
	return false
}

func gone(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s exists (%v)", p, err)
		}
	}
}

// logEntries are the lines of d whose body is a log entry.
func logEntries(t *testing.T, d *capdir.Dir) int {
	t.Helper()
	n := 0
	for _, r := range d.Requests {
		if r.Body == nil {
			continue
		}
		body, err := d.Body(r)
		if err != nil {
			t.Fatal(err)
		}
		var typed struct {
			Type string `json:"@odata.type"`
		}
		if json.Unmarshal(body, &typed) == nil && strings.HasPrefix(typed.Type, "#LogEntry.") {
			n++
		}
	}
	return n
}

// sanitizedOut holds when out reads back as a capture of raw's lines but its log entries, with no marker and no
// planted value.
func sanitizedOut(t *testing.T, raw *capdir.Dir, out string) {
	t.Helper()
	got, err := capdir.Open(out)
	if err != nil {
		t.Fatalf("the sanitized output does not read back: %v", err)
	}
	defer got.Close()
	// The phase drops log entries, and only them.
	if want := len(raw.Requests) - logEntries(t, raw); len(got.Requests) != want {
		t.Errorf("the sanitized output has %d lines, want %d: the raw one's %d less its log entries", len(got.Requests),
			want, len(raw.Requests))
	}
	gone(t, filepath.Join(out, marker.Name))
	if holds(t, out, planted) {
		t.Errorf("the sanitized output holds the planted value")
	}
}

// treeOf is every entry under dir by its path: a file's bytes, a link's target, a directory's mode.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[rel] = "link " + target
			return err
		case e.IsDir():
			out[rel] = "dir " + info.Mode().String()
			return nil
		}
		data, err := os.ReadFile(p)
		out[rel] = info.Mode().String() + " " + string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type defaulted struct {
	code           int
	stdout, stderr string
}

// planted is a serial number the mockup holds, which no sanitized output may.
const planted = "437XR1138R2"

func TestDefaultPlacement(t *testing.T) {
	t.Run("T-CAP-272", func(t *testing.T) {
		t.Run("--raw writes the raw capture alone", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r := gitRoost(t)
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--raw", "--roost", r)...)
			if got.code != 0 {
				t.Fatalf("exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			raw, all := rawIn(t, r)
			marked(t, raw)
			if len(all) != 1 {
				t.Errorf("captures/raw holds %v, want the raw output alone", all)
			}
			gone(t, filepath.Join(r, "captures", "sanitized", filepath.Base(raw)))
		})
		t.Run("--raw with a sanitize setting as a flag is refused", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r := gitRoost(t)
			for _, extra := range [][]string{{"--key", keyFile(t)}, {"--rules", "base"}} {
				args := sanitizingArgs(t, "https://"+b.Addr(), append(extra, "--raw", "--roost", r)...)
				got := asDefault(t, t.Context(), args...)
				if got.code != 2 || !strings.Contains(got.stderr, "cannot be given with --raw") {
					t.Errorf("%q with --raw exited %d, want 2 (stderr %q)", extra, got.code, got.stderr)
				}
			}
			gone(t, filepath.Join(r, "captures", "raw"))
			nothingReached(t, b, filepath.Join(r, "captures", "raw"))
		})
		t.Run("a key from the environment or the file is ignored under --raw", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r, r2 := gitRoost(t), gitRoost(t)
			key := filepath.Join(t.TempDir(), "no-such-key")
			t.Setenv("TYTO_KEY", key)
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--raw", "--roost", r)...)
			os.Unsetenv("TYTO_KEY")
			inFile := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--raw", "--roost", r2, "--config",
				writeConfig(t, "key: "+key+"\nrules: base\n"))...)
			if got.code != 0 || inFile.code != 0 {
				t.Fatalf("exited %d and %d, want 0 (stderr %q, %q)", got.code, inFile.code, got.stderr, inFile.stderr)
			}
			for _, dir := range []string{r, r2} {
				if _, all := rawIn(t, dir); len(all) != 1 {
					t.Errorf("captures/raw holds %v, want the raw output alone", all)
				}
				gone(t, filepath.Join(dir, "captures", "sanitized"))
			}
		})
		t.Run("raw is read from the command line alone", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r := gitRoost(t)
			t.Setenv("TYTO_RAW", "1")
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r)...)
			os.Unsetenv("TYTO_RAW")
			if got.code != 2 || !strings.Contains(got.stderr, "TYTO_RAW is set, and tyto capture reads no such variable") {
				t.Errorf("TYTO_RAW: exit %d, stderr %q; want 2, the variable refused", got.code, got.stderr)
			}
			inFile := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--config",
				writeConfig(t, "raw: true\n"))...)
			if inFile.code != 2 || !strings.Contains(inFile.stderr, "an unknown key") {
				t.Errorf("raw in the file: exit %d, stderr %q; want 2, the key refused", inFile.code, inFile.stderr)
			}
			nothingReached(t, b, filepath.Join(r, "captures", "raw"))
			r2 := gitRoost(t)
			off := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--raw=false", "--roost", r2, "--key",
				keyFile(t))...)
			if off.code != 0 {
				t.Fatalf("--raw=false exited %d, want 0 (stderr %q)", off.code, off.stderr)
			}
			dumped(t, off.stderr, "raw", "false", "flag")
			raw, _ := rawIn(t, r2)
			sanitizedOut(t, rawKept(t, raw), filepath.Join(r2, "captures", "sanitized", filepath.Base(raw)))
		})
		t.Run("a default run's outputs are in the roost, and nothing in the working directory", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r, cwd := gitRoost(t), t.TempDir()
			t.Chdir(cwd)
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t))...)
			if got.code != 0 {
				t.Fatalf("exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			raw, all := rawIn(t, r)
			if len(all) != 1 {
				t.Errorf("captures/raw holds %v, want the raw output alone", all)
			}
			out := filepath.Join(r, "captures", "sanitized", filepath.Base(raw))
			for _, p := range []string{out, out + ".sanitize-report.json"} {
				if _, err := os.Lstat(p); err != nil {
					t.Errorf("%s is not there: %v", p, err)
				}
			}
			if left, _ := os.ReadDir(cwd); len(left) != 0 {
				t.Errorf("the working directory holds %v, want nothing", left)
			}
		})
		t.Run("--out names the sanitized output, the raw one in the roost", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r, out := gitRoost(t), filepath.Join(t.TempDir(), "clean")
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t), "--out",
				out)...)
			if got.code != 0 {
				t.Fatalf("exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			raw, all := rawIn(t, r)
			sanitizedOut(t, rawKept(t, raw), out)
			if len(all) != 1 {
				t.Errorf("captures/raw holds %v, want the raw output alone", all)
			}
			var rep struct{ Findings []json.RawMessage }
			data, err := os.ReadFile(out + ".sanitize-report.json")
			if err != nil || json.Unmarshal(data, &rep) != nil || rep.Findings == nil || len(rep.Findings) != 0 {
				t.Errorf("the report beside --out holds findings or does not read (%v)", err)
			}
		})
		t.Run("a raw run with no --out makes its output in the roost, and nothing in the working directory", func(t *testing.T) {
			withCredentials(t)
			dir, cwd := aRoost(t), t.TempDir()
			t.Chdir(cwd)
			got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", "--roost", dir)...)
			if got.code != 3 {
				t.Fatalf("exited %d, want 3: the run went on to the unreachable target (stderr %q)", got.code, got.stderr)
			}
			if made, _ := os.ReadDir(filepath.Join(dir, "captures", "raw")); len(made) != 1 {
				t.Errorf("the roost's captures/raw holds %v, want the one raw output", made)
			}
			if left, _ := os.ReadDir(cwd); len(left) != 0 {
				t.Errorf("the working directory holds %v, want nothing", left)
			}
		})
		t.Run("with no roost a run that sanitizes is refused, --out or not", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			cwd := workTree(t)
			t.Chdir(cwd)
			out := filepath.Join(t.TempDir(), "out")
			for _, extra := range [][]string{{"--key", keyFile(t)}, {"--key", keyFile(t), "--out", out}} {
				if got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), extra...)...); got.code != 2 {
					t.Errorf("%q with no roost exited %d, want 2 (stderr %q)", extra, got.code, got.stderr)
				}
			}
			gone(t, filepath.Join(cwd, "captures"))
			nothingReached(t, b, out)
		})
		t.Run("no key lets the run go on and sanitize", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r := gitRoost(t)
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r)...)
			if got.code != 0 || count(b.Log(), "POST", coll) != 1 {
				t.Errorf("exit %d (stderr %q), want 0 and the login", got.code, got.stderr)
			}
			if _, err := os.Stat(filepath.Join(r, "captures", "sanitized")); err != nil {
				t.Errorf("no sanitized capture in the roost: %v", err)
			}
		})
	})
}
