// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// workTree makes a git work tree that ignores ignored, one pattern a line, and returns its root.
func workTree(t *testing.T, ignored ...string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "tree")
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	testkit.Must(t, os.WriteFile(filepath.Join(root, ".gitignore"), []byte(strings.Join(ignored, "\n")+"\n"), 0o600))
	return root
}

var defaultName = regexp.MustCompile(`^` + label + `-[0-9]{8}T[0-9]{6}Z$`)

// defaultOut is the one output directory a run with no --out made under base's captures/raw.
func defaultOut(t *testing.T, base string) string {
	t.Helper()
	raw := filepath.Join(base, "captures", "raw")
	entries, err := os.ReadDir(raw)
	if err != nil || len(entries) != 1 || !defaultName.MatchString(entries[0].Name()) {
		t.Fatalf("%s holds %v (%v), want one directory named for the label and the UTC time", raw, entries, err)
	}
	return filepath.Join(raw, entries[0].Name())
}

// markerFirst, set by the testhooks build, checks the marker stands before the writer takes the first line.
var markerFirst func(t *testing.T)

func TestAtRest(t *testing.T) {
	t.Run("T-REC-232", func(t *testing.T) {
		// killed runs tyto record from dir with no --out and a umask of 000, takes one answer, and kills it.
		killed := func(t *testing.T, dir string) {
			t.Helper()
			b := serveStub(t, script(), newDriven())
			c := startCommandIn(t, dir, []string{umaskEnv + "=000"}, "--upstream", "https://"+b.Addr(), "--label", label,
				"--intent", "write", "--insecure-upstream")
			sendTo(t, c.addr, get("/redfish/v1/", c.addr))
			c.signal(t, syscall.SIGKILL)
			c.exited(t)
		}
		check := func(t *testing.T, base string) {
			t.Helper()
			out := defaultOut(t, base)
			atRest(t, out)
			if info, err := os.Lstat(filepath.Dir(out)); err != nil || info.Mode().Perm()&0o077 != 0 {
				t.Errorf("captures/raw is %v (%v), want no access for group or others", info.Mode(), err)
			}
			f, err := os.Open(filepath.Join(out, trace.File))
			testkit.Must(t, err)
			defer f.Close()
			if _, err := trace.NewReader(f, trace.DefaultLimits); err != nil {
				t.Errorf("the killed run's trace does not read: %v", err)
			}
			if born(t, filepath.Join(out, marker.Name)) > born(t, filepath.Join(out, trace.File)) {
				t.Error("the trace file was made before the marker")
			}
		}
		t.Run("from a work tree's root the output is under its captures/raw", func(t *testing.T) {
			root := workTree(t, "/captures/raw/")
			killed(t, root)
			check(t, root)
		})
		t.Run("from a subdirectory it is under the work tree's root, not the subdirectory", func(t *testing.T) {
			root := workTree(t, "/captures/raw/")
			sub := filepath.Join(root, "sub", "deeper")
			testkit.Must(t, os.MkdirAll(sub, 0o700))
			killed(t, sub)
			check(t, root)
			if _, err := os.Lstat(filepath.Join(sub, "captures")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the subdirectory holds captures (%v)", err)
			}
		})
		t.Run("outside any work tree it is under the working directory", func(t *testing.T) {
			dir := t.TempDir()
			killed(t, dir)
			check(t, dir)
		})
		if markerFirst != nil {
			t.Run("the marker is in place before the first line is written", markerFirst)
		}
	})

	t.Run("T-REC-233", func(t *testing.T) {
		t.Run("an --out in a work tree that git does not ignore exits 2, nothing written or sent", func(t *testing.T) {
			root := workTree(t, "/ignored/")
			b := serveStub(t, script(), newDriven())
			out := filepath.Join(root, "kept", "run")
			inv := invoke(t, recordArgs(b.Addr(), out, "--intent", "write", "--listen", testkit.Loopback())...)
			if code := inv.ended(t); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if _, err := os.Lstat(filepath.Join(root, "kept")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused run made its parent (%v)", err)
			}
			if n := len(b.Events()); n != 0 {
				t.Errorf("%d upstream connections", n)
			}
		})
		t.Run("an --out at a path git ignores runs", func(t *testing.T) {
			root := workTree(t, "/ignored/")
			b := serveStub(t, script(), newDriven())
			out := filepath.Join(root, "ignored", "run")
			inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write")...)
			sendTo(t, at, get("/redfish/v1/", at))
			inv.stopped(t, 0)
			if tr := commandTrace(t, out); len(tr.Lines) != 1 {
				t.Errorf("%d lines, want 1", len(tr.Lines))
			}
		})
	})

	t.Run("T-REC-235", func(t *testing.T) {
		const (
			token    = "tok-own-logs-0235"
			password = "pw-own-logs-0235"
			serial   = "SERIAL-RAW-Q235"
		)
		basic := base64.StdEncoding.EncodeToString([]byte("op-0235:" + password))
		secrets := []string{token, password, basic, serial}
		// failing runs tyto record with --debug against upstream, sends a request carrying every secret, and returns
		// the run's stderr and output once it has stopped.
		failing := func(t *testing.T, upstream string, wantStatus string) {
			t.Helper()
			out := outPath(t)
			inv, at := serveCommand(t, "--upstream", "https://"+upstream, "--label", label, "--out", out, "--intent", "write",
				"--debug")
			c := dialAny(t, at)
			if got, err := talk(t, c, request("POST", "/redfish/v1/Systems/"+serial+"/Actions/X", at,
				`{"Password":"`+password+`"}`, "Authorization: Basic "+basic, "X-Auth-Token: "+token,
				"Content-Type: application/json")); !isReset(err) || len(got) != 0 {
				t.Errorf("the request: %.40q (%v), want a reset", got, err)
			}
			inv.stopped(t, 3)
			stderr := inv.stderr.String()
			for _, v := range append(secrets, upstream) {
				if strings.Contains(stderr, v) {
					t.Errorf("stderr holds %q", v)
				}
			}
			tr := commandTrace(t, out)
			if len(tr.Lines) != 1 || tr.Lines[0].Status.Failure != wantStatus {
				t.Fatalf("lines %+v, want one recorded %s", tr.Lines, wantStatus)
			}
			p := filepath.Join(out, "debug.jsonl")
			info, err := os.Lstat(p)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatalf("the debug log is %v (%v), want a file 0600 in the output", info, err)
			}
			data, err := os.ReadFile(p)
			testkit.Must(t, err)
			for _, v := range []string{token, password, basic} {
				if strings.Contains(string(data), v) {
					t.Errorf("the debug log holds %q", v)
				}
			}
			seen := false
			sc := bufio.NewScanner(strings.NewReader(string(data)))
			for sc.Scan() {
				var line map[string]any
				if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
					t.Fatalf("a debug line is not JSON: %v", err)
				}
				for _, v := range line {
					seen = seen || v == wantStatus
				}
			}
			if !seen {
				t.Errorf("the debug log names no %s failure", wantStatus)
			}
		}
		t.Run("a TLS failure: stderr holds no secret, path or upstream; the debug log is in the output, 0600",
			func(t *testing.T) {
				failing(t, serveStub(t, script(), newDriven()).Addr(), trace.TLS)
			})
		t.Run("a refused upstream: the same", func(t *testing.T) {
			closed := closedAddr(t)
			failing(t, closed, trace.Refused)
		})
		t.Run("an answered exchange: stderr and the debug log hold no secret; the debug log names it", func(t *testing.T) {
			const (
				bodySecret = "body-secret-0235"
				cookie     = "cookie-0235"
			)
			b := serveStub(t, script(answer("GET", "/redfish/v1/Systems/"+serial, 200, `{"Note":"`+bodySecret+`"}`, jsonType,
				wire.Header{Name: "Set-Cookie", Value: "sid=" + cookie})), newDriven())
			out := outPath(t)
			inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--debug")...)
			got := sendTo(t, at, get("/redfish/v1/Systems/"+serial, at, "Authorization: Basic "+basic, "X-Auth-Token: "+token))
			if statusOf(t, got) != 200 {
				t.Fatalf("the read: %q", firstLine(string(got)))
			}
			inv.stopped(t, 0)
			for _, v := range append(secrets, b.Addr(), bodySecret, cookie) {
				if strings.Contains(inv.stderr.String(), v) {
					t.Errorf("stderr holds %q", v)
				}
			}
			data, err := os.ReadFile(filepath.Join(out, "debug.jsonl"))
			testkit.Must(t, err)
			for _, v := range []string{token, password, basic, bodySecret, cookie} {
				if strings.Contains(string(data), v) {
					t.Errorf("the debug log holds %q", v)
				}
			}
			named := false
			sc := bufio.NewScanner(strings.NewReader(string(data)))
			for sc.Scan() {
				var line map[string]any
				if json.Unmarshal(sc.Bytes(), &line) == nil && line["status"] == float64(200) && line["seq"] == float64(1) {
					named = true
				}
			}
			if !named {
				t.Errorf("the debug log %q names no answer 200 to seq 1", data)
			}
		})
		t.Run("without --debug there is no debug log", func(t *testing.T) {
			b, out := serveStub(t, script(), newDriven()), outPath(t)
			inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write")...)
			sendTo(t, at, get("/redfish/v1/", at))
			inv.cancel()
			inv.ended(t)
			if _, err := os.Lstat(filepath.Join(out, "debug.jsonl")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a debug log without --debug (%v)", err)
			}
			verdict(t, stubbmc.Exactly(b.Log(), []stubbmc.Req{{Method: "GET", Target: "/redfish/v1/"}}))
		})
	})
}
