// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/cli/roosttools"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// childArgs carries a re-executed test binary's command line, one argument per line.
const childArgs = "CAPTURE_TEST_CHILD_ARGS"

func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv(childArgs); ok {
		os.Exit(exit.Code(invoked(context.Background(), os.Stdin, os.Stderr, strings.Split(args, "\n")...)))
	}
	// The first Notify starts the runtime's signal goroutine; were it a bubble's, a later Notify outside
	// that bubble would be fatal.
	primed := make(chan os.Signal, 1)
	signal.Notify(primed, syscall.SIGWINCH)
	signal.Stop(primed)
	// The resolver loads its configuration on first use, which a bubble's first lookup must not be the one to do.
	_, _ = (&net.Resolver{PreferGo: true}).LookupHost(context.Background(), "localhost")
	os.Exit(testkit.Isolated(m.Run))
}

// tyto is the program that the commands are run in.
var tyto = config.Program{Name: "tyto", Env: "TYTO_"}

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

func withCredentials(t *testing.T) {
	t.Helper()
	withoutTytoEnv(t)
	t.Setenv("TYTO_USER", user)
	t.Setenv("TYTO_PASSWORD", password)
}

func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// cliArgs is a command line for a quick run: no pacing, and where the build allows, no back-off.
func cliArgs(t *testing.T, target, label string, extra ...string) []string {
	t.Helper()
	return fileArgs(t, append([]string{"--target", target, "--insecure", "--label", label}, extra...), true)
}

// fileArgs moves the settings of args that are no flags into a settings file, merged with the one --config names, as
// a test names them in the shape they once had. A key the file holds is the line's, which is given last. With quick,
// the run has no pacing, and no back-off where the build lets the file say so.
func fileArgs(t *testing.T, args []string, quick bool) []string {
	t.Helper()
	moved := map[string]bool{}
	for _, f := range capture.Flags {
		if f.Where == config.Config || f.Where == config.Default && fixedFromFile {
			moved[f.Name] = true
		}
	}
	keys := map[string]string{}
	var rest, files []string
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
		switch {
		case !strings.HasPrefix(args[i], "--"):
			rest = append(rest, args[i])
		case name == "config" && joined:
			files = append(files, value)
		case name == "config" && i+1 < len(args):
			i++
			files = append(files, args[i])
		case moved[name] && joined:
			keys[name] = value
		case moved[name] && i+1 < len(args):
			i++
			keys[name] = args[i]
		default:
			rest = append(rest, args[i])
		}
	}
	held := map[string]string{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for line := range strings.Lines(string(data)) {
			name, _, _ := strings.Cut(line, ":")
			if seen[name] {
				t.Fatalf("%s is twice in %s: give the line as it is", name, file)
			}
			seen[name] = true
			held[name] = strings.TrimSuffix(line, "\n") + "\n"
		}
	}
	if quick {
		for name, off := range map[string]string{"interval": "0s", "backoff-base": "0s", "backoff-cap": "0s", "retries": "0",
			"latency-factor": "0"} {
			_, given := keys[name]
			_, inFile := held[name]
			if moved[name] && !given && !inFile {
				keys[name] = off
			}
		}
	}
	if len(keys) == 0 && len(files) <= 1 {
		for _, file := range files {
			rest = append(rest, "--config", file)
		}
		return rest
	}
	for name, v := range keys {
		held[name] = name + ": " + strconv.Quote(v) + "\n"
	}
	var body strings.Builder
	for _, name := range slices.Sorted(maps.Keys(held)) {
		body.WriteString(held[name])
	}
	return append(rest, "--config", writeConfig(t, body.String()))
}

type ran struct {
	code   int
	stderr string
}

// invoked runs tyto capture --raw with the command line argv, as the binary parses and reports it, on stdin and
// stderr. Its error carries the exit code.
func invoked(ctx context.Context, stdin io.Reader, stderr io.Writer, argv ...string) error {
	root := cli.New(tyto, "", roosttools.Tools(), os.Environ())
	if code := cli.Run(ctx, root, append([]string{"capture", "--raw"}, argv...), stdin, io.Discard, stderr); code != 0 {
		return exit.Child(code, nil)
	}
	return nil
}

