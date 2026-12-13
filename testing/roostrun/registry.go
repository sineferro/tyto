// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
	"github.com/sineferro/tyto/testing/gopin"
)

// errUnknown is the error for a client name the harness does not carry.
var errUnknown = errors.New("roostrun: no such client")

// installTimeout bounds the fetch and build of one built-in client.
const installTimeout = 5 * time.Minute

// Registry is the built-in clients by name, and the tools of a roost by its directory and their names, each installed
// the first time a scenario runs it, and once. Close removes what they made.
type Registry struct {
	mu      sync.Mutex
	install map[string]func(context.Context) (scenario.Client, func(), error)
	made    map[string]*made
	undo    []func()
	cache   string // where built tools are kept, once the first is asked for
}

// made is a client's installation, kept whether it worked or not.
type made struct {
	c   scenario.Client
	err error
}

// NewRegistry is a registry of the built-in clients: gofish, redfishtool and bmclib.
func NewRegistry() *Registry {
	return &Registry{made: map[string]*made{}, install: map[string]func(context.Context) (scenario.Client, func(), error){
		"gofish":      func(context.Context) (scenario.Client, func(), error) { return clients.Gofish{}, nil, nil },
		"redfishtool": installRedfishtool,
		"bmclib":      installBmclib,
	}}
}

func installRedfishtool(ctx context.Context) (scenario.Client, func(), error) {
	dir, err := os.MkdirTemp("", "tyto-rft-")
	if err != nil {
		return nil, nil, err
	}
	c, err := clients.InstallRedfishtool(ctx, filepath.Join(dir, "rft"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	return c, func() { os.RemoveAll(dir) }, nil
}

// bmclibInstall is how the pinned bmclib is built, which a test replaces.
var bmclibInstall = clients.InstallBmclib

// installBmclib is the pinned bmclib, and the removal of the directory it made, which it may have made though it failed.
func installBmclib(ctx context.Context) (scenario.Client, func(), error) {
	c, own, err := bmclibInstall(ctx)
	var undo func()
	if own != "" {
		undo = func() { os.RemoveAll(own) }
	}
	if err != nil {
		return nil, undo, err
	}
	return c, undo, nil
}

// Client is the built-in client of the name, installed if it is not. An error wrapping clients.ErrUnfetched is a client
// that cannot be fetched, and one wrapping errUnknown a name the harness lacks.
func (r *Registry) Client(ctx context.Context, name string) (scenario.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	install, ok := r.install[name]
	if !ok {
		return nil, errUnknown
	}
	return r.once(ctx, name, func(ctx context.Context) (scenario.Client, func(), error) {
		ctx, cancel := context.WithTimeout(ctx, installTimeout)
		defer cancel()
		return install(ctx)
	})
}

// toolInstall is how a roost's tool is installed, which a test replaces.
var toolInstall = clients.InstallTool

// Tool is the tool the roost at roostDir defines as name, installed if it is not. The key holds a NUL, which a built-in
// client's name never does, so that a tool and a built-in of one name are two clients. The install has no deadline of
// the registry's: the tool's own build timeout bounds it.
func (r *Registry) Tool(ctx context.Context, roostDir, name string) (scenario.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.once(ctx, roostDir+"\x00"+name, func(ctx context.Context) (scenario.Client, func(), error) {
		if r.cache == "" {
			root, own, err := gopin.Root("tools")
			if err != nil {
				return nil, nil, err
			}
			r.cache = root
			if own != "" {
				r.undo = append(r.undo, func() { _ = clients.RemoveTree(own) })
			}
		}
		t, err := toolInstall(ctx, roostDir, name, r.cache)
		if err != nil {
			return nil, nil, err
		}
		return t, nil, nil
	})
}

// once is the installation under key, made by install if it was not: and kept, unless the context cut it short. The
// caller holds the lock.
func (r *Registry) once(ctx context.Context, key string, install func(context.Context) (scenario.Client, func(), error),
) (scenario.Client, error) {
	if m, ok := r.made[key]; ok {
		return m.c, m.err
	}
	c, undo, err := install(ctx)
	if undo != nil {
		r.undo = append(r.undo, undo)
	}
	if ctx.Err() == nil {
		r.made[key] = &made{c, err}
	}
	return c, err
}

// has says whether the registry carries a client of the name.
func (r *Registry) has(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.install[name]
	return ok
}

// Close removes what the installed clients made.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, undo := range r.undo {
		undo()
	}
	r.undo, r.made, r.cache = nil, map[string]*made{}, ""
	return nil
}
