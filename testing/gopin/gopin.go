// SPDX-License-Identifier: BSD-3-Clause

// Package gopin builds a Go program from a nested module that pins what it links: its go.mod and go.sum are the pin,
// every build is checked against them, and a verified build is kept in a cache that outlives the run.
package gopin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
)

// Pin is one nested module at Dir that requires Module at Version, so that its go.sum holds the checksum every build is
// verified against. Command is the package built, Name the binary's, and Sources the files of Dir besides go.mod and
// go.sum that the build compiles. Mod is go's -mod mode for the build: readonly, or mod, which lets go complete its
// copy of the pin so that an incomplete pin is refused as such rather than by whatever go says of it.
type Pin struct {
	Dir     string
	Module  string
	Version string
	Command string
	Name    string
	Sources []string
	Source  string // Module's source in the module cache, set by Load
	Mod     string
}

var errMod = errors.New("gopin: a pin builds with -mod=readonly or -mod=mod")

// modFlags is the build's GOFLAGS, set whole in the environment, so that the caller's flags decide nothing.
func (p Pin) modFlags() (string, error) {
	if p.Mod != "readonly" && p.Mod != "mod" {
		return "", errMod
	}
	return "GOFLAGS=-mod=" + p.Mod, nil
}

// buildFlags are how every build is made, besides its -mod mode.
var buildFlags = []string{"-trimpath"}

// Key names what a build of the pin depends on, for a cache of builds: the pin's modules and checksums, its version, the
// sources it compiles, the platform and Go that build it, and the flags.
func (p Pin) Key() (string, error) {
	flags, err := p.modFlags()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	parts := []string{p.Module, p.Version, p.Command, runtime.GOOS, runtime.GOARCH, runtime.Version(),
		strings.Join(buildFlags, " "), flags}
	for _, name := range append([]string{"go.mod", "go.sum"}, p.Sources...) {
		data, err := p.read(name)
		if err != nil {
			return "", err
		}
		parts = append(parts, name, string(data))
	}
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// read is a file of the pin's directory, which a name may not leave.
func (p Pin) read(name string) ([]byte, error) {
	root, err := os.OpenRoot(p.Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(name)
}

// CacheDir is where root keeps the pin's build: a directory of its own for each pin, platform and Go.
func (p Pin) CacheDir(root string) (string, error) {
	key, err := p.Key()
	return filepath.Join(root, key), err
}

// Load fetches the source of the module the pin requires, checked against its go.sum, refusing a version other than the
// pin's, a replaced module, and a module cache whose sources no longer hash as downloaded: a build records go.sum's
// checksums, not the sources it compiled, so only this catches an edited cache.
func (p Pin) Load(ctx context.Context) (Pin, error) {
	if _, err := goCmd(ctx, p.Dir, "mod", "download", p.Module); err != nil {
		return Pin{}, err
	}
	if _, err := goCmd(ctx, p.Dir, "mod", "verify"); err != nil {
		return Pin{}, err
	}
	out, err := goCmd(ctx, p.Dir, "list", "-m", "-json", p.Module)
	if err != nil {
		return Pin{}, err
	}
	var m struct {
		Version, Dir string
		Replace      *struct{ Path string }
		Error        *struct{ Err string }
	}
	if err := json.Unmarshal(out, &m); err != nil {
		return Pin{}, fmt.Errorf("gopin: go list: %w", err)
	}
	switch {
	case m.Error != nil:
		return Pin{}, fmt.Errorf("gopin: go list: %s", m.Error.Err)
	case m.Replace != nil:
		return Pin{}, fmt.Errorf("gopin: %s replaces %s", p.Dir, p.Module)
	case m.Version != p.Version:
		return Pin{}, fmt.Errorf("gopin: %s pins %s, not %s", p.Dir, m.Version, p.Version)
	case m.Dir == "":
		return Pin{}, fmt.Errorf("gopin: go has no source of %s %s", p.Module, p.Version)
	}
	p.Source = m.Dir
	return p, nil
}

// Stage copies the pin's go.mod, go.sum and sources, and the files besides that extra names, into stage, which is made
// afresh, whatever an earlier copy left in it. A name may not leave the pin's directory.
func (p Pin) Stage(stage string, extra ...string) error {
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	for _, name := range slices.Concat([]string{"go.mod", "go.sum"}, p.Sources, extra) {
		data, err := p.read(name)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(filepath.Join(stage, name)), 0o700)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(stage, name), data, 0o600)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Build writes the binary to out, built in a copy of the pin in src beside out, so that go never writes the pin's own
// files and a build that is killed leaves its copy in the cache, for the next to replace, and none in the temp directory.
// The binary is verified after. Where go may complete the copy's go.mod or go.sum, a copy that no longer matches the pin
// means the pin is incomplete, and the build is refused.
func (p Pin) Build(ctx context.Context, out string) error {
	flags, err := p.modFlags()
	if err != nil {
		return err
	}
	stage := filepath.Join(filepath.Dir(out), "src")
	defer os.RemoveAll(stage)
	if err := p.Stage(stage); err != nil {
		return err
	}
	args := append(append([]string{"build"}, buildFlags...), "-o", out, p.Command)
	if _, err := run(ctx, stage, flags, args...); err != nil {
		return err
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		was, _ := p.read(name)
		now, _ := os.ReadFile(filepath.Join(stage, name))
		if !bytes.Equal(was, now) {
			os.Remove(out)
			return fmt.Errorf("gopin: %s: the pin is incomplete, go would rewrite its %s", p.Dir, name)
		}
	}
	return p.Verify(out)
}

// Verify refuses bin unless its build information names the pinned module and every module it links, none replaced,
// each with the checksum the pin's go.sum holds for its version. The pin's own module, where the program is its own, is
// the one module that carries no checksum.
func (p Pin) Verify(bin string) error {
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		return fmt.Errorf("gopin: %s carries no Go build information", bin)
	}
	sums, err := p.sums()
	if err != nil {
		return err
	}
	self, err := p.self()
	if err != nil {
		return err
	}
	found := false
	// Built as a tool of the pin module, the pinned module may be the main module; built otherwise, a dependency.
	for i, m := range append([]*debug.Module{&info.Main}, info.Deps...) {
		if m.Replace != nil {
			return fmt.Errorf("gopin: %s was built with %s replaced", bin, m.Path)
		}
		if i == 0 && m.Sum == "" && m.Path == self && m.Path != p.Module {
			continue
		}
		if want, ok := sums[m.Path+" "+m.Version]; !ok || m.Sum != want {
			return fmt.Errorf("gopin: %s links %s %s, which %s/go.sum does not pin", bin, m.Path, m.Version, p.Dir)
		}
		found = found || m.Path == p.Module && m.Version == p.Version
	}
	if !found {
		return fmt.Errorf("gopin: %s holds no %s %s", bin, p.Module, p.Version)
	}
	return nil
}

// self is the path of the pin's own module.
func (p Pin) self() (string, error) {
	data, err := p.read("go.mod")
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(string(data), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "module" {
			return strings.Trim(f[1], `"`), nil
		}
	}
	return "", fmt.Errorf("gopin: %s/go.mod names no module", p.Dir)
}

// maxSum bounds the pin's go.sum, a file of this repository.
const maxSum = 1 << 20

// sums are the module checksums the pin's go.sum holds, by path and version.
func (p Pin) sums() (map[string]string, error) {
	data, err := p.read("go.sum")
	if err != nil {
		return nil, err
	}
	if len(data) > maxSum {
		return nil, fmt.Errorf("gopin: %s/go.sum passes %d bytes", p.Dir, maxSum)
	}
	out := map[string]string{}
	s := bufio.NewScanner(bytes.NewReader(data))
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) == 3 && strings.HasPrefix(f[2], "h1:") && !strings.HasSuffix(f[1], "/go.mod") {
			out[f[0]+" "+f[1]] = f[2]
		}
	}
	return out, s.Err()
}

