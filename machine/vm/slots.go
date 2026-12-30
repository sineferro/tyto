// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sineferro/libhootl/net/unixsocket"
	"github.com/sineferro/libhootl/pcie/configspace"
	"github.com/sineferro/libhootl/pcie/vfiouser"
)

// MaxSlots is the most PCIe slots a VM has.
const MaxSlots = 8

// MaxFunctions is the most functions, physical and virtual, that the devices of all slots have together.
//
// A bus would take 256. But where the firmware changes the map of the guest's memory QEMU sends the socket of every function a
// descriptor for each range that it changes, two of them at a start, before it waits for the first answer. The system counts the
// descriptors that nobody has read yet for all processes of a user together, and refuses a process to send any once they are more
// than its own limit of open files, which is 1024 for most: a desktop dies of it. This many functions leave three quarters of
// that free. QEMU waits 5 seconds for a program and goes on, and at a start it sends each four in all: half is free where none
// reads at all.
const MaxFunctions = 128

// Slots is what the guest has in its PCIe slots, by their numbers, 1 to MaxSlots. Only Linux's program has them.
//
// The process that runs the host connects to each socket as it starts, so the device has its power from then until the process
// ends. The one that proves the settings has the ports alone, and one whose boot finds nothing has neither.
type Slots map[int]Slot

// Have says whether a slot has the device of the part, or of one that carries it; boards has the part that carries each.
func (s Slots) Have(part string, boards map[string]string) bool {
	for ; part != ""; part = boards[part] {
		for _, slot := range s {
			if slot.Part == part {
				return true
			}
		}
	}
	return false
}

// Slot is the device of a slot, which another program serves by vfio-user: the unix socket of its physical function, and its
// virtual functions, where it has any. "%n" in a path is the node's number once a node has it.
//
// A slot that names a part of the machine has its device while that part works, and a new one, by a new connection to the socket,
// each time that it comes back; the machine tells of that by its orders. One that names none has it always. Slots that name one
// part have the functions of one card between them: these go out together, and none comes back before all can.
//
// Control is the socket at which the same program takes the identity of that part, which it is told before each connection; ""
// tells it nothing. One slot of a part has it for all of them.
type Slot struct {
	Socket    string
	Functions Functions
	Part      string
	Control   string
}

// Functions are the virtual functions of a device, numbered from 1: how many there are, and the unix socket of each, in which
// "%f" is its number. The guest has them once its driver turns them on.
type Functions struct {
	Count  int
	Socket string
}

// PartError is the ErrSettings of a part that two slots name, each with a control socket.
type PartError struct {
	Part          string
	Slot, Another int
}

func (e *PartError) Error() string {
	return fmt.Sprintf("vm: slots %d and %d both have a control socket of one part: %q", e.Slot, e.Another, e.Part)
}
func (*PartError) Unwrap() error { return ErrSettings }

// slotDevice is the type of the program's device that another program serves.
const slotDevice = "vfio-user-pci"

// slotMemory is the name of the guest's memory where it has a device in a slot.
const slotMemory = "slotmem"

// Check says whether s can be used, with ErrSettings if not, a PartError for one part with two control sockets. Nobody need
// listen yet. Paths are checked as they will be with a node's number of two digits, which is as many as a deployment has. A part
// is the machine's to know.
func (s Slots) Check() error {
	const numbered = 64
	functions := 0
	parts := map[string]int{}
	whole := s.For(numbered)
	for _, n := range slices.Sorted(maps.Keys(s)) {
		slot := whole[n]
		if slot.Control != "" && slot.Part != "" {
			if first, twice := parts[slot.Part]; twice {
				return &PartError{slot.Part, first, n}
			}
			parts[slot.Part] = n
		}
		f := slot.Functions
		ok := runtime.GOOS == "linux" && n >= 1 && n <= MaxSlots && !strings.Contains(slot.Socket, functionNumber) &&
			(f == Functions{} || f.Count >= 1 && f.Count < MaxFunctions) &&
			(f.Count <= 1 || strings.Contains(f.Socket, functionNumber)) &&
			(slot.Control == "" || slot.Part != "" && socketPath(slot.Control) && !strings.Contains(slot.Control, functionNumber))
		if !ok {
			return ErrSettings
		}
		for _, path := range slot.sockets() {
			functions++
			if !socketPath(path) || !utf8.ValidString(path) {
				return ErrSettings
			}
		}
	}
	if functions > MaxFunctions {
		return ErrSettings
	}
	return nil
}

// functions says whether a slot has virtual functions.
func (s Slots) functions() bool {
	for _, slot := range s {
		if slot.Functions.Count > 0 {
			return true
		}
	}
	return false
}