// plain is a command line against b writing to out, then extra, given as it is.
func plain(b *bmc, out string, extra ...string) []string {
	return append([]string{"--target", "https://" + b.Addr(), "--insecure", "--label", "plat", "--out", out}, extra...)
}

// command is tyto capture on args, the settings that are no flags moved to a file.
func command(t *testing.T, args ...string) ran {
	t.Helper()
	return asGiven(t, fileArgs(t, args, false)...)
}

// asGiven is tyto capture on exactly args.
func asGiven(t *testing.T, args ...string) ran {
	t.Helper()
	var stderr bytes.Buffer
	stdin := devNull(t)
	done := make(chan error, 1)
	go func() { done <- invoked(t.Context(), stdin, &stderr, args...) }()
	select {
	case err := <-done:
		return ran{exit.Code(err), stderr.String()}
	case <-time.After(wallLimit(t)):
		t.Fatalf("tyto capture %q did not end", args)
	}
	return ran{}
}

// nothingReached holds when no output was made and the stub saw no connection before the
// test's own, which it makes now: the stub numbers connections in accept order.
func nothingReached(t *testing.T, b *bmc, out string) {
	t.Helper()
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the output %s was made (%v)", out, err)
	}
	c, err := tls.Dial("tcp", b.Addr(), insecure)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "GET /redfish HTTP/1.1\r\nHost: probe\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitLog(func(l []stubbmc.Entry) bool { return len(l) > 0 }, wallLimit(t)); err != nil {
		t.Fatal(err)
	}
	if log := b.Log(); len(log) != 1 || log[0].ConnID != 1 {
		t.Fatalf("the stub saw the command: %+v", log)
	}
}

// errWordsFlag are the fixed words of a flag the command line or the library refuses.
const errWordsFlag = "a flag or an argument is unknown or malformed: see tyto capture --help"

func usage(t *testing.T, args ...string) {
	t.Helper()
	got := command(t, args...)
	if got.code != 2 {
		t.Fatalf("tyto capture %q exited %d, want 2 (stderr %q)", args, got.code, got.stderr)
	}
	if !strings.Contains(got.stderr, "\ntyto capture: ") && !strings.HasPrefix(got.stderr, "tyto capture: ") {
		t.Errorf("tyto capture %q: stderr %q, want the usage error reported", args, got.stderr)
	}
}

// logLines parses stderr as logx lines, failing the test for any line that is not one.
func logLines(t *testing.T, stderr string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(stderr) {
		if strings.HasPrefix(line, "tyto capture: ") {
			continue
		}
		var l map[string]any
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Errorf("stderr line %q is not JSON: %v", line, err)
			continue
		}
		for _, k := range []string{"ts", "level", "msg", "component"} {
			if _, ok := l[k]; !ok {
				t.Errorf("stderr line %q has no %s", line, k)
			}
		}
		lines = append(lines, l)
	}
	return lines
}

// mentions holds when a value of the line other than its time holds s.
func mentions(l map[string]any, s string) bool {
	for k, v := range l {
		if v, ok := v.(string); ok && k != "ts" && strings.Contains(v, s) {
			return true
		}
	}
	return false
}

