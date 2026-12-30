// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/libhootl/files/secret"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/controller"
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

// readAccounts reads the accounts file at path, no further than its cap, and a regular file alone, never waiting on a FIFO.
func readAccounts(path string) ([]controller.Account, error) {
	b, err := yamlfile.ReadFile(path, maxAccountsFile)
	if err != nil {
		return nil, err
	}
	return parseAccounts(b)
}

// openToOthers is the refusal of a file of credentials that is, after the words which lead to it, and what to do about it. The
// file is no wrong setting: it is refused for safety, as every program of the family does, with exit code 4.
func openToOthers(format string, a ...any) error {
	return refusal(exit.Policy, fmt.Sprintf(format, a...)+" is open to its group or others: chmod 600, or give --insecure-files")
}

// tooOpen says whether the file at path, which holds credentials, is to be refused: it is not known to be closed to all but its
// owner, and --insecure-files is not given.
func tooOpen(eff config.Effective, path string) bool {
	insecure, _ := strconv.ParseBool(eff["insecure-files"].Val)
	return secret.Files{TakeOpen: insecure}.Check(path) != nil
}

// generatedUser is the account serve makes when none is given.
const generatedUser = "admin"

// generated is one Administrator with a password from the system's random source: 100 bits in the 20 characters that IPMI
// takes at most.
func generated() controller.Account {
	return controller.Account{UserName: generatedUser, Password: rand.Text()[:20], RoleID: "Administrator"}
}
