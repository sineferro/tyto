// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// tooHuge is more than a program's standard error may be kept of.
var tooHuge = strings.Repeat("x", 4*maxStderr)

func TestOpen(t *testing.T) {
	t.Run("a program that is missing or cannot be run", func(t *testing.T) {
		for name, mod := range map[string]func(*rig, *Settings){
			"none named":  func(_ *rig, s *Settings) { s.QEMU = "" },
			"not found":   func(r *rig, s *Settings) { s.QEMU = filepath.Join(r.root, "absent") },
			"a directory": func(r *rig, s *Settings) { s.QEMU = r.root },
			"not a program": func(r *rig, s *Settings) {
				s.QEMU = r.code
			},
			"a program of no kind the system runs": func(r *rig, s *Settings) {
				s.QEMU = filepath.Join(r.root, "odd")
				testkit.Must(t, os.WriteFile(s.QEMU, []byte("#!/nonexistent/interpreter\n"), 0o700))
			},
		} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				s := r.settings()
				mod(r, &s)
				if _, err := Open(s, r.config()); !errors.Is(err, ErrNoQEMU) {
					t.Errorf("Open: %v", err)
				}
			})
		}
	})
	t.Run("firmware that is missing or unreadable", func(t *testing.T) {
		for name, mod := range map[string]func(*rig){
			"no code":       func(r *rig) { os.Remove(r.code) },
			"no variables":  func(r *rig) { os.Remove(r.vars) },
			"code unread":   func(r *rig) { os.Chmod(r.code, 0) },
			"vars unread":   func(r *rig) { os.Chmod(r.vars, 0) },
			"a directory":   func(r *rig) { os.Remove(r.code); os.Mkdir(r.code, 0o700) },
			"default place": func(r *rig) { r.code, r.vars = "", "" },
		} {
			t.Run(name, func(t *testing.T) {
				if os.Geteuid() == 0 {
					t.Skip("root reads what it likes")
				}
				r := newRig(t)
				mod(r)
				if _, err := Open(r.settings(), r.config()); !errors.Is(err, ErrFirmware) {
					t.Errorf("Open: %v", err)
				}
			})
		}
	})
	t.Run("settings that cannot be", func(t *testing.T) {
		for name, mod := range map[string]func(*Settings, *Config){
			"code without variables":       func(s *Settings, _ *Config) { s.Vars = "" },
			"an architecture that is none": func(s *Settings, _ *Config) { s.Architecture = "arm" },
			"negative memory":              func(s *Settings, _ *Config) { s.Memory = -1 },
			"negative processors":          func(s *Settings, _ *Config) { s.Processors = -1 },
			"no directory":                 func(_ *Settings, c *Config) { c.Directory = "" },
			"no clock":                     func(_ *Settings, c *Config) { c.Clock = nil },
			"no Tell":                      func(_ *Settings, c *Config) { c.Tell = nil },
			"a device that is none":        func(_ *Settings, c *Config) { c.Options = []BootOption{{"Boot0001", "floppy"}} },
		} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				s, c := r.settings(), r.config()
				mod(&s, &c)
				if _, err := Open(s, c); !errors.Is(err, ErrSettings) {
					t.Errorf("Open: %v", err)
				}
			})
		}
	})
	for architecture, pair := range map[string][2]string{
		ArchitectureX86: {"edk2-x86_64-code.fd", "edk2-i386-vars.fd"},
		ArchitectureArm: {"edk2-aarch64-code.fd", "edk2-aarch64-vars.fd"},
	} {
		t.Run("the firmware of "+architecture+" defaults to the pair beside the program", func(t *testing.T) {
			r := newRig(t)
			share := filepath.Join(r.root, "share", "qemu")
			if err := os.MkdirAll(share, 0o700); err != nil {
				t.Fatal(err)
			}
			os.Rename(r.code, filepath.Join(share, pair[0]))
			os.Rename(r.vars, filepath.Join(share, pair[1]))
			bin := filepath.Join(r.root, "bin")
			os.Mkdir(bin, 0o700)
			os.Rename(r.qemu, filepath.Join(bin, "fake"))
			os.Rename(r.qemu+".json", filepath.Join(bin, "fake.json"))
			r.qemu = filepath.Join(bin, "fake")
			s := Settings{QEMU: r.qemu, Architecture: architecture, NoSandbox: qemutest.NoSandbox}
			v, err := Open(s, r.config())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(v.Close)
			r.next()
			f := r.start(v, 1)
			if want := "file=" + filepath.Join(share, pair[0]); !slices.ContainsFunc(f.Args, func(a string) bool {
				return strings.HasSuffix(a, want)
			}) {
				t.Errorf("args %q", f.Args)
			}
		})
	}
	t.Run("the program is found on the path", func(t *testing.T) {
		r := newRig(t)
		t.Setenv("PATH", r.root)
		s := r.settings()
		s.QEMU = "fake"
		v, err := Open(s, r.config())
		if err != nil {
			t.Fatal(err)
		}
		v.Close()
	})
	t.Run("a directory that cannot be made", func(t *testing.T) {
		r := newRig(t)
		r.dir = filepath.Join(r.code, "inside")
		if _, err := Open(r.settings(), r.config()); !errors.Is(err, ErrDirectory) {
			t.Errorf("Open: %v", err)
		}
	})
	t.Run("a file in the directory that cannot be read, or cannot be written", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads what it likes")
		}
		for _, c := range []struct {
			name string
			mode fs.FileMode
		}{{varsFile, 0o200}, {varsFile, 0o400}, {"disk0.raw", 0o200}, {"disk0.raw", 0o400}} {
			t.Run(fmt.Sprintf("%s of mode %#o", c.name, c.mode), func(t *testing.T) {
				r := newRig(t)
				os.MkdirAll(r.dir, 0o700)
				if err := os.WriteFile(filepath.Join(r.dir, c.name), nil, c.mode); err != nil {
					t.Fatal(err)
				}
				for range 2 { // the second finds the directory unlocked
					v, err := Open(r.settings(), r.disked("S-1"))
					if err == nil {
						v.Close()
					}
					if !errors.Is(err, ErrDirectory) {
						t.Errorf("Open: %v", err)
					}
				}
			})
		}
	})
	t.Run("a program that does not start names that step, and what it wrote is in the log, bounded", func(t *testing.T) {
		r := newRig(t)
		r.configure(fakeConf{Die: tooHuge})
		_, err := Open(r.settings(), r.config())
		if !errors.Is(err, ErrStart) || errors.Is(err, ErrLate) || strings.Contains(err.Error(), "xx") {
			t.Fatalf("Open: %v", err)
		}
		if n := len(r.log.String()); n != maxStderr {
			t.Errorf("the log holds %d bytes, want %d", n, maxStderr)
		}
		r.configure(fakeConf{})
		r.open() // and the directory is free to open
	})
	t.Run("a program that never greets is proved wrong by the clock", func(t *testing.T) {
		r := newRig(t)
		r.configure(fakeConf{Hang: "greeting"})
		out := make(chan error, 1)
		go func() { _, err := Open(r.settings(), r.config()); out <- err }()
		f := r.next()
		if err := r.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		r.clk.Advance(time.Hour)
		if err := <-out; !errors.Is(err, ErrLate) {
			t.Fatalf("Open: %v", err)
		}
		if f.Alive() {
			t.Error("the program is left running")
		}
	})
	t.Run("the proof runs the full command line, stopped, and ends the process", func(t *testing.T) {
		r := newRig(t)
		v, err := Open(r.settings(), r.config())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(v.Close)
		f := r.next()
		<-f.Gone
		if !slices.Contains(f.Args, "-S") || !slices.Contains(f.Args, "chardev:con") {
			t.Errorf("args %q", f.Args)
		}
		if got := f.Sync(); !slices.Equal(got, []string{"qmp_capabilities"}) {
			t.Errorf("the proof asked %v", got)
		}
	})
}

