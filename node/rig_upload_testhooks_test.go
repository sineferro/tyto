// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

// uploadMax is the most that is placed in the firmware's upload directory: a host's flash and its archive around it.
const uploadMax = hostFlash + 1<<20

// The image manager's upload directory, and where a file is written before it is whole: a file system it does not watch,
// and the one its directory is on.
const (
	uploadPart   = "/tmp/tyto-upload.part"
	uploadPlaced = "/tmp/images/tyto.tar"
)

var (
	errNoAnswer   = errors.New("the firmware closed without an answer")
	errUploadSize = errors.New("the file is larger than is placed")
)

// exchange sends req over conn and returns the status answered, which it reads as the body is still being written: a server
// that refuses a body by its header closes before it has all of it. The connection is closed.
func exchange(conn net.Conn, req *http.Request) (int, error) {
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		_ = req.Write(conn)
	}()
	defer func() {
		conn.Close()
		<-sent
	}()
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return 0, errNoAnswer
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

// shellUpload has run write body to part and move it to placed once all of it has arrived. The image manager acts on a file
// that is closed after writing and not on one that is moved in, so the placed file is then opened and closed once more.
func shellUpload(ctx context.Context, run func(context.Context, string, []byte) ([]byte, error), part, placed string,
	body []byte) error {
	if len(body) > uploadMax {
		return errUploadSize
	}
	_, err := run(ctx, fmt.Sprintf("mkdir -p %[3]s && cat > %[1]s && test \"$(wc -c < %[1]s)\" -eq %[4]d && "+
		"mv %[1]s %[2]s && : >> %[2]s || { rm -f %[1]s; exit 1; }", part, placed, filepath.Dir(placed), len(body)), body)
	return err
}

// failedWrite tells of the first write that failed.
type failedWrite struct {
	net.Conn
	once   sync.Once
	failed chan struct{}
}

func (c *failedWrite) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil {
		c.once.Do(func() { close(c.failed) })
	}
	return n, err
}

// uploadServer takes one request's header at a unix socket, then does with the connection what then says.
func uploadServer(t *testing.T, then func(*net.UnixConn, *http.Request)) net.Conn {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(socketDir(t), "s"), Net: "unix"})
	testkit.Must(t, err)
	t.Cleanup(func() { l.Close() })
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		c, err := l.AcceptUnix()
		if err != nil {
			return
		}
		defer c.Close()
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err == nil {
			then(c, req)
		}
	}()
	conn, err := net.Dial("unix", l.Addr().String())
	testkit.Must(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestLiveUpload(t *testing.T) {
	update := func(t *testing.T) *http.Request {
		t.Helper()
		req, err := http.NewRequest("POST", "http://bmc/update", bytes.NewReader(make([]byte, 8<<20)))
		testkit.Must(t, err)
		return req
	}
	t.Run("an answer that comes after the writing failed is read", func(t *testing.T) {
		failed := make(chan struct{})
		conn := uploadServer(t, func(c *net.UnixConn, _ *http.Request) {
			_ = c.CloseRead()
			_, _ = io.Copy(io.Discard, c) // a writer already waiting for room is woken only as what is queued goes
			<-failed
			_, _ = io.WriteString(c, "HTTP/1.1 413 Payload Too Large\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
		})
		code, err := exchange(&failedWrite{Conn: conn, failed: failed}, update(t))
		if code != http.StatusRequestEntityTooLarge || err != nil {
			t.Errorf("exchange = %d, %v", code, err)
		}
	})
	t.Run("an answer to a whole body is read", func(t *testing.T) {
		conn := uploadServer(t, func(c *net.UnixConn, req *http.Request) {
			if n, err := io.Copy(io.Discard, req.Body); err == nil && n == 8<<20 {
				_, _ = io.WriteString(c, "HTTP/1.1 202 Accepted\r\nContent-Length: 0\r\n\r\n")
			}
		})
		if code, err := exchange(conn, update(t)); code != http.StatusAccepted || err != nil {
			t.Errorf("exchange = %d, %v", code, err)
		}
	})
	t.Run("a close with no answer is told as such, quoting nothing", func(t *testing.T) {
		conn := uploadServer(t, func(c *net.UnixConn, _ *http.Request) {
			_, _ = io.WriteString(c, "a secret of the BMC\r\n\r\n")
		})
		code, err := exchange(conn, update(t))
		if code != 0 || !errors.Is(err, errNoAnswer) || err.Error() != errNoAnswer.Error() {
			t.Errorf("exchange = %d, %v", code, err)
		}
	})
}

// localShell runs a command in this machine's shell, of whose input only the first cut bytes arrive.
func localShell(cut int) func(context.Context, string, []byte) ([]byte, error) {
	return func(ctx context.Context, command string, stdin []byte) ([]byte, error) {
		c := exec.CommandContext(ctx, "sh", "-c", command)
		c.Stdin = bytes.NewReader(stdin[:min(cut, len(stdin))])
		return nil, c.Run()
	}
}

func TestShellUpload(t *testing.T) {
	places := func(t *testing.T) (part, placed string) {
		t.Helper()
		dir := t.TempDir()
		return filepath.Join(dir, "part"), filepath.Join(dir, "images", "up.tar")
	}
	absent := func(t *testing.T, paths ...string) {
		t.Helper()
		for _, p := range paths {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s is left", filepath.Base(p))
			}
		}
	}
	body := bytes.Repeat([]byte("image"), 1<<10)
	t.Run("a whole file is placed", func(t *testing.T) {
		part, placed := places(t)
		testkit.Must(t, shellUpload(t.Context(), localShell(len(body)), part, placed, body))
		if got, err := os.ReadFile(placed); err != nil || !bytes.Equal(got, body) {
			t.Errorf("placed %d bytes, %v", len(got), err)
		}
		absent(t, part)
	})
	t.Run("a file cut short is not placed", func(t *testing.T) {
		part, placed := places(t)
		if err := shellUpload(t.Context(), localShell(len(body)-1), part, placed, body); err == nil {
			t.Error("taken")
		}
		absent(t, part, placed)
	})
	t.Run("a file past the bound is not sent", func(t *testing.T) {
		part, placed := places(t)
		ran := func(context.Context, string, []byte) ([]byte, error) { t.Error("sent"); return nil, nil }
		if err := shellUpload(t.Context(), ran, part, placed, make([]byte, uploadMax+1)); !errors.Is(err, errUploadSize) {
			t.Errorf("shellUpload = %v", err)
		}
	})
}
