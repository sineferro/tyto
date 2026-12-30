// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/libhootl/net/unixsocket"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/cloudinit"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
	"go.yaml.in/yaml/v3"
)

// hostFile is the settings file --vm names: how the host of the computer the BMC powers is run as a virtual machine.
type hostFile struct {
	QEMU       string `yaml:"qemu"`
	Emulator   string `yaml:"emulator"`
	Code       string `yaml:"code"`
	Vars       string `yaml:"vars"`
	Memory     int    `yaml:"memory"`
	Processors int    `yaml:"processors"`
	Disk       int    `yaml:"disk"`
	// Accelerator is nil where the file has none: an empty one is no accelerator.
	Accelerator *string `yaml:"accelerator"`
	// Architecture is nil where the file has none.
	Architecture *string `yaml:"architecture"`
	Directory    string  `yaml:"directory"`
	// HMCUser and HMCPassword are the account the BMC logs in to an emulated HMC with.
	HMCUser     string `yaml:"hmc-user"`
	HMCPassword string `yaml:"hmc-password"`
	// Network is where the first card leads: left out, nowhere; present, outside, or to a tap, or served by TFTP.
	Network *networkFile `yaml:"network"`
	// Cards is where cards lead, each by the Id of its EthernetInterface; it excludes network.
	Cards map[string]*cardFile `yaml:"cards"`
	// UnlistedCards are cards that no EthernetInterface stands for.
	UnlistedCards []*unlistedFile `yaml:"unlisted-cards"`
	// Slots is what is in the guest's PCIe slots, each by its number.
	Slots map[string]*slotFile `yaml:"slots"`
	// VirtioConsole is the socket at which another program listens for a console of the guest.
	VirtioConsole *string `yaml:"virtio-console"`
	// VirtioPorts are ports of the guest, at whose sockets other programs listen.
	VirtioPorts []*portFile `yaml:"virtio-ports"`
	// Orders is the socket at which another program has orders for the computer.
	Orders *string `yaml:"orders"`
	// StatePort gives the guest the port on which it reads the state of its machine.
	StatePort *bool `yaml:"state-port"`
	// PCILayout shows the guest the PCI layout of the computer.
	PCILayout *bool `yaml:"pci-layout"`
}

// cardFile is the mapping of one card in the mapping cards of the settings file.
type cardFile struct {
	networkFile `yaml:",inline"`
	Outside     bool   `yaml:"outside"`
	Socket      string `yaml:"socket"`
	Peer        string `yaml:"peer"`
	Speed       int    `yaml:"speed"`
	// Model is nil where the file has none: an empty one is no model.
	Model *string `yaml:"model"`
}

// unlistedFile is one card in the list unlisted-cards of the settings file.
type unlistedFile struct {
	MAC    string `yaml:"mac"`
	Socket string `yaml:"socket"`
	Peer   string `yaml:"peer"`
}

// portFile is one port in the list virtio-ports of the settings file.
type portFile struct {
	Name   string `yaml:"name"`
	Socket string `yaml:"socket"`
}

// network is where the card leads: nowhere, unless something in the mapping says where.
func (c cardFile) network(at func(string) string) vm.Network {
	n := c.networkFile.network(at)
	n.Nowhere = !c.Outside && n == vm.Network{} && c.Socket == "" && c.Peer == ""
	n.Socket, n.Peer, n.Speed = at(c.Socket), at(c.Peer), c.Speed
	if c.Model != nil {
		n.Model = *c.Model
	}
	return n
}

// slotFile is the mapping of one slot in the mapping slots of the settings file.
type slotFile struct {
	VFIOUser string `yaml:"vfio-user"`
	// Part is the part of the machine that the device follows, any that it has, or none.
	Part *string `yaml:"part"`
	// Control is the socket at which the program is told which part its device is.
	Control *string `yaml:"control"`
	// Functions are the device's virtual functions.
	Functions *functionsFile `yaml:"functions"`
}

// functionsFile is the mapping functions of a slot.
type functionsFile struct {
	Count    int    `yaml:"count"`
	VFIOUser string `yaml:"vfio-user"`
}

