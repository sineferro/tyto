// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// The operator listener's sockets are guarded on wall time, as the Redfish listener's are.
func TestAdminServerGuards(t *testing.T) {
	t.Parallel()
	s := adminServer(http.NotFoundHandler())
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.IdleTimeout <= 0 || s.ReadTimeout < s.ReadHeaderTimeout {
		t.Errorf("admin server guards: header %v, read %v, idle %v", s.ReadHeaderTimeout, s.ReadTimeout, s.IdleTimeout)
	}
}

// The operator listener holds at most its cap of connections; the next is accepted once one closes.
func TestAdminConnectionCap(t *testing.T) {
	t.Parallel()
	inner, err := net.Listen("tcp", testkit.Loopback())
	if err != nil {
		t.Fatal(err)
	}
	ln := capped(inner, 2)
	defer ln.Close()
	for range 3 {
		c, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	var held []net.Conn
	for range 2 {
		c, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	third := make(chan net.Conn)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			t.Error(err)
		}
		third <- c
	}()
	select {
	case <-third:
		t.Fatal("a third connection was accepted while two were held")
	default:
	}
	if err := held[0].Close(); err != nil {
		t.Fatal(err)
	}
	_ = held[0].Close() // a second close gives back nothing more
	c := nodetest.Within(t, third)
	c.Close()
	held[1].Close()
}

// OPTIONS * reaches the operator handler, so it needs the token as any request does: net/http would otherwise answer it
// before any handler runs.
func TestAdminOptionsStar(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-089", func(t *testing.T) {
		ln, err := net.Listen("tcp", testkit.Loopback())
		if err != nil {
			t.Fatal(err)
		}
		validity := func() operator.Validity { return operator.Validity{} }
		s := adminServer(operator.Handler(func() operator.Tokens { return operator.Tokens{Admin: "tok"} },
			operator.Backend{Validity: validity}))
		go s.Serve(ln)
		defer s.Close()
		for _, c := range []struct {
			auth string
			want int
		}{{"", 401}, {"Authorization: Bearer wrong\r\n", 401}, {"Authorization: Bearer tok\r\n", 404}} {
			conn, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(conn, "OPTIONS * HTTP/1.1\r\nHost: x\r\n%sConnection: close\r\n\r\n", c.auth)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.want {
				t.Errorf("OPTIONS * with %q = %d, want %d", c.auth, resp.StatusCode, c.want)
			}
			resp.Body.Close()
			conn.Close()
		}
	})
}

// A pin table with no room is a conflict with the node's state, and no other failure is.
func TestPinFullIsConflict(t *testing.T) {
	t.Parallel()
	if err := fullIsConflict(fmt.Errorf("set: %w", pins.ErrFull)); !errors.Is(err, operator.ErrConflict) {
		t.Errorf("a full table is %v, want a conflict", err)
	}
	other := errors.New("no")
	if err := fullIsConflict(other); err != other || errors.Is(err, operator.ErrConflict) {
		t.Errorf("another failure is %v, want it as it was", err)
	}
	if fullIsConflict(nil) != nil {
		t.Error("no failure is a failure")
	}
}

// The operator document publishes the restore cap a modelled node gives the operator, and the node gives every body
// the listener's own read guard.
func TestOperatorGuards(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../docs/reference/operator-api.json")
	testkit.Must(t, err)
	var doc struct {
		Paths map[string]map[string]struct {
			Cap int64 `json:"x-max-body-bytes"`
		}
	}
	testkit.Must(t, json.Unmarshal(raw, &doc))
	b := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n.backend()
	if published := doc.Paths["/admin/v1/restore"]["post"].Cap; int64(b.RestoreBytes) != published || published == 0 {
		t.Errorf("the node reads a restore to %d bytes, the document says %d", b.RestoreBytes, published)
	}
	if b.ReadGuard != adminServer(http.NotFoundHandler()).ReadTimeout {
		t.Errorf("the node gives a body %v, the listener reads a request for %v", b.ReadGuard,
			adminServer(http.NotFoundHandler()).ReadTimeout)
	}
}