// settings is the configuration dumped on stderr, which must be one line, by flag name.
func settings(t *testing.T, stderr string) map[string]struct{ Value, Source string } {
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

// dumped holds when the dump gives the flag name its value and source.
func dumped(t *testing.T, stderr, name, value, source string) {
	t.Helper()
	if got, ok := settings(t, stderr)[name]; !ok || got.Value != value || got.Source != source {
		t.Errorf("the dump gives %s = %q from %q (%v), want %q from %q", name, got.Value, got.Source, ok, value, source)
	}
}

// ranEnd is the line that logged how the run ended.
func ranEnd(t *testing.T, stderr string) map[string]any {
	t.Helper()
	for _, l := range logLines(t, stderr) {
		if l["msg"] == "run ended" {
			return l
		}
	}
	t.Fatalf("no run ended line on stderr:\n%s", stderr)
	return nil
}

// levels are the levels of the lines on stderr.
func levels(t *testing.T, stderr string) []any {
	t.Helper()
	var out []any
	for _, l := range logLines(t, stderr) {
		out = append(out, l["level"])
	}
	return out
}

func writeConfig(t *testing.T, yaml string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "capture.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// unreachable runs a command line whose target refuses connections, exit 3 showing it was accepted,
// and returns its stderr and what capture.json recorded.
func unreachable(t *testing.T, extra ...string) (string, capdir.Capture) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	args := cliArgs(t, "https://"+refusingAddr(t), "plat", append([]string{"--out", out}, extra...)...)
	got := command(t, args...)
	if got.code != 3 {
		t.Fatalf("tyto capture %q exited %d, want 3 (stderr %q)", args, got.code, got.stderr)
	}
	d, err := capdir.Open(out)
	if err != nil {
		t.Fatalf("the output does not read back: %v", err)
	}
	defer d.Close()
	return got.stderr, d.Capture
}

func TestCommandLine(t *testing.T) {
	t.Run("the settings dump holds neither credential, key nor value", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", filepath.Join(t.TempDir(), "out"), "--no-probes")...)
		if got.code != 0 {
			t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		dump := settings(t, got.stderr)
		for _, name := range []string{"user", "password"} {
			if v, ok := dump[name]; ok {
				t.Errorf("the dump holds %s: %v", name, v)
			}
		}
		if _, ok := dump["label"]; !ok {
			t.Error("the dump holds no label: the probe of the dump found nothing")
		}
		if strings.Contains(got.stderr, password) {
			t.Errorf("stderr holds the password: %s", got.stderr)
		}
	})

	t.Run("--insecure takes the leaf unverified, warning once across handshakes and naming it for a pin", func(t *testing.T) {
		withCredentials(t)
		cert, _ := testCertificate(t)
		b := serve(t, func(sc *stubbmc.Script) {
			withCertificate(cert)(sc)
			sc.Rules = append(sc.Rules, closing("/redfish"), linkedRoot)
		})
		args := cliArgs(t, "https://"+b.Addr(), "plat", "--no-probes")
		got := command(t, append(args, "--out", filepath.Join(t.TempDir(), "out"))...)
		var fps []string
		for _, l := range logLines(t, got.stderr) {
			if l["level"] == "warn" {
				fp, _ := l["leafSha256"].(string)
				fps = append(fps, fp)
			}
		}
		if n := handshakes(b); n < 2 {
			t.Fatalf("the run made %d handshakes, want several for the warning to be counted", n)
		}
		if got.code != 0 || len(fps) != 1 || fps[0] == "" {
			t.Fatalf("command exited %d, warnings naming %q, stderr %q; want 0 and one warning naming the leaf", got.code, fps,
				got.stderr)
		}
		fp := fps[0]
		again := command(t, append(args, "--out", filepath.Join(t.TempDir(), "out"), "--tls-fingerprint", fp)...)
		if again.code != 0 || slices.Contains(levels(t, again.stderr), "warn") {
			t.Errorf("pinned to the fingerprint the warning named: exit %d, stderr %q; want 0 and no warning", again.code,
				again.stderr)
		}
	})

	t.Run("a run that does not complete logs its stop and exit at error level", func(t *testing.T) {
		withCredentials(t)
		stderr, _ := unreachable(t)
		end := ranEnd(t, stderr)
		if end["level"] != "error" || end["stop"] != "unreachable" || end["exit"] != float64(3) || end["leafSha256"] != nil {
			t.Errorf("the run's end logged as %v; want error level, stop unreachable, exit 3, and no leaf", end)
		}
	})

	t.Run("dumps the effective configuration on one line, every flag with its value and source", func(t *testing.T) {
		withCredentials(t)
		stderr, _ := unreachable(t, "--timeout", "7s", "--config", writeConfig(t, "note: from the file\ncontroller: satellite\n"))
		var want []string
		for _, f := range capture.Flags {
			if f.Name != "config" && !f.Secret {
				want = append(want, f.Name)
			}
		}
		got := slices.Sorted(maps.Keys(settings(t, stderr)))
		if slices.Sort(want); !slices.Equal(got, want) {
			t.Errorf("the dump names %v, want every flag but --config: %v", got, want)
		}
		dumped(t, stderr, "timeout", "7s", "file")
		dumped(t, stderr, "controller", "satellite", "file")
		dumped(t, stderr, "note", "from the file", "file")
		dumped(t, stderr, "auth", "session", "default")
	})

	t.Run("--target and --label are taken from the file", func(t *testing.T) {
		withCredentials(t)
		out := filepath.Join(t.TempDir(), "out")
		file := writeConfig(t, "target: https://"+refusingAddr(t)+"\nlabel: from-file\ninterval: 0s\n")
		if got := command(t, "--config", file, "--out", out); got.code != 3 {
			t.Fatalf("command exited %d, want 3: the run went ahead and found the target unreachable (stderr %q)",
				got.code, got.stderr)
		}
		if c := captured(t, out); c.PlatformID != "from-file" {
			t.Errorf("capture.json platformId %q, want from-file", c.PlatformID)
		}
	})

	t.Run("a target with user information never reaches stderr, from a flag", func(t *testing.T) {
		const secret = "hunter2-9f2c"
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		target := "https://admin:" + secret + "@" + b.Addr()
		for name, args := range map[string][]string{
			"flag": cliArgs(t, target, "plat", "--out", out),
		} {
			t.Run(name, func(t *testing.T) {
				withCredentials(t)
				got := command(t, args...)
				if got.code != 2 {
					t.Fatalf("command exited %d, want 2 (stderr %q)", got.code, got.stderr)
				}
				leaked(t, "stderr", []byte(got.stderr), []string{secret, "admin:" + secret, b.Addr()})
				if strings.Contains(got.stderr, `"msg":"config"`) {
					t.Errorf("stderr %q: the configuration was dumped before it was valid", got.stderr)
				}
			})
		}
		nothingReached(t, b, out)
	})

	t.Run("a refused platform or output is not dumped", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		for _, args := range [][]string{cliArgs(t, "https://"+b.Addr(), "a/b", "--out", out),
			cliArgs(t, "https://"+b.Addr(), "plat", "--out", filepath.Join(workTree(t), "tracked", "out"))} {
			got := command(t, args...)
			if got.code != 2 || strings.Contains(got.stderr, `"msg":"config"`) {
				t.Fatalf("tyto capture %q exited %d, stderr %q; want 2 and no dump", args, got.code, got.stderr)
			}
		}
		nothingReached(t, b, out)
	})

	t.Run("credentials never appear in the dump", func(t *testing.T) {
		withoutTytoEnv(t)
		const operator, secret = "operator-9f2c", "s3\"c\\r<&>:%\u00e9t-9f2c"
		t.Setenv("TYTO_USER", operator)
		t.Setenv("TYTO_PASSWORD", secret)
		stderr, _ := unreachable(t)
		leaked(t, "stderr", []byte(stderr), []string{operator, secret, operator + ":" + secret})
		logLines(t, stderr)
	})

	t.Run("a flag error names no value", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		const value = "HUNTER2"
		for _, extra := range [][]string{
			{"--no-such-flag=" + value},
			{"--config", filepath.Join(t.TempDir(), value+".yaml")},
			{"--config", t.TempDir() + "/" + value + "/"},
		} {
			args := plain(b, out, extra...)
			got := asGiven(t, args...)
			if got.code != 2 || strings.Contains(got.stderr, value) || !strings.HasPrefix(got.stderr, "tyto capture: ") {
				t.Errorf("tyto capture %q: exit %d, stderr %q; want a usage error that names no value", args, got.code,
					got.stderr)
			}
		}
		nothingReached(t, b, out)
	})
}

