// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
	"github.com/sineferro/tyto/testing/gopin"
)

// fakeDriver writes a driver that prints each argument on a line, then the mode and text of the login file it is named,
// whether the file is still there when it ends, its environment, and then the line it is told to, and exits as told.
func fakeDriver(t *testing.T, line string, exit int) clients.Bmclib {
	t.Helper()
	script := `#!/bin/sh
for a in "$@"; do echo "arg $a"; done
while [ $# -gt 0 ]; do
	if [ "$1" = "-login" ]; then echo "mode $(stat -c %a "$2")"; echo "login $(cat "$2")"; echo "file $2"; fi
	shift
done
env | sort | sed 's/^/env /'
echo '` + line + `'
exit ` + string(rune('0'+exit)) + `
`
	bin := filepath.Join(t.TempDir(), "driver")
	//nolint:gosec // the test's own script, run as the driver
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return clients.BmclibAt(bin)
}

// lineDriver is a driver that prints the line it is told to, as the real one does, and exits as told.
func lineDriver(t *testing.T, line string, exit int) clients.Bmclib {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "driver")
	script := "#!/bin/sh\necho '" + line + "'\nexit " + string(rune('0'+exit)) + "\n"
	//nolint:gosec // the test's own script, run as the driver
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return clients.BmclibAt(bin)
}

