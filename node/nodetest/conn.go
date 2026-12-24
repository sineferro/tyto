// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
)

// Answered is a connection to the node on which one request was answered and read to its end, left open.
func Answered(t *testing.T, n Served) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	c, err := tls.Dial("tcp", n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(SurfaceWait))
	br := bufio.NewReader(c)
	SendRoot(t, c)
	resp, err := http.ReadResponse(br, nil)
	testkit.Must(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	testkit.Must(t, err)
	return c, br
}

// StartedTLS starts a handshake with the node's Redfish listener, and gives what it ends with: the connect's own error
// where the connection is reset before the connect has returned.
func StartedTLS(t *testing.T, n Served) <-chan error {
	t.Helper()
	out := make(chan error, 1)
	raw, err := net.Dial("tcp", n.RedfishAddr().String())
	if err != nil {
		out <- err
		return out
	}
	t.Cleanup(func() { raw.Close() })
	_ = raw.SetDeadline(time.Now().Add(SurfaceWait))
	go func() { out <- tls.Client(raw, &tls.Config{InsecureSkipVerify: true}).Handshake() }()
	return out
}

// SendRoot writes a GET of the service root to c.
func SendRoot(t *testing.T, c io.Writer) {
	t.Helper()
	_, err := io.WriteString(c, "GET /redfish/v1 HTTP/1.1\r\nHost: bmc\r\n\r\n")
	testkit.Must(t, err)
}

// ServingAgain waits until the node at addr answers a request, each try on a new connection: a connection made
// while the node restarts closes unanswered, or waits for its next life.
func ServingAgain(t *testing.T, addr string) {
	t.Helper()
	// Bounded by the failsafe alone, not by a count of tries: a node starved of CPU closes many before its next life.
	// Each try that closes waits longer before the next, so the tries leave the node the CPU it restarts with.
	pause := time.Millisecond
	for end := time.Now().Add(Failsafe); time.Now().Before(end); pause = min(2*pause, 64*time.Millisecond) {
		if Tried(t, addr, "/redfish/v1") != 0 {
			return
		}
		time.Sleep(pause)
	}
	t.Fatalf("the node at %s never served again", addr)
}

// Tried is the status a GET of path at addr is answered with on a new connection, or 0 when the connection closes
// first, in its handshake or after: a node closes what it holds as it restarts.
func Tried(t *testing.T, addr, path string) int {
	t.Helper()
	// A node that never takes the connection, or never answers on it, fails the test rather than hangs it.
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: Failsafe}, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		return 0
	}
	defer c.Close()
	testkit.Must(t, c.SetDeadline(time.Now().Add(Failsafe)))
	if _, err := io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: bmc\r\n\r\n"); err != nil {
		return 0
	}
	status, _ := AnswerOrClose(t, c, bufio.NewReader(c))
	return status
}

// WantHeld checks that no other listener can bind addr, which a node holds on Linux while it refuses connections.
func WantHeld(t *testing.T, addr string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Log("not asserted off Linux, where the node holds no port")
		return
	}
	if ln, err := net.Listen("tcp", addr); err == nil {
		ln.Close()
		t.Error("another listener bound the port a down surface keeps")
	}
}

// WantRefused checks that a connection to addr is refused, as the node does on Linux, where it holds the port of a
// surface that is down. Elsewhere it takes the connection and resets it.
func WantRefused(t *testing.T, addr, while string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Logf("not asserted off Linux, where a crashed surface accepts a connection and resets it (%s)", while)
		return
	}
	c, err := net.Dial("tcp", addr)
	if err == nil {
		c.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a connection made while %s = %v, want it refused", while, err)
	}
}

// WantReset fails unless err is a reset, as the death of the process that held the connection sends: not an orderly
// close, and not a wait that ran out.
func WantReset(t *testing.T, err error, what string) {
	t.Helper()
	if !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("%s ended with %v, want a reset", what, err)
	}
}

// Within is what ch gives, failing the test where nothing comes within the failsafe, so that a hang is a failure. It
// logs every goroutine's stack as it fails.
func Within[T any](t testing.TB, ch <-chan T) T {
	t.Helper()
	return within(t, ch, Failsafe)
}

func within[T any](t testing.TB, ch <-chan T, bound time.Duration) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(bound):
		logStacks(t)
		t.Fatal("nothing came within the failsafe: the node hangs")
	}
	var zero T
	return zero
}

// logStacks logs every goroutine's stack: a hang too rare to bring back shows where it is only as it happens.
func logStacks(t testing.TB) {
	t.Helper()
	buf := make([]byte, 8<<20)
	t.Log("every goroutine at the failsafe:\n" + string(buf[:runtime.Stack(buf, true)]))
}

// Waiting reports whether a goroutine waits as wait says, from within the function frame names, as it comes to; false
// once done is closed first. Where neither comes within the failsafe it fails the test with the stacks of the goroutines
// in frame, and is false.
func Waiting(t *testing.T, done <-chan struct{}, wait, frame string) bool {
	t.Helper()
	buf := make([]byte, 1<<20)
	for end := time.Now().Add(Failsafe); ; runtime.Gosched() {
		select {
		case <-done:
			return false
		default:
		}
		in := []string{}
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(g, wait) && strings.Contains(g, frame) {
				return true
			}
			if strings.Contains(g, frame) {
				in = append(in, g)
			}
		}
		if time.Now().After(end) {
			t.Errorf("no goroutine waited on %s in %s within the failsafe; %d in it:\n%s", wait, frame, len(in),
				strings.Join(in, "\n\n"))
			return false
		}
	}
}

// Parked is Waiting for a lock.
func Parked(t *testing.T, done <-chan struct{}, frame string) bool {
	t.Helper()
	return Waiting(t, done, "sync.(*Mutex).Lock", frame)
}

// joinFailsafe is how long Joined waits before it reports.
var joinFailsafe = Failsafe

// Joined waits for wg. Where it is not done within the failsafe it fails the test, and still waits for it before it
// stops the test, so that no goroutine of it reports into a test that has ended; one that never ends is left to the
// test timeout, which shows where it is.
func Joined(t testing.TB, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	case <-time.After(joinFailsafe):
	}
	t.Error("the goroutines were not done within the failsafe: the node hangs; waiting for them before the test stops")
	<-done
	t.FailNow()
}
