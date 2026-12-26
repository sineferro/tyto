// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/command"
)

// adminSecret is the operator API's token of the nodes that a test starts.
const adminSecret = "0123456789abcdef0123"

// serve starts tyto serve on the platform tree of the roost at dir, through the command line, and returns the node's
// status once it answers, as the operator API gives it. The node is stopped when the test ends.
func serve(tb testing.TB, dir, tree string) map[string]any {
	tb.Helper()
	_, status := serveAs(tb, dir, tree)
	return status
}

// serveAs is serve, and the address the node's Redfish service answers at, which holds the account admin with the password
// admin-pw-1.
func serveAs(tb testing.TB, dir, tree string) (redfish string, status map[string]any) {
	tb.Helper()
	redfish, admin := started(tb, "--roost", dir, "--platform", tree)
	code, body := asks(tb, admin, http.MethodGet, "status", "")
	if err := json.Unmarshal(body, &status); code != 200 || err != nil {
		tb.Fatalf("the status is %d: %v", code, err)
	}
	return redfish, status
}

// started runs tyto serve with args on addresses of the system's choosing until the test ends, and returns those of its
// Redfish service, which has serveAs's account, and of its operator API.
func started(tb testing.TB, args ...string) (redfish, admin string) {
	tb.Helper()
	accounts := filepath.Join(tb.TempDir(), "accounts")
	if err := os.WriteFile(accounts, []byte("admin:admin-pw-1:Administrator\n"), 0o600); err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	out, in := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		command.Run(ctx, append([]string{"serve", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(),
			"--ipmi-addr", testkit.Loopback(), "--accounts", accounts}, args...),
			[]string{"TYTO_ADMIN_TOKEN=" + adminSecret}, strings.NewReader(""), in, io.Discard)
		in.Close()
	}()
	tb.Cleanup(func() {
		cancel()
		io.Copy(io.Discard, out)
		<-done
	})
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if a, ok := strings.CutPrefix(sc.Text(), "redfish "); ok {
			redfish = a
		}
		if a, ok := strings.CutPrefix(sc.Text(), "admin "); ok {
			return redfish, a
		}
	}
	tb.Fatal("tyto serve did not start")
	return "", ""
}

// asks is what the operator API at admin answers a call with.
func asks(tb testing.TB, admin, method, path, body string) (int, []byte) {
	tb.Helper()
	req, err := http.NewRequestWithContext(tb.Context(), method, "http://"+admin+"/admin/v1/"+path, strings.NewReader(body))
	if err != nil {
		tb.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+adminSecret)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		tb.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		tb.Fatal(err)
	}
	return resp.StatusCode, b
}

// serveExit runs tyto serve on the platform tree of the roost at dir, through the command line, and returns its exit
// code and what it said once it stops; a node that starts instead fails the test.
func serveExit(tb testing.TB, dir, tree string) (int, string) {
	tb.Helper()
	accounts := filepath.Join(tb.TempDir(), "accounts")
	if err := os.WriteFile(accounts, []byte("admin:admin-pw-1:Administrator\n"), 0o600); err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, in := io.Pipe()
	code := make(chan int, 1)
	var said bytes.Buffer
	go func() {
		code <- command.Run(ctx, []string{"serve", "--roost", dir, "--platform", tree, "--addr", "127.0.0.1:0",
			"--admin-addr", "127.0.0.1:0", "--accounts", accounts},
			[]string{"TYTO_ADMIN_TOKEN=0123456789abcdef0123"}, strings.NewReader(""), in, &said)
		in.Close()
	}()
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if strings.HasPrefix(sc.Text(), "admin ") {
			cancel()
			io.Copy(io.Discard, out)
			<-code
			tb.Fatal("tyto serve started")
		}
	}
	c := <-code
	return c, said.String()
}