func TestBmclibRun(t *testing.T) {
	login := scenario.Login{User: "u-login", Password: "pw-on-no-command-line"}
	call := scenario.Call{Addr: "127.0.0.1:8443", Login: login, Auth: "Basic"}
	lines := func(ran scenario.Ran) []string { return strings.Split(strings.TrimSpace(string(ran.Out)), "\n") }
	t.Run("the login goes in a file only its user reads, gone after the run, never on the command line", func(t *testing.T) {
		ran, err := fakeDriver(t, `{"ok":true,"status":0}`, 0).Run(t.Context(), call, "power", "get")
		if err != nil || ran.Exit != 0 {
			t.Fatalf("the run = %+v, %v", ran, err)
		}
		var file string
		for _, l := range lines(ran) {
			if strings.HasPrefix(l, "arg ") && strings.Contains(l, login.Password) {
				t.Errorf("the command line carries %q", l)
			}
			if f, ok := strings.CutPrefix(l, "file "); ok {
				file = f
			}
		}
		held := `login {"password":"pw-on-no-command-line","user":"u-login"}`
		if !slices.Contains(lines(ran), "mode 600") || !slices.Contains(lines(ran), held) {
			t.Errorf("the driver was given %q, want a 0600 file holding the login", lines(ran))
		}
		if _, err := os.Stat(file); file == "" || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the login file %q outlives the run: %v", file, err)
		}
	})
	t.Run("the driver is told the service and the authentication, then the call as it was given", func(t *testing.T) {
		withData := call
		withData.Data = `{"url":"http://a/b"}`
		ran, err := fakeDriver(t, `{"ok":true}`, 0).Run(t.Context(), withData, "media", "set", "CD")
		if err != nil {
			t.Fatal(err)
		}
		got := slices.DeleteFunc(lines(ran), func(l string) bool { return !strings.HasPrefix(l, "arg ") })
		want := []string{"arg -login", "arg -addr", "arg 127.0.0.1:8443", "arg -auth", "arg basic", "arg -d",
			`arg {"url":"http://a/b"}`, "arg media", "arg set", "arg CD"}
		if len(got) != len(want)+1 || !slices.Equal(slices.Delete(got, 1, 2), want) {
			t.Errorf("arguments %q, want %q around the login file", got, want)
		}
		session := call
		session.Auth = "Session"
		ran, err = fakeDriver(t, `{"ok":true}`, 0).Run(t.Context(), session, "power", "get")
		if err != nil || !slices.Contains(lines(ran), "arg session") || slices.Contains(lines(ran), "arg -d") {
			t.Errorf("a session login without data ran as %q, %v", lines(ran), err)
		}
	})
	t.Run("the driver is given an environment of its own", func(t *testing.T) {
		t.Setenv("HTTPS_PROXY", "http://proxy.invalid:1")
		t.Setenv("HOME", "/home/caller")
		ran, err := fakeDriver(t, `{}`, 0).Run(t.Context(), call, "power", "get")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines(ran) {
			if strings.HasPrefix(l, "env ") && (strings.Contains(l, "proxy.invalid") || strings.Contains(l, "/home/caller")) {
				t.Errorf("the driver inherited %q", l)
			}
		}
		if !slices.Contains(lines(ran), "env NO_PROXY=*") {
			t.Errorf("the driver may be given a proxy: %q", lines(ran))
		}
	})
	t.Run("a refusal is exit 1 with the status the driver prints", func(t *testing.T) {
		ran, err := lineDriver(t, `{"ok":false,"status":503}`, 1).Run(t.Context(), call, "power", "set", "on")
		if err != nil || ran.Exit != 1 || ran.Status != 503 {
			t.Errorf("the run = %+v, %v", ran, err)
		}
	})
	t.Run("a call that works reports the status the driver prints, which is none", func(t *testing.T) {
		ran, err := lineDriver(t, `{"ok":true,"state":"on","status":0}`, 0).Run(t.Context(), call, "power", "get")
		if err != nil || ran.Exit != 0 || ran.Status != 0 {
			t.Errorf("the run = %+v, %v", ran, err)
		}
	})
	t.Run("a call the driver cannot read is an error of the harness", func(t *testing.T) {
		if ran, err := fakeDriver(t, `usage`, 2).Run(t.Context(), call, "power", "toggle"); err == nil {
			t.Errorf("a usage error was a run: %+v", ran)
		}
	})
	t.Run("a token is refused before anything runs", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "ran")
		bin := filepath.Join(t.TempDir(), "driver")
		//nolint:gosec // the test's own script, run as the driver
		if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := clients.BmclibAt(bin).Run(t.Context(), scenario.Call{Addr: call.Addr, Token: "tok"}, "power", "get")
		if _, serr := os.Stat(marker); err == nil || serr == nil {
			t.Errorf("a token was run: %v, %v", err, serr)
		}
	})
	t.Run("a call with no service, or no login, or another authentication is an error", func(t *testing.T) {
		d := fakeDriver(t, `{}`, 0)
		for _, c := range []scenario.Call{{Login: login, Auth: "Basic"}, {Addr: call.Addr, Auth: "Basic"},
			{Addr: call.Addr, Login: login, Auth: "Digest"}} {
			if _, err := d.Run(t.Context(), c, "power", "get"); err == nil {
				t.Errorf("the call %+v ran", c)
			}
		}
	})
	t.Run("a driver that was never installed runs nothing", func(t *testing.T) {
		if _, err := (clients.Bmclib{}).Run(t.Context(), call, "power", "get"); err == nil {
			t.Error("a zero driver ran")
		}
	})
	t.Run("what the driver prints past the cap is cut, and said to be", func(t *testing.T) {
		bin := filepath.Join(t.TempDir(), "driver")
		//nolint:gosec // the test's own script, run as the driver
		if err := os.WriteFile(bin, []byte("#!/bin/sh\nyes x | head -c 5000000\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		ran, err := clients.BmclibAt(bin).Run(t.Context(), call, "power", "get")
		if err != nil || !ran.Cut || len(ran.Out) > 4<<20 || len(ran.Out) == 0 {
			t.Errorf("5 MB printed: %d bytes kept, cut %v, %v", len(ran.Out), ran.Cut, err)
		}
		small, err := lineDriver(t, `{"ok":true,"status":0}`, 0).Run(t.Context(), call, "power", "get")
		if err != nil || small.Cut {
			t.Errorf("a line was cut: %+v, %v", small, err)
		}
	})
	t.Run("a run that outlasts its context is an error", func(t *testing.T) {
		bin := filepath.Join(t.TempDir(), "driver")
		//nolint:gosec // the test's own script, run as the driver
		if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if ran, err := clients.BmclibAt(bin).Run(ctx, call, "power", "get"); err == nil {
			t.Errorf("a run after its context ended: %+v", ran)
		}
	})
}

// statusLines are what a driver may print, and the status each reports.
var statusLines = []struct {
	out  string
	want int
}{
	{`{"ok":false,"status":503}`, 503},
	{`{"ok":false,"status":400}` + "\n", 400},
	{`{"ok":true,"state":"on","status":0}`, 0},
	{`{"ok":false}`, 0},
	{`{"ok":false,"status":99}`, 0},
	{`{"ok":false,"status":600}`, 0},
	{`{"ok":false,"status":-5}`, 0},
	{`{"ok":false,"status":"503"}`, 0},
	{`{"ok":false,"status":1e3}`, 0},
	{`not json`, 0},
	{``, 0},
	{"\x00", 0},
	{`[]`, 0},
	{`null`, 0},
	{`{"ok":false,"status":503} trailing`, 0},
	{`{"status":503}{"status":400}`, 0},
}

func TestStatusOf(t *testing.T) {
	for _, c := range statusLines {
		if got := clients.StatusOf([]byte(c.out)); got != c.want {
			t.Errorf("%q reports %d, want %d", c.out, got, c.want)
		}
	}
}

// Whatever the driver prints, the status read from it is none or an HTTP status, and a line the driver prints reads back
// as the status it holds.
func FuzzStatusOf(f *testing.F) {
	for _, c := range statusLines {
		f.Add([]byte(c.out))
	}
	f.Fuzz(func(t *testing.T, out []byte) {
		got := clients.StatusOf(out)
		if got != 0 && (got < 100 || got > 599) {
			t.Fatalf("%q reports %d", out, got)
		}
		line, _ := json.Marshal(struct {
			OK     bool `json:"ok"`
			Status int  `json:"status"`
		}{false, got})
		if back := clients.StatusOf(line); back != got {
			t.Fatalf("%q reads back as %d, want %d", line, back, got)
		}
	})
}

// pinnedBmclib is the driver built from its pin into a directory of the test's own; unfetched ends the test where the
// pin cannot be fetched.
func pinnedBmclib(t *testing.T) (gopin.Pin, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: builds the pinned client")
	}
	pin, err := clients.BmclibPin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if pin, err = pin.Load(t.Context()); err != nil {
		if gopin.Unreachable(err) {
			unfetched(t, "bmclib", err)
		}
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "driver")
	if err := pin.Build(t.Context(), bin); err != nil {
		if gopin.Unreachable(err) {
			unfetched(t, "bmclib", err)
		}
		t.Fatal(err)
	}
	return pin, bin
}