// settingsKept is what capture.json keeps of the settings a run was given.
type settingsKept struct {
	Platform, Role, Auth, Note           string
	TimeoutMS, MaxRequests, MaxRuntimeMS int
	LogPages, LogEntries, MaxLinks       int
	MaxLinkBytes, MaxBody                int64
}

func settingsKeptOf(c capdir.Capture) settingsKept {
	l := c.Limits
	return settingsKept{c.PlatformID, c.Role, c.Auth, c.Note, l.TimeoutMS, l.MaxRequests, l.MaxRuntimeMS, l.LogPages,
		l.LogEntries, l.MaxLinks, l.MaxLinkBytes, l.MaxBody}
}

func TestCommandRecordsSettings(t *testing.T) {
	t.Run("T-CAP-270", func(t *testing.T) {
		withCredentials(t)
		base := settingsKept{Platform: "plat", Role: "bmc", Auth: "session", TimeoutMS: 60000, MaxRequests: 50000,
			MaxRuntimeMS: 2 * 3600 * 1000,
			LogPages:     2, LogEntries: 20, MaxLinks: 500000, MaxLinkBytes: 256 << 20, MaxBody: 64 << 20}
		fromFile := writeConfig(t, "timeout: 13s\ncontroller: satellite-file\nnote: from the file\n")
		for _, c := range []struct {
			name  string
			extra []string
			set   func(*settingsKept)
		}{
			{"a run given no setting takes the defaults", nil, func(*settingsKept) {}},
			{"the flags, and a timeout from the file", []string{"--controller", "satellite", "--auth", "basic",
				"--max-requests", "12345", "--max-runtime", "30m", "--config", writeConfig(t, "timeout: 7s\n")},
				func(r *settingsKept) {
					r.Role, r.Auth, r.TimeoutMS, r.MaxRequests, r.MaxRuntimeMS = "satellite", "basic", 7000, 12345, 1800000
				}},
			{"a note, and a fingerprint in upper-case pairs", []string{"--note", "a note", "--tls-fingerprint",
				strings.TrimSuffix(strings.Repeat("AB:", 32), ":")}, func(r *settingsKept) { r.Note = "a note" }},
			{"log bounds of zero are zero", []string{"--log-pages", "0", "--log-entries", "0"},
				func(r *settingsKept) { r.LogPages, r.LogEntries = 0, 0 }},
			{"sizes written with KiB and MiB are bytes", []string{"--max-link-bytes", "64MiB", "--max-body", "4096KiB"},
				func(r *settingsKept) { r.MaxLinkBytes, r.MaxBody = 64<<20, 4<<20 }},
			{"sizes of a few KiB and MiB", []string{"--max-link-bytes", "4KiB", "--max-body", "3MiB"},
				func(r *settingsKept) { r.MaxLinkBytes, r.MaxBody = 4<<10, 3<<20 }},
			{"a size in bytes, and a timeout below a millisecond", []string{"--max-link-bytes", "1000", "--max-body", "64KiB",
				"--timeout", "1ns"}, func(r *settingsKept) { r.MaxLinkBytes, r.MaxBody, r.TimeoutMS = 1000, 64<<10, 0 }},
			{"the body bound at its ceiling", []string{"--max-body", "1024MiB"}, func(r *settingsKept) { r.MaxBody = 1 << 30 }},
			{"the file beats the defaults", []string{"--config", fromFile}, func(r *settingsKept) {
				r.Role, r.Note, r.TimeoutMS = "satellite-file", "from the file", 13000
			}},
			{"a flag beats the file", []string{"--controller", "satellite-flag", "--config", fromFile},
				func(r *settingsKept) { r.Role, r.Note, r.TimeoutMS = "satellite-flag", "from the file", 13000 }},
		} {
			t.Run(c.name, func(t *testing.T) {
				want := base
				c.set(&want)
				if _, got := unreachable(t, c.extra...); settingsKeptOf(got) != want {
					t.Errorf("capture.json records %+v, want %+v", settingsKeptOf(got), want)
				}
			})
		}
		for _, c := range []struct {
			name, auth, logout string
			extra              []string
		}{
			{"a session is made and logged out by default", "session", "ok", nil},
			{"--auth basic makes no session", "basic", "none", []string{"--auth", "basic"}},
		} {
			t.Run(c.name, func(t *testing.T) {
				b := serve(t, nil)
				out := filepath.Join(t.TempDir(), "out")
				args := cliArgs(t, "https://"+b.Addr(), "plat", append([]string{"--out", out, "--no-probes"}, c.extra...)...)
				if got := command(t, args...); got.code != 0 {
					t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
				}
				if got := captured(t, out); got.Auth != c.auth || got.Logout != c.logout {
					t.Errorf("capture.json auth %q, logout %q; want %q, %q", got.Auth, got.Logout, c.auth, c.logout)
				}
				if c.auth == "basic" {
					if err := stubbmc.Exactly(b.Log(), reqs(basicRun())); err != nil {
						t.Error(err)
					}
				}
			})
		}

		t.Run("--tls-fingerprint pins the leaf", func(t *testing.T) {
			withCredentials(t)
			fingerprint := strings.Repeat("ab", 32)
			cert, leaf := testCertificate(t)
			sum := sha256.Sum256(leaf.Raw)
			for fp, code := range map[string]int{hex.EncodeToString(sum[:]): 0, fingerprint: 3} {
				b := serve(t, func(sc *stubbmc.Script) {
					withCertificate(cert)(sc)
					sc.Rules = append(sc.Rules, linkedRoot)
				})
				out := filepath.Join(t.TempDir(), "out")
				args := fileArgs(t, []string{"--target", "https://" + b.Addr(), "--label", "plat", "--out", out,
					"--tls-fingerprint", fp}, true)
				got := command(t, args...)
				if got.code != code {
					t.Fatalf("--tls-fingerprint %s: command exited %d, want %d (stderr %q)", fp, got.code, code, got.stderr)
				}
				end := ranEnd(t, got.stderr)
				if code == 0 {
					if lv := levels(t, got.stderr); slices.Contains(lv, "warn") || slices.Contains(lv, "error") {
						t.Errorf("a pinned, complete run logged at levels %v, want info alone", lv)
					}
					continue
				}
				quiet(t, b)
				if n := len(b.Log()); n != 0 {
					t.Fatalf("the stub received %d requests over the unpinned connection", n)
				}
				if end["level"] != "error" || end["stop"] != "pin" || end["exit"] != float64(3) ||
					end["leafSha256"] != hex.EncodeToString(sum[:]) {
					t.Errorf("the run's end logged as %v; want error level, stop pin, exit 3 and the leaf %x", end, sum)
				}
			}
		})

	})
}

