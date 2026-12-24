// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/roost"
)

// Result is what a scaffold wrote: the paths, relative to the roost and sorted, the bodies strict JSON refuses that it
// declared, and the relayed controllers it wrote, in id order.
type Result struct {
	Files    []string
	Declared []Declared
	Relays   []Relayed
}

// Relayed is a relayed controller a scaffold wrote, at its level: the one the capture's answer gives, or for a dark one,
// which answered nothing, a stand-in.
type Relayed struct {
	ID, Level string
	Dark      bool
}

// Declared is a body a scaffold declared: its path, shown as a gap's pointer is, and the way it breaks.
type Declared struct {
	At     string
	Breaks redfish.Fault
}

// The bounds on a scaffold: its files, the bytes of one file of the tree and of all of them (the platform reader's own
// bounds), and the signals it derives, which a larger capture leaves for the characteriser to bind; and the bytes of the
// machine file, the machine reader's own bound, since a machine holds every answer of the capture.
var (
	maxFiles, maxFileBytes, maxTotalBytes, maxSignals = 128, platform.FileBytes(), platform.TotalBytes(), 1024
	maxMachineBytes                                   = roost.MachineBytes()
)

// Scaffold writes the platform tree req names, and its machine if it names one, from the sanitized capture it names, as
// files that do not exist yet: it writes nothing where any of them does. A value the capture cannot give is left
// unstated, which a node served on the files lists as a stand-in. Where ctx ends before the files are all written, those
// written are removed and the error is ErrInterrupted.
func Scaffold(ctx context.Context, req Request) (Result, error) {
	if !capdir.ValidFamily(req.Platform) || req.Machine != "" && !capdir.ValidFamily(req.Machine) {
		return Result{}, ErrTree
	}
	o, err := open(req, false, nil)
	if err != nil {
		return Result{}, err
	}
	defer o.close()
	if err := step(ctx, "read"); err != nil {
		return Result{}, err
	}
	at := []string{"platforms/" + req.Platform}
	if req.Machine != "" {
		at = append(at, "machines/"+req.Machine+".yaml")
	}
	// What is there already is found before the capture is read for the files, which a machine of the capture may be
	// tens of MiB of.
	for _, p := range at {
		switch _, err := o.roost.Dir().Lstat(p); {
		case err == nil:
			return Result{}, ErrExists
		case !errors.Is(err, fs.ErrNotExist):
			return Result{}, ErrWrite
		}
	}
	files, relays, err := plan(ctx, o, req)
	if err != nil {
		return Result{}, err
	}
	if err := store(ctx, o.roost.Dir(), files); err != nil {
		return Result{}, err
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.path
	}
	slices.Sort(out)
	var declared []Declared
	for _, u := range o.rep.Undeclared {
		declared = append(declared, Declared{shown(u.At), u.Breaks})
	}
	return Result{Files: out, Declared: declared, Relays: relays}, nil
}

// step ends one step of a scaffold's read and plan: ErrInterrupted where ctx has ended, so that a signal stops a large
// capture's plan as it stops the write.
func step(ctx context.Context, name string) error {
	stepHook(ctx, name)
	return interrupted(ctx)
}

// interrupted is ErrInterrupted where ctx has ended.
func interrupted(ctx context.Context) error {
	if ctx.Err() != nil {
		return ErrInterrupted
	}
	return nil
}

// file is one file to write, by its path in the roost.
type file struct {
	path string
	data []byte
}

var rootMember = regexp.MustCompile(`^/redfish/v1/(Systems|Chassis|Managers)/[^/]+$`)

// plan is the files of the scaffold the capture gives, and the relays they hold.
func plan(ctx context.Context, o *opened, req Request) ([]file, []Relayed, error) {
	sh, err := shapeOf(o, req)
	if err != nil {
		return nil, nil, err
	}
	if err := step(ctx, "shaped"); err != nil {
		return nil, nil, err
	}
	sh.machine = req.Machine
	// A body no set declares is declared in the set written, as the declaration by hand would be; but one of a system,
	// chassis or manager of any controller, which the tree is built from, would leave the tree without what it shows, so the
	// capture is refused as strict JSON refuses it. A broken member the family's key reads is refused as unkeyed.
	sh.defects = o.sets.defects()
	if slices.ContainsFunc(o.rep.Undeclared, func(u importer.Undeclared) bool {
		return rootMember.MatchString(strings.TrimSuffix(u.At, "/"))
	}) || !sh.declaring(o.rep.Undeclared) {
		return nil, nil, importer.ErrStrict
	}
	root := "platforms/" + req.Platform + "/"
	files := []file{
		{root + "topology.yaml", Emit(sh.topology())},
		{root + "hardware.yaml", Emit(sh.hardware())},
		{root + "bundles/b1.yaml", Emit(sh.bundle())},
	}
	for _, c := range sh.controllers() {
		files = append(files, file{root + "controllers/" + c.id + "/" + c.level + ".yaml", Emit(sh.set(c, o.name))})
	}
	if d := sh.divergences(); d != nil {
		files = append(files, file{root + "divergences.yaml", Emit(d)})
	}
	if len(sh.states) > 0 {
		files = append(files, file{root + "states.yaml", Emit(sh.register())})
	}
	total := 0
	for _, f := range files {
		if total += len(f.data); len(f.data) > maxFileBytes || total > maxTotalBytes {
			return nil, nil, ErrBounds
		}
	}
	if err := step(ctx, "emitted"); err != nil {
		return nil, nil, err
	}
	if req.Machine != "" {
		m, err := machineFile(ctx, o, req)
		if err != nil {
			return nil, nil, err
		}
		files = append(files, file{"machines/" + req.Machine + ".yaml", m})
	}
	if len(files) > maxFiles {
		return nil, nil, ErrBounds
	}
	var relays []Relayed
	for _, r := range sh.relays {
		relays = append(relays, Relayed{r.id, r.level, r.dark})
	}
	return files, relays, nil
}
