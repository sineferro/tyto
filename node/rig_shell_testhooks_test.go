// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// The shell of a live BMC over SSH, for the journey that has to act there. What the BMC writes is bounded, and none of it is
// in an error.

// shellOutput is the most a command of the BMC's may write.
const shellOutput = 64 << 10

var (
	errShellLogin   = errors.New("the BMC's shell: the login was not taken")
	errShellCommand = errors.New("the BMC's shell: the command failed")
	errShellOutput  = errors.New("the BMC's shell: the command wrote more than is taken")
	errShellEnded   = errors.New("the BMC's shell: the command did not end within its bound")
	errShellLost    = errors.New("the BMC's shell: the connection was lost")
)

// bmcShell is one login at the BMC.
type bmcShell struct{ client *ssh.Client }

// dialShell logs in over a connection that dial makes, until ctx ends. The host key is the firmware's own, which nothing
// states, on a socket that only the emulator listens at.
func dialShell(ctx context.Context, dial func(context.Context) (net.Conn, error), user, password string) (*bmcShell, error) {
	conn, err := dial(ctx)
	if err != nil {
		return nil, errShellLogin
	}
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	c, channels, requests, err := ssh.NewClientConn(conn, "bmc", &ssh.ClientConfig{User: user,
		Auth:            []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey()}) //nolint:gosec // see above
	if err != nil {
		conn.Close()
		return nil, errShellLogin
	}
	return &bmcShell{ssh.NewClient(c, channels, requests)}, nil
}

func (s *bmcShell) close() { _ = s.client.Close() }

// keptOutput keeps what a command writes, up to shellOutput, and calls over at the first byte past it.
type keptOutput struct {
	kept []byte
	past bool
	over func()
}

func (c *keptOutput) Write(p []byte) (int, error) {
	if !c.past && len(p) <= shellOutput-len(c.kept) {
		c.kept = append(c.kept, p...)
	} else if !c.past {
		c.past = true
		c.over()
	}
	return len(p), nil
}

// run has the shell do command, with stdin as its input, and returns what it wrote to its standard output. A command that
// writes too much or outlasts ctx takes the login with it.
func (s *bmcShell) run(ctx context.Context, command string, stdin []byte) ([]byte, error) {
	defer context.AfterFunc(ctx, s.close)()
	out := &keptOutput{over: s.close}
	session, err := s.client.NewSession()
	if err == nil {
		defer session.Close()
		session.Stdin, session.Stdout, session.Stderr = bytes.NewReader(stdin), out, io.Discard
		err = session.Run(command)
	}
	var exit *ssh.ExitError
	switch {
	case out.past:
		return nil, errShellOutput
	case ctx.Err() != nil:
		return nil, errShellEnded
	case errors.As(err, &exit):
		return nil, errShellCommand
	case err != nil:
		return nil, errShellLost
	}
	return out.kept, nil
}

// ownEndpoint ends the path of the BMC's own endpoint, whose ID the link's unit gives it.
const ownEndpoint = "/endpoints/8"

// endpointOfType says whether a listing, a line for each endpoint of its path, "ay", the count of its message types and the
// types, has one of the type that is not
// the BMC's own.
func endpointOfType(listing []byte, typ uint8) bool {
	for line := range strings.Lines(string(listing)) {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "ay" || strings.HasSuffix(f[0], ownEndpoint) {
			continue
		}
		if n, err := strconv.Atoi(f[2]); err == nil && n == len(f)-3 && slices.Contains(f[3:], strconv.Itoa(int(typ))) {
			return true
		}
	}
	return false
}

var softwareObject = regexp.MustCompile(`^/xyz/openbmc_project/software/[A-Za-z0-9_]+$`)

// softwarePaths are the lines of a tree of the bus that are software objects, each safe to hand back to the shell.
func softwarePaths(tree []byte) []string {
	var out []string
	for line := range strings.Lines(string(tree)) {
		if p := strings.TrimSpace(line); softwareObject.MatchString(p) {
			out = append(out, p)
		}
	}
	return out
}

var activationValue = regexp.MustCompile(`^s "xyz\.openbmc_project\.Software\.Activation\.Activations\.([A-Za-z]+)"\n?$`)

// activationOf is the last word of an Activation property's value, empty where the value is none.
func activationOf(value []byte) string {
	if m := activationValue.FindSubmatch(value); m != nil {
		return string(m[1])
	}
	return ""
}

// keptShell is a login that is made again, at the next command, after one that lost it.
type keptShell struct {
	dial           func(context.Context) (net.Conn, error)
	user, password string
	sh             *bmcShell
}

func (k *keptShell) run(ctx context.Context, command string, stdin []byte) ([]byte, error) {
	if k.sh == nil {
		sh, err := dialShell(ctx, k.dial, k.user, k.password)
		if err != nil {
			return nil, err
		}
		k.sh = sh
	}
	out, err := k.sh.run(ctx, command, stdin)
	if err != nil && !errors.Is(err, errShellCommand) {
		k.close()
	}
	return out, err
}

func (k *keptShell) close() {
	if k.sh != nil {
		k.sh.close()
		k.sh = nil
	}
}