// refusal holds when a command line exited 2 with the one error line why.
func refusal(t *testing.T, why string, args ...string) {
	t.Helper()
	refusedWith(t, command(t, args...), why)
}

// refusedWith is refusal for a run already made.
func refusedWith(t *testing.T, got ran, why string) {
	t.Helper()
	// The quick run's own settings come first in the file in a tagged build, so the line a key is on is not the test's.
	stderr := regexp.MustCompile(`config file: line [0-9]+: `).ReplaceAllString(got.stderr, "config file: ")
	if got.code != 2 || stderr != "tyto capture: "+why+"\n" {
		t.Errorf("exit %d, stderr %q; want 2 and %q", got.code, got.stderr, why)
	}
}

func TestCommandRefusals(t *testing.T) {
	t.Run("T-CAP-271", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		at := "https://" + b.Addr()
		with := func(extra ...string) []string {
			return cliArgs(t, at, "plat", append([]string{"--out", out}, extra...)...)
		}
		size := func(key, value string) []string { return with("--config", writeConfig(t, key+": "+value+"\n")) }
		const (
			bodyForm    = "--max-body is a count of bytes, KiB or MiB"
			linkForm    = "--max-link-bytes is a count of bytes, KiB or MiB"
			targetForm  = "--target is https://host[:port]"
			unknownForm = "a flag or an argument is unknown or malformed: see tyto capture --help"
			pinForm     = "--tls-fingerprint is a SHA-256 in hex"
			bodyCeil    = "--max-body is at most 1024MiB"
		)
		fingerprint := strings.Repeat("ab", 32)
		for _, c := range []struct {
			name string
			args []string
			why  string
		}{
			{"a target of http", cliArgs(t, "http://"+b.Addr(), "plat", "--out", out), targetForm},
			{"a target of ftp", cliArgs(t, "ftp://"+b.Addr(), "plat", "--out", out), targetForm},
			{"a target with no scheme", cliArgs(t, b.Addr(), "plat", "--out", out), targetForm},
			{"a target with a path", cliArgs(t, at+"/redfish/v1", "plat", "--out", out), targetForm},
			{"a target with a query", cliArgs(t, at+"?x=1", "plat", "--out", out), targetForm},
			{"a target with a user", cliArgs(t, "https://admin@"+b.Addr(), "plat", "--out", out), targetForm},
			{"a label of dots", cliArgs(t, at, "..", "--out", out), "label \"..\" is not one path element"},
			{"a label with a slash", cliArgs(t, at, "a/b", "--out", out), "label \"a/b\" is not one path element"},
			{"a label of nothing", cliArgs(t, at, "", "--out", out), "--label is required"},
			{"an unknown flag", with("--no-such-flag"), unknownForm},
			{"a positional argument", with("extra"), unknownForm},
			{"an authentication that is a token", with("--auth", "token"), "--auth is session or basic"},
			{"a family that is none", with("--family", "no-such-family"), "--family names no family this build or the roost has"},
			{"a key of the file that is none", with("--config", writeConfig(t, "no-such-key: 1\n")),
				"config file: an unknown key"},
			{"a user in the file", with("--config", writeConfig(t, "user: "+user+"\n")),
				"config file: user is a credential: set TYTO_USER in the environment"},
			{"a password in the file", with("--config", writeConfig(t, "password: "+password+"\n")),
				"config file: password is a credential: set TYTO_PASSWORD in the environment"},
			{"a link size below zero", with("--max-link-bytes", "-1"), linkForm},
			{"a link size of 2GiB", with("--max-link-bytes", "2GiB"), linkForm},
			{"a link size with a unit of KB", with("--max-link-bytes", "1KB"), linkForm},
			{"a body size with a plus", with("--max-body", "+1"), bodyForm},
			{"a body size with a fraction", with("--max-body", "1.5MiB"), bodyForm},
			{"a body size with a space", with("--max-body", "1 MiB"), bodyForm},
			{"a body size with a unit in lower case", with("--max-body", "1mib"), bodyForm},
			{"a body size of a unit alone", with("--max-body", "MiB"), bodyForm},
			{"a body size that overflows", with("--max-body", "9223372036854775807MiB"), bodyForm},
			{"a body size over the ceiling in MiB", with("--max-body", "1025MiB"), bodyCeil},
			{"a body size over the ceiling in bytes", with("--max-body", "1073741825"), bodyCeil},
			{"a link count of zero in the file", size("max-links", "0"), "--max-links is a count above zero"},
			{"a link size of zero in the file", size("max-link-bytes", "0"),
				"--max-link-bytes is a count of bytes, KiB or MiB above zero"},
			{"a body size of zero in the file", size("max-body", "0"), "--max-body is a count of bytes, KiB or MiB above zero"},
			{"a fingerprint that is short", with("--tls-fingerprint", fingerprint[2:]), pinForm},
			{"a fingerprint that is long", with("--tls-fingerprint", fingerprint+"ab"), pinForm},
			{"a fingerprint that is no hex", with("--tls-fingerprint", strings.Repeat("zz", 32)), pinForm},
		} {
			t.Run(c.name, func(t *testing.T) { refusal(t, c.why, c.args...) })
		}
		// A file the test means as it is, not merged into the quick run's.
		for _, c := range []struct{ name, file, why string }{
			{"a settings file that is a list", writeConfig(t, "- interval\n"),
				"config file: want a mapping of flag names to values"},
			{"a settings file that holds a key twice", writeConfig(t, "interval: 1s\ninterval: 2s\n"),
				"config file has a key twice"},
			{"a settings file that is not there", filepath.Join(t.TempDir(), "missing.yaml"),
				"--config names no regular file of at most 1 MiB that can be read"},
		} {
			t.Run(c.name, func(t *testing.T) { refusedWith(t, asGiven(t, plain(b, out, "--config", c.file)...), c.why) })
		}
		for _, unset := range []string{"TYTO_USER", "TYTO_PASSWORD"} {
			t.Run("no "+unset, func(t *testing.T) {
				withCredentials(t)
				os.Unsetenv(unset)
				refusal(t, "TYTO_USER and TYTO_PASSWORD are not both set, and standard input and error are not both terminals",
					with()...)
			})
		}
		t.Run("a target and a label are required, and the error names the one missing", func(t *testing.T) {
			for missing, args := range map[string][]string{
				"--target": {"--label", "plat", "--out", out},
				"--label":  {"--target", at, "--out", out},
			} {
				got := command(t, args...)
				if got.code != 2 || !strings.HasSuffix(got.stderr, "tyto capture: "+missing+" is required\n") {
					t.Errorf("tyto capture %q: exit %d, stderr %q; want 2 and the error to name %s", args, got.code,
						got.stderr, missing)
				}
			}
		})
		nothingReached(t, b, out)
	})
}

