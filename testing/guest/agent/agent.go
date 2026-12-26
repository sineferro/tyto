// SPDX-License-Identifier: BSD-3-Clause

// Package agent is the command table and the report lines of the test guest: what a test types on the guest's serial
// console and what the guest answers. A command is one line, a word and arguments; a report is one line that begins
// with Prefix. Anything else on the console is the firmware's or the kernel's.
//
// The commands:
//
//	poweroff   reports "poweroff", then powers the machine off
//	reboot     reports "reboot", then restarts it
//	nmi        reports "nmi N", the count of non-maskable interrupts so far, or "nmi unavailable"
//	ignore     reports "ignoring"; from then on a press of the power button is reported and no more
//	rtc        reports "rtc S", the seconds since the Unix epoch that the guest's RTC reads, or "rtc unavailable"
//	setrtc S   sets the RTC to S seconds since the Unix epoch and reports "setrtc S", or "setrtc failed"
//	smbios     reports "smbios" and the values of DMIFields in order, each quoted, an unreadable one as ""
//	disks      reports "disks" and, for each NVMe namespace, its name and serial quoted and its size in bytes
//	macs       reports "macs" and, for each Ethernet interface, its name and its address quoted, in the order of its index
//	pci        reports "pci" and, for each PCI function in the order of its address,
//	           PLACE=ID,CLASS,SUBSYSTEM,REVISION,LINK,MAXLINK: the place is its root bus and the device and function at each
//	           step down from there, as 0000:40/01.0/00.0, which holds no bus number that the firmware chose, and a link is its
//	           speed in GT/s and its width, as 32.0x16
//	functions PLACE N   has the PCI function at the place turn on N virtual functions, 0 for none; reports "functions N", or
//	           "functions failed"
//	watch PLACE   reads the PCI function at the place over and over, as a driver talks to its device until it lets go of it.
//	           Reports "watching" once it does, then "watched" as the kernel takes the function away, or "watched failed" where
//	           the function had stopped answering before
//	diskwrite DEV OFFSET WORD   writes WORD at the offset of the namespace and flushes it; reports "diskwrote DEV OFFSET"
//	diskread DEV OFFSET LEN     reports "diskread DEV OFFSET" and the LEN bytes there, quoted
//	boots      reports "boots" and NUMBER=PATH, the device path in hexadecimal, for the boot entry that the firmware took and
//	           then for each one of its boot order, or "boots unavailable"
//	setboots N...   writes the boot order of the entries numbered, in hexadecimal; reports "setboots N..." or
//	                "setboots failed"
//
// A failed disk command reports "diskwrote failed" or "diskread failed", and one with a device or a number it cannot take
// reports "usage". A report's quoted values are Go string literals, which Parse takes whole, spaces and all.
//
// and, by themselves, "ready ID" once the guest is up (ID is the kernel's boot id, which differs on every boot),
// "button N poweroff|ignored" for the Nth press of the power button since boot, "link NAME up|down" as an Ethernet interface's
// carrier changes, "usb add|remove NAME cd|disk" as a block device on USB comes and goes, and "unknown" for any other word.
package agent

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Prefix begins every report line.
const Prefix = "@@guest "

// maxLine bounds a command line; a console that sends more is not a test.
const maxLine = 4096

// System is what the guest does to the machine it runs on.
type System interface {
	PowerOff()
	Reboot()
	NMIs() (uint64, error)
	// DMI is the text of one field of the firmware's identity, as the kernel shows it.
	DMI(field string) (string, error)
	// Disks are the namespaces of NVMe controllers.
	Disks() ([]Disk, error)
	// NICs are the Ethernet interfaces, by their index.
	NICs() ([]NIC, error)
	// PCI are the functions on the PCI buses, by their address.
	PCI() ([]PCIFunction, error)
	// SetFunctions has the function at the place turn on n virtual functions.
	SetFunctions(place string, n int) error
	// Watch reads the function at the place until the kernel has none there, says once that it does, and fails where the function
	// answers another thing than at first.
	Watch(place string, watching func()) error
	DiskRead(dev string, off int64, n int) ([]byte, error)
	DiskWrite(dev string, off int64, b []byte) error
	RTC() (time.Time, error)
	SetRTC(time.Time) error
	// EFIVar is the data of a variable of the firmware's boot namespace, and SetEFIVar gives one new data.
	EFIVar(name string) ([]byte, error)
	SetEFIVar(name string, data []byte) error
}

// Disk is a namespace the guest sees: its device name, the serial of its controller and its size in bytes.
type Disk struct {
	Name, Serial string
	Size         uint64
}

