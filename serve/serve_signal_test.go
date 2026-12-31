// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
)

// signalling is a standard output that has the process sent sig once the addresses are written to it.
type signalling struct{ sig syscall.Signal }

func (s signalling) Write(p []byte) (int, error) { return len(p), syscall.Kill(os.Getpid(), s.sig) }

// heeded has the process no longer ignore a hangup, as it does where the tests run under nohup: a Notify undoes an Ignore for
// good.
func heeded() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGHUP)
	signal.Stop(c)
}

func TestServeEnded(t *testing.T) {
	heeded()
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	dump := rootDump(t)
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String()+" ends the run, which takes its socket away", func(t *testing.T) {
			sock := filepath.Join(socketDir(t), "a.sock")
			ctx, cancel := context.WithTimeout(context.Background(), failsafe)
			defer cancel()
			err := invoked(ctx, Env{Stdout: signalling{sig}, Stderr: &guardedBuffer{}, Clock: clock.NewDriven(epoch)},
				capturedAs([]string{"--replay", dump, "--addr", testkit.Loopback(), "--admin-addr", "unix:" + sock})...)
			if exit.Code(err) != 0 || ctx.Err() != nil {
				t.Errorf("serve = %v, ended by the test's bound: %v; want 0, ended by the signal", err, ctx.Err() != nil)
			}
			if _, err := os.Lstat(sock); !os.IsNotExist(err) {
				t.Errorf("the socket's path is %v once the run ended", err)
			}
		})
	}
	t.Run("a hangup is left ignored where the run was started so, as nohup does", func(t *testing.T) {
		signal.Ignore(syscall.SIGHUP)
		t.Cleanup(heeded)
		ctx, cancel := context.WithTimeout(context.Background(), failsafe)
		defer cancel()
		served := false
		err := invoked(ctx, Env{Stdout: announced(func() { served = signal.Ignored(syscall.SIGHUP); cancel() }),
			Stderr: &guardedBuffer{}, Clock: clock.NewDriven(epoch)},
			capturedAs([]string{"--replay", dump, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback()})...)
		if exit.Code(err) != 0 || !served {
			t.Errorf("serve = %v, a hangup ignored while it served: %v; want 0 and true", err, served)
		}
	})
}

// announced is a standard output that is called once the addresses are written to it.
type announced func()

func (a announced) Write(p []byte) (int, error) { a(); return len(p), nil }

// endsInput is a standard output that ends the run's input once the addresses are written to it.
type endsInput struct{ in io.Closer }

func (e endsInput) Write(p []byte) (int, error) { return len(p), e.in.Close() }

// Every other run here has no input at all, and would fail if it read it unasked.
func TestServeEndsWithStdin(t *testing.T) {
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	line := capturedAs([]string{"--replay", rootDump(t), "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback()})
	ctx, cancel := context.WithTimeout(context.Background(), failsafe)
	defer cancel()
	in, theirs := io.Pipe()
	err := invoked(ctx, Env{Stdin: in, Stdout: endsInput{theirs}, Stderr: &guardedBuffer{}, Clock: clock.NewDriven(epoch)},
		append(line, "--end-with-stdin")...)
	if exit.Code(err) != 0 || ctx.Err() != nil {
		t.Errorf("serve = %v, ended by the test's bound: %v; want 0, ended by its input", err, ctx.Err() != nil)
	}
	if err := invoked(ctx, Env{Stdout: io.Discard, Stderr: &guardedBuffer{}}, append(line, "--end-with-stdin=x")...); exit.Code(
		err) != 2 || !strings.Contains(err.Error(), "--end-with-stdin") {
		t.Errorf("a value that is no bool: serve = %v", err)
	}
}

func TestServeSocketLeft(t *testing.T) {
	dump := rootDump(t)
	sock := filepath.Join(socketDir(t), "a.sock")
	left, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	testkit.Must(t, err)
	left.SetUnlinkOnClose(false) // as a kill leaves it
	testkit.Must(t, left.Close())
	line := []string{"--replay", dump, "--addr", testkit.Loopback(), "--admin-addr", "unix:" + sock}
	if _, admin, _ := launched(t, "", line...); admin != "unix:"+sock {
		t.Errorf("serve listens on %s in place of the socket that was left, want unix:%s", admin, sock)
	}
	if code, _, stderr := ranServe(t, "", line...); code != 2 || !strings.Contains(stderr, "has the socket open") {
		t.Errorf("a second run on the socket of one that serves: exit %d, %q", code, stderr)
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("the first run lost its socket to the second: %v", err)
	}
	c.Close()
}

func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ts") // short enough for a socket's path
	testkit.Must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// childLine is the variable that has TestServeChild serve, by the lines of its value.
const childLine = "SERVE_TEST_CHILD"

// TestServeChild is tyto serve in a process of its own, for a test that starts it.
func TestServeChild(t *testing.T) {
	line := os.Getenv(childLine)
	if line == "" {
		t.Skip("another test starts it")
	}
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	os.Exit(exit.Code(invoked(context.Background(), Env{Stdout: os.Stdout, Stderr: os.Stderr, Clock: clock.Real()},
		strings.Split(line, "\n")...)))
}

// A log that is piped to a program that has ended is lost, and the node is not: Go would end the process at its next line.
func TestServeOutlivesItsLogsReader(t *testing.T) {
	dir := t.TempDir()
	crash, path := filepath.Join(dir, "crash"), filepath.Join(dir, "software")
	testkit.Must(t, syscall.Mkfifo(crash, 0o600))
	script := "#!/bin/sh\nread x < " + crash + "\nexit 3\n"
	testkit.Must(t, os.WriteFile(path, []byte(script), 0o700)) //nolint:gosec // it is to be run
	m := machines.Named(t, "host-on")                          // whose computer has booted as the node starts
	line := modelledFrom(t, m).line("--platform", m.Machine.Platform, "--bundle", m.Bundles(t)[0], "--host-program", path,
		"--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback())
	reader, log, err := os.Pipe()
	testkit.Must(t, err)
	cmd := exec.Command(os.Args[0], "-test.run=^TestServeChild$")
	cmd.Env, cmd.Stderr = append(os.Environ(), childLine+"="+strings.Join(line, "\n")), log
	out, err := cmd.StdoutPipe()
	testkit.Must(t, err)
	testkit.Must(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	testkit.Must(t, reader.Close())
	testkit.Must(t, log.Close())
	admin := ""
	for sc := bufio.NewScanner(out); admin == "" && sc.Scan(); {
		if a, ok := strings.CutPrefix(sc.Text(), "admin "); ok {
			admin = a
		}
	}
	if admin == "" {
		t.Fatalf("the run ended before it served: %v", cmd.Wait())
	}
	testkit.Must(t, os.WriteFile(crash, []byte("now\n"), 0)) // waits for the program to read it
	ctx, cancel := context.WithTimeout(t.Context(), failsafe)
	defer cancel()
	for told := false; !told; { // the failure is listed as its line is logged
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+admin+"/admin/v1/status", nil)
		testkit.Must(t, err)
		req.Header.Set("Authorization", "Bearer "+adminSecret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("the node is gone once it has logged: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		told = strings.Contains(string(b), `"kind":"host"`)
	}
	testkit.Must(t, cmd.Process.Signal(syscall.SIGTERM))
	if err := cmd.Wait(); err != nil {
		t.Errorf("the run ended with %v, want 0 at the SIGTERM", err)
	}
}