func TestBmclibPin(t *testing.T) {
	pin, bin := pinnedBmclib(t)
	if err := pin.Verify(bin); err != nil {
		t.Errorf("the build does not verify: %v", err)
	}
	t.Run("the pin names bmclib and gofish at the versions the driver is meant for", func(t *testing.T) {
		mod, err := os.ReadFile(filepath.Join(pin.Dir, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(mod), "\n")
		for _, want := range []string{"github.com/bmc-toolbox/bmclib/v2 v2.3.6",
			"github.com/stmcginnis/gofish v0.29.0"} {
			if !slices.ContainsFunc(lines, func(l string) bool { return strings.TrimSpace(l) == want }) {
				t.Errorf("go.mod requires no %q", want)
			}
		}
		if strings.Contains(string(mod), "replace") {
			t.Error("the pin replaces a module")
		}
	})
	t.Run("the driver's own tests pass in a copy of the pin", func(t *testing.T) {
		tests, err := filepath.Glob(filepath.Join(pin.Dir, "*_test.go"))
		if err != nil || len(tests) < 2 {
			t.Fatalf("the driver's tests: %q, %v", tests, err)
		}
		for i, name := range tests {
			tests[i] = filepath.Base(name)
		}
		dir := filepath.Join(t.TempDir(), "src")
		if err := pin.Stage(dir, tests...); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly", "GOTOOLCHAIN=local")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("go test: %v\n%s", err, out)
		}
	})
}