// NIC is an Ethernet interface the guest sees: its name and its address, in the kernel's lower-case form.
type NIC struct{ Name, MAC string }

// PCIFunction is a PCI function the guest sees: its place, its numbers in hexadecimal digits, and its link as it is and as it
// can be, each empty where the kernel shows none.
type PCIFunction struct{ Place, ID, Class, Subsystem, Revision, Link, MaxLink string }

// DMIFields are the fields smbios reports, in order: the system's, then the chassis'.
var DMIFields = []string{"sys_vendor", "product_name", "product_serial", "product_uuid", "product_sku", "chassis_vendor",
	"chassis_serial", "chassis_asset_tag"}

// maxMarker bounds what a disk command writes or reads, which is a marker and not a file.
const maxMarker = 256

// Agent answers commands and reports events on one console.
type Agent struct {
	sys      System
	mu       sync.Mutex // one report line at a time
	out      io.Writer
	ignoring atomic.Bool
	presses  atomic.Uint64
}

// New returns an Agent that reports to out and acts through sys.
func New(sys System, out io.Writer) *Agent {
	return &Agent{sys: sys, out: out}
}

// commands is the table; a later report adds a row here and nowhere else.
var commands = map[string]func(a *Agent, args []string){
	"smbios": func(a *Agent, _ []string) {
		vals := make([]any, len(DMIFields))
		for i, f := range DMIFields {
			v, _ := a.sys.DMI(f)
			vals[i] = strconv.Quote(v)
		}
		a.Say("smbios", vals...)
	},
	"disks":     func(a *Agent, _ []string) { a.disks() },
	"macs":      func(a *Agent, _ []string) { a.macs() },
	"pci":       func(a *Agent, _ []string) { a.pci() },
	"functions": func(a *Agent, args []string) { a.functions(args) },
	"watch": func(a *Agent, args []string) {
		if a.sys.Watch(strings.Join(args, " "), func() { a.Say("watching") }) != nil {
			a.Say("watched", "failed")
			return
		}
		a.Say("watched")
	},
	"diskwrite": func(a *Agent, args []string) { a.diskWrite(args) },
	"diskread":  func(a *Agent, args []string) { a.diskRead(args) },
	"poweroff":  func(a *Agent, _ []string) { a.Say("poweroff"); a.sys.PowerOff() },
	"reboot":    func(a *Agent, _ []string) { a.Say("reboot"); a.sys.Reboot() },
	"ignore":    func(a *Agent, _ []string) { a.ignoring.Store(true); a.Say("ignoring") },
	"nmi": func(a *Agent, _ []string) {
		n, err := a.sys.NMIs()
		if err != nil {
			a.Say("nmi", "unavailable")
			return
		}
		a.Say("nmi", n)
	},
	"boots":    func(a *Agent, _ []string) { a.boots() },
	"setboots": func(a *Agent, args []string) { a.setBoots(args) },
	"rtc": func(a *Agent, _ []string) {
		at, err := a.sys.RTC()
		if err != nil {
			a.Say("rtc", "unavailable")
			return
		}
		a.Say("rtc", at.Unix())
	},
	"setrtc": func(a *Agent, args []string) {
		secs, err := strconv.ParseInt(strings.Join(args, ""), 10, 64)
		if err == nil {
			err = a.sys.SetRTC(time.Unix(secs, 0).UTC())
		}
		if err != nil {
			a.Say("setrtc", "failed")
			return
		}
		a.Say("setrtc", secs)
	},
}

func (a *Agent) disks() {
	ds, err := a.sys.Disks()
	if err != nil {
		a.Say("disks", "unavailable")
		return
	}
	var vals []any
	for _, d := range ds {
		vals = append(vals, strconv.Quote(d.Name), strconv.Quote(d.Serial), d.Size)
	}
	a.Say("disks", vals...)
}

func (a *Agent) macs() {
	nics, err := a.sys.NICs()
	if err != nil {
		a.Say("macs", "unavailable")
		return
	}
	var vals []any
	for _, n := range nics {
		vals = append(vals, strconv.Quote(n.Name), strconv.Quote(n.MAC))
	}
	a.Say("macs", vals...)
}

func (a *Agent) pci() {
	fs, err := a.sys.PCI()
	if err != nil {
		a.Say("pci", "unavailable")
		return
	}
	var vals []any
	for _, f := range fs {
		vals = append(vals, f.Place+"="+strings.Join([]string{f.ID, f.Class, f.Subsystem, f.Revision, f.Link, f.MaxLink}, ","))
	}
	a.Say("pci", vals...)
}

