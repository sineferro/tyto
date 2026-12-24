// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// The files a probe leaves in its directory.
const (
	consoleFile   = "console.log"
	reportFile    = "report.txt"
	emulationFile = "emulation.yaml"
)

// The errors of OpenOut.
var (
	ErrOutHeld       = errors.New("the directory already holds a probe's files, or cannot be read")
	ErrOutUnwritable = errors.New("the directory or a file in it cannot be written")
)

// Out is the directory a probe's console, report and emulation file are left in, each made new.
type Out struct {
	dir     string
	console *os.File
}

// OpenOut makes dir where it is not there, and the console's file in it. A dir that holds one of the three is refused.
func OpenOut(dir string) (*Out, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // the user named it
		return nil, ErrOutUnwritable
	}
	for _, name := range []string{consoleFile, reportFile, emulationFile} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // the user named it
			return nil, ErrOutHeld
		}
	}
	//nolint:gosec // the user named it
	console, err := os.OpenFile(filepath.Join(dir, consoleFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, ErrOutUnwritable
	}
	return &Out{dir, console}, nil
}

// Attach has the run of cfg keep its console in o, and make its own run directory there.
func (o *Out) Attach(cfg *Config) { cfg.Console, cfg.Dir = o.console, o.dir }

// Discard removes the console's file: a run that was refused leaves no file behind that would have the next one refused.
func (o *Out) Discard() { os.Remove(filepath.Join(o.dir, consoleFile)) } //nolint:gosec // the user named it

// Close closes the console's file.
func (o *Out) Close() error { return o.console.Close() }

// Leave prints the report and the emulation file to w and, where o is not nil, keeps both in o. The error is that of a
// file of o that could not be written.
func (r *Report) Leave(w io.Writer, o *Out) error {
	var text bytes.Buffer
	r.Write(&text)
	if o != nil {
		fmt.Fprintf(&text, "console: %s\n", filepath.Join(o.dir, consoleFile))
	}
	file := r.File()
	fmt.Fprintf(w, "%s\nemulation file:\n%s", text.String(), file)
	if o == nil {
		return nil
	}
	if len(r.emulator) > 0 {
		fmt.Fprintf(&text, "the emulator's last messages:\n%s", r.emulator)
	}
	if err := o.create(reportFile, text.Bytes()); err != nil {
		return err
	}
	return o.create(emulationFile, file)
}

func (o *Out) create(name string, b []byte) error {
	//nolint:gosec // the user named it
	w, err := os.OpenFile(filepath.Join(o.dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return errors.Join(err, w.Close())
}
