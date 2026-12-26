// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"

	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/node"
)

// maxAdminFile is the most bytes of a file of the operator listener's.
const maxAdminFile = 64 << 10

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

// adminToken gives cfg the operator API's token: the environment's, the file's, or one drawn where neither is given and
// the operator listener is private.
func adminToken(env Env, cfg *node.Config, eff config.Effective) (drawn bool, err error) {
	token, file := eff["admin-token"], eff["admin-token-file"]
	switch {
	case token.From != "" && file.From != "":
		return false, exit.Usagef("--admin-token-file and TYTO_ADMIN_TOKEN each give the operator API's token: give one of " +
			"the two")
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
		cfg.AdminToken, cfg.AdminTokenNow = k.good, k.now
		return false, err
	case token.From == "" && private(cfg.AdminAddr):
		cfg.AdminToken = rand.Text()
		return true, nil
	}
	if cfg.AdminToken = bearable(token.Val); len(cfg.AdminToken) < node.MinToken {
		return false, exit.Usagef("set TYTO_ADMIN_TOKEN to the operator API's token, of at least 16 bytes on one line, or name " +
			"its file with --admin-token-file")
	}
	return false, nil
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