func TestCommandEnd(t *testing.T) {
	t.Run("a second signal abandons the logout", func(t *testing.T) {
		b := serve(t, func(sc *stubbmc.Script) {
			sc.Sessions.Delete = stubbmc.DeleteHang
			sc.Rules = append(sc.Rules, fault("GET", "/redfish/v1/odata", 0, stubbmc.FaultHang))
		})
		var stderr bytes.Buffer
		child, done, out := started(t, b, &stderr)
		until(t, b, done, "the hung request", sent("GET", "/redfish/v1/odata"))
		if err := child.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		until(t, b, done, "the logout", sent("DELETE", session1))
		select {
		case <-done:
			t.Fatal("the command ended on one signal while its logout hung")
		case <-time.After(300 * time.Millisecond):
		}
		if err := child.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(wallLimit(t)):
			t.Fatal("the command did not end on the second signal")
		}
		if code := child.ProcessState.ExitCode(); code != 10 {
			t.Errorf("the command exited %d, want 10", code)
		}
		if c := captured(t, out); c.Stop != "signal" || c.Logout != "failed" {
			t.Errorf("capture.json stop %q, logout %q; want signal, failed", c.Stop, c.Logout)
		}
		if !slices.ContainsFunc(logLines(t, stderr.String()), func(l map[string]any) bool {
			return l["msg"] == "logout failed" && !mentions(l, session1) && mentions(l, "the capture's request log names it")
		}) {
			t.Errorf("stderr %q; want the abandoned logout reported, and the session to be deleted by hand", stderr.String())
		}
	})
}

