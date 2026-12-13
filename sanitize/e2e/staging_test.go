// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/fixtures"
)

// withoutTytoEnv unsets every TYTO_ variable for the test, so the caller's shell cannot leak in.
func withoutTytoEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "TYTO_") {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
	}
}

// outsideTrees is a new directory no git work tree holds.
func outsideTrees(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			t.Fatalf("the temporary directory %s is inside the work tree %s", dir, d)
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// reportNamed is the report path a run printed, which must exist outside out.
func reportNamed(t *testing.T, r ran, out string) string {
	t.Helper()
	for l := range strings.Lines(r.stdout) {
		if p, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "tyto capture sanitize: report "); ok {
			info, err := os.Lstat(p)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Errorf("the report %s is missing or not 0600 (%v)", p, err)
			}
			if inside, err := filepath.Rel(out, p); err == nil && !strings.HasPrefix(inside, "..") {
				t.Errorf("the report %s is inside the output", p)
			}
			return p
		}
	}
	t.Fatalf("the run named no report: %q", r.stdout)
	return ""
}

// namesPath says whether a line of text other than the report's own names p whole: p followed by the line's end,
// a space or punctuation, never by more of a path, so the report's own name, which starts with p, does not count.
func namesPath(text, p string) bool {
	for l := range strings.Lines(text) {
		if strings.HasPrefix(l, "tyto capture sanitize: report ") {
			continue
		}
		for rest := strings.TrimRight(l, "\n"); ; {
			i := strings.Index(rest, p)
			if i < 0 {
				break
			}
			if end := i + len(p); end == len(rest) || strings.ContainsRune(" \t\",:;)", rune(rest[end])) {
				return true
			}
			rest = rest[i+1:]
		}
	}
	return false
}

func absent(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	return errors.Is(err, fs.ErrNotExist)
}

// entries are the names in dir; none when it does not exist.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

