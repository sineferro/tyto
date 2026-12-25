// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/internal/roostcheck"
	"github.com/sineferro/tyto/testing/roostrun"
)

// maxSettings is the most bytes of a settings file of an emulated run.
const maxSettings = 4 << 10

var errSettings = errors.New("settings.yaml gives user, password and roles, the system's among them, and nothing else")

// copyPrefix names the copies emulationOf makes, each followed by the pid of the process that made it.
const copyPrefix = "gaterun-roost-"

// emulationOf reads the directory setup of an emulated run: settings.yaml, the firmware's account and paths, and roost,
// files that are laid over a copy of the roost at dir, such as the emulation file of a platform. A file the roost has is
// not replaced, and the copy passes the check of a roost. It gives the copy, made under parent, which the caller removes;
// a copy that a process which has ended left under parent is removed first.
func emulationOf(ctx context.Context, parent, dir, setup string) (string, *roostrun.Emulated, error) {
	data, err := yamlfile.ReadFile(filepath.Join(setup, "settings.yaml"), maxSettings)
	if err != nil {
		return "", nil, errSettings
	}
	var f struct {
		User     string            `yaml:"user"`
		Password string            `yaml:"password"`
		Roles    map[string]string `yaml:"roles"`
	}
	_, err = yamlfile.New(yamlfile.Limits{Bytes: maxSettings, Nodes: 64, Width: 16, Depth: 4}).Parse(data)
	if err != nil || yamlfile.DecodeText(data, &f) != nil || f.User == "" || f.Password == "" || f.Roles["system"] == "" {
		return "", nil, errSettings
	}
	prune(parent)
	out, err := os.MkdirTemp(parent, fmt.Sprintf("%s%d-", copyPrefix, os.Getpid()))
	if err != nil {
		return "", nil, err
	}
	for _, from := range []string{dir, filepath.Join(setup, "roost")} {
		if err := os.CopyFS(out, os.DirFS(from)); err != nil {
			_ = os.RemoveAll(out)
			return "", nil, errors.New("the roost and the files over it could not be copied together")
		}
	}
	if _, err := roostcheck.CheckRoost(ctx, out); err != nil {
		_ = os.RemoveAll(out)
		return "", nil, fmt.Errorf("the roost with the files over it: %w", err)
	}
	return out, &roostrun.Emulated{User: f.User, Password: f.Password, Roles: f.Roles}, nil
}

// prune removes the copies under parent that emulationOf made in processes that have ended.
func prune(parent string) {
	found, _ := filepath.Glob(filepath.Join(parent, copyPrefix+"*"))
	for _, dir := range found {
		pid, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(dir), copyPrefix), "-")
		if n, err := strconv.Atoi(pid); err == nil && n > 0 && errors.Is(syscall.Kill(n, 0), syscall.ESRCH) {
			_ = os.RemoveAll(dir)
		}
	}
}