// mediaService is a Redfish service that keeps its virtual media under its system, as some BMCs do, so that bmclib's look
// for it under the manager is answered 404, and that refuses the first body of an insert before it takes the second, or
// refuses every one if refuseAll. A refusal carries the secret, which no output of a client may quote.
func mediaService(t *testing.T, refuseAll bool) (*httptest.Server, *atomic.Bool) {
	t.Helper()
	closed := new(atomic.Bool)
	const sys, slot = "/redfish/v1/Systems/1", "/redfish/v1/Systems/1/VirtualMedia/CD"
	srv := testkit.Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		user, pass, basic := r.BasicAuth()
		path := strings.TrimSuffix(r.URL.Path, "/")
		b, _ := io.ReadAll(r.Body)
		switch {
		case path == "/redfish/v1":
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1","Id":"RootService","RedfishVersion":"1.9.0",` +
				`"Systems":{"@odata.id":"/redfish/v1/Systems"},"Managers":{"@odata.id":"/redfish/v1/Managers"},` +
				`"Links":{"Sessions":{"@odata.id":"/redfish/v1/SessionService/Sessions"}}}`))
		case path == "/redfish/v1/SessionService/Sessions" && r.Method == http.MethodPost:
			w.Header().Set("X-Auth-Token", "tok")
			w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/7")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1/SessionService/Sessions/7","Id":"7"}`))
		case path == "/redfish/v1/SessionService/Sessions/7" && r.Method == http.MethodDelete:
			closed.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case (!basic || user != "u" || pass != "p") && r.Header.Get("X-Auth-Token") != "tok":
			w.WriteHeader(http.StatusUnauthorized)
		case path == "/redfish/v1/Systems":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"` + sys + `"}],"Members@odata.count":1}`))
		case path == sys:
			_, _ = w.Write([]byte(`{"@odata.id":"` + sys + `","Id":"1","PowerState":"On",` +
				`"VirtualMedia":{"@odata.id":"` + sys + `/VirtualMedia"}}`))
		case path == sys+"/VirtualMedia":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"` + slot + `"}],"Members@odata.count":1}`))
		case path == slot:
			_, _ = w.Write([]byte(`{"@odata.id":"` + slot + `","Id":"CD","MediaTypes":["CD"],"Inserted":false,"Actions":{` +
				`"#VirtualMedia.InsertMedia":{"target":"` + slot + `/Actions/VirtualMedia.InsertMedia"},` +
				`"#VirtualMedia.EjectMedia":{"target":"` + slot + `/Actions/VirtualMedia.EjectMedia"}}}`))
		case path == slot+"/Actions/VirtualMedia.InsertMedia" && (refuseAll || strings.Contains(string(b), "WriteProtected")):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"x","message":"` + secret + `"}}`))
		case path == slot+"/Actions/VirtualMedia.InsertMedia":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, closed
}

// The driver reports the status of the service's refusal that failed the call, and none for a call that worked or that
// bmclib refused itself: a refusal on the way to either is no part of its outcome.
func TestBmclibDriverStatus(t *testing.T) {
	_, bin := pinnedBmclib(t)
	driver := clients.BmclibAt(bin)
	insert := []string{"media", "set", "CD"}
	call := func(srv *httptest.Server) scenario.Call {
		return scenario.Call{Addr: strings.TrimPrefix(srv.URL, "https://"), Login: scenario.Login{User: "u", Password: "p"},
			Auth: "Basic"}
	}
	media := func(srv *httptest.Server) scenario.Call {
		c := call(srv)
		c.Data = `{"url":"http://images.example/a.iso"}`
		return c
	}
	served := func(refuseAll bool) *httptest.Server {
		srv, _ := mediaService(t, refuseAll)
		return srv
	}
	t.Run("a call that worked after refusals reports none", func(t *testing.T) {
		ran, err := driver.Run(t.Context(), media(served(false)), insert...)
		if err != nil || ran.Exit != 0 || ran.Status != 0 {
			t.Errorf("the run = %+v, %v; out %q", ran, err, ran.Out)
		}
	})
	t.Run("a call bmclib refuses after a refusal on the way reports none", func(t *testing.T) {
		ran, err := driver.Run(t.Context(), media(served(false)), "media", "set", "Floppy")
		if err != nil || ran.Exit != 1 || ran.Status != 0 {
			t.Errorf("the run = %+v, %v; out %q", ran, err, ran.Out)
		}
	})
	t.Run("a call that failed reports the service's refusal", func(t *testing.T) {
		ran, err := driver.Run(t.Context(), media(served(true)), insert...)
		if err != nil || ran.Exit != 1 || ran.Status != http.StatusBadRequest {
			t.Errorf("the run = %+v, %v; out %q", ran, err, ran.Out)
		}
	})
	t.Run("a login the service refuses reports its 401", func(t *testing.T) {
		c := call(served(false))
		c.Login.Password = "wrong"
		ran, err := driver.Run(t.Context(), c, "power", "get")
		if err != nil || ran.Exit != 1 || ran.Status != http.StatusUnauthorized {
			t.Errorf("the run = %+v, %v; out %q", ran, err, ran.Out)
		}
	})
	t.Run("a session is closed when the call ends, whether it worked or not", func(t *testing.T) {
		for _, refuse := range []bool{false, true} {
			srv, closed := mediaService(t, refuse)
			c := media(srv)
			c.Auth = "Session"
			ran, err := driver.Run(t.Context(), c, insert...)
			if err != nil || (ran.Exit == 0) == refuse || !closed.Load() {
				t.Errorf("refused %v: the run = %+v, %v; session closed %v", refuse, ran, err, closed.Load())
			}
		}
	})
	t.Run("what the service says is never quoted", func(t *testing.T) {
		ran, err := driver.Run(t.Context(), media(served(true)), insert...)
		if err != nil || ran.Exit != 1 || strings.Contains(string(ran.Out)+string(ran.Err), secret) {
			t.Errorf("the run quoted: %q %q, %v", ran.Out, ran.Err, err)
		}
	})
}

