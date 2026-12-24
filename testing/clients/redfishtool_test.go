// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
)

// pinned is the pinned client, installed once for the package's tests: an install is a venv and a pip run.
var pinned struct {
	once sync.Once
	tool clients.Redfishtool
	err  error
}

// pinnedTool is the pinned client; a test skips where it cannot be fetched.
func pinnedTool(t *testing.T) clients.Redfishtool {
	t.Helper()
	pinned.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		pinned.tool, pinned.err = clients.InstallRedfishtool(ctx, filepath.Join(filepath.Dir(probeBin), "rft"))
	})
	if errors.Is(pinned.err, clients.ErrUnfetched) {
		msg := pinned.err.Error()
		t.Skipf("the pinned redfishtool cannot be fetched: %s", msg[:min(len(msg), 300)])
	}
	if pinned.err != nil {
		t.Fatal(pinned.err)
	}
	return pinned.tool
}

// root is a Redfish service reduced to its open root and a system that Basic credentials u and p read.
func root(t *testing.T) *httptest.Server {
	t.Helper()
	srv := testkit.Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		switch {
		case r.URL.Path == "/redfish/v1/Systems/1" && u == "u" && p == "p":
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1/Systems/1","Id":"1"}`))
			return
		case r.URL.Path != "/redfish/v1" && r.URL.Path != "/redfish/v1/":
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1","Id":"RootService","RedfishVersion":"1.9.0"}`))
	}))
	srv.StartTLS()
	return srv
}

// fake is a client that writes each argument it is given on a line of its own, then the mode and the text of the
// configuration file it is named, then its home.
const fake = `#!/bin/sh
for a in "$@"; do echo "arg $a"; done
while [ $# -gt 0 ]; do
	if [ "$1" = "-c" ]; then echo "mode $(stat -c %a "$2")"; echo "config $(cat "$2")"; echo "file $2"; fi
	shift
done
echo "home $HOME"
`