// functionNumber stands for a virtual function's number in the path of its socket.
const functionNumber = "%f"

// sockets are the paths of the slot's sockets: the physical function's, then the virtual ones' by their numbers.
func (s Slot) sockets() []string {
	out := []string{s.Socket}
	for i := range s.Functions.Count {
		out = append(out, strings.ReplaceAll(s.Functions.Socket, functionNumber, strconv.Itoa(i+1)))
	}
	return out
}

// Sockets are the paths of all sockets of all slots, one for each function, in their shortest form.
func (s Slots) Sockets() []string {
	var out []string
	for _, slot := range s {
		for _, path := range slot.sockets() {
			out = append(out, filepath.Clean(path))
		}
	}
	return out
}

// Controls are the paths of the slots' control sockets, in their shortest form.
func (s Slots) Controls() []string {
	var out []string
	for _, slot := range s {
		if slot.Control != "" {
			out = append(out, filepath.Clean(slot.Control))
		}
	}
	return out
}

// For is s as the node numbered index has it.
func (s Slots) For(index int) Slots {
	out := maps.Clone(s)
	for n, slot := range out {
		slot.Socket, slot.Functions.Socket = withNumber(slot.Socket, index), withNumber(slot.Functions.Socket, index)
		slot.Control = withNumber(slot.Control, index)
		out[n] = slot
	}
	return out
}

// args give the guest a root port for each slot, and the device behind it for those of with: a process that only proves the
// settings leaves the other programs without a guest that comes and goes. The device reads and writes the guest's memory, which
// has to be one that two processes can share.
func (s Slots) args(memory int, with Slots) []string {
	if len(s) == 0 {
		return nil
	}
	args := []string{"-object", fmt.Sprintf("memory-backend-memfd,id=%s,size=%dM,share=on", slotMemory, memory),
		"-machine", "memory-backend=" + slotMemory}
	for _, n := range slices.Sorted(maps.Keys(s)) {
		port := "slot" + strconv.Itoa(n)
		args = append(args, "-device", fmt.Sprintf("pcie-root-port,id=%s,chassis=%d,slot=%d,x-speed=32,x-width=16", port, n, n)+
			guestPCI.option(slotPort, n-1))
		if slot, ok := with[n]; ok {
			for _, device := range slot.devices(port, "slotdev"+strconv.Itoa(n)) {
				args = append(args, "-device", device)
			}
		}
	}
	return args
}

// vfioUser is a function of a slot's device, as the program is given it.
type vfioUser struct {
	Driver        string     `json:"driver"`
	ID            string     `json:"id,omitempty"`
	Bus           string     `json:"bus"`
	Addr          string     `json:"addr,omitempty"`
	Multifunction bool       `json:"multifunction,omitempty"`
	PF            string     `json:"sriov-pf,omitempty"`
	Socket        unixSocket `json:"socket"`
}

type unixSocket struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// devices are the functions of the slot's device on the bus of the port, the physical one with the id. The program takes the
// virtual ones for its own as it makes it, so they come first.
func (s Slot) devices(port, id string) []string {
	var out []string
	sockets := s.sockets()
	for i, path := range sockets[1:] {
		out = append(out, virtualFunction(port, id, i+1, path).String())
	}
	return append(out, s.physical(port, id).String())
}

func (s Slot) physical(port, id string) vfioUser {
	out := vfioUser{Driver: slotDevice, ID: id, Bus: port, Socket: unixSocket{"unix", s.Socket}}
	if s.Functions.Count > 0 {
		out.Addr, out.Multifunction = functionAddress(0), true
	}
	return out
}

func virtualFunction(port, physical string, number int, path string) vfioUser {
	return vfioUser{Driver: slotDevice, Bus: port, Addr: functionAddress(number), PF: physical, Socket: unixSocket{"unix", path}}
}

func (d vfioUser) String() string {
	b, _ := json.Marshal(d)
	return string(b)
}

// functionAddress is the place of a function on the bus of its slot. The port forwards ARI, so the bus is one device of up to 256
// functions, and what the program calls the device's number is the higher bits of the function's.
func functionAddress(n int) string { return fmt.Sprintf("0x%x.%d", n/slotFunctions, n%slotFunctions) }

// absent are the functions of the slot whose sockets no program listens at, 0 for the physical one: where that has none, it
// alone.
func (s Slot) absent() []int {
	var out []int
	for i, path := range s.sockets() {
		if unixsocket.Served(path) {
			continue
		}
		out = append(out, i)
		if i == 0 {
			break
		}
	}
	return out
}