// networkFile is the mapping network of the settings file.
type networkFile struct {
	Tap      string `yaml:"tap"`
	TFTP     string `yaml:"tftp"`
	Bootfile string `yaml:"bootfile"`
	HTTP     string `yaml:"http"`
	// Metadata is what the guest finds at a cloud's metadata address, and Setup the directory of the seeds of its setup. Each is
	// nil where the file has none.
	Metadata *string `yaml:"metadata"`
	Setup    *string `yaml:"setup"`
}

func (n networkFile) network(at func(string) string) vm.Network {
	out := vm.Network{Tap: n.Tap, TFTP: at(n.TFTP), Bootfile: n.Bootfile, HTTP: n.HTTP}
	if n.Metadata != nil {
		out.Metadata = *n.Metadata
		if path, ok := strings.CutPrefix(out.Metadata, "unix:"); ok {
			out.Metadata = "unix:" + at(path)
		}
	}
	if n.Setup != nil {
		out.Setup = at(*n.Setup)
	}
	return out
}

// misled is why what n, as the mapping m gives it, has the guest find at the metadata address cannot be, "" where it can.
func (n networkFile) misled(m *yaml.Node, on vm.Network) string {
	metadata, setup := keyed(m, "metadata"), keyed(m, "setup")
	other := on
	other.Metadata, other.Setup = "", ""
	switch {
	case !metadata && !setup:
		return ""
	case blank(n.Metadata, m, "metadata") || blank(n.Setup, m, "setup"):
		return metadataRules
	case on.Tap+on.Socket+on.Peer != "":
		return "metadata and setup are for a card on the program's own network, and not for one on a tap or a cable, whose " +
			"guest reaches only what is there"
	case metadata && setup:
		return "metadata and setup are two services for one address: give one of them"
	case other.Check() == nil && on.Check() != nil:
		return metadataRules
	}
	return ""
}

const metadataRules = "metadata is open, or the service that the guest finds at " + vm.MetadataAddress + ": unix: and the " +
	"path of a socket, no longer than a unix socket's may be, or a host and port; left out, the guest finds nothing there. " +
	"setup is a directory, and it is there"

var hostLimits = yamlfile.Limits{Bytes: 16 << 10, Files: 1, Total: 16 << 10, Nodes: 512, Width: 32, Depth: 5, KeyWork: 1 << 10}

// ofFile has the refusal err of the settings file at path say which file it is of.
func ofFile(path string, err *error) {
	if *err != nil {
		*err = exit.Usagef("--vm %s: %w", path, *err)
	}
}

// settingsFile is the settings file at path read and decoded, and where a path in it points: a relative path in it is the
// directory of the file's.
func settingsFile(path string) (f hostFile, at func(string) string, doc *yaml.Node, err error) {
	bad := func(why string) (hostFile, func(string) string, *yaml.Node, error) {
		return hostFile{}, nil, nil, exit.Usagef("%s", why)
	}
	data, err := yamlfile.ReadFile(path, hostLimits.Bytes)
	if err != nil {
		return bad("no readable file is there")
	}
	root, err := yamlfile.New(hostLimits).Parse(data)
	if err != nil || root.Content[0].Kind != yaml.MappingNode {
		return bad("the file is not one YAML mapping")
	}
	doc = root.Content[0]
	if err := yamlfile.Numbers(reflect.TypeFor[hostFile](), doc, ""); err != nil {
		return bad(numberRules)
	}
	if err := yamlfile.Decode(doc, &f); err != nil {
		return bad("it " + err.Error()) // in fixed words, with the line and the key and never the value
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return bad("no readable file is there")
	}
	at = func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(filepath.Dir(abs), p)
	}
	return f, at, doc, nil
}

// program is the program p of the file, which the path of programs looks up when it is named without a directory.
func program(p string, at func(string) string) string {
	if strings.Contains(p, "/") {
		return at(p)
	}
	return p
}

