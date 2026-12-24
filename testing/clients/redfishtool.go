// SPDX-License-Identifier: BSD-3-Clause

package clients

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/tyto/scenario"
)

// RedfishtoolVersion is the redfishtool release the harness runs, unmodified.
const RedfishtoolVersion = "1.1.8"

// RedfishtoolPins are the client and each of its dependencies, at one version and one file hash each.
//
//go:embed redfishtool.txt
var RedfishtoolPins string

var (
	// ErrUnfetched is the error InstallRedfishtool wraps when the pinned client cannot be fetched: no Python, or no
	// way to the package index.
	ErrUnfetched = errors.New("clients: a pinned client cannot be fetched")
	errPinned    = errors.New("clients: a fetched file is not the one its pin names")
	errCall      = errors.New("clients: a redfishtool call names no service, or neither a login nor a token")
	// errUninstalled keeps a zero Redfishtool from running whatever bin/redfishtool the working directory holds.
	errUninstalled = errors.New("clients: a redfishtool that was never installed")
)

// Redfishtool is the pinned client, installed in a Python environment of its own.
type Redfishtool struct{ dir string }

// offline are what pip says when it cannot reach the index; a cold cache then skips a test, never fails it.
var offline = []string{"Failed to establish a new connection", "Temporary failure in name resolution",
	"Network is unreachable", "Connection refused", "Read timed out"}

// waitAfterKill is how long a run killed at its context's end may take to close its outputs.
var waitAfterKill = 5 * time.Second

// InstallRedfishtool installs the pinned client into dir, which must not exist yet: a Python environment holding the
// client and each dependency at its pinned version, every file checked against its pinned hash before it is used.
func InstallRedfishtool(ctx context.Context, dir string) (Redfishtool, error) {
	return install(ctx, dir, RedfishtoolPins)
}

func install(ctx context.Context, dir, pins string) (Redfishtool, error) {
	python, err := exec.LookPath("python3")
	if err != nil {
		return Redfishtool{}, fmt.Errorf("%w: no python3", ErrUnfetched)
	}
	if err := os.Mkdir(dir, 0o750); err != nil {
		return Redfishtool{}, err
	}
	if err := os.Mkdir(filepath.Join(dir, "home"), 0o700); err != nil {
		return Redfishtool{}, err
	}
	if _, err := run(ctx, python, "-I", "-m", "venv", dir); err != nil {
		return Redfishtool{}, fmt.Errorf("%w: %w", ErrUnfetched, err)
	}
	list := filepath.Join(dir, "pins.txt")
	if err := os.WriteFile(list, []byte(pins), 0o600); err != nil {
		return Redfishtool{}, err
	}
	env := filepath.Join(dir, "bin", "python")
	if _, err := run(ctx, env, "-I", "-m", "pip", "install", "--isolated", "--no-input", "--disable-pip-version-check",
		"--no-deps", "--only-binary", ":all:", "--require-hashes", "-r", list); err != nil {
		switch {
		case strings.Contains(err.Error(), "DO NOT MATCH THE HASHES"):
			return Redfishtool{}, fmt.Errorf("%w: %w", errPinned, err)
		case slices.ContainsFunc(offline, func(s string) bool { return strings.Contains(err.Error(), s) }):
			return Redfishtool{}, fmt.Errorf("%w: %w", ErrUnfetched, err)
		}
		return Redfishtool{}, err
	}
	out, err := run(ctx, env, "-I", "-c", "import importlib.metadata as m; print(m.version('redfishtool'))")
	if err != nil {
		return Redfishtool{}, err
	}
	if v := strings.TrimSpace(string(out)); v != RedfishtoolVersion {
		return Redfishtool{}, fmt.Errorf("%w: redfishtool %q installed", errPinned, v)
	}
	return Redfishtool{dir: dir}, nil
}