// maxNamed is how many virtual functions are named one by one.
const maxNamed = 3

// slotWithout is what Unmet says of a slot as the host starts, or is lost, where no program is at the sockets of the functions
// absent of its device, which has count virtual ones.
func slotWithout(n, count int, absent []int) string {
	switch {
	case absent[0] == 0:
		return fmt.Sprintf("slot %d with no program at its socket", n)
	case len(absent) == 1:
		return fmt.Sprintf("slot %d with no program at the socket of its virtual function %d", n, absent[0])
	}
	word := fmt.Sprintf("slot %d with no program at the sockets of %d of its %d virtual functions: ", n, len(absent), count)
	for i, f := range absent[:min(len(absent), maxNamed)] {
		if i > 0 {
			word += ", "
		}
		word += strconv.Itoa(f)
	}
	if more := len(absent) - maxNamed; more > 0 {
		word += fmt.Sprintf(" and %d more", more)
	}
	return word
}

// probeSocket is the socket in the VM's directory at which the program finds the function that it is tried with.
const probeSocket = "vf.sock"

// takesFunctions is ErrNoFunctions where the device of the program that p runs cannot be a virtual function. The program lists
// the property for each PCI device that it has, also for those that it refuses it to, and refuses them only once they are made:
// so it is given one, at a port of a slot, from a socket of ours.
func (v *VM) takesFunctions(p *proc) error {
	path := filepath.Join(v.cfg.Directory, probeSocket)
	_ = os.Remove(path) // what a VM that was killed left, as the directory is ours alone
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return &SocketError{path}
	}
	v.goroutine(func() { // which serves the program until it ends
		is := configspace.Description{Vendor: probeVendor, Device: 1, Class: probeClass, Speed: 1, Width: 1}
		_ = vfiouser.Serve(context.Background(), l, vfiouser.Plain(is), nil)
	})
	port := "slot" + strconv.Itoa(slices.Min(slices.Collect(maps.Keys(v.cfg.Slots))))
	err = p.client.Run(v.base, "device_add", virtualFunction(port, "slotdev", 1, path))
	l.Close() // which ends the wait for a program that did not connect
	if err != nil {
		return ErrNoFunctions
	}
	return nil
}

// What the function that a program is tried with is known by, which no guest sees: numbers of nobody's, and of no known class.
const (
	probeVendor = 0xfff1
	probeClass  = 0xff0000
)

// placeWarning is in the warning that the program has for each virtual function past the seventh, with an empty line after it.
const placeWarning = "is not valid for"

// maxWarnings is how many of those are kept of a run.
const maxWarnings = 8

// refusedWord is in the line that the program has for each connection of the guest to a unix socket that takes none, as that of
// an address that is closed to it: a guest may have as many as it likes.
const refusedWord = "Slirp: open_unix()"

// heldWord is in the line with which the program ends where another process has a lock on a disk or on the variables.
const heldWord = `Failed to get "write" lock`

// fewWarnings passes on what the program writes to its standard error, a line at a time and without most of the warnings that
// it repeats, which would fill the room there is before the reason that it ends for.
type fewWarnings struct {
	to   io.Writer
	line []byte
	seen int
	last bool // the last line was such a warning
	held bool // another process holds a file that the program is to have for itself

	flushing sync.Mutex // more than one may end a process
}

func (w *fewWarnings) Write(b []byte) (int, error) {
	for _, c := range b {
		if w.line = append(w.line, c); c == '\n' || len(w.line) == maxStderr {
			w.pass()
		}
	}
	return len(b), nil
}

func (w *fewWarnings) pass() {
	w.held = w.held || bytes.Contains(w.line, []byte(heldWord))
	again := bytes.Contains(w.line, []byte(placeWarning))
	if again {
		w.seen++
	}
	itsEnd := w.last && len(w.line) == 1
	if !itsEnd && (!again || w.seen <= maxWarnings) && !bytes.Contains(w.line, []byte(refusedWord)) {
		_, _ = w.to.Write(w.line)
	}
	w.line, w.last = w.line[:0], again
}

// flush passes on a last line that was not ended, once the program is gone.
func (w *fewWarnings) flush() {
	if w == nil {
		return
	}
	w.flushing.Lock()
	defer w.flushing.Unlock()
	if len(w.line) != 0 {
		w.pass()
	}
}

// has says whether the program that p runs has the type of device.
func (p *proc) has(ctx context.Context, device string) bool {
	types, _ := p.client.Query(ctx, "qom-list-types", map[string]string{"implements": device})
	var found []json.RawMessage
	return json.Unmarshal(types, &found) == nil && len(found) > 0
}