// hostSettings reads the settings file at path, which has the host run as a virtual machine. A relative path in it is the
// directory of the file's, except a program named without a directory, which the path of programs looks up.
func hostSettings(path string) (h *node.HostVM, err error) {
	defer ofFile(path, &err)
	f, at, doc, err := settingsFile(path)
	if err != nil {
		return nil, err
	}
	switch {
	case f.QEMU == "" || f.Directory == "":
		return nil, exit.Usagef("the file must give qemu and directory")
	case f.Emulator != "":
		return nil, exit.Usagef("emulator is the program of a controller --emulate runs: name it with --emulate")
	case f.HMCUser != "" || f.HMCPassword != "":
		return nil, exit.Usagef(noHMCAccount)
	}
	return hostOf(f, at, doc)
}

// noHMCAccount refuses an account of the HMC where no HMC is emulated.
const noHMCAccount = "hmc-user and hmc-password are the account of an hmc --emulate runs: name it with --emulate"

// emulatorSettings reads the settings file at path of a run that emulates the BMC: it gives emulator and directory, and
// the host, where it gives qemu too, which otherwise runs no virtual machine.
func emulatorSettings(path string) (h *node.HostVM, e *node.EmulatedBMC, err error) {
	defer ofFile(path, &err)
	f, at, doc, err := settingsFile(path)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case f.Emulator == "" || f.Directory == "":
		return nil, nil, exit.Usagef("the file must give emulator and directory")
	case (f.HMCUser == "") != (f.HMCPassword == ""):
		return nil, nil, exit.Usagef("hmc-user and hmc-password are one account: give both or neither")
	}
	e = &node.EmulatedBMC{QEMU: program(f.Emulator, at), Directory: at(f.Directory), User: f.HMCUser, Password: f.HMCPassword}
	if f.QEMU == "" {
		for _, k := range []string{"code", "vars", "memory", "processors", "disk", "architecture", "accelerator", "network",
			"cards", "unlisted-cards", "slots", "virtio-console", "virtio-ports", "orders", "state-port", "pci-layout"} {
			if keyed(doc, k) {
				return nil, nil, exit.Usagef("code, vars, memory, processors, disk, architecture, accelerator, network, cards, " +
					"unlisted-cards, slots, virtio-console, virtio-ports, orders, state-port and pci-layout are the host's, " +
					"which runs only where qemu is given")
			}
		}
		return nil, e, nil
	}
	h, err = hostOf(f, at, doc)
	return h, e, err
}