func TestDirectory(t *testing.T) {
	t.Run("the variables are copied from the template once, and the modes are the owner's", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		vars := filepath.Join(r.dir, varsFile)
		if b, err := os.ReadFile(vars); err != nil || !bytes.Equal(b, qemutest.NVRAM()) {
			t.Fatalf("%d bytes of variables, %v", len(b), err)
		}
		for path, want := range map[string]fs.FileMode{r.dir: 0o700, vars: 0o600} {
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: %v, %v", filepath.Base(path), fi.Mode().Perm(), err)
			}
		}
		if ents, _ := os.ReadDir(r.dir); len(ents) != 1 {
			t.Errorf("the directory holds %v", ents)
		}
		v.Close()
		changed := qemutest.NVRAM(qemutest.Global("Lang", []byte("changed by a guest")))
		os.WriteFile(vars, changed, 0o600)
		os.WriteFile(r.vars, qemutest.NVRAM(qemutest.Global("Lang", []byte("another template"))), 0o600)
		r.open()
		if b, _ := os.ReadFile(vars); !bytes.Equal(b, changed) {
			t.Error("the variables of a guest were replaced")
		}
	})
	t.Run("a directory in use is refused, by another VM and by another process", func(t *testing.T) {
		r := newRig(t)
		first := r.open()
		r.wantInUse()
		first.Close()
		holder := exec.Command(filepath.Join(r.root, "holder"), r.dir)
		os.Symlink(r.qemu, filepath.Join(r.root, "holder"))
		stdin, _ := holder.StdinPipe()
		stdout, _ := holder.StdoutPipe()
		if err := holder.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stdin.Close(); holder.Wait() })
		if _, err := stdout.Read(make([]byte, 1)); err != nil {
			t.Fatal("the other process did not lock the directory")
		}
		r.wantInUse()
		stdin.Close()
		holder.Wait()
		r.open()
	})
	t.Run("after Close the directory opens again and no process is left", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		v.Close()
		if f.Alive() {
			t.Error("the process is left")
		}
		r.open()
		if _, err := os.Stat(filepath.Join(r.dir, varsFile)); err != nil {
			t.Error(err)
		}
	})
}

// wantInUse has a VM opened on the rig's directory, and refused since another holds it.
func (r *rig) wantInUse() {
	r.t.Helper()
	if _, err := Open(r.settings(), r.config()); !errors.Is(err, ErrInUse) {
		r.t.Fatalf("Open: %v", err)
	}
}

// The program of a VM that was killed holds its disks for a moment longer than the VM held its directory. A program that ends for
// another reason is not run again.
func TestOpenAfterKill(t *testing.T) {
	r := newRig(t)
	r.configure(fakeConf{Die: "no such device\n", Dies: 1})
	if _, err := Open(r.settings(), r.config()); !errors.Is(err, ErrStart) {
		t.Fatalf("Open: %v", err)
	}
	r.configure(fakeConf{Die: "Failed to get \"write\" lock\nIs another process using the image?\n", Dies: 2})
	r.start(r.open(), 1)
}
