// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
)

// hostFile is the settings file --vm names: how the host of the computer the BMC powers is run as a virtual machine.
type hostFile struct {
	QEMU       string `yaml:"qemu"`
	Code       string `yaml:"code"`
	Vars       string `yaml:"vars"`
	Memory     int    `yaml:"memory"`
	Processors int    `yaml:"processors"`
	Disk       int    `yaml:"disk"`
	Directory  string `yaml:"directory"`
	// Network is where the first card leads: left out, nowhere; present, outside, or to a tap, or served by TFTP.
	Network *networkFile `yaml:"network"`
}

// networkFile is the mapping network of the settings file.
type networkFile struct {
	Tap      string `yaml:"tap"`
	TFTP     string `yaml:"tftp"`
	Bootfile string `yaml:"bootfile"`
	HTTP     string `yaml:"http"`
}

var hostLimits = yamlread.Limits{Bytes: 16 << 10, Files: 1, Total: 16 << 10, Nodes: 256, Width: 32, Depth: 4, KeyWork: 1 << 10}

// hostSettings reads the settings file at path. A relative path in it is the directory of the file's, except a program
// named without a directory, which the path of programs looks up.
func hostSettings(path string) (*node.HostVM, error) {
	bad := func(why string) (*node.HostVM, error) { return nil, exit.Usagef("--vm: %s", why) }
	data, err := yamlread.ReadFile(path, hostLimits.Bytes)
	if err != nil {
		return bad("names no readable file")
	}
	doc, err := yamlread.New(hostLimits).Parse(data)
	if err != nil || doc.Content[0].Kind != yaml.MappingNode {
		return bad("the file is not one YAML mapping")
	}
	var f hostFile
	switch err := yamlread.Numbers(reflect.TypeFor[hostFile](), doc.Content[0], ""); {
	case err != nil:
		return bad("memory, processors and disk are whole numbers")
	case yamlread.Decode(doc.Content[0], &f) != nil:
		return bad("the file holds a key it does not take, or a value of the wrong kind")
	}
	switch {
	case f.QEMU == "" || f.Directory == "":
		return bad("the file must give qemu and directory")
	case (f.Code == "") != (f.Vars == ""):
		return bad("code and vars are given both or neither")
	}
	if f.Network == nil && keyed(doc.Content[0], "network") {
		return bad("network is a mapping")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return bad("names no readable file")
	}
	at := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(filepath.Dir(abs), p)
	}
	if strings.Contains(f.QEMU, "/") {
		f.QEMU = at(f.QEMU)
	}
	h := &node.HostVM{Settings: vm.Settings{QEMU: f.QEMU, Code: at(f.Code), Vars: at(f.Vars), Memory: f.Memory,
		Processors: f.Processors, Disk: f.Disk}, Directory: at(f.Directory)}
	if n := f.Network; n != nil {
		h.Network = &vm.Network{Tap: n.Tap, TFTP: at(n.TFTP), Bootfile: n.Bootfile, HTTP: n.HTTP}
		if h.Network.Check() != nil {
			return bad("network cannot be used: a tap excludes the rest and exists, a boot file needs a directory, a directory " +
				"is there, and an address is of http or https and holds no login")
		}
	}
	return h, nil
}

// keyed says whether the mapping m has the key.
func keyed(m *yaml.Node, key string) bool {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return true
		}
	}
	return false
}

// hostRefused is the exit a node whose host could not be run in a virtual machine takes, naming the step.
func hostRefused(err error) error {
	if tap, ok := errors.AsType[*vm.TapError](err); ok {
		return exit.Usagef("--vm: the tap %q cannot be opened: it must be there, made for this user, with no script", tap.Name)
	}
	why := "the virtual machine did not open"
	for _, s := range []struct {
		err error
		why string
	}{
		{vm.ErrNoQEMU, "the program in qemu is not found or cannot be run"},
		{vm.ErrFirmware, "the firmware files in code and vars, or beside the program, are not readable"},
		{vm.ErrVariables, "the variables in vars, or the directory's copy of them, cannot be read as a variable store"},
		{vm.ErrDirectory, "the directory cannot be made, or it or a file in it cannot be read or written"},
		{vm.ErrInUse, "the directory is in use by another node or process"},
		{vm.ErrDisks, "the computer has more disks than the virtual machine holds"},
		{vm.ErrSandbox, "the program runs in a sandbox that only Linux has: give --no-sandbox"},
		{node.ErrStorage, "the computer's storage lists more than the node follows to find its drives"},
		{vm.ErrStart, "the program did not start as the file gives it; one built without a sandbox needs --no-sandbox"},
		{vm.ErrSettings, "the settings of the file cannot be used"},
	} {
		if errors.Is(err, s.err) {
			why = s.why
			break
		}
	}
	return exit.Usagef("--vm: %s", why)
}