// TestAdminSocketBorn0600 pins that the admin socket is its owner's alone from the moment it is at its path, whatever
// the process's umask and its directory's mode; that it is never bound over what is there already, and that it is gone
// from its path once closed, and only then.
func TestAdminSocketBorn0600(t *testing.T) {
	was := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(was) })
	dir := socketDir(t)
	testkit.Must(t, os.Chmod(dir, 0o755))
	sock := filepath.Join(dir, "a.sock")
	stop, seen := make(chan struct{}), make(chan os.FileMode, 1)
	go func() {
		defer close(seen)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if fi, err := os.Lstat(sock); err == nil && fi.Mode().Perm() != 0o600 {
				seen <- fi.Mode().Perm()
				return
			}
		}
	}()
	for range 100 {
		ln, err := listenAdmin("unix:" + sock)
		testkit.Must(t, err)
		fi, err := os.Stat(sock)
		testkit.Must(t, err)
		if fi.Mode().Perm() != 0o600 || ln.Addr().String() != sock {
			t.Fatalf("the socket at %s is %v, want 0600 at %s", ln.Addr(), fi.Mode(), sock)
		}
		if again, err := listenAdmin("unix:" + sock); err == nil {
			again.Close()
			t.Fatal("a second socket was bound over the first")
		}
		testkit.Must(t, ln.Close())
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Fatalf("closed, the socket's directory holds %v (%v), want nothing", left, err)
		}
		next, err := listenAdmin("unix:" + sock)
		testkit.Must(t, err)
		ln.Close()
		if _, err := os.Stat(sock); err != nil {
			t.Fatalf("a socket closed again took the next one's path: %v", err)
		}
		testkit.Must(t, next.Close())
	}
	close(stop)
	if m, ok := <-seen; ok {
		t.Errorf("the socket was at its path with mode %v", m)
	}
	if now := syscall.Umask(0); now != 0 {
		t.Errorf("the umask is %#o after the binds, want it as it was, 0", now)
	}
}

// An admin socket is refused where no socket can be dialled, or where any local user could reach it: at a path too
// long for a socket address, and as an abstract socket, which has no file and so no mode.
func TestAdminSocketRefused(t *testing.T) {
	t.Parallel()
	dir := socketDir(t)
	long := filepath.Join(dir, strings.Repeat("s", 120))
	for _, addr := range []string{"unix:" + long, "unix:@tyto-admin"} {
		if ln, err := listenAdmin(addr); err == nil {
			ln.Close()
			t.Errorf("an admin socket at %s was bound", addr)
		}
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the refusals left %v (%v)", left, err)
	}
	if _, err := listenAdmin("unix:@tyto-admin"); !errors.Is(err, ErrListen) {
		t.Errorf("an abstract socket = %v, want %v", err, ErrListen)
	}
}

// TestAdminBindLeavesOtherFiles pins that binding admin sockets changes nothing the rest of the process makes: a
// directory made while they are bound keeps its owner's bits.
func TestAdminBindLeavesOtherFiles(t *testing.T) {
	dir, made := socketDir(t), t.TempDir()
	done := make(chan error, 1)
	go func() {
		for i := range 500 {
			ln, err := listenAdmin("unix:" + filepath.Join(dir, fmt.Sprint(i)))
			if err != nil {
				done <- err
				return
			}
			ln.Close()
		}
		done <- nil
	}()
	for {
		select {
		case err := <-done:
			testkit.Must(t, err)
			return
		default:
		}
		d, err := os.MkdirTemp(made, "d")
		testkit.Must(t, err)
		fi, err := os.Stat(d)
		testkit.Must(t, err)
		if fi.Mode().Perm()&0o700 != 0o700 {
			t.Errorf("a directory made beside admin binds is %v, want its owner's to read, write and search", fi.Mode())
			testkit.Must(t, nodetest.Within(t, done))
			return
		}
	}
}
