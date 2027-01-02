// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/api/ended"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

const adminToken = "a-token-of-a-test-for-admin"

// The test binary is tyto, and its watcher and reapers, where it is not go test that started it.
func init() {
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.") {
		main()
	}
}

// serve is the command line of a node of a modelled machine that has a host, with extra after it.
func serve(t *testing.T, extra ...string) []string {
	return append([]string{"serve", "--roost", machines.Named(t, "levels").Roost, "--platform", "levels", "--bundle", "b1",
		"--addr", "127.0.0.1:0", "--admin-addr", "127.0.0.1:0", "--ipmi-addr", "127.0.0.1:0"}, extra...)
}

// A QEMU, which the node runs once to try its settings, writes down its environment and then has tyto crash, which is told.
func TestACrashIsToldAndNoChildHasTheSwitches(t *testing.T) {
	got := make(chan ended.Ended, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e ended.Ended
		if r.URL.Path == "/v0/ended" && json.UnmarshalRead(r.Body, &e) == nil {
			select {
			case got <- e:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	at := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil { //nolint:gosec // one of them is to be run
			t.Fatal(err)
		}
		return path
	}
	env := filepath.Join(dir, "env")
	qemu := at("qemu", "#!/bin/sh\nenv > '"+env+"'\nkill -QUIT $PPID\nexec tail -f /dev/null\n")
	code, vars := at("code", "c"), at("vars", string(qemutest.NVRAM()))
	settings := at("vm.yaml", "qemu: "+qemu+"\ncode: "+code+"\nvars: "+vars+"\ndirectory: "+dir+"\n")
	cmd := exec.CommandContext(t.Context(), os.Args[0], serve(t, "--vm", settings)...)
	cmd.Env = append(os.Environ(), "TYTO_ADMIN_TOKEN="+adminToken, "TYTO_TELL="+server.URL+"/v0/ended",
		"TYTO_TELL_TOKEN=a-token-of-a-test", "TYTO_SENTRY_DSN="+strings.Replace(server.URL, "//", "//key@", 1)+"/7",
		"TYTO_SENTRY_ENVIRONMENT=test", "TYTO_PROFILES=yes")
	if out, err := cmd.CombinedOutput(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 2 {
		t.Fatalf("tyto did not crash: %v: %s", err, out)
	}
	deadline, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	select {
	case e := <-got:
		if e.Program != "tyto" || e.Reason != "crashed" || !strings.HasPrefix(e.Stack, "SIGQUIT") {
			t.Errorf("told %s %s: %s", e.Program, e.Reason, e.Error)
		}
	case <-deadline.Done():
		t.Fatal("nothing was told")
	}
	text, err := os.ReadFile(env)
	if err != nil || !strings.Contains(string(text), "PATH=") {
		t.Fatal("the child wrote no environment", err)
	}
	for _, name := range []string{"TYTO_TELL", "TYTO_SENTRY", "TYTO_PROFILES"} {
		if strings.Contains(string(text), name) {
			t.Errorf("the child has a %s switch", name)
		}
	}
}

// A run that fails tells the last line that it wrote on standard error, and writes it there as ever.
func TestTheErrorOfARunIsTold(t *testing.T) {
	got := make(chan ended.Ended, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e ended.Ended
		if json.UnmarshalRead(r.Body, &e) == nil {
			got <- e
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "serve", "--replay", "/nowhere")
	cmd.Env = append(os.Environ(), "TYTO_TELL="+server.URL, "TYTO_TELL_TOKEN=a-token-of-a-test", "GORACE=atexit_sleep_ms=0")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	_ = cmd.Run()
	deadline, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	select {
	case e := <-got:
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		if e.Reason != "failed" || e.Code == nil || *e.Code != 2 || e.Error != lines[len(lines)-1] || len(lines) < 2 {
			t.Errorf("told %s %q, and stderr has %q", e.Reason, e.Error, lines)
		}
	case <-deadline.Done():
		t.Fatal("nothing was told")
	}
}

// TYTO_PROFILES=yes serves Go's profiles to the operator, and without it there is no such page.
func TestProfilesAreServedOnlyWithTheSwitch(t *testing.T) {
	for value, want := range map[string]int{"": http.StatusNotFound, "yes": http.StatusOK} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], serve(t)...)
		cmd.Env = append(os.Environ(), "TYTO_ADMIN_TOKEN="+adminToken, "TYTO_PROFILES="+value, "GORACE=atexit_sleep_ms=0")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		admin := ""
		for lines := bufio.NewScanner(stdout); admin == "" && lines.Scan(); {
			if name, address, _ := strings.Cut(lines.Text(), " "); name == "admin" {
				admin = address
			}
		}
		if !strings.Contains(admin, "://") {
			admin = "http://" + admin
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, admin+"/debug/pprof/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+adminToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal("never served: ", err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("TYTO_PROFILES=%q: %d, want %d", value, res.StatusCode, want)
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
	}
}
