// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
)

// probeBin is the fixture tool, built once for the package's tests from the stdlib program under testdata.
var probeBin string

// unfetched ends a test that needs the pinned client, which err says cannot be fetched: it is skipped, or fails where
// TYTO_TEST_FETCH is 1, as in CI, where a skip would leave the client untested unseen.
func unfetched(t *testing.T, client string, err error) {
	t.Helper()
	end := t.Skipf
	if os.Getenv("TYTO_TEST_FETCH") == "1" {
		end = t.Fatalf
	}
	msg := err.Error()
	end("the pinned %s cannot be fetched: %s", client, msg[:min(len(msg), 300)])
}

func TestMain(m *testing.M) { os.Exit(withProbe(m)) }

func withProbe(m *testing.M) int {
	dir, err := os.MkdirTemp("", "toolprobe-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	probeBin = filepath.Join(dir, "probe")
	build := exec.Command("go", "build", "-o", probeBin, ".")
	build.Dir = filepath.Join("testdata", "toolprobe")
	build.Env = append(os.Environ(), "GOWORK=off") // it is a module of its own, in no workspace this one is worked on in
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "the fixture tool does not build: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

// report is what the fixture tool prints in its dump mode.
type report struct {
	Argv    []string `json:"argv"`
	Env     []string `json:"env"`
	Cwd     string   `json:"cwd"`
	CwdMode string   `json:"cwdMode"`
	Entries []string `json:"entries"`
	Files   []struct {
		Flag, Path, Mode, Content string
	} `json:"files"`
	Cmdline string `json:"cmdline"`
}

// sumOf is the SHA-256 of the file at path, in hex.
func sumOf(t testing.TB, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// prebuilt is a copy of the fixture tool in a directory of the test's own, and its hash.
func prebuilt(t testing.TB) (path, sum string) {
	t.Helper()
	b, err := os.ReadFile(probeBin)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(path, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return path, sumOf(t, path)
}

// standard is a run that gives the tool its mode first, then its login, the service and the data.
const standard = `  argv: ["{args}", "{auth}", "--url", "{url}", "--host={addr}", "{data}"]
  auth:
    basic: [--login-file, "{login-file}", --auth, basic]
    session: [--login-file, "{login-file}", --auth, session]
    token: [--token-file, "{token-file}"]
`

// prebuiltYAML is a tool file for the prebuilt tool at path, with run as its run section's body.
func prebuiltYAML(path, sum, run string) string {
	return "apiVersion: roost/v1\nkind: Tool\nprebuilt:\n  path: " + path + "\n  sha256: " + sum + "\nrun:\n" + run +
		"output: json\n"
}

// makeRoost is a roost holding the tool file name.yaml and, under tools/name, the sources.
func makeRoost(t testing.TB, name, doc string, src map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "roost")
	if err := roostdir.Init(dir); err != nil {
		t.Fatal(err)
	}
	writeTool(t, dir, name, doc, src)
	return dir
}

// writeTool puts a tool file, and its sources, in a roost, replacing what was there.
func writeTool(t testing.TB, dir, name, doc string, src map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "tools"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", name+".yaml"), []byte(doc), 0o640); err != nil {
		t.Fatal(err)
	}
	for rel, body := range src {
		p := filepath.Join(dir, "tools", name, rel)
		mode := os.FileMode(0o640)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o750
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
}

// install installs the fixture as a prebuilt tool whose run section is run.
func install(t testing.TB, run string) clients.Tool {
	t.Helper()
	path, sum := prebuilt(t)
	tool, err := clients.InstallTool(context.Background(), makeRoost(t, "probe", prebuiltYAML(path, sum, run), nil), "probe",
		t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

var (
	basic = scenario.Call{Addr: "bmc.test:8443", Auth: "Basic", Login: scenario.Login{User: "operator", Password: "pw-secret"}}
	token = scenario.Call{Addr: "bmc.test:8443", Token: "tok-secret"}
)

// dump runs the tool with args, which hold its dump mode, and decodes what it reports.
func dump(t testing.TB, tool clients.Tool, c scenario.Call, args ...string) report {
	t.Helper()
	// The tool tells its directory with no link in it, so the one that it is made in has none either.
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	ran, err := tool.Run(context.Background(), c, args...)
	if err != nil {
		t.Fatal(err)
	}
	var r report
	if err := json.Unmarshal(ran.Out, &r); err != nil {
		t.Fatalf("the tool's report does not decode: %v", err)
	}
	return r
}

// watch reads a FIFO in the background, which a tool's child is handed. held closes when the child has written its
// byte to it, so that it holds the FIFO and the tool's outputs, and gone when every writer is gone.
func watch(t testing.TB) (fifo string, held, gone <-chan struct{}) {
	t.Helper()
	fifo = filepath.Join(t.TempDir(), "held")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("no FIFO: %v", err)
	}
	h, g := make(chan struct{}), make(chan struct{})
	go func() {
		f, err := os.Open(fifo)
		if err != nil {
			return
		}
		defer f.Close()
		if n, _ := f.Read(make([]byte, 1)); n == 1 {
			close(h)
		}
		_, _ = io.Copy(io.Discard, f)
		close(g)
	}()
	t.Cleanup(func() {
		// frees a reader no child ever reached
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	return fifo, h, g
}

// within fails the test if ch does not close in time; the time only bounds a bug's hang.
func within(t testing.TB, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s never happened", what)
	}
}

// contains reports whether any of list holds sub.
func contains(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
