// SPDX-License-Identifier: BSD-3-Clause

package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/gopin"
)

// The driver's pin: bmclib at the version Tinkerbell's release requires, which pulls the gofish that bmclib itself
// selects, and the driver's package, built from a module of its own so that nothing tyto builds imports bmclib.
const (
	bmclibModule  = "github.com/bmc-toolbox/bmclib/v2"
	bmclibVersion = "v2.3.6-0.20261015063909-146c9866b98e"
	bmclibPackage = "github.com/sineferro/tyto/testing/clients"
)

var (
	errBmclibCall = errors.New("clients: a bmclib call names no service, no login, or an authentication it lacks")
	errBmclibArgs = errors.New("clients: the bmclib driver does not read the call")
)

// Bmclib is bmclib's generic Redfish provider, as Rufio calls it, run as a build of the driver that the pin names.
type Bmclib struct{ bin string }

// BmclibPin is the pin of the driver, found through go from the working directory, which must lie inside this module.
func BmclibPin(ctx context.Context) (gopin.Pin, error) {
	dir, err := gopin.PackageDir(ctx, bmclibPackage)
	if err != nil {
		return gopin.Pin{}, err
	}
	return gopin.Pin{Dir: filepath.Join(dir, "bmclib"), Module: bmclibModule, Version: bmclibVersion, Command: ".",
		Name: "bmclib-driver", Sources: []string{"main.go", "args.go"}, Mod: "mod"}, nil
}

// InstallBmclib is the driver, built from its pin into the user's cache, or where that cannot be written into a
// directory named as own, which the caller removes. An error that says the module proxy cannot be reached wraps
// ErrUnfetched.
func InstallBmclib(ctx context.Context) (Bmclib, string, error) {
	pin, err := BmclibPin(ctx)
	if err != nil {
		return Bmclib{}, "", err
	}
	return installBmclib(ctx, pin)
}

// installBmclib builds pin. Only its fetch may pend for want of the network: once its modules are in the cache, a build
// that still needs the network has a pin that is incomplete, which is refused.
func installBmclib(ctx context.Context, pin gopin.Pin) (b Bmclib, own string, err error) {
	if pin, err = pin.Load(ctx); err != nil {
		if gopin.Unreachable(err) {
			err = fmt.Errorf("%w: %w", ErrUnfetched, err)
		}
		return Bmclib{}, "", err
	}
	var root string
	if root, own, err = gopin.Root("bmclib"); err != nil {
		return Bmclib{}, own, err
	}
	if b.bin, err = pin.Cached(ctx, root); err != nil {
		return Bmclib{}, own, err
	}
	return b, own, nil
}

// Run runs the driver with the call as c says, as a run of the driver's own: the service at c.Addr, the login in a file
// that only the run's user reads and that is removed when the run ends, never on the command line, and an environment
// that holds no proxy and none of the caller's. A token is not a login bmclib takes.
func (b Bmclib) Run(ctx context.Context, c scenario.Call, args ...string) (scenario.Ran, error) {
	switch {
	case b.bin == "":
		return scenario.Ran{}, errUninstalled
	case c.Addr == "" || c.Token != "" || c.Login.User == "" || c.Auth != "Basic" && c.Auth != "Session":
		return scenario.Ran{}, errBmclibCall
	}
	file, err := writeLogin(os.TempDir(), c.Login)
	if err != nil {
		return scenario.Ran{}, err
	}
	defer os.Remove(file)
	full := []string{"-login", file, "-addr", c.Addr, "-auth", strings.ToLower(c.Auth)}
	if c.Data != "" {
		full = append(full, "-d", c.Data)
	}
	full = append(full, args...)
	//nolint:gosec // the driver the harness built, run with the test's own arguments
	cmd := exec.CommandContext(ctx, b.bin, full...)
	cmd.Env, cmd.WaitDelay = []string{"NO_PROXY=*"}, waitAfterKill
	var out, stderr capped
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err = cmd.Run()
	ran := scenario.Ran{Status: statusOf(out.Bytes()), Out: out.Bytes(), Err: stderr.Bytes(), Cut: out.over || stderr.over}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return scenario.Ran{}, ctx.Err()
	case errors.As(err, &exit) && exit.ExitCode() == usageExit:
		return scenario.Ran{}, errBmclibArgs
	case errors.As(err, &exit):
		ran.Exit = exit.ExitCode()
		return ran, nil
	case err != nil:
		return scenario.Ran{}, err
	}
	return ran, nil
}

// usageExit is the driver's exit status for a call or a login it does not read.
const usageExit = 2

// statusOf is the status of a refusal that the driver's line reports, or 0 where it reports none, or the line is no such
// document, or the status is no HTTP status.
func statusOf(out []byte) int {
	var line struct{ Status int }
	d := json.NewDecoder(bytes.NewReader(out))
	if d.Decode(&line) != nil || d.More() || line.Status < 100 || line.Status > 599 {
		return 0
	}
	return line.Status
}