func TestInstallBmclib(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds the pinned client")
	}
	t.Run("the driver is built into the cache and runs", func(t *testing.T) {
		// The driver's cache is a new one, but not go's build cache, which a new XDG_CACHE_HOME would also move: the
		// build would compile bmclib and its modules from nothing.
		gocache, err := exec.Command("go", "env", "GOCACHE").Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOCACHE", strings.TrimSpace(string(gocache)))
		cache := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cache)
		b, own, err := clients.InstallBmclib(t.Context())
		if err != nil && errors.Is(err, clients.ErrUnfetched) {
			unfetched(t, "bmclib", err)
		}
		if err != nil || own != "" {
			t.Fatalf("install: own %q, %v", own, err)
		}
		if built, _ := filepath.Glob(filepath.Join(cache, "tyto", "test-bmclib", "*", "bmclib-driver")); len(built) != 1 {
			t.Errorf("the driver is not in the cache: %q", built)
		}
		srv, _ := mediaService(t, false)
		call := scenario.Call{Addr: strings.TrimPrefix(srv.URL, "https://"), Login: scenario.Login{User: "u", Password: "p"},
			Auth: "Basic"}
		ran, err := b.Run(t.Context(), call, "power", "get")
		if err != nil || ran.Exit != 0 || !strings.Contains(string(ran.Out), `"state":"On"`) {
			t.Errorf("the run = %+v, %v; out %q", ran, err, ran.Out)
		}
	})
	t.Run("a cold module cache with no proxy is unfetched, to pend and never to fail", func(t *testing.T) {
		t.Setenv("GOMODCACHE", t.TempDir())
		t.Setenv("GOPROXY", "off")
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		_, own, err := clients.InstallBmclib(t.Context())
		defer os.RemoveAll(own)
		if !errors.Is(err, clients.ErrUnfetched) {
			t.Errorf("a cold cache gave %v, want ErrUnfetched", err)
		}
	})
	t.Run("a pin that cannot be built as it is is refused offline too, never pended", func(t *testing.T) {
		// The pinned module is one this module itself requires, so that a cold cache has it by now: only a pin whose
		// modules are fetched can be found incomplete.
		sums, err := os.ReadFile("../../go.sum")
		if err != nil {
			t.Fatal(err)
		}
		var sum strings.Builder
		for l := range strings.SplitSeq(string(sums), "\n") {
			if strings.HasPrefix(l, "github.com/spf13/pflag v1.1.0/go.mod ") {
				sum.WriteString(l + "\n")
			}
		}
		dir := t.TempDir()
		for name, body := range map[string]string{
			"go.mod": "module example.test/incomplete\n\ngo 1.27\n\nrequire github.com/spf13/pflag v1.1.0\n",
			"go.sum": sum.String(),
			"main.go": "package main\n\nimport (\n\t_ \"github.com/spf13/cobra\"\n\t_ \"github.com/spf13/pflag\"\n)\n\n" +
				"func main() {}\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("GOPROXY", "off")
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		pin := gopin.Pin{Dir: dir, Module: "github.com/spf13/pflag", Version: "v1.1.0", Command: ".", Name: "d",
			Sources: []string{"main.go"}, Mod: "mod"}
		_, own, err := clients.InstallBmclibPin(t.Context(), pin)
		defer os.RemoveAll(own)
		if err == nil || errors.Is(err, clients.ErrUnfetched) {
			t.Errorf("an incomplete pin offline gave %v, want a failure", err)
		}
	})
	t.Run("another failure is not unfetched", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, own, err := clients.InstallBmclib(t.Context())
		defer os.RemoveAll(own)
		if err == nil || errors.Is(err, clients.ErrUnfetched) {
			t.Errorf("a missing go gave %v, want a failure", err)
		}
	})
}
