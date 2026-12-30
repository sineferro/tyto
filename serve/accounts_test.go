// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
)

// accountsFile writes accounts as an accounts file and returns its path.
func accountsFile(t *testing.T, accounts ...controller.Account) string {
	t.Helper()
	var b strings.Builder
	for _, a := range accounts {
		b.WriteString(a.UserName + ":" + a.Password + ":" + a.RoleID + "\n")
	}
	path := filepath.Join(t.TempDir(), "accounts")
	testkit.Must(t, os.WriteFile(path, []byte(b.String()), 0o600))
	return path
}

var accountCases = []struct {
	text string
	want []controller.Account
}{
	{"alice:pw-1:Administrator\n", []controller.Account{{UserName: "alice", Password: "pw-1", RoleID: "Administrator"}}},
	{"# operators\n\nalice:pa:ss:Operator\nbob:x:ReadOnly", []controller.Account{
		{UserName: "alice", Password: "pa:ss", RoleID: "Operator"}, {UserName: "bob", Password: "x", RoleID: "ReadOnly"}}},
	{"u:" + strings.Repeat("p", 1024) + ":ReadOnly\n", []controller.Account{
		{UserName: "u", Password: strings.Repeat("p", 1024), RoleID: "ReadOnly"}}},
	{"", nil},
	{"# only a comment\n", nil},
	{"alice:pw-1\n", nil},
	{"alice:pw-1:Root\n", nil},
	{"alice:pw-1:administrator\n", nil},
	{":pw-1:Administrator\n", nil},
	{"alice::Administrator\n", nil},
	{"alice:pw-1:Administrator\nalice:pw-2:ReadOnly\n", nil},
	{"alice:p\tw:Administrator\n", nil},
	{"al\xffice:pw-1:Administrator\n", nil},
	{"u:" + strings.Repeat("p", 1025) + ":ReadOnly\n", nil},
	{strings.Repeat("u", 1025) + ":p:ReadOnly\n", nil},
	{strings.Repeat("#\n", 40<<10), nil},
}

func TestParseAccounts(t *testing.T) {
	t.Parallel()
	for _, c := range accountCases {
		got, err := parseAccounts([]byte(c.text))
		if (err == nil) != (c.want != nil) || !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseAccounts(%.60q) = %v, %v; want %v", c.text, got, err, c.want)
		}
	}
	var many strings.Builder
	for i := range maxAccounts + 1 {
		many.WriteString("user-" + strings.Repeat("x", i) + ":pw:ReadOnly\n")
	}
	if got, err := parseAccounts([]byte(many.String())); err == nil {
		t.Errorf("%d accounts were taken, want a refusal past %d", len(got), maxAccounts)
	}
	for _, text := range []string{"alice:pw-1:Administrator\r\n", "# a comment\r\nalice:pw-1:Administrator\n",
		"alice:pw-1:Administrator\nbob:pw-2:ReadOnly\r\n"} {
		if _, err := parseAccounts([]byte(text)); !errors.Is(err, errCRLF) {
			t.Errorf("parseAccounts(%q) = %v, want the CR LF refusal", text, err)
		}
	}
	if _, err := parseAccounts([]byte("alice:pw\r1:Administrator\n")); err == nil || errors.Is(err, errCRLF) {
		t.Errorf("a CR inside a password = %v, want the plain refusal", err)
	}
}

// filled is an accounts file of n bytes: one account, then comment lines, each ending in a newline.
func filled(t *testing.T, n int) string {
	t.Helper()
	b := []byte("alice:pw-1:Administrator\n")
	for len(b) < n {
		line := append([]byte{'#'}, make([]byte, min(80, n-len(b))-1)...)
		for i := 1; i < len(line)-1; i++ {
			line[i] = 'x'
		}
		line[len(line)-1] = '\n'
		b = append(b, line...)
	}
	path := filepath.Join(t.TempDir(), "accounts")
	testkit.Must(t, os.WriteFile(path, b, 0o600))
	return path
}

func TestReadAccountsCap(t *testing.T) {
	t.Parallel()
	for _, n := range []int{maxAccountsFile, maxAccountsFile + 1, maxAccountsFile + 2, 4 * maxAccountsFile} {
		got, err := readAccounts(filled(t, n))
		if ok := err == nil && len(got) == 1; ok != (n <= maxAccountsFile) {
			t.Errorf("a file of %d bytes = %v, %v; want it read only within %d bytes", n, got, err, maxAccountsFile)
		}
	}
}

func TestFirstAdministratorOfNone(t *testing.T) {
	t.Parallel()
	if got := firstAdministrator(nil); got != (controller.Account{}) {
		t.Errorf("firstAdministrator(nil) = %v, want no account", got)
	}
	ro := controller.Account{UserName: "ro", Password: "pw", RoleID: "ReadOnly"}
	if got := firstAdministrator([]controller.Account{ro, replayAccount}); got != replayAccount {
		t.Errorf("firstAdministrator = %v, want the Administrator", got)
	}
}

// A file of credentials that is a FIFO is refused, and the read does not wait for a writer that may never come.
func TestAccountsFIFO(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "fifo")
	testkit.Must(t, syscall.Mkfifo(fifo, 0o600))
	done := make(chan error, 1)
	go func() {
		_, err := readAccounts(fifo)
		done <- err
	}()
	if await.Within(t, done, "the read of a FIFO, which has no writer") == nil {
		t.Error("a FIFO was read as a file of accounts")
	}
}