func TestRedfishtoolLogin(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // the test's own script, run as the client
	if err := os.WriteFile(filepath.Join(dir, "bin", "redfishtool"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	tool := clients.ToolAt(dir)
	login := scenario.Login{User: "u-login", Password: "pw-on-no-command-line"}
	t.Run("the login goes in a file only its user reads, gone after the run, never on the command line", func(t *testing.T) {
		ran, err := tool.Run(t.Context(), scenario.Call{Addr: "127.0.0.1:1", Login: login, Auth: "Basic"}, "root")
		if err != nil || ran.Exit != 0 {
			t.Fatalf("the run = %+v, %v", ran, err)
		}
		lines := strings.Split(strings.TrimSpace(string(ran.Out)), "\n")
		var file string
		for _, l := range lines {
			if strings.HasPrefix(l, "arg ") && (strings.Contains(l, login.Password) || l == "arg -u" || l == "arg -p") {
				t.Errorf("the command line carries %q", l)
			}
			if f, ok := strings.CutPrefix(l, "file "); ok {
				file = f
			}
		}
		held := `config {"password":"pw-on-no-command-line","user":"u-login"}`
		if !slices.Contains(lines, "mode 600") || !slices.Contains(lines, held) {
			t.Errorf("the client was given %q, want a 0600 file holding the login", lines)
		}
		if _, err := os.Stat(file); file == "" || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the login file %q outlives the run: %v", file, err)
		}
		own := "home " + filepath.Join(dir, "home")
		if home := os.Getenv("HOME"); slices.Contains(lines, "home "+home) || !slices.Contains(lines, own) {
			t.Errorf("the client ran with %q, want a home of its own", lines)
		}
	})
	t.Run("data is given as the client's -d before the call, and none is given without it", func(t *testing.T) {
		call := scenario.Call{Addr: "127.0.0.1:1", Token: "tok-1", Data: `{"a":1}`}
		ran, err := tool.Run(t.Context(), call, "raw", "PATCH", "/x")
		args := slices.DeleteFunc(strings.Split(string(ran.Out), "\n"),
			func(l string) bool { return !strings.HasPrefix(l, "arg ") })
		if err != nil || !slices.Equal(args[len(args)-5:], []string{"arg -d", `arg {"a":1}`, "arg raw", "arg PATCH", "arg /x"}) {
			t.Errorf("the run with data = %q, %v", args, err)
		}
		call.Data = ""
		ran, err = tool.Run(t.Context(), call, "raw", "GET", "/x")
		if err != nil || strings.Contains(string(ran.Out), "arg -d") {
			t.Errorf("the run without data = %q, %v", ran.Out, err)
		}
	})
	t.Run("a token is passed as a token, with no file", func(t *testing.T) {
		ran, err := tool.Run(t.Context(), scenario.Call{Addr: "127.0.0.1:1", Token: "tok-1"}, "root")
		if err != nil || !strings.Contains(string(ran.Out), "arg tok-1") || strings.Contains(string(ran.Out), "arg -c") {
			t.Errorf("the run with a token = %q, %v", ran.Out, err)
		}
	})
}

func TestRedfishtoolPins(t *testing.T) {
	line := regexp.MustCompile(`^[a-z0-9-]+==[0-9][0-9a-z.]* --hash=sha256:[0-9a-f]{64}$`)
	lines := strings.Split(strings.TrimSuffix(clients.RedfishtoolPins, "\n"), "\n")
	client := false
	for _, l := range lines {
		if !line.MatchString(l) {
			t.Errorf("pin %q names no exact version and hash", l)
		}
		client = client || strings.HasPrefix(l, "redfishtool=="+clients.RedfishtoolVersion+" ")
	}
	if !client {
		t.Errorf("the pins hold no redfishtool %s", clients.RedfishtoolVersion)
	}
}

func TestRedfishtool(t *testing.T) {
	tool := pinnedTool(t)
	srv := root(t)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	t.Run("Basic credentials reach what they guard", func(t *testing.T) {
		ran, err := tool.Run(ctx, scenario.Call{Addr: addr, Login: scenario.Login{User: "u", Password: "p"}, Auth: "Basic"},
			"raw", "GET", "/redfish/v1/Systems/1")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if ran.Exit != 0 || json.Unmarshal(ran.Out, &body) != nil || body["Id"] != "1" {
			t.Fatalf("the system = %d %q %q, want 0 and the system", ran.Exit, ran.Out, ran.Err)
		}
	})
	t.Run("a call the service refuses exits non-zero and names the status", func(t *testing.T) {
		ran, err := tool.Run(ctx, scenario.Call{Addr: addr, Login: scenario.Login{User: "u", Password: "wrong"},
			Auth: "Basic"}, "raw", "GET", "/redfish/v1/Systems/1")
		if err != nil {
			t.Fatal(err)
		}
		if ran.Exit == 0 || !bytes.Contains(ran.Err, []byte("401")) {
			t.Fatalf("a wrong password = %d %q %q, want non-zero naming 401", ran.Exit, ran.Out, ran.Err)
		}
	})
	t.Run("a token is sent in place of credentials", func(t *testing.T) {
		ran, err := tool.Run(ctx, scenario.Call{Addr: addr, Token: "tok"}, "raw", "GET", "/redfish/v1/Systems/1")
		if err != nil {
			t.Fatal(err)
		}
		if ran.Exit == 0 || !bytes.Contains(ran.Err, []byte("401")) {
			t.Fatalf("a token the service does not know = %d %q %q, want refused with 401", ran.Exit, ran.Out, ran.Err)
		}
	})
	t.Run("a call with neither credentials nor a token, or no service, is refused before it runs", func(t *testing.T) {
		if _, err := tool.Run(ctx, scenario.Call{Addr: addr}, "root"); err == nil {
			t.Error("a call with nothing to log in with ran")
		}
		nowhere := scenario.Call{Login: scenario.Login{User: "u", Password: "p"}, Auth: "Basic"}
		if _, err := tool.Run(ctx, nowhere, "root"); err == nil {
			t.Error("a call naming no service ran")
		}
	})
}

func TestInstallRedfishtool(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: installs the pinned client")
	}
	pinnedTool(t)
	t.Run("a pin whose hash the file does not have is refused", func(t *testing.T) {
		bad := strings.Replace(clients.RedfishtoolPins, "sha256:2", "sha256:3", 1)
		if bad == clients.RedfishtoolPins {
			t.Fatal("the test's edit changed no hash")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		_, err := clients.InstallPins(ctx, filepath.Join(t.TempDir(), "rft"), bad)
		if err == nil || errors.Is(err, clients.ErrUnfetched) {
			t.Fatalf("install with a wrong hash = %v, want refused as a pin it cannot verify", err)
		}
	})
	t.Run("a directory that exists is refused", func(t *testing.T) {
		if _, err := clients.InstallRedfishtool(t.Context(), t.TempDir()); err == nil {
			t.Error("install into an existing directory went ahead")
		}
	})
}

// standIn is a stand-in for the pinned client at dir, a script that records its arguments and answers as told.
type standIn struct{ dir string }

func newStandIn(t *testing.T) standIn {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"bin", "home"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nd=$(dirname \"$0\")/..\nprintf '%s\\n' \"$@\" > \"$d/args\"\n" +
		"cat \"$d/out\"\ncat \"$d/err\" >&2\nexit $(cat \"$d/code\")\n"
	//nolint:gosec // the test's own script, run as the client
	if err := os.WriteFile(filepath.Join(dir, "bin", "redfishtool"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	x := standIn{dir}
	x.answer(t, "{}", "", 0)
	return x
}

func (x standIn) answer(t *testing.T, out, err string, code int) {
	t.Helper()
	for name, v := range map[string]string{"out": out, "err": err, "code": strconv.Itoa(code)} {
		if e := os.WriteFile(filepath.Join(x.dir, name), []byte(v), 0o600); e != nil {
			t.Fatal(e)
		}
	}
}

// args is what the last run was given, after the options the harness sets.
func (x standIn) args(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(x.dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestRedfishtoolRun(t *testing.T) {
	x := newStandIn(t)
	tool := clients.ToolAt(x.dir)
	call := scenario.Call{Addr: "127.0.0.1:1", Token: "tok"}
	t.Run("the exit, both outputs and the last status the client printed are the run's, its arguments last", func(t *testing.T) {
		x.answer(t, `{"Id":"x"}`, "noise\nstatus_code: 200\nstatus_code: 404\n", 3)
		ran, err := tool.Run(t.Context(), call, "Systems", "list")
		if err != nil || ran.Exit != 3 || ran.Status != 404 || string(ran.Out) != `{"Id":"x"}` ||
			!bytes.HasPrefix(ran.Err, []byte("noise")) {
			t.Fatalf("the run = %+v, %v", ran, err)
		}
		if got := x.args(t); !slices.Equal(got[len(got)-2:], []string{"Systems", "list"}) {
			t.Fatalf("args %q", got)
		}
	})
	t.Run("a run that prints no status reports 0, and a clean exit is 0", func(t *testing.T) {
		x.answer(t, "{}", "nothing", 0)
		ran, err := tool.Run(t.Context(), call, "x")
		if err != nil || ran.Exit != 0 || ran.Status != 0 {
			t.Fatalf("the run = %+v, %v", ran, err)
		}
	})
	t.Run("a client that cannot be run is an error", func(t *testing.T) {
		if _, err := clients.ToolAt(t.TempDir()).Run(t.Context(), call, "x"); err == nil {
			t.Fatal("a client with no program ran")
		}
	})
}

func TestRedfishtoolOutputCap(t *testing.T) {
	x := newStandIn(t)
	tool := clients.ToolAt(x.dir)
	const most = 4 << 20
	for _, c := range []struct {
		name     string
		out, err int
		cut      bool
	}{
		{"both outputs at the cap are kept whole", most, most, false},
		{"an output one byte past the cap is cut at it", most + 1, 1, true},
		{"an error output one byte past the cap is cut at it", 1, most + 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x.answer(t, strings.Repeat("a", c.out), strings.Repeat("b", c.err), 0)
			ran, err := tool.Run(t.Context(), scenario.Call{Addr: "127.0.0.1:1", Token: "tok"}, "x")
			if err != nil || ran.Cut != c.cut || len(ran.Out) != min(c.out, most) || len(ran.Err) != min(c.err, most) {
				t.Fatalf("the run kept %d and %d bytes, cut %v, %v; want %d and %d, cut %v", len(ran.Out), len(ran.Err),
					ran.Cut, err, min(c.out, most), min(c.err, most), c.cut)
			}
		})
	}
}

func TestRedfishtoolUninstalled(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(dir, "ran")
	//nolint:gosec // the test's own script, which must never run
	if err := os.WriteFile(filepath.Join(dir, "bin", "redfishtool"), []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	call := scenario.Call{Addr: "127.0.0.1:1", Token: "tok"}
	if _, err := (clients.Redfishtool{}).Run(t.Context(), call, "x"); err == nil {
		t.Error("a client never installed ran")
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a client never installed ran what the working directory holds: %v", err)
	}
	if _, err := clients.ToolAt(dir).Run(t.Context(), call, "x"); err != nil {
		t.Errorf("an installed client did not run: %v", err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("an installed client ran nothing: %v", err)
	}
}

func TestSetupCommandCancel(t *testing.T) {
	dir := t.TempDir()
	child, started := filepath.Join(dir, "child"), filepath.Join(dir, "started")
	for _, f := range []string{child, started} {
		if err := syscall.Mkfifo(f, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The grandchild holds one fifo open, which ends only with it; the shell says it is up on the other.
	script := `sleep 300 > "$1" & echo up > "$2"; wait`
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := clients.SetupRun(ctx, "/bin/sh", "-c", script, "sh", child, started)
		done <- err
	}()
	held, err := os.Open(child)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if b, err := os.ReadFile(started); err != nil || string(b) != "up\n" {
		t.Fatalf("the command said %q, %v", b, err)
	}
	cancel()
	if err := <-done; err == nil {
		t.Error("a cancelled command ended without an error")
	}
	_ = held.SetReadDeadline(time.Now().Add(time.Minute))
	if n, err := held.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("a child of the cancelled command is alive: read %d, %v", n, err)
	}
}