// hostOf is the host a settings file f that gives qemu and directory runs.
func hostOf(f hostFile, at func(string) string, doc *yaml.Node) (*node.HostVM, error) {
	bad := func(why string) (*node.HostVM, error) { return nil, exit.Usagef("%s", why) }
	if (f.Code == "") != (f.Vars == "") {
		return bad("code and vars are given both or neither")
	}
	if f.Network == nil && keyed(doc, "network") {
		return bad("network is a mapping")
	}
	if blank(f.VirtioConsole, doc, "virtio-console") {
		return bad(consoleRules)
	}
	if blank(f.Orders, doc, "orders") {
		return bad(ordersRules)
	}
	if f.StatePort == nil && keyed(doc, "state-port") {
		return bad("state-port is true or false")
	}
	if f.PCILayout == nil && keyed(doc, "pci-layout") {
		return bad("pci-layout is true or false")
	}
	var accelerator, architecture string
	if f.Architecture != nil {
		architecture = *f.Architecture
	}
	if f.Accelerator != nil {
		accelerator = *f.Accelerator
	}
	if keyed(doc, "accelerator") && accelerator != vm.AcceleratorKVM && accelerator != vm.AcceleratorTCG {
		return bad("accelerator is kvm or tcg: leave it out for the best that the program can have")
	}
	if f.Architecture == nil && keyed(doc, "architecture") || f.Architecture != nil && *f.Architecture != vm.ArchitectureX86 &&
		*f.Architecture != vm.ArchitectureArm {
		return bad("architecture is x86-64, which is meant where it is left out, or aarch64")
	}
	h := &node.HostVM{Settings: vm.Settings{QEMU: program(f.QEMU, at), Code: at(f.Code), Vars: at(f.Vars), Memory: f.Memory,
		Processors: f.Processors, Disk: f.Disk, Accelerator: accelerator, Architecture: architecture}, Directory: at(f.Directory),
		StatePort: f.StatePort != nil && *f.StatePort, PCILayout: f.PCILayout != nil && *f.PCILayout}
	if f.VirtioConsole != nil {
		if h.Console = at(*f.VirtioConsole); !socketFits(h.Console) {
			return bad(consoleRules)
		}
	}
	if keyed(doc, "virtio-ports") {
		for _, p := range f.VirtioPorts {
			if p == nil || p.Socket == "" || !socketFits(at(p.Socket)) {
				return bad(portRules)
			}
			h.Ports = append(h.Ports, vm.Port{Name: p.Name, Socket: at(p.Socket)})
		}
		err := vm.CheckPorts(h.Ports)
		if name, ok := errors.AsType[*vm.PortError](err); ok {
			return nil, exit.Usagef("virtio-ports cannot have a port named %q: %s", name.Name, portNames)
		}
		if len(h.Ports) == 0 || err != nil {
			return bad(portRules)
		}
	}
	if f.Orders != nil {
		if h.Orders = at(*f.Orders); !socketFits(h.Orders) {
			return bad(ordersRules)
		}
	}
	if n := f.Network; n != nil {
		first := n.network(at)
		h.Network = &first
		if why := n.misled(valued(doc, "network"), first); why != "" {
			return bad(why)
		}
		if first.Check() != nil {
			return bad("network cannot be used: " + networkRules)
		}
	}
	if keyed(doc, "cards") {
		if f.Network != nil || len(f.Cards) == 0 {
			return bad("cards is a mapping with a mapping for each card, in place of network")
		}
		h.Cards = map[string]vm.Network{}
		setups := 0
		for port, c := range f.Cards {
			if port == "" {
				return bad("cards names each card by the Id of its EthernetInterface, which is not empty")
			}
			if c == nil {
				return bad("cards is a mapping with a mapping for each card, in place of network")
			}
			n := c.network(at)
			if why := c.misled(valued(valued(doc, "cards"), port), n); why != "" {
				return bad(why)
			}
			if n.Setup != "" {
				setups++
			}
			if n.Check() != nil || c.Outside && n.Tap+n.Socket+n.Peer != "" || c.Model != nil && n.Model == "" {
				return bad("a card in cards cannot be used: socket and peer are two paths, given both, and exclude the " +
					"rest, a speed is in Mb/s, a model is virtio or e1000e, whose speed is 1000, " + networkRules)
			}
			h.Cards[port] = n
		}
		if setups > 1 {
			return bad("setup is of one card in cards: a guest is set up once")
		}
	}
	if keyed(doc, "unlisted-cards") {
		for _, c := range f.UnlistedCards {
			if c == nil {
				return bad(unlistedRules)
			}
			n := vm.Network{Socket: at(c.Socket), Peer: at(c.Peer)}
			mac, err := net.ParseMAC(c.MAC)
			if err != nil || len(mac) != 6 || !vm.ValidMAC([6]byte(mac)) || n.Socket == "" || n.Check() != nil {
				return bad(unlistedRules)
			}
			h.Unlisted = append(h.Unlisted, vm.Card{MAC: [6]byte(mac), Network: &n})
		}
		if len(h.Unlisted) == 0 {
			return bad(unlistedRules)
		}
	}
	if keyed(doc, "slots") {
		h.Slots = vm.Slots{}
		for number, s := range f.Slots {
			n, _ := strconv.Atoi(number) // what is no number does not come back as it was written
			given := valued(valued(doc, "slots"), number)
			if strconv.Itoa(n) != number || s == nil || blank(s.Part, given, "part") || blank(s.Control, given, "control") {
				return bad(slotRules)
			}
			slot, virtual := vm.Slot{Socket: at(s.VFIOUser)}, s.Functions
			if s.Part != nil {
				slot.Part = *s.Part
			}
			if s.Control != nil {
				slot.Control = at(*s.Control)
			}
			if functions := valued(given, "functions"); functions != nil {
				if virtual == nil || virtual.Count == 0 {
					return bad(slotRules)
				}
				if n := valued(functions, "count"); n != nil && n.Value != strconv.Itoa(virtual.Count) {
					return bad(numberRules)
				}
				slot.Functions = vm.Functions{Count: virtual.Count, Socket: at(virtual.VFIOUser)}
			}
			h.Slots[n] = slot
		}
		err := h.Slots.Check()
		if part, ok := errors.AsType[*vm.PartError](err); ok {
			return nil, exit.Usagef("slots %d and %d both have control for %q, and one of them speaks for the part", part.Slot,
				part.Another, part.Part)
		}
		if len(h.Slots) == 0 || err != nil {
			return bad(slotRules)
		}
	}
	return h, nil
}