// stagedReport holds that the run's report is in staging under root's captures/raw/, never under
// captures/sanitized/, and that staging holds no other file of the run but under kept; it returns the report.
func stagedReport(t *testing.T, r ran, root string, kept ...string) string {
	t.Helper()
	report := reportNamed(t, r, filepath.Join(root, "captures", "sanitized"))
	raw := filepath.Join(root, "captures", "raw")
	if rel, err := filepath.Rel(raw, report); err != nil || strings.HasPrefix(rel, "..") {
		t.Errorf("the report %s is not in staging under %s", report, raw)
	}
	err := filepath.WalkDir(raw, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == report {
			return err
		}
		for _, k := range kept {
			if rel, err := filepath.Rel(k, p); err == nil && !strings.HasPrefix(rel, "..") {
				return nil
			}
		}
		t.Errorf("staging still holds %s", p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// landed holds that a clean run's capture output is at dest, unmarked, and that it landed as landedAs says.
func landed(t *testing.T, r ran, root, dest string, m fixtures.Manifest) {
	t.Helper()
	if len(openCapture(t, dest).Requests) == 0 {
		t.Errorf("the output at %s holds no line", dest)
	}
	if !absent(t, filepath.Join(dest, "UNSANITIZED")) {
		t.Error("the output that exited 0 keeps its marker")
	}
	landedAs(t, r, root, dest, m)
}

// landedAs holds what every landed output keeps: no planted value in it or its report, the report moved beside it
// with the hash of what landed, nothing of the run left in staging, and the roost's root, captures/ and
// captures/sanitized/ holding nothing else of the run.
func landedAs(t *testing.T, r ran, root, dest string, m fixtures.Manifest) {
	t.Helper()
	report := reportNamed(t, r, dest)
	if want := dest + ".sanitize-report.json"; report != want {
		t.Errorf("the report is at %s, want it beside the output at %s", report, want)
	}
	if hits := found(t, m, leftText(t, dest, report)); len(hits) > 0 {
		t.Errorf("planted values landed: %v", hits)
	}
	want := treeHash(t, dest)
	var doc struct {
		OutputSHA256 string `json:"outputSha256"`
	}
	if err := json.Unmarshal(readFile(t, report), &doc); err != nil || doc.OutputSHA256 != want {
		t.Errorf("the report's output hash %q, want that of what landed, %q (%v)", doc.OutputSHA256, want, err)
	}
	for dir, allowed := range map[string][]string{
		root:                                   {".git", ".gitignore", "captures", "families", "platforms", "roost.yaml"},
		filepath.Join(root, "captures"):        {"raw", "sanitized"},
		filepath.Join(root, "captures", "raw"): nil,
		filepath.Join(root, "captures", "sanitized"): {filepath.Base(dest), filepath.Base(report)},
	} {
		for _, n := range entries(t, dir) {
			if !slices.Contains(allowed, n) {
				t.Errorf("the run left %s in %s", n, dir)
			}
		}
	}
}

// configLine is the effective configuration dumped on stderr, which must be one line, by flag name.
func configLine(t *testing.T, stderr string) map[string]struct{ Value, Source string } {
	t.Helper()
	var dumps []map[string]struct{ Value, Source string }
	for line := range strings.Lines(stderr) {
		var l struct {
			Msg      string
			Settings map[string]struct{ Value, Source string }
		}
		if json.Unmarshal([]byte(line), &l) == nil && l.Msg == "config" {
			dumps = append(dumps, l.Settings)
		}
	}
	if len(dumps) != 1 {
		t.Fatalf("%d config lines on stderr, want one:\n%s", len(dumps), stderr)
	}
	return dumps[0]
}

func dumpedAs(t *testing.T, stderr, name, value, source string) {
	t.Helper()
	if got, ok := configLine(t, stderr)[name]; !ok || got.Value != value || got.Source != source {
		t.Errorf("the dump gives %s = %q from %q (%v), want %q from %q", name, got.Value, got.Source, ok, value, source)
	}
}

func TestDefaultOutput(t *testing.T) {
	t.Run("T-SAN-208", func(t *testing.T) {
		in, inM := slimBuild(t)
		key := keyFile(t, testKey)
		own := slimWaivers(t)

		t.Run("a clean run is staged in captures/raw, then moved with its report into captures/sanitized", func(t *testing.T) {
			repo := aRoost(t)
			r := runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", repo)
			if r.code != 0 {
				t.Fatalf("exited %d, want 0 (stderr %q)", r.code, r.stderr)
			}
			landed(t, r, repo, filepath.Join(repo, "captures", "sanitized", "capture"), inM)
		})

		t.Run("the roost may come from the environment, and a run with none is refused with nothing made", func(t *testing.T) {
			repo, cwd := aRoost(t), outsideTrees(t)
			t.Chdir(cwd)
			before := snapshot(t, cwd)
			r := runCommand(t, "--in", in, "--key", key, "--waivers", own)
			if r.code != 2 || !strings.Contains(r.stderr, "--out or --roost is required") {
				t.Errorf("with no roost and no --out: exited %d (stderr %q), want 2 saying one is required", r.code, r.stderr)
			}
			sameSnapshot(t, "the working directory", before, snapshot(t, cwd))
			t.Setenv("TYTO_ROOST", repo)
			r = runCommand(t, "--in", in, "--key", key, "--waivers", own)
			if r.code != 0 {
				t.Fatalf("with TYTO_ROOST: exited %d, want 0 (stderr %q)", r.code, r.stderr)
			}
			landed(t, r, repo, filepath.Join(repo, "captures", "sanitized", "capture"), inM)
			sameSnapshot(t, "the working directory", before, snapshot(t, cwd))
		})

		t.Run("a run that exits non-zero stays in staging and says where", func(t *testing.T) {
			repo := aRoost(t)
			r := runCommand(t, "--in", in, "--key", key, "--roost", repo)
			if r.code != 1 {
				t.Fatalf("exited %d, want 1 for the fixture's own findings (stderr %q)", r.code, r.stderr)
			}
			if !absent(t, filepath.Join(repo, "captures", "sanitized")) {
				t.Error("a run with findings was moved out of staging")
			}
			at := filepath.Join(repo, "captures", "raw", "capture.sanitized")
			report := stagedReport(t, r, repo, at)
			if want := at + ".sanitize-report.json"; report != want {
				t.Errorf("the report is at %s, want %s", report, want)
			}
			if len(openCapture(t, at).Requests) == 0 || absent(t, filepath.Join(at, "UNSANITIZED")) {
				t.Error("the staged output is not the marked capture")
			}
			if !namesPath(r.text(), at) && !namesPath(string(readFile(t, report)), at) {
				t.Errorf("neither the run's output, its report line aside, nor its report names %s", at)
			}
		})

		t.Run("an existing destination is refused before anything is written", func(t *testing.T) {
			repo := aRoost(t)
			dest := filepath.Join(repo, "captures", "sanitized", "capture")
			writtenFile(t, filepath.Join(mkdirs(t, dest), "kept"), []byte("an earlier output"))
			before := snapshot(t, filepath.Join(repo, "captures"))
			const want = "tyto capture sanitize: the destination exists\n"
			if r := runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", repo); r.code != 2 || r.stderr != want {
				t.Errorf("exited %d (stderr %q), want 2 and %q", r.code, r.stderr, want)
			}
			sameSnapshot(t, "captures", before, snapshot(t, filepath.Join(repo, "captures")))
			if err := os.RemoveAll(dest); err != nil {
				t.Fatal(err)
			}
			r := runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", repo)
			if r.code != 0 {
				t.Fatalf("with the destination gone: exited %d, want 0 (stderr %q)", r.code, r.stderr)
			}
			landed(t, r, repo, dest, inM)
		})

		t.Run("an existing staging name is refused before anything is written, and a free one runs", func(t *testing.T) {
			repo := aRoost(t)
			taken := filepath.Join(repo, "captures", "raw", "capture.sanitized")
			writtenFile(t, filepath.Join(mkdirs(t, taken), "kept"), []byte("an earlier output"))
			before := snapshot(t, filepath.Join(repo, "captures"))
			const want = "tyto capture sanitize: the staging name or the destination exists\n"
			if r := runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", repo); r.code != 2 || r.stderr != want {
				t.Errorf("exited %d (stderr %q), want 2 and %q", r.code, r.stderr, want)
			}
			sameSnapshot(t, "captures", before, snapshot(t, filepath.Join(repo, "captures")))
			if err := os.RemoveAll(taken); err != nil {
				t.Fatal(err)
			}
			if r := runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", repo); r.code != 0 {
				t.Errorf("with the name free: exited %d, want 0 (stderr %q)", r.code, r.stderr)
			}
		})

		t.Run("--roost beside --out is ignored, even one that is no roost, which without --out is refused", func(t *testing.T) {
			notRoost := t.TempDir()
			out := filepath.Join(t.TempDir(), "out")
			r := runCommand(t, "--in", in, "--out", out, "--key", key, "--waivers", own, "--roost", notRoost)
			if r.code != 0 || absent(t, out) {
				t.Fatalf("exited %d (stderr %q), want 0 and the output at --out", r.code, r.stderr)
			}
			if got := entries(t, notRoost); len(got) != 0 {
				t.Errorf("the run wrote %v into the --roost it was to ignore", got)
			}
			const want = "tyto capture sanitize: --roost is no roost\n"
			r = runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", notRoost)
			if r.code != 2 || r.stderr != want {
				t.Errorf("without --out: exited %d (stderr %q), want 2 and %q", r.code, r.stderr, want)
			}
		})

		t.Run("IPMI dumps land under captures/sanitized/<name>, refused there when it exists", func(t *testing.T) {
			// IPMI session and user values are swept only with a Redfish run's map.
			redfishMap := filepath.Join(t.TempDir(), "map")
			sanitized(t, in, testKey, "--emit-map", redfishMap)
			input, m := ipmiBuild(t)
			extra := []string{"--map-in", redfishMap}
			clean := ownWaivers(t, input, extra...)
			repo := aRoost(t)
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			dir := filepath.Join(repo, "captures", "sanitized", "ipmi")
			writtenFile(t, filepath.Join(mkdirs(t, dir), "kept"), []byte("an earlier output"))
			before := snapshot(t, filepath.Join(repo, "captures"))
			args := append([]string{"--in", input, "--key", key, "--waivers", clean, "--roost", repo}, extra...)
			if r := runCommand(t, args...); r.code != 2 {
				t.Errorf("over an existing destination: exited %d, want 2 (stderr %q)", r.code, r.stderr)
			}
			sameSnapshot(t, "captures", before, snapshot(t, filepath.Join(repo, "captures")))
			if err := os.RemoveAll(filepath.Join(repo, "captures")); err != nil {
				t.Fatal(err)
			}
			r := runCommand(t, args...)
			if r.code != 0 {
				t.Fatalf("exited %d, want 0 (stderr %q)", r.code, r.stderr)
			}
			for _, d := range []string{filepath.Join(repo, "captures", "sanitized"), dir} {
				if info, err := os.Lstat(d); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
					t.Errorf("%s is not a 0700 directory (%v)", d, err)
				}
			}
			got, want := slices.Sorted(maps.Keys(files(t, dir))), slices.Sorted(slices.Values(ipmiNames))
			if !slices.Equal(got, want) {
				t.Errorf("%s holds %q, want the dumps", dir, got)
			}
			for name := range files(t, dir) {
				if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("%s is not 0600 (%v)", name, err)
				}
			}
			landedAs(t, r, repo, dir, m)
			if left := entries(t, tmp); len(left) > 0 {
				t.Errorf("the temp directory holds %q after the run", left)
			}
		})

		t.Run("a run of IPMI dumps with findings stays in staging and says where", func(t *testing.T) {
			input, _ := ipmiBuild(t)
			sdr := filepath.Join(input, "sdr")
			writtenFile(t, sdr, append(readFile(t, sdr), "Aux Mail         | ops@rv-sdr.example | ok\n"...))
			repo := aRoost(t)
			r := runCommand(t, "--in", input, "--key", key, "--roost", repo)
			if r.code != 1 {
				t.Fatalf("exited %d, want 1 for the fixture's own findings (stderr %q)", r.code, r.stderr)
			}
			if !absent(t, filepath.Join(repo, "captures", "sanitized")) {
				t.Error("a run with findings was moved out of staging")
			}
			raw := filepath.Join(repo, "captures", "raw")
			report := reportNamed(t, r, filepath.Join(repo, "captures", "sanitized"))
			var staged []string
			for _, n := range entries(t, raw) {
				if p := filepath.Join(raw, n); p != report {
					staged = append(staged, p)
				}
			}
			if len(staged) != 1 {
				t.Fatalf("staging holds %q besides the report, want the one output", staged)
			}
			at := staged[0]
			if absent(t, at) {
				t.Fatalf("the staged output is not at %s", at)
			}
			stagedReport(t, r, repo, staged[0])
			if !namesPath(r.text(), at) && !namesPath(string(readFile(t, report)), at) {
				t.Errorf("nothing names the staged output %s", at)
			}
		})

		t.Run("a failed run of any input leaves nothing in staging", func(t *testing.T) {
			crowded, _ := buildAs(t, fixtures.CaptureDir, "crowded", crowdedPlant())
			ipmi, _ := ipmiBuild(t)
			writtenFile(t, filepath.Join(ipmi, "fru"), []byte("\x00"+canary+"\n"))
			for _, input := range []string{crowded, ipmi} {
				repo := aRoost(t)
				if r := runCommand(t, "--in", input, "--key", key, "--roost", repo); r.code == 0 || r.code == 1 {
					t.Errorf("%s: exited %d, want a refusal", filepath.Base(input), r.code)
				}
				if left := entries(t, filepath.Join(repo, "captures", "raw")); len(left) > 0 {
					t.Errorf("%s: a failed run left %q in staging", filepath.Base(input), left)
				}
				if !absent(t, filepath.Join(repo, "captures", "sanitized")) {
					t.Errorf("%s: a failed run made captures/sanitized", filepath.Base(input))
				}
			}
		})

		t.Run("a refused capture run takes away its staged output and leaves the staging root", func(t *testing.T) {
			// The sweep lengthens the host name past the body limit the capture records, once the output is staged.
			const body = `{"HostName": "rvbox", "SerialNumber": "RVSER12345", "ManagerAddress": "198.51.100.7"}`
			grown := small(t, func(c *capdir.Capture) { c.Limits.MaxBody = int64(len(body)) }, jsonAt(sys, body))
			repo := aRoost(t)
			r := runCommand(t, "--in", grown, "--key", key, "--roost", repo)
			if r.code != 2 || !strings.Contains(r.stderr, "what the sweep made passes a limit") {
				t.Fatalf("exited %d (%q), want the refusal for an output past a limit", r.code, r.stderr)
			}
			raw := filepath.Join(repo, "captures", "raw")
			if info, err := os.Lstat(raw); err != nil || !info.IsDir() {
				t.Errorf("captures/raw after a refused run: %v; want it left, as another run may be using it", err)
			}
			if left := entries(t, raw); len(left) > 0 {
				t.Errorf("a refused run left %q in staging", left)
			}
		})

		t.Run("staging git does not ignore is refused for every input, nothing made", func(t *testing.T) {
			ipmi, _ := ipmiBuild(t)
			for _, input := range []string{in, ipmi} {
				bare := aRoost(t)
				writtenFile(t, filepath.Join(bare, ".gitignore"), []byte("/captures/sanitized/*\n"))
				if r := runCommand(t, "--in", input, "--key", key, "--roost", bare); r.code != 2 {
					t.Errorf("%s: exited %d, want 2 (stderr %q)", filepath.Base(input), r.code, r.stderr)
				}
				if !absent(t, filepath.Join(bare, "captures")) {
					t.Errorf("%s: an output was made where git does not ignore it", filepath.Base(input))
				}
			}
		})

		outside := t.TempDir()
		for what, prepare := range map[string]func(repo string){
			"a dangling symlink at the destination": func(repo string) {
				mkdirs(t, filepath.Join(repo, "captures", "sanitized"))
				at := filepath.Join(repo, "captures", "sanitized", "capture")
				if err := os.Symlink(filepath.Join(outside, "gone"), at); err != nil {
					t.Fatal(err)
				}
			},
			"captures/sanitized a symlink out of the tree": func(repo string) {
				mkdirs(t, filepath.Join(repo, "captures"))
				if err := os.Symlink(outside, filepath.Join(repo, "captures", "sanitized")); err != nil {
					t.Fatal(err)
				}
			},
		} {
			t.Run("a destination through a symlink, or a dangling one, is refused with nothing written: "+what,
				func(t *testing.T) {
					repo := aRoost(t)
					prepare(repo)
					before, beforeOut := snapshot(t, repo), snapshot(t, outside)
					if r := runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", repo); r.code != 2 {
						t.Errorf("exited %d, want 2 (stderr %q)", r.code, r.stderr)
					}
					sameSnapshot(t, "the work tree", before, snapshot(t, repo))
					sameSnapshot(t, "the directory outside", beforeOut, snapshot(t, outside))
				})
		}

		t.Run("--emit-map at or under the destination is refused, captures/ unchanged", func(t *testing.T) {
			for _, at := range []string{"capture", filepath.Join("capture", "map")} {
				repo := aRoost(t)
				mapAt := filepath.Join(repo, "captures", "sanitized", at)
				r := runCommand(t, "--in", in, "--key", key, "--waivers", own, "--roost", repo, "--emit-map", mapAt)
				if r.code != 2 {
					t.Errorf("--emit-map %s: exited %d, want 2 (stderr %q)", at, r.code, r.stderr)
				}
				if !absent(t, filepath.Join(repo, "captures")) {
					t.Errorf("--emit-map %s: captures/ was made", at)
				}
			}
		})

		t.Run("an explicit --out is never moved, and must be git-ignored whatever the input", func(t *testing.T) {
			ipmi, _ := ipmiBuild(t)
			others := []string{ipmi}
			repo := aRoost(t)
			out := filepath.Join(repo, "captures", "raw", "mine")
			if r := runSanitize(t, "--in", in, "--out", out, "--key", key, "--waivers", own); r.code != 0 {
				t.Fatalf("exited %d, want 0 (stderr %q)", r.code, r.stderr)
			}
			if len(openCapture(t, out).Requests) == 0 || !absent(t, filepath.Join(repo, "captures", "sanitized")) {
				t.Error("an explicit --out was moved")
			}
			for _, input := range others {
				name := filepath.Base(input)
				refused(t, name+" to an --out git does not ignore", "--in", input, "--out", filepath.Join(repo, name),
					"--key", key)
				if r := runSanitize(t, "--in", input, "--out", filepath.Join(repo, "captures", "raw", name), "--key",
					key); r.code != 0 && r.code != 1 {
					t.Errorf("%s to an ignored --out: exited %d (stderr %q)", name, r.code, r.stderr)
				}
			}
		})

		t.Run("settings reach the run from TYTO_KEY, --config and the flags, and are dumped", func(t *testing.T) {
			withoutTytoEnv(t)
			t.Chdir(outsideTrees(t))
			config := func(yaml string) string { return writeTemp(t, "sanitize.yaml", yaml) }
			drops := func(out string) int { return len(reportOf(t, out).Drops) }
			missing := filepath.Join(t.TempDir(), "no-key")

			t.Setenv("TYTO_KEY", key)
			envOut := filepath.Join(t.TempDir(), "from-env")
			r := runCommand(t, "--in", in, "--out", envOut)
			if r.code != 0 && r.code != 1 {
				t.Fatalf("the key from the environment: exited %d (stderr %q)", r.code, r.stderr)
			}
			if drops(envOut) == 0 {
				t.Error("logs were kept though nothing asked")
			}
			dumpedAs(t, r.stderr, "key", key, "env")
			dumpedAs(t, r.stderr, "keep-logs", "false", "default")
			var want []string
			for _, f := range sanitize.Flags {
				if f.Name != "config" {
					want = append(want, f.Name)
				}
			}
			if got := slices.Sorted(maps.Keys(configLine(t, r.stderr))); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
				t.Errorf("the dump names %v, want every flag but --config: %v", got, want)
			}

			fileOut := filepath.Join(t.TempDir(), "from-file")
			r = runCommand(t, "--in", in, "--out", fileOut, "--config", config("keep-logs: true\n"))
			if drops(fileOut) != 0 {
				t.Error("the file's keep-logs was not taken")
			}
			dumpedAs(t, r.stderr, "keep-logs", "true", "file")
			dumpedAs(t, r.stderr, "out", fileOut, "flag")

			t.Setenv("TYTO_KEY", missing)
			if r = runCommand(t, "--in", in, "--out", filepath.Join(t.TempDir(), "none")); r.code != 2 {
				t.Errorf("a key file that is not there: exited %d, want 2", r.code)
			}
		})

		t.Run("a bad setting is refused with nothing written and nothing dumped", func(t *testing.T) {
			withoutTytoEnv(t)
			t.Chdir(outsideTrees(t))
			good := filepath.Join(t.TempDir(), "good")
			r := runCommand(t, "--in", in, "--out", good, "--key", key, "--config",
				writeTemp(t, "good.yaml", "keep-logs: true\n"))
			if r.code != 0 && r.code != 1 || len(configLine(t, r.stderr)) == 0 {
				t.Fatalf("a good file: exited %d (stderr %q)", r.code, r.stderr)
			}
			for what, file := range map[string]string{
				"a file not there":       filepath.Join(t.TempDir(), "missing.yaml"),
				"a value no boolean":     writeTemp(t, "maybe.yaml", "keep-logs: maybe\n"),
				"a duration no duration": writeTemp(t, "shift.yaml", "time-shift: x\n"),
				"a file that is no text": writeTemp(t, "nul.yaml", "\x00"),
			} {
				out := filepath.Join(t.TempDir(), "out")
				r := runSanitize(t, "--in", in, "--out", out, "--key", key, "--config", file)
				if r.code != 2 || strings.Contains(r.stderr, `"msg":"config"`) || !absent(t, out) {
					t.Errorf("%s: exited %d, want 2 with no output and no dump (stderr %q)", what, r.code, r.stderr)
				}
			}
			out := filepath.Join(t.TempDir(), "out")
			const words = "a setting or the settings file is not as required"
			r = runSanitize(t, "--in", in, "--out", out, "--key", key, "--time-shift", "x")
			if r.code != 2 || !strings.Contains(r.stderr, words) || strings.Contains(r.stderr, `"msg":"config"`) ||
				!absent(t, out) {
				t.Errorf("--time-shift no duration: exited %d, want 2 naming %q with no output and no dump (stderr %q)", r.code,
					words, r.stderr)
			}
		})
		runHooked(t, "default output")
		outputPaths(t)
		everyFormVerified(t)
		stagedInputs(t)
	})
}

