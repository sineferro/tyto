// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// rulesFile writes a path rules file holding body and returns its path.
func rulesFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rules.yaml")
	testkit.Must(t, os.WriteFile(p, []byte(body), 0o600))
	return p
}

// refusedCommand checks tyto record, a write run in front of b with args after, exits 2, leaving nothing at out and
// sending nothing to b.
func refusedCommand(t *testing.T, b *bmc, out string, args ...string) {
	t.Helper()
	refusedRun(t, b, out, append(recordArgs(b.Addr(), out, "--intent", "write", "--listen", testkit.Loopback()), args...)...)
}

// refusedRun checks tyto record with args alone exits 2, leaving nothing at out and sending nothing to b.
func refusedRun(t *testing.T, b *bmc, out string, args ...string) {
	t.Helper()
	inv := invoke(t, args...)
	if code := inv.ended(t); code != int(exit.Usage) {
		t.Errorf("%q: exit %d, want 2", args, code)
	}
	untouched(t, out)
	if n := len(b.Events()); n != 0 {
		t.Errorf("%q: %d upstream connections", args, n)
	}
}

func TestCommandFlags(t *testing.T) {
	t.Run("--max-auth-failures sets the limit", func(t *testing.T) {
		needFixed(t)
		b, out := serveStub(t, authScript(), newDriven()), outPath(t)
		inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--max-auth-failures", "1")...)
		if got := sendTo(t, at, request("POST", sessionsPath, at, createBody(acctUser, "wrong"),
			"Content-Type: application/json")); statusOf(t, got) != 401 {
			t.Fatalf("the refused create: %q", firstLine(string(got)))
		}
		c := dialAny(t, at)
		if got, err := talk(t, c, request("POST", sessionsPath, at, createBody(acctUser, acctPassword),
			"Content-Type: application/json")); !isReset(err) || len(got) != 0 {
			t.Errorf("a create past the limit: %.40q (%v), want a reset", got, err)
		}
		inv.stopped(t, 11)
	})
	t.Run("--drain bounds the stop: a held request is cut at the deadline, exit 13", func(t *testing.T) {
		needFixed(t)
		held := answer("DELETE", heldSession, 204, "")
		held.Respond.Delay = time.Hour
		b, out := serveStub(t, script(held), newDriven()), outPath(t)
		inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--drain", "50ms")...)
		c := dialAny(t, at)
		send(t, c, request("DELETE", heldSession, at, ""))
		b.waitLog(t, "the held DELETE", func(log []stubbmc.Entry) bool { return len(log) == 1 })
		inv.stopped(t, 13)
		if tr := commandTrace(t, out); tr.Stop == nil || len(tr.Stop.Cut) != 1 {
			t.Errorf("stop %+v, want one naming the DELETE", tr.Stop)
		}
	})
	t.Run("a zero, negative or malformed value exits 2 with nothing written or sent", func(t *testing.T) {
		needFixed(t)
		for _, args := range [][]string{
			{"--max-auth-failures", "0"}, {"--max-auth-failures", "-1"}, {"--max-auth-failures", "two"},
			{"--max-auth-failures", ""}, {"--drain", "0s"}, {"--drain", "-5s"}, {"--drain", "soon"}, {"--drain", "300"},
		} {
			refusedCommand(t, serveStub(t, script(), newDriven()), outPath(t), args...)
		}
	})
	t.Run("path rules", func(t *testing.T) {
		t.Run("--path-rules names a file of patterns, each applied", func(t *testing.T) {
			b, out := serveStub(t, script(), newDriven()), outPath(t)
			inv, at := serveCommand(t, recordArgs(b.Addr(), out, "--intent", "write", "--path-rules",
				rulesFile(t, "- '^S[0-9]+$'\n- '^R-[a-z]+$'\n"))...)
			sendTo(t, at, get("/redfish/v1/Systems/S123", at))
			sendTo(t, at, get("/redfish/v1/Chassis/R-abc", at))
			inv.stopped(t, 0)
			for _, l := range commandTrace(t, out).Lines {
				if strings.Contains(string(l.Path), "S123") || strings.Contains(string(l.Path), "R-abc") {
					t.Errorf("path %q, want the segment templated", l.Path)
				}
			}
		})
		t.Run("--path-rules naming a file that is missing or bad exits 2 with nothing written or sent", func(t *testing.T) {
			missing := filepath.Join(t.TempDir(), "absent.yaml")
			for _, file := range []string{missing, rulesFile(t, "a: [\n"), rulesFile(t, "rules: x\n")} {
				refusedCommand(t, serveStub(t, script(), newDriven()), outPath(t), "--path-rules", file)
			}
		})
	})
}

