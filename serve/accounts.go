// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/yamlread"
)

const (
	maxAccountsFile = 64 << 10 // the most bytes of an accounts file
	maxAccounts     = 64       // the most accounts it names
	maxCredential   = 1 << 10  // the most bytes of a user name or password
)

// roles are the roles an account may hold.
var roles = []string{"Administrator", "Operator", "ReadOnly"}

var (
	errAccounts = errors.New("node: not one user:password:role per line")
	errCRLF     = errors.New("node: lines end in CR LF")
)

// parseAccounts reads an accounts file: one user:password:role per line, the user before the first colon and the
// role after the last; blank lines and lines starting with # are skipped. It names at least one account, each user
// once.
func parseAccounts(text []byte) ([]controller.Account, error) {
	if len(text) > maxAccountsFile {
		return nil, errAccounts
	}
	if bytes.Contains(text, []byte("\r\n")) {
		return nil, errCRLF
	}
	if !utf8.Valid(text) {
		return nil, errAccounts
	}
	var out []controller.Account
	for line := range bytes.SplitSeq(text, []byte("\n")) {
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		user, rest, ok := strings.Cut(string(line), ":")
		i := strings.LastIndexByte(rest, ':')
		if !ok || i < 0 || len(out) == maxAccounts {
			return nil, errAccounts
		}
		a := controller.Account{UserName: user, Password: rest[:i], RoleID: rest[i+1:]}
		if !credential(a.UserName) || !credential(a.Password) || !slices.Contains(roles, a.RoleID) ||
			slices.ContainsFunc(out, func(b controller.Account) bool { return b.UserName == a.UserName }) {
			return nil, errAccounts
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, errAccounts
	}
	return out, nil
}

func credential(s string) bool {
	return s != "" && len(s) <= maxCredential && utf8.ValidString(s) &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// readAccounts reads the accounts file at path, no further than its cap, and reports whether its group or others
// may read it.
func readAccounts(path string) (accounts []controller.Account, loose bool, err error) {
	b, loose, err := readSecret(path)
	if err != nil {
		return nil, false, err
	}
	accounts, err = parseAccounts(b)
	return accounts, loose, err
}

// readSecret reads a file of credentials, regular and within its cap, and reports whether its group or
// others may read it.
func readSecret(path string) ([]byte, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, false, err
	}
	b, err := yamlread.ReadFile(path, maxAccountsFile) // a regular file alone, never waiting on a FIFO
	return b, info.Mode().Perm()&0o044 != 0, err
}

// generatedUser is the account serve makes when none is given.
const generatedUser = "admin"

// generated is one Administrator with a password from the system's random source: 100 bits in the 20 characters that IPMI
// takes at most.
func generated() controller.Account {
	return controller.Account{UserName: generatedUser, Password: rand.Text()[:20], RoleID: "Administrator"}
}