func TestMarkerRemoval(t *testing.T) {
	t.Run("T-SAN-036", func(t *testing.T) {
		in, _ := slimBuild(t)
		line := readFile(t, filepath.Join(in, "UNSANITIZED"))
		clean, r := sanitized(t, in, testKey, "--waivers", slimWaivers(t))
		if r.code != 0 {
			t.Fatalf("with the fixture's own findings waived: exited %d, want 0 (stderr %q)", r.code, r.stderr)
		}
		if !absent(t, filepath.Join(clean, "UNSANITIZED")) {
			t.Error("a run that exited 0 left its marker")
		}
		if got, want := reportOf(t, clean).OutputSHA256, treeHash(t, clean); got != want {
			t.Errorf("the report's output hash %q, the tree's as left %q", got, want)
		}
		for _, name := range []string{"capture.json", "requests.jsonl", "links.jsonl", "probes.jsonl", "volatile.json"} {
			if absent(t, filepath.Join(clean, name)) {
				t.Errorf("the clean output lost %s with its marker", name)
			}
		}
		kept, r := sanitized(t, in, testKey)
		if r.code != 1 {
			t.Fatalf("with the fixture's own findings open: exited %d, want 1 (stderr %q)", r.code, r.stderr)
		}
		if got, err := os.ReadFile(filepath.Join(kept, "UNSANITIZED")); err != nil || string(got) != string(line) {
			t.Errorf("a run with an open finding did not keep its input's marker line (%v)", err)
		}
	})
}

// ownWaivers is a waiver file of every finding a run on input with extra flags gives, so such a run exits 0.
func ownWaivers(t *testing.T, input string, extra ...string) string {
	t.Helper()
	first, _ := sanitized(t, input, testKey, extra...)
	var all []waiverLine
	for _, f := range reportOf(t, first).Findings {
		all = append(all, waiverFor(f, "the fixture's own"))
	}
	return writeTemp(t, "waivers.jsonl", waivers(all...))
}

func mkdirs(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