// started runs the command in a child process against b, its standard error to stderr, and returns
// it, a channel that yields when it ends, and its output directory.
func started(t *testing.T, b *bmc, stderr io.Writer) (*exec.Cmd, <-chan error, string) {
	t.Helper()
	withCredentials(t)
	out := filepath.Join(t.TempDir(), "out")
	args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)
	child := exec.Command(os.Args[0])
	// A coverage build's child warns on stderr when it has nowhere to write its counters.
	child.Env = append(os.Environ(), childArgs+"="+strings.Join(args, "\n"), "GOCOVERDIR="+t.TempDir())
	child.Stderr = stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.Process.Kill() })
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	return child, done, out
}

// signalled runs the command in a child process against b, whose script hangs the odata seed,
// sends sig once that request is in, and returns the child's exit code and output directory.
func signalled(t *testing.T, b *bmc, sig syscall.Signal) (int, string) {
	t.Helper()
	child, done, out := started(t, b, nil)
	until(t, b, done, "the hung request", sent("GET", "/redfish/v1/odata"))
	if err := child.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(wallLimit(t)):
		t.Fatalf("the command did not end after %v", sig)
	}
	return child.ProcessState.ExitCode(), out
}

// workTree is a git work tree that ignores captures/raw/ and ignored/, with tracked/ and sub/deeper/.
func workTree(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/captures/raw/\n/ignored/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"tracked", "ignored", "sub/deeper"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func marked(t *testing.T, dir string) {
	t.Helper()
	if info, err := os.Lstat(filepath.Join(dir, marker.Name)); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s has no marker (%v)", dir, err)
	}
}