// Cached is the pin's build under root. It outlives the run so that a run killed mid-test leaves nothing in the temp
// directory, and processes building at once must not overwrite a binary another is running.
func (p Pin) Cached(ctx context.Context, root string) (string, error) {
	dir, err := p.CacheDir(root)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	bin := filepath.Join(dir, p.Name)
	partial := bin + ".new"
	os.Remove(partial)
	if p.Verify(bin) == nil {
		return bin, nil
	}
	if err := p.Build(ctx, partial); err != nil {
		os.Remove(partial)
		return "", err
	}
	return bin, os.Rename(partial, bin)
}

// Root is the user's cache for the builds of name, or where that is missing or cannot be written, a temp directory,
// named again as own, which the caller removes.
func Root(name string) (root, own string, err error) {
	if cache, err := os.UserCacheDir(); err == nil {
		root := filepath.Join(cache, "tyto", "test-"+name)
		if err := os.MkdirAll(root, 0o700); err == nil {
			if probe, err := os.MkdirTemp(root, ".w"); err == nil {
				os.Remove(probe)
				return root, "", nil
			}
		}
	}
	own, err = os.MkdirTemp("", "tyto-"+name+"-")
	return own, own, err
}

// unreachable are what go says when it cannot reach the module proxy; a cold cache then skips, never fails.
var unreachable = []string{"dial tcp", "no such host", "network is unreachable", "connection refused", "i/o timeout",
	"GOPROXY=off", "module lookup disabled"}

// Unreachable says whether err is go failing to reach the module proxy.
func Unreachable(err error) bool {
	return err != nil && slices.ContainsFunc(unreachable, func(s string) bool { return strings.Contains(err.Error(), s) })
}

// PackageDir is the directory of the package pkg of the module the working directory lies in, which go finds with or
// without -trimpath.
func PackageDir(ctx context.Context, pkg string) (string, error) {
	out, err := goCmd(ctx, ".", "list", "-f", "{{.Dir}}", pkg)
	if err != nil {
		return "", err
	}
	dir := string(bytes.TrimSpace(out))
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("gopin: go named no directory for %s", pkg)
	}
	return dir, nil
}

// goCmd runs go in dir as a module of its own: no workspace, read-only whatever flags the caller's environment sets,
// and the toolchain installed, whatever a go.mod asks for.
func goCmd(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return run(ctx, dir, "GOFLAGS=-mod=readonly", args...)
}

func run(ctx context.Context, dir, flags string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...) //nolint:gosec // go, run on the pin's own arguments
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", flags, "GOTOOLCHAIN=local")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gopin: go %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}