const numberRules = "memory, processors, disk, a card's speed and the count of a slot's functions are whole numbers, " +
	"written in digits alone"

const slotRules = "slots gives slots of the guest by number, 1 to 8, each a mapping with vfio-user: the path, no longer " +
	"than a unix socket's may be, at which another program serves the slot's device, and functions where the device has " +
	"virtual functions: a mapping with count and vfio-user, the path at which each is served, with %f for its number, which no " +
	"other path has; and part where the device is that of a part of the machine: the part's name in the platform's " +
	"hardware.yaml, which several slots may name; and control, only with part and in one slot of it: the path at which the " +
	"same program is told the numbers of that part, without %f. The devices of all slots have at most 128 functions together, " +
	"the physical ones counted. Slots are for Linux"

const unlistedRules = "unlisted-cards is a list of cards that no EthernetInterface stands for, each a mapping with mac, a " +
	"unicast address, and socket and peer, the two paths of a cable as a card in cards has them"

const ordersRules = "orders is the path, no longer than a unix socket's may be, at which another program has orders for " +
	"the computer"

const consoleRules = "virtio-console is the path, no longer than a unix socket's may be, at which another program listens for " +
	"a console of the guest"

const portNames = "a name is of 1 to 64 letters, digits and ._:+=@-, begins with a letter or a digit, and is no other port's, " +
	"nor " + vm.StatePort

var portRules = fmt.Sprintf("virtio-ports is a list of at most %d ports of the guest, each a mapping with name and socket, the "+
	"path, no longer than a unix socket's may be, at which another program listens: %s", vm.MaxPorts, portNames)

// socketFits says whether path is one that a unix socket may have for a node whose number has two digits.
func socketFits(path string) bool {
	return utf8.ValidString(path) && len(strings.ReplaceAll(path, "%n", "64")) <= unixsocket.MaxPath
}

const networkRules = "a tap excludes the rest and exists, a boot file needs a directory, a directory is there, and an address " +
	"is of http or https and holds no login"

// shares says whether several nodes would have one tap or one socket, as a name of either lacks the node's number.
func shares(h *node.HostVM) bool {
	one := func(s string) bool { return s != "" && !strings.Contains(filepath.Clean(s), "%n") }
	for _, n := range h.Cards {
		if one(n.Tap) || one(n.Socket) {
			return true
		}
	}
	for _, c := range h.Unlisted {
		if one(c.Network.Socket) {
			return true
		}
	}
	for _, slot := range h.Slots {
		if one(slot.Socket) || one(slot.Functions.Socket) || one(slot.Control) {
			return true
		}
	}
	for _, p := range h.Ports {
		if one(p.Socket) {
			return true
		}
	}
	return one(h.Console) || one(h.Orders) || h.Network != nil && one(h.Network.Tap)
}

// meets says whether two of the count nodes from first on have one name for a socket: "%n%f" is 111 for function 11 of node 1 and
// for function 1 of node 11.
func meets(h *node.HostVM, first, count int) bool {
	held := map[string]int{}
	for number := first; number < first+count; number++ {
		slots := h.Slots.For(number)
		paths := append(slots.Sockets(), slots.Controls()...)
		for _, n := range h.Cards {
			if n.Socket != "" {
				paths = append(paths, filepath.Clean(n.For(number).Socket))
			}
		}
		for _, c := range h.Unlisted {
			paths = append(paths, filepath.Clean(c.Network.For(number).Socket))
		}
		more := []string{h.Console, h.Orders}
		for _, p := range h.Ports {
			more = append(more, p.Socket)
		}
		for _, path := range more {
			if path != "" {
				paths = append(paths, filepath.Clean(strings.ReplaceAll(path, "%n", strconv.Itoa(number))))
			}
		}
		for _, path := range paths {
			if other := held[path]; other != 0 && other != number {
				return true
			}
			held[path] = number
		}
	}
	return false
}

