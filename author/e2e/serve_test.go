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

	"github.com/sineferro/tyto/internal/cli/command"
	"github.com/sineferro/tyto/testing/testkit"
)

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
	const token = "0123456789abcdef0123"
	accounts := filepath.Join(tb.TempDir(), "accounts")
	if err := os.WriteFile(accounts, []byte("admin:admin-pw-1:Administrator\n"), 0o600); err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	out, in := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		command.Run(ctx, []string{"serve", "--roost", dir, "--platform", tree, "--addr", testkit.Loopback(),
			"--admin-addr", testkit.Loopback(), "--accounts", accounts},
			[]string{"TYTO_ADMIN_TOKEN=" + token}, strings.NewReader(""), in, io.Discard)
		in.Close()
	}()
	tb.Cleanup(func() {
		cancel()
		io.Copy(io.Discard, out)
		<-done
	})
	var admin string
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if a, ok := strings.CutPrefix(sc.Text(), "redfish "); ok {
			redfish = a
		}
		if a, ok := strings.CutPrefix(sc.Text(), "admin "); ok {
			admin = a
			break
		}
	}
	if admin == "" {
		tb.Fatal("tyto serve did not start")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+admin+"/admin/v1/status", nil)
	if err != nil {
		tb.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		tb.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		tb.Fatal(err)
	}
	return redfish, status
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