// run runs a setup command with the caller's home, where pip keeps its cache, and returns its output, each output
// cut at maxRan, or an error carrying what it said.
func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := groupCmd(ctx, name, args...)
	home, _ := os.LookupEnv("HOME")
	cmd.Env = environ(home)
	var out, stderr capped
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	_ = killGroup(cmd)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", filepath.Base(name), args[len(args)-1], err,
			bytes.TrimSpace(stderr.Bytes()))
	}
	return out.Bytes(), nil
}

// environ is the environment the harness's Python runs in: the system's path, home, and no proxy, so that nothing
// of the caller's environment comes between the client and the node.
func environ(home string) []string {
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "NO_PROXY=*"}
	if home != "" {
		env = append(env, "HOME="+home)
	}
	return env
}

// Run runs the client with args as c says: the service at c.Addr over HTTPS whatever its certificate, a timeout far
// above any step's, and the login in a configuration file only the run's user reads, removed when the run ends, never on
// its command line. A session's token does stand there, in the client's option for one, for any user of the machine to
// read: it is one of the node under test, and ends with it. The client's home is its own.
func (r Redfishtool) Run(ctx context.Context, c scenario.Call, args ...string) (scenario.Ran, error) {
	full := []string{"-r", c.Addr, "-S", "Always", "-T", "120"}
	switch {
	case r.dir == "":
		return scenario.Ran{}, errUninstalled
	case c.Addr == "":
		return scenario.Ran{}, errCall
	case c.Token != "":
		full = append(full, "-t", c.Token, "-A", "Session")
	case c.Login.User != "" && (c.Auth == "Basic" || c.Auth == "Session"):
		cfg, err := r.config(c.Login)
		if err != nil {
			return scenario.Ran{}, err
		}
		defer os.Remove(cfg)
		full = append(full, "-c", cfg, "-A", c.Auth)
	default:
		return scenario.Ran{}, errCall
	}
	if c.Data != "" {
		full = append(full, "-d", c.Data)
	}
	//nolint:gosec // the client the harness installed, run with the test's own arguments
	cmd := exec.CommandContext(ctx, filepath.Join(r.dir, "bin", "redfishtool"), append(full, args...)...)
	cmd.Env, cmd.WaitDelay = environ(filepath.Join(r.dir, "home")), waitAfterKill
	var out, stderr capped
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	ran := scenario.Ran{Status: reported(stderr.Bytes()), Out: out.Bytes(), Err: stderr.Bytes(), Cut: out.over || stderr.over}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return scenario.Ran{}, ctx.Err()
	case errors.As(err, &exit):
		ran.Exit = exit.ExitCode()
		return ran, nil
	case err != nil:
		return scenario.Ran{}, err
	}
	return ran, nil
}

var statusLine = regexp.MustCompile(`status_code:\s*(\d+)`)

// reported is the last status the client wrote to its error output, or 0 where it wrote none.
func reported(stderr []byte) int {
	m := statusLine.FindAllSubmatch(stderr, -1)
	if len(m) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(string(m[len(m)-1][1]))
	return n
}

// config writes l as the client's configuration file reads it, in a file of its own that only the user reads.
func (r Redfishtool) config(l scenario.Login) (string, error) { return writeLogin(r.dir, l) }

// writeLogin writes l as JSON in a file of its own in dir, which only the user reads.
func writeLogin(dir string, l scenario.Login) (string, error) {
	b, err := json.Marshal(map[string]string{"user": l.User, "password": l.Password})
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "login-*.json")
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// maxRan bounds what the harness keeps of each output of a run.
const maxRan = roostdir.MaxGolden

// capped keeps the first maxRan bytes written to it and drops the rest, noting that it did. The buffer is a field,
// not embedded: an embedded one lends capped its ReadFrom, which io.Copy prefers to Write, and nothing is cut.
type capped struct {
	buf  bytes.Buffer
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := max(maxRan-c.buf.Len(), 0)
	c.buf.Write(p[:min(len(p), room)])
	c.over = c.over || len(p) > room
	return len(p), nil
}

func (c *capped) Bytes() []byte { return c.buf.Bytes() }