// crowded refuses more functions in the slots of all of nodes together than one may have: the descriptors that vm.MaxFunctions
// bounds are counted for the user, and so over all of them. Where none is virtual it warns of them alone, as such a run was
// taken before there were any.
func crowded(env Env, slots vm.Slots, nodes int) error {
	functions := len(slots.Sockets())
	switch all := functions * nodes; {
	case all <= vm.MaxFunctions:
	case functions > len(slots):
		return exit.Usagef("--vm: the slots' devices of all nodes of a run have at most %d functions together, the physical "+
			"ones counted: these %d nodes have %d", vm.MaxFunctions, nodes, all)
	default:
		fmt.Fprintf(env.Stderr, "tyto serve: --vm: the slots' devices of these %d nodes have %d functions together, more than "+
			"%d: as the hosts start, each has open files on the way to its program, which Linux counts for all that you run, "+
			"and past 1024 it may refuse other programs theirs, a desktop's among them\n", nodes, all, vm.MaxFunctions)
	}
	return nil
}

// blank says whether the mapping m has the key with nothing at it, or an empty name, where v is what was decoded of it.
func blank(v *string, m *yaml.Node, key string) bool {
	return v == nil && keyed(m, key) || v != nil && *v == ""
}

// keyed says whether the mapping m has the key.
func keyed(m *yaml.Node, key string) bool { return valued(m, key) != nil }

