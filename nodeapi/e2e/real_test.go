// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/command"
	"github.com/sineferro/tyto/nodeapi/nodetest"
	"github.com/sineferro/tyto/testing/local"
)

// A test hands this program to nodetest as tyto, which runs it to check a roost.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "roost" {
		os.Exit(command.Main(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// The token of a node of serve, and the login that its BMC takes.
const (
	secret   = "token-of-a-real-node"
	user     = "admin"
	password = "0123456789abcdef"
	most     = 30 * time.Second // the most that a node may take to start, and to end
)

// A real node is held to what the stand-in of the other tests is.
func TestReal(t *testing.T) {
	t.Parallel()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	nodetest.Real(t, nodetest.Tyto{Program: program, Roost: local.TestRoostDir(), Serve: serve,
		Token: func() string { return secret }, User: user, Password: password})
}

// serve runs a node of a platform of the test roost, with more arguments after its name, for as long as the test does, and
// gives the addresses of its operator API and of its Redfish. environ is added to its environment.
func serve(t testing.TB, environ []string, platform ...string) (admin, redfish string) {
	t.Helper()
	accounts := filepath.Join(t.TempDir(), "accounts")
	if err := os.WriteFile(accounts, []byte(user+":"+password+":Administrator\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"serve", "--accounts", accounts, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(),
		"--ipmi-addr", testkit.Loopback(), "--roost", local.TestRoostDir(), "--platform"}, platform...)
	ctx, cancel := context.WithCancel(context.Background()) // t.Context ends before the clean-up
	out, in := io.Pipe()
	ended := make(chan int, 1)
	go func() {
		code := command.Run(ctx, args, append([]string{"TYTO_ADMIN_TOKEN=" + secret}, environ...), strings.NewReader(""), in,
			t.Output())
		in.Close()
		ended <- code
	}()
	// Its output ends here too, as a node that hangs may not heed the end of ctx.
	hangs := time.AfterFunc(most, func() { cancel(); in.Close() })
	t.Cleanup(func() {
		hangs.Stop()
		cancel()
		go io.Copy(io.Discard, out)
		select {
		case code := <-ended:
			if code != 0 {
				t.Errorf("the node ended with %d", code)
			}
		case <-time.After(most):
			t.Error("the node did not end")
		}
	})
	for lines := bufio.NewScanner(out); lines.Scan(); {
		switch what, address, _ := strings.Cut(lines.Text(), " "); what {
		case "redfish":
			redfish = address
		case "admin":
			hangs.Stop()
			return address, redfish
		}
	}
	t.Fatal("the node did not start")
	return "", ""
}