func TestCommandOutput(t *testing.T) {
	t.Run("a listen address refused, or one in use, leaves no output directory behind", func(t *testing.T) {
		busy, err := net.Listen("tcp", testkit.Loopback())
		testkit.Must(t, err)
		defer busy.Close()
		for _, listen := range []string{"0.0.0.0:0", "localhost:0", "192.0.2.1:8443", busy.Addr().String()} {
			out := outPath(t)
			refusedCommand(t, serveStub(t, script(), newDriven()), out, "--listen", listen)
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("--listen %s: the output directory is there (%v)", listen, err)
			}
		}
		// A refused address is refused before any directory is made, the output's missing parents included.
		parent := filepath.Join(t.TempDir(), "new")
		refusedCommand(t, serveStub(t, script(), newDriven()), filepath.Join(parent, "out"), "--listen", "0.0.0.0:0")
		if _, err := os.Stat(parent); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the refused start made the output's parent (%v)", err)
		}
	})
}

// commandChild is tyto record in a child process, its stderr collected.
type commandChild struct {
	cmd    *exec.Cmd
	stderr *lockedBuffer
	done   chan struct{}
	addr   string
}

func startCommand(t *testing.T, args ...string) *commandChild {
	return startCommandIn(t, "", nil, args...)
}

// startCommandIn is startCommand run in dir, the working directory's when empty, with env added to its environment.
func startCommandIn(t *testing.T, dir string, env []string, args ...string) *commandChild {
	t.Helper()
	argv, err := json.Marshal(fileArgs(t, append(args, "--listen", testkit.Loopback())))
	testkit.Must(t, err)
	cmd := exec.Command(os.Args[0])
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), commandEnv+"="+string(argv)), env...)
	pipe, err := cmd.StderrPipe()
	testkit.Must(t, err)
	testkit.Must(t, cmd.Start())
	c := &commandChild{cmd: cmd, stderr: &lockedBuffer{}, done: make(chan struct{})}
	t.Cleanup(func() {
		if c.cmd.ProcessState == nil {
			_ = c.cmd.Process.Kill()
			<-c.done
		}
	})
	go func() {
		defer close(c.done)
		_, _ = io.Copy(c.stderr, pipe)
		_ = cmd.Wait()
	}()
	inv := &invocation{stderr: c.stderr, done: c.done}
	if c.addr = inv.listenAddr(t); c.addr == "" {
		t.Fatalf("the command ended before it listened; stderr %q", c.stderr.String())
	}
	return c
}

func (c *commandChild) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	testkit.Must(t, c.cmd.Process.Signal(sig))
}

func (c *commandChild) exited(t *testing.T) int {
	t.Helper()
	select {
	case <-c.done:
		return c.cmd.ProcessState.ExitCode()
	case <-time.After(failsafe):
		t.Fatal("the command did not end")
	}
	return 0
}

// commandCut runs tyto record: a TERM drains, a second TERM cuts the held request, exit 13, the stop line names it;
// the fingerprint on stderr is the one presented.
func commandCut(t *testing.T) {
	held := answer("DELETE", heldSession, 204, "")
	held.Respond.Delay = time.Hour
	b, out := serveStub(t, script(held), newDriven()), outPath(t)
	c := startCommand(t, recordArgs(b.Addr(), out, "--intent", "write")...)
	conn := dialAny(t, c.addr)
	leaf := conn.ConnectionState().PeerCertificates[0]
	if !strings.Contains(c.stderr.String(), fingerprint(leaf.Raw)) {
		t.Errorf("stderr %q does not name the presented certificate's fingerprint", c.stderr.String())
	}
	send(t, conn, request("DELETE", heldSession, c.addr, ""))
	b.waitLog(t, "the held DELETE", func(log []stubbmc.Entry) bool { return len(log) == 1 })
	c.signal(t, syscall.SIGTERM)
	refusesNew(t, c.addr)
	c.signal(t, syscall.SIGTERM)
	if code := c.exited(t); code != 13 {
		t.Errorf("exit %d, want 13; stderr %q", code, c.stderr.String())
	}
	tr := commandTrace(t, out)
	if tr.Stop == nil || !slices.Equal(tr.Stop.Cut, []int{seqOf(t, tr, "DELETE", heldSession)}) {
		t.Errorf("stop %+v, want one naming the DELETE", tr.Stop)
	}
}

// commandStop runs tyto record: a TERM with nothing in flight ends it at once, exit 0, with a stop line that cuts
// nothing.
func commandStop(t *testing.T) {
	b, out := serveStub(t, script(), newDriven()), outPath(t)
	c := startCommand(t, recordArgs(b.Addr(), out, "--intent", "write")...)
	sendTo(t, c.addr, get("/redfish/v1/", c.addr))
	c.signal(t, syscall.SIGTERM)
	if code := c.exited(t); code != 0 {
		t.Errorf("exit %d, want 0; stderr %q", code, c.stderr.String())
	}
	if tr := commandTrace(t, out); tr.Stop == nil || len(tr.Stop.Cut) != 0 || len(tr.Lines) != 1 {
		t.Errorf("stop %+v and %d lines, want one cutting nothing after the GET", tr.Stop, len(tr.Lines))
	}
}

// dialAny opens a TLS connection to a run whose certificate the test does not know.
func dialAny(t *testing.T, addr string) *tls.Conn {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", addr, anyCert)
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}
