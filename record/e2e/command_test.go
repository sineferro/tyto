// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/cli/roosttools"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/testkit"
)

// lockedBuffer is a buffer the command writes and the test reads at once, with word of each write.
type lockedBuffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	changed chan struct{}
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// next is closed by the next write.
func (b *lockedBuffer) next() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	return b.changed
}

// invocation is tyto record run in this process; ending its context stops it as a first signal does.
type invocation struct {
	cancel context.CancelFunc
	done   chan struct{}
	code   int
	stderr *lockedBuffer
	stdout *lockedBuffer
}

// tyto is the program that the commands are run in.
var tyto = config.Program{Name: "tyto", Env: "TYTO_"}

// invoked runs tyto record, or the subcommand argv names first, with the command line argv, as the binary parses and
// reports it. Its error carries the exit code.
func invoked(ctx context.Context, env record.Env, argv ...string) error {
	root := cli.New(tyto, "", roosttools.Tools(), os.Environ())
	if code := cli.Run(ctx, root, append([]string{"record"}, argv...), env.Stdin, env.Stdout, env.Stderr); code != 0 {
		return exit.Child(code, nil)
	}
	return nil
}

func invoke(t *testing.T, args ...string) *invocation {
	t.Helper()
	args = fileArgs(t, args)
	ctx, cancel := context.WithCancel(context.Background())
	inv := &invocation{cancel: cancel, done: make(chan struct{}), stderr: &lockedBuffer{}, stdout: &lockedBuffer{}}
	go func() {
		defer close(inv.done)
		inv.code = exit.Code(invoked(ctx, record.Env{Stdin: os.Stdin, Stdout: inv.stdout, Stderr: inv.stderr}, args...))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-inv.done:
		case <-time.After(failsafe):
			t.Error("the command did not stop")
		}
	})
	return inv
}

// ended waits for the command to end and returns its exit code.
func (inv *invocation) ended(t *testing.T) int {
	t.Helper()
	select {
	case <-inv.done:
		return inv.code
	case <-time.After(failsafe):
		t.Fatal("the command did not end")
	}
	return 0
}

// listenAddr is the address the command's log says it listens on, once it says so; "" when it ends first.
func (inv *invocation) listenAddr(t *testing.T) string {
	t.Helper()
	deadline := time.After(failsafe)
	for {
		next := inv.stderr.next()
		for _, l := range strings.Split(inv.stderr.String(), "\n") {
			var line struct {
				Listen string `json:"listen"`
			}
			if json.Unmarshal([]byte(l), &line) == nil && line.Listen != "" {
				return line.Listen
			}
		}
		select {
		case <-next:
		case <-inv.done:
			return ""
		case <-deadline:
			t.Fatal("the command neither logged where it listens nor ended")
		}
	}
}

// serveCommand starts tyto record with args on a port of the system's choosing, and returns it with the address
// it listens on.
func serveCommand(t *testing.T, args ...string) (*invocation, string) {
	t.Helper()
	inv := invoke(t, append(args, "--listen", testkit.Loopback())...)
	at := inv.listenAddr(t)
	if at == "" {
		t.Fatalf("the command ended %d before it listened; stderr %q", inv.ended(t), inv.stderr.String())
	}
	return inv, at
}

// anyCert is a client of a run whose fingerprint the test does not know.
var anyCert = &tls.Config{InsecureSkipVerify: true}

// sendTo writes raw to the run at addr over TLS and reads until the end.
func sendTo(t *testing.T, addr, raw string) []byte {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", addr, anyCert)
	testkit.Must(t, err)
	defer c.Close()
	got, err := talk(t, c, raw)
	if err != nil {
		t.Fatalf("%v after %q", err, got)
	}
	return got
}

// recordArgs are a run's flags in front of the stub at upstream, writing to out, and then extra.
func recordArgs(upstream, out string, extra ...string) []string {
	return append([]string{"--upstream", "https://" + upstream, "--label", label, "--out", out, "--insecure-upstream"},
		extra...)
}

// untouched checks a refused start wrote nothing at out.
func untouched(t *testing.T, out string) {
	t.Helper()
	if entries, err := os.ReadDir(out); !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
		t.Errorf("the refused start left %d entries at %s (%v)", len(entries), out, err)
	}
}

func outPath(t *testing.T) string { return filepath.Join(t.TempDir(), "out") }

func newDriven() *clock.Driven { return clock.NewDriven(epoch) }

// stopped stops the command as a first signal does and checks it exits code.
func (inv *invocation) stopped(t *testing.T, code int) {
	t.Helper()
	inv.cancel()
	if got := inv.ended(t); got != code {
		t.Errorf("exit %d, want %d; stderr %q", got, code, inv.stderr.String())
	}
}