func (a *Agent) functions(args []string) {
	if len(args) != 2 {
		a.Say("usage")
		return
	}
	n, err := strconv.Atoi(args[1])
	if err != nil || n < 0 {
		a.Say("usage")
		return
	}
	if a.sys.SetFunctions(args[0], n) != nil {
		a.Say("functions", "failed")
		return
	}
	a.Say("functions", n)
}

// diskArgs reads a device name, which is an NVMe namespace's alone, and a non-negative offset, from the first two arguments.
func diskArgs(args []string) (string, int64, bool) {
	if len(args) < 2 || !isNamespace(args[0]) {
		return "", 0, false
	}
	off, err := strconv.ParseInt(args[1], 10, 64)
	return args[0], off, err == nil && off >= 0
}

// isNamespace says whether name is of the form nvme<N>n<M>, the one form that cannot name a path.
func isNamespace(name string) bool {
	rest, ok := strings.CutPrefix(name, "nvme")
	c, n, ok2 := strings.Cut(rest, "n")
	digits := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	return ok && ok2 && digits(c) && digits(n)
}

func (a *Agent) diskWrite(args []string) {
	dev, off, ok := diskArgs(args)
	if !ok || len(args) != 3 || len(args[2]) > maxMarker {
		a.Say("usage")
		return
	}
	if a.sys.DiskWrite(dev, off, []byte(args[2])) != nil {
		a.Say("diskwrote", "failed")
		return
	}
	a.Say("diskwrote", dev, off)
}

func (a *Agent) diskRead(args []string) {
	dev, off, ok := diskArgs(args)
	if !ok || len(args) != 3 {
		a.Say("usage")
		return
	}
	n, err := strconv.Atoi(args[2])
	if err != nil || n < 1 || n > maxMarker {
		a.Say("usage")
		return
	}
	b, err := a.sys.DiskRead(dev, off, n)
	if err != nil {
		a.Say("diskread", "failed")
		return
	}
	a.Say("diskread", dev, off, strconv.Quote(string(b)))
}

// boots reports the entry that this boot took and then the firmware's order as the OS reads it, each entry as its number and its
// device path in hexadecimal, or nothing after the "=" where there is no such entry.
func (a *Agent) boots() {
	current, err := a.sys.EFIVar("BootCurrent")
	order, oerr := a.sys.EFIVar("BootOrder")
	if err != nil || oerr != nil || len(current) != 2 {
		a.Say("boots", "unavailable")
		return
	}
	var vals []any
	for order = append(current, order...); len(order) >= 2; order = order[2:] {
		n := fmt.Sprintf("%04X", binary.LittleEndian.Uint16(order))
		entry, _ := a.sys.EFIVar("Boot" + n)
		vals = append(vals, fmt.Sprintf("%s=%x", n, entryPath(entry)))
	}
	a.Say("boots", vals...)
}

// entryPath is the device path of a boot entry: past its attributes, the length of the path, and a title that ends with a zero.
func entryPath(b []byte) []byte {
	if len(b) < 6 {
		return nil
	}
	n, rest := int(binary.LittleEndian.Uint16(b[4:])), b[6:]
	for len(rest) >= 2 {
		c := binary.LittleEndian.Uint16(rest)
		if rest = rest[2:]; c == 0 {
			return rest[:min(n, len(rest))]
		}
	}
	return nil
}

// setBoots writes the boot order that the numbers given make.
func (a *Agent) setBoots(args []string) {
	var order []byte
	for _, s := range args {
		n, err := strconv.ParseUint(s, 16, 16)
		if err != nil {
			a.Say("usage")
			return
		}
		order = binary.LittleEndian.AppendUint16(order, uint16(n))
	}
	if len(order) == 0 {
		a.Say("usage")
		return
	}
	if a.sys.SetEFIVar("BootOrder", order) != nil {
		a.Say("setboots", "failed")
		return
	}
	a.Say("setboots", strings.Join(args, " "))
}

// Say writes one report line.
func (a *Agent) Say(kind string, args ...any) {
	line := Prefix + kind
	for _, x := range args {
		line += fmt.Sprintf(" %v", x)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, _ = io.WriteString(a.out, line+"\n")
}

// Ready reports that the guest is up, naming the boot.
func (a *Agent) Ready(bootID string) { a.Say("ready", bootID) }

// Press reports one press of the power button, and powers off unless the guest was told to ignore it.
func (a *Agent) Press() {
	n := a.presses.Add(1)
	if a.ignoring.Load() {
		a.Say("button", n, "ignored")
		return
	}
	a.Say("button", n, "poweroff")
	a.sys.PowerOff()
}

// Serve runs the commands in, a line at a time, until it ends or a line is too long.
func (a *Agent) Serve(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 256), maxLine)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		run, ok := commands[f[0]]
		if !ok {
			a.Say("unknown")
			continue
		}
		run(a, f[1:])
	}
	return sc.Err()
}