// valued is what the mapping m has at the key, nil for one that it lacks.
func valued(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// step is an error a start may end in, and what a user is told of it.
type step struct {
	err error
	why string
}

// reason is the why of the first of steps that err is, or otherwise.
func reason(err error, otherwise string, steps []step) string {
	for _, s := range steps {
		if errors.Is(err, s.err) {
			return s.why
		}
	}
	return otherwise
}

// lateProgram is why a program that ran was given up.
const lateProgram = "the program did not greet within a minute, or then answer within 10 seconds: the " +
	"computer may be too loaded, or the program hangs"

// hostRefused is the exit a node whose host could not be run in a virtual machine takes, naming the step, and the flag that
// turns the sandbox off where it was on.
func hostRefused(err error, sandboxed bool) error {
	if tap, ok := errors.AsType[*vm.TapError](err); ok {
		return exit.Usagef("--vm: the tap %q cannot be opened: it must be there, made for this user, with no script", tap.Name)
	}
	if socket, ok := errors.AsType[*vm.SocketError](err); ok {
		return exit.Usagef("--vm: the socket %q cannot be made: its directory must be there, and nothing in its "+
			"place but a socket that no program has open", socket.Path)
	}
	if card, ok := errors.AsType[*node.CardError](err); ok {
		return exit.Usagef("--vm: cards names %q, which is the Id of no EthernetInterface that the computer has a "+
			"network card for", card.Port)
	}
	if part, ok := errors.AsType[*node.PartError](err); ok {
		return exit.Usagef("--vm: slot %d names %q, which is no part of the machine: give the name of one of the components in "+
			"the platform's hardware.yaml, or no part", part.Slot, part.Part)
	}
	if seed, ok := errors.AsType[*cloudinit.SeedError](err); ok {
		return exit.Usagef("--vm: setup: %v", seed)
	}
	return exit.Usagef("--vm: %s", reason(err, "the virtual machine did not open", []step{
		{vm.ErrShared, "two cards, or a card and a slot, or two functions of slots, have one tap or one socket, a " +
			"slot's control socket and those of the console, the ports and the orders counted"},
		{vm.ErrNoSlots, "the program in qemu has no vfio-user-pci, the device that slots needs"},
		{vm.ErrNoFunctions, "the vfio-user-pci of the program in qemu cannot be a virtual function (sriov-pf), which functions " +
			"in slots needs"},
		{vm.ErrNoMetadata, "the program in qemu cannot lead a guest to a service at " + vm.MetadataAddress + ", which " +
			"setup, and metadata with a service, need: take the project's QEMU, a release whose guestfwd takes " +
			"connect: and an address outside of the guest's network, or leave the key out"},
		{node.ErrNoPCILayout, "pci-layout is given, and the platform tree has no PCI layout for the computer at this bundle"},
		{vm.ErrNoLayout, "pci-layout is given, and nothing of the computer's PCI layout can be shown"},
		{vm.ErrNoPCI, "the program in qemu lacks a device that pci-layout needs, such as pcie-placeholder"},
		{vm.ErrNoQEMU, "the program in qemu is not found or cannot be run"},
		{vm.ErrFirmware, "the firmware files in code and vars, or beside the program, are not readable"},
		{vm.ErrVariables, "the variables in vars, or the directory's copy of them, cannot be read as a variable store"},
		{vm.ErrDirectory, "the directory cannot be made, or it or a file in it cannot be read or written"},
		{vm.ErrLongDirectory, "the directory is too long: a socket is made in the node's part of it, for functions in " +
			"slots, for the guest's IPMI, or for setup or a host and port in metadata, whose whole path may be no longer " +
			"than a unix socket's"},
		{vm.ErrInUse, "the directory is in use by another node or process"},
		{vm.ErrCards, "the computer's network cards leave no room for those in unlisted-cards: there are at most 8 together"},
		{vm.ErrAddress, "a card in unlisted-cards has the mac of another card, or one that is no card's"},
		{vm.ErrDisks, "the computer has more disks than the virtual machine holds"},
		{vm.ErrNoKVM, "accelerator is kvm, and /dev/kvm is not there or cannot be opened by this user for reading and writing: " +
			"make it usable, or give tcg or no accelerator"},
		{vm.ErrForeignKVM, "accelerator is kvm, which runs only guests of this computer's own architecture: give tcg or no " +
			"accelerator"},
		{vm.ErrSandbox, "the program runs in a sandbox that only Linux has: give --no-sandbox"},
		{node.ErrStorage, "the computer's storage lists more than the node follows to find its drives"},
		{vm.ErrLate, lateProgram},
		{vm.ErrStart, "the program did not start as the file gives it: it must be the one for the file's " +
			"architecture, and so must the vars.fd that the directory may have from before" + unsandboxedHint(sandboxed)},
		{vm.ErrSettings, "the settings of the file cannot be used"},
	}))
}

// emulatedRefused is the exit a node whose controller id could not be run from its image takes, naming the controller and the
// step, and the flag that turns the sandbox off where it was on.
func emulatedRefused(id string, err error, sandboxed bool) error {
	return exit.Usagef("--emulate %s: %s", id, reason(err, "the emulator did not open", []step{
		{emulated.ErrNoQEMU, "the program in emulator is not found or cannot be run"},
		{emulated.ErrDirectory, "the directory cannot be made, or it or a file in it cannot be read or written"},
		{emulated.ErrInUse, "the directory is in use by another node or process"},
		{emulated.ErrImage, "the image named by --image cannot be read"},
		{emulated.ErrImageSize, "the image does not fit the storage of the recipe in the emulation file"},
		{emulated.ErrLate, lateProgram},
		{emulated.ErrStart, "the program did not start as the recipe in the emulation file gives it" +
			unsandboxedHint(sandboxed)},
		{emulated.ErrSettings, "the recipe in the emulation file cannot be used"},
		{emulated.ErrForward, "the program could not forward the IPMI service from a loopback port, on any port it was given"},
		{emulated.ErrDefaults, "the image holds no boot loader variables where the recipe in the emulation file says"},
		{emulated.ErrVersion, "a part's flash cannot hold the version the machine has"},
	}))
}

// unsandboxedHint tells of --no-sandbox, after why a program did not start, where it ran in the sandbox.
func unsandboxedHint(sandboxed bool) string {
	if sandboxed {
		return "; one built without a sandbox needs --no-sandbox"
	}
	return ""
}
