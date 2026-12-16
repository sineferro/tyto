// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/testkit"
)

// childEnv, when set, makes the test binary a proxy run that serves until it is killed; commandEnv makes it tyto
// record, its arguments the variable's JSON list.
const (
	childEnv   = "RECORD_TEST_CHILD"
	commandEnv = "RECORD_TEST_COMMAND"
	// umaskEnv sets a command child's umask, in octal, before the command starts.
	umaskEnv = "RECORD_TEST_UMASK"
	// ipmitoolEnv makes the test binary a stand-in for ipmitool: it prints its arguments as a JSON list and exits
	// with the variable's value, or kills itself with SIGTERM when the value is "kill".
	ipmitoolEnv = "RECORD_TEST_IPMITOOL"
)

// childFailsafe bounds a wait on a child, which relays hundreds of MiB under the race detector.
const childFailsafe = 5 * time.Minute

type childConfig struct{ Upstream, Out string }

// childSetup runs in a child before its proxy starts: the testhooks build adds its hooks here.
var childSetup []func()

// commandSetup runs in a command's child before the command starts.
var commandSetup []func()

func TestMain(m *testing.M) {
	if code, ok := os.LookupEnv(ipmitoolEnv); ok {
		if code == "kill" {
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			select {}
		}
		n, err := strconv.Atoi(code)
		if err != nil {
			os.Exit(125)
		}
		if err := json.NewEncoder(os.Stdout).Encode(os.Args[1:]); err != nil {
			os.Exit(125)
		}
		os.Exit(n)
	}
	if cfg, ok := os.LookupEnv(childEnv); ok {
		os.Exit(child(cfg))
	}
	if args, ok := os.LookupEnv(commandEnv); ok {
		var argv []string
		if err := json.Unmarshal([]byte(args), &argv); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if m, ok := os.LookupEnv(umaskEnv); ok {
			n, err := strconv.ParseUint(m, 8, 32)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			syscall.Umask(int(n))
		}
		for _, f := range commandSetup {
			f()
		}
		os.Exit(exit.Code(invoked(context.Background(), record.Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr},
			argv...)))
	}
	// A race-built child sleeps a second as it exits unless told not to, and the tests start hundreds of children.
	if g := os.Getenv("GORACE"); !strings.Contains(g, "atexit_sleep_ms") {
		_ = os.Setenv("GORACE", strings.TrimSpace(g+" atexit_sleep_ms=0"))
	}
	os.Exit(testkit.Isolated(m.Run))
}

// child runs a proxy on a clock standing at epoch, and prints its address and fingerprint once it serves.
func child(cfg string) int {
	var c childConfig
	if err := json.Unmarshal([]byte(cfg), &c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	u, err := url.Parse(c.Upstream)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	out, err := atrest.Open("", c.Out, label, epoch)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	for _, f := range childSetup {
		f()
	}
	// Asked, the child reports the memory its runtime has taken from the system, a figure that never falls,
	// so it is the peak. Rusage cannot say it: a child forked from a large test process inherits its high water.
	report := make(chan os.Signal, 1)
	signal.Notify(report, syscall.SIGUSR1)
	go func() {
		for range report {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			fmt.Printf("memory %d\n", m.Sys)
		}
	}()
	p := &record.Proxy{Listen: testkit.Loopback(), Upstream: u, Label: label, Clock: clock.NewDriven(epoch), Out: out,
		InsecureUpstream: true, Intent: record.IntentWrite}
	run, err := p.Start(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Println(run.Addr(), run.Fingerprint())
	select {}
}

// childRun is a proxy in a child process: its address, its certificate's fingerprint, its output and the
// lines it prints after the first.
type childRun struct {
	cmd      *exec.Cmd
	addr, fp string
	out      string
	lines    chan string
}

// startChild starts one, collecting garbage as a release does, whatever the run around it is set to: a test bounds the
// memory it takes.
func startChild(t *testing.T, upstream string) *childRun {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	cfg, err := json.Marshal(childConfig{Upstream: upstream, Out: out})
	testkit.Must(t, err)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), childEnv+"="+string(cfg), "GOGC=100")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	testkit.Must(t, err)
	testkit.Must(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	c := &childRun{cmd: cmd, out: out, lines: make(chan string, 1024)}
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
	}()
	if _, err := fmt.Sscan(c.next(t), &c.addr, &c.fp); err != nil {
		t.Fatalf("the child started with no address: %v", err)
	}
	return c
}

// next is the next line the child prints.
func (c *childRun) next(t *testing.T) string {
	t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			t.Fatal("the child ended")
		}
		return line
	case <-time.After(childFailsafe):
		t.Fatal("the child printed nothing more")
	}
	return ""
}

func (c *childRun) dial(t *testing.T) *tls.Conn {
	t.Helper()
	conf := &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		if fingerprint(cs.PeerCertificates[0].Raw) != c.fp {
			return errors.New("not the run's certificate")
		}
		return nil
	}}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", c.addr, conf)
	testkit.Must(t, err)
	testkit.Must(t, conn.SetDeadline(time.Now().Add(childFailsafe)))
	t.Cleanup(func() { conn.Close() })
	return conn
}

// kill ends the child as a kill does, no deferred call running.
func (c *childRun) kill(t *testing.T) {
	t.Helper()
	testkit.Must(t, c.cmd.Process.Signal(syscall.SIGKILL))
	_ = c.cmd.Wait()
}

// memory is the bytes the child's runtime has taken from the system so far.
func (c *childRun) memory(t *testing.T) int64 {
	t.Helper()
	testkit.Must(t, c.cmd.Process.Signal(syscall.SIGUSR1))
	for {
		line := c.next(t)
		if v, ok := strings.CutPrefix(line, "memory "); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				t.Fatalf("the child reported %q", line)
			}
			return n
		}
	}
}