// Parse reads a report out of a console line: its kind and arguments. The prefix may follow what the firmware wrote
// on the same line.
func Parse(line string) (kind string, args []string, ok bool) {
	_, rest, found := strings.Cut(line, Prefix)
	if !found {
		return "", nil, false
	}
	rest = strings.TrimSpace(rest)
	kind = rest
	if i := strings.IndexAny(rest, blanks); i >= 0 {
		kind, rest = rest[:i], rest[i:]
	} else {
		rest = ""
	}
	if kind == "" {
		return "", nil, false
	}
	return kind, tokens(rest), true
}

// blanks are what ends a word of a line: a kind or a token.
const blanks = " \t\r\n"

// tokens splits on blanks, a token that begins with a quote being a string literal that holds its own: one that does not
// end is taken as plain text.
func tokens(s string) []string {
	var out []string
	for s = strings.TrimLeft(s, blanks); s != ""; s = strings.TrimLeft(s, blanks) {
		if s[0] == '"' {
			if lit, err := strconv.QuotedPrefix(s); err == nil {
				if v, err := strconv.Unquote(lit); err == nil {
					out = append(out, v)
					s = s[len(lit):]
					continue
				}
			}
		}
		i := strings.IndexAny(s, blanks)
		if i < 0 {
			i = len(s)
		}
		out = append(out, s[:i])
		s = s[i:]
	}
	return out
}

// ParseNMI sums the NMI row of /proc/interrupts over the processors.
func ParseNMI(interrupts string) (uint64, bool) {
	for l := range strings.Lines(interrupts) {
		f := strings.Fields(l)
		if len(f) == 0 || f[0] != "NMI:" {
			continue
		}
		var sum uint64
		found := false
		for _, c := range f[1:] {
			n, err := strconv.ParseUint(c, 10, 64)
			if err != nil {
				break
			}
			sum += n
			found = true
		}
		return sum, found
	}
	return 0, false
}

// ParsePlace is the place of a function by where the kernel has it among its devices: a root bus, then an address at each step.
func ParsePlace(devpath string) string {
	_, after, _ := strings.Cut(devpath, "/pci")
	root, steps, _ := strings.Cut(after, "/")
	for step := range strings.SplitSeq(steps, "/") {
		root += "/" + step[strings.LastIndexByte(step, ':')+1:]
	}
	return root
}

// Uevent is what a kernel event of the device kind says, of the members this package reads.
type Uevent struct{ Action, Subsystem, Devtype, Devname, Devpath string }

// ParseUevent reads the members of a kernel event, a run of NAME=VALUE words each ended by a zero, ahead of which the kernel puts
// a word of its own. The first of a name is the one that counts, and a word with no name or no value is passed.
func ParseUevent(b []byte) Uevent {
	var ev Uevent
	for _, kv := range strings.Split(string(b), "\x00") {
		name, val, ok := strings.Cut(kv, "=")
		if !ok || name == "" || val == "" {
			continue
		}
		for k, field := range map[string]*string{"ACTION": &ev.Action, "SUBSYSTEM": &ev.Subsystem, "DEVTYPE": &ev.Devtype,
			"DEVNAME": &ev.Devname, "DEVPATH": &ev.Devpath} {
			if name == k && *field == "" {
				*field = val
			}
		}
	}
	return ev
}

// Block reports a whole block device on USB that comes or goes, a CD by the name sr, and says whether the event was one.
func (a *Agent) Block(ev Uevent) bool {
	if ev.Subsystem != "block" || ev.Devtype != "disk" || ev.Devname == "" || !strings.Contains(ev.Devpath, "/usb") ||
		ev.Action != "add" && ev.Action != "remove" {
		return false
	}
	kind := "disk"
	if strings.HasPrefix(ev.Devname, "sr") {
		kind = "cd"
	}
	a.Say("usb", ev.Action, ev.Devname, kind)
	return true
}

// Link reports an interface's carrier.
func (a *Agent) Link(name string, up bool) {
	state := "down"
	if up {
		state = "up"
	}
	a.Say("link", name, state)
}
