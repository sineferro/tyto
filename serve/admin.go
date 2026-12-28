// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
)

// maxAdminFile is the most bytes of a file of the operator listener's.
const maxAdminFile = 64 << 10

// maxReadTokens is the most tokens that may only read. Each request is compared with all of them.
const maxReadTokens = 64

// kept is what files of the operator listener's hold. They are read at each use, since what mounts them replaces them
// while the nodes run, and a restart would cut the power of the machines.
type kept[T any] struct {
	read func() (T, error)
	log  io.Writer

	mu   sync.Mutex
	good T
	bad  bool
}

// keep reads the files for the first time, and its error is that they are no good.
func keep[T any](log io.Writer, read func() (T, error)) (*kept[T], error) {
	good, err := read()
	return &kept[T]{read: read, log: log, good: good}, err
}

// now is what the files hold, or last held while they were good. It tells once of files that went bad.
func (k *kept[T]) now() T {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, err := k.read()
	if err == nil {
		k.good, k.bad = v, false
		return v
	}
	if !k.bad {
		k.bad = true
		fmt.Fprintf(k.log, "tyto serve: %v; the last good one stays in use\n", err)
	}
	return k.good
}

// adminFile is the bytes of the file at path that flag names.
func adminFile(flag, path string) ([]byte, error) {
	b, err := yamlfile.ReadFile(path, maxAdminFile)
	if err != nil {
		return nil, exit.Usagef("%s names no regular file of at most 64 KiB that can be read", flag)
	}
	return b, nil
}

// closedAdminFile is adminFile for a file of credentials, which is closed to others.
func closedAdminFile(eff config.Effective, flag, path string) ([]byte, error) {
	b, err := adminFile(flag, path)
	if err == nil && tooOpen(eff, path) {
		return nil, exit.Usagef("%s names %s, which %s", flag, path, openToOthers)
	}
	return b, err
}

// adminTokens gives cfg the operator API's tokens, and says whether the admin's was drawn.
func adminTokens(env Env, cfg *node.Config, eff config.Effective) (drawn bool, err error) {
	admin, drawn, err := adminToken(env, cfg.AdminAddr, eff)
	if err != nil {
		return false, err
	}
	readers, err := readTokens(env, eff, admin)
	if err != nil {
		return false, err
	}
	cfg.AdminToken = admin()
	cfg.Tokens = func() operator.Tokens { return operator.Tokens{Admin: admin(), Readers: readers()} }
	return drawn, nil
}

// adminToken gives the token that may do everything, as it is now: the environment's, the file's, or one drawn where neither
// is given and the operator listener, at addr, is private.
func adminToken(env Env, addr string, eff config.Effective) (now func() string, drawn bool, err error) {
	token, file := eff["admin-token"], eff["admin-token-file"]
	always := func(token string) func() string { return func() string { return token } }
	switch {
	case token.From != "" && file.From != "":
		return nil, false, exit.Usagef("--admin-token-file and TYTO_ADMIN_TOKEN each give the operator API's token: give one " +
			"of the two")
	case file.From != "":
		k, err := keep(env.Stderr, func() (string, error) {
			b, err := closedAdminFile(eff, "--admin-token-file", file.Val)
			if err != nil {
				return "", err
			}
			t := bearable(string(b))
			if len(t) < node.MinToken {
				return "", exit.Usagef("--admin-token-file holds no token of at least 16 bytes on one line")
			}
			return t, nil
		})
		return k.now, false, err
	case token.From == "" && private(addr):
		return always(rand.Text()), true, nil
	}
	t := bearable(token.Val)
	if len(t) < node.MinToken {
		return nil, false, exit.Usagef("set TYTO_ADMIN_TOKEN to the operator API's token, of at least 16 bytes on one line, or " +
			"name its file with --admin-token-file")
	}
	return always(t), false, nil
}

// readTokens gives the tokens that may only read, as they are now: the one of the environment, those of the file, or none.
// admin gives the token that none of them may be.
func readTokens(env Env, eff config.Effective, admin func() string) (now func() []string, err error) {
	token, file := eff["admin-read-token"], eff["admin-read-token-file"]
	var read func() ([]string, error)
	switch {
	case token.From != "" && file.From != "":
		return nil, exit.Usagef("--admin-read-token-file and TYTO_ADMIN_READ_TOKEN each give the operator API's tokens that " +
			"may only read: give one of the two")
	case file.From != "":
		read = func() ([]string, error) {
			b, err := closedAdminFile(eff, "--admin-read-token-file", file.Val)
			if err != nil {
				return nil, err
			}
			return readTokensIn(string(b), admin())
		}
	case token.From != "":
		read = func() ([]string, error) {
			switch t := bearable(token.Val); {
			case len(t) < node.MinToken:
				return nil, exit.Usagef("TYTO_ADMIN_READ_TOKEN holds no token of at least 16 bytes on one line")
			case t == admin():
				return nil, exit.Usagef("TYTO_ADMIN_READ_TOKEN holds the admin's token: a token that may only read is another")
			default:
				return []string{t}, nil
			}
		}
	default:
		return func() []string { return nil }, nil
	}
	k, err := keep(env.Stderr, read)
	return k.now, err
}

// readTokensIn are the tokens of the text of a file, one a line. It may have none, or the last one could not be ended while
// the nodes run.
func readTokensIn(text, admin string) ([]string, error) {
	var out []string
	n := 0
	for line := range strings.SplitSeq(text, "\n") {
		n++
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		t := bearable(line)
		switch {
		case len(t) < node.MinToken:
			return nil, exit.Usagef("--admin-read-token-file holds no token of at least 16 bytes on line %d", n)
		case t == admin:
			return nil, exit.Usagef("--admin-read-token-file holds the admin's token on line %d: a token that may only read is "+
				"another", n)
		case slices.Contains(out, t):
			return nil, exit.Usagef("--admin-read-token-file holds the token of line %d twice", n)
		case len(out) == maxReadTokens:
			return nil, exit.Usagef("--admin-read-token-file holds more than %d tokens", maxReadTokens)
		}
		out = append(out, t)
	}
	return out, nil
}

// adminCertificate has the operator listener of cfg speak TLS, where a certificate and its key are given.
func adminCertificate(env Env, cfg *node.Config, eff config.Effective) error {
	cert, key := eff["admin-cert"], eff["admin-key"]
	if cert.From == "" && key.From == "" {
		return nil
	}
	if cert.From == "" || key.From == "" {
		return exit.Usagef("--admin-cert and --admin-key are a certificate and its key: give both or neither")
	}
	k, err := keep(env.Stderr, func() (*tls.Certificate, error) {
		chain, err := adminFile("--admin-cert", cert.Val)
		if err != nil {
			return nil, err
		}
		private, err := closedAdminFile(eff, "--admin-key", key.Val)
		if err != nil {
			return nil, err
		}
		pair, err := tls.X509KeyPair(chain, private)
		if err != nil {
			return nil, exit.Usagef("--admin-cert and --admin-key hold no certificate and its key, in PEM")
		}
		return &pair, nil
	})
	if err != nil {
		return err
	}
	cfg.AdminTLS = &tls.Config{MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return k.now(), nil }}
	return nil
}

// bearable is token without the white space at its end, and nothing where what is left has a control character but a tab:
// no header can carry either.
func bearable(token string) string {
	token = strings.TrimRight(token, " \t\r\n\v\f")
	if strings.ContainsFunc(token, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
		return ""
	}
	return token
}