func TestOutputDirectory(t *testing.T) {
	t.Run("T-CAP-201", func(t *testing.T) {
		withCredentials(t)
		repo := workTree(t)
		// Nothing defaults into the working directory or the work tree holding it: with no roost a run names its output.
		refused := func(t *testing.T, wd string) {
			t.Helper()
			b := serve(t, nil)
			t.Chdir(wd)
			if got := command(t, cliArgs(t, "https://"+b.Addr(), "plat")...); got.code != 2 {
				t.Fatalf("command exited %d, want 2 (stderr %q)", got.code, got.stderr)
			}
			nothingReached(t, b, filepath.Join(repo, "captures"))
		}
		t.Run("no --out and no roost, from the work tree's root", func(t *testing.T) { refused(t, repo) })
		t.Run("no --out and no roost, from a subdirectory", func(t *testing.T) {
			refused(t, filepath.Join(repo, "sub", "deeper"))
		})
		t.Run("--out where git does not ignore it", func(t *testing.T) {
			b := serve(t, nil)
			out := filepath.Join(repo, "tracked", "out")
			usage(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
			nothingReached(t, b, out)
		})
		t.Run("--out where git ignores it", func(t *testing.T) {
			b := serve(t, nil)
			out := filepath.Join(repo, "ignored", "out")
			if got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...); got.code != 0 {
				t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			marked(t, out)
		})
	})
}

func handshakes(b *bmc) int {
	n := 0
	for _, e := range b.Events() {
		if e.Kind == stubbmc.EventHandshake {
			n++
		}
	}
	return n
}
