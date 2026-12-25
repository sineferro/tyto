// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && amd64

// Command guestinit is the test guest: the program a Linux kernel runs as /init from the initrd that package guest packs.
// It mounts what it needs, loads the packed modules in their order, watches the power button, and then serves the
// commands of package agent on the console. Whatever is missing, it comes up and says ready.
package main

import (
	"bufio"
	"encoding/binary"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/testing/guest/agent"
)

const (
	console    = "/dev/console" // the kernel puts it on the port of its command line
	keyPower   = 116
	evKey      = 1
	sectorSize = 512 // of a block device's size file, whatever its own sectors
	// An input event is a timeval, then type, code and value.
	eventSize = 24
	pciBus    = "/sys/bus/pci/"
)

type system struct{}

func (system) PowerOff() { unix.Sync(); _ = unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF) }
func (system) Reboot()   { unix.Sync(); _ = unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART) }
func (system) NMIs() (uint64, error) {
	b, err := os.ReadFile("/proc/interrupts")
	if err != nil {
		return 0, err
	}
	n, ok := agent.ParseNMI(string(b))
	if !ok {
		return 0, os.ErrNotExist
	}
	return n, nil
}

func (system) DMI(field string) (string, error) {
	b, err := os.ReadFile("/sys/class/dmi/id/" + field)
	return strings.TrimSpace(string(b)), err
}

// Disks are the NVMe namespaces in the order of their names, each with the serial of the controller it is on.
func (system) Disks() ([]agent.Disk, error) {
	ents, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, err
	}
	var ds []agent.Disk
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "nvme") {
			continue
		}
		dir := "/sys/block/" + e.Name()
		serial, _ := os.ReadFile(dir + "/device/serial")
		sectors, err := os.ReadFile(dir + "/size")
		n, perr := strconv.ParseUint(strings.TrimSpace(string(sectors)), 10, 64)
		if err != nil || perr != nil {
			continue
		}
		ds = append(ds, agent.Disk{Name: e.Name(), Serial: strings.TrimSpace(string(serial)), Size: n * sectorSize})
	}
	return ds, nil
}

// NICs are the Ethernet interfaces in the order of their index, which is the order the kernel found their devices in.
func (system) NICs() ([]agent.NIC, error) {
	ents, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil, err
	}
	type link struct {
		index int
		agent.NIC
	}
	var links []link
	for _, e := range ents {
		dir := "/sys/class/net/" + e.Name() + "/"
		kind, _ := os.ReadFile(dir + "type")
		addr, aerr := os.ReadFile(dir + "address")
		index, ierr := os.ReadFile(dir + "ifindex")
		i, perr := strconv.Atoi(strings.TrimSpace(string(index)))
		if strings.TrimSpace(string(kind)) != "1" || aerr != nil || ierr != nil || perr != nil {
			continue
		}
		links = append(links, link{i, agent.NIC{Name: e.Name(), MAC: strings.TrimSpace(string(addr))}})
	}
	slices.SortFunc(links, func(a, b link) int { return a.index - b.index })
	out := make([]agent.NIC, len(links))
	for i, l := range links {
		out[i] = l.NIC
	}
	return out, nil
}

// PCI are the functions as the kernel lists them, which is by their address.
func (system) PCI() ([]agent.PCIFunction, error) {
	const devices = pciBus + "devices/"
	ents, err := os.ReadDir(devices)
	if err != nil {
		return nil, err
	}
	out := make([]agent.PCIFunction, len(ents))
	for i, e := range ents {
		value := func(name string) string {
			b, _ := os.ReadFile(devices + e.Name() + "/" + name)
			return strings.TrimPrefix(strings.TrimSpace(string(b)), "0x")
		}
		link := func(state string) string {
			speed, _, ok := strings.Cut(value(state+"_link_speed"), " GT/s")
			if !ok {
				return ""
			}
			return speed + "x" + value(state+"_link_width")
		}
		path, err := os.Readlink(devices + e.Name())
		if err != nil {
			return nil, err
		}
		out[i] = agent.PCIFunction{Place: agent.ParsePlace(path), ID: value("vendor") + ":" + value("device"),
			Class: value("class"), Subsystem: value("subsystem_vendor") + ":" + value("subsystem_device"),
			Revision: value("revision"), Link: link("current"), MaxLink: link("max")}
	}
	return out, nil
}

// functionAt is the kernel's name of the function at the place.
func functionAt(place string) (string, error) {
	const devices = pciBus + "devices/"
	ents, err := os.ReadDir(devices)
	if err != nil {
		return "", err
	}
	for _, e := range ents {
		if path, err := os.Readlink(devices + e.Name()); err == nil && agent.ParsePlace(path) == place {
			return e.Name(), nil
		}
	}
	return "", os.ErrNotExist
}

// SetFunctions gives the function the kernel's driver for one whose virtual functions are all that it is for, as the kernel turns
// them on through a function's driver alone.
func (system) SetFunctions(place string, n int) error {
	name, err := functionAt(place)
	if err != nil {
		return err
	}
	dir := pciBus + "devices/" + name
	for _, f := range [][2]string{{dir + "/driver_override", "pci-pf-stub"}, {pciBus + "drivers_probe", name},
		{dir + "/sriov_numvfs", strconv.Itoa(n)}} {
		if err := os.WriteFile(f[0], []byte(f[1]), 0o200); err != nil {
			return err
		}
	}
	return nil
}

// Watch reads the vendor from the function's configuration space. The kernel has the function's files end, and waits for a read
// that is under way, before it lets go of the device: a read that fails is of a function that the kernel has taken away.
func (system) Watch(place string, watching func()) error {
	name, err := functionAt(place)
	if err != nil {
		return err
	}
	f, err := os.Open(pciBus + "devices/" + name + "/config")
	if err != nil {
		return err
	}
	defer f.Close()
	var first, now [2]byte
	if _, err := f.ReadAt(first[:], 0); err != nil {
		return err
	}
	watching()
	for {
		if _, err := f.ReadAt(now[:], 0); err != nil {
			return nil
		}
		if now != first {
			return os.ErrInvalid
		}
	}
}

func (system) DiskRead(dev string, off int64, n int) ([]byte, error) {
	f, err := os.Open("/dev/" + dev)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, n)
	got, err := f.ReadAt(b, off)
	if got > 0 {
		err = nil
	}
	return b[:got], err
}

func (system) DiskWrite(dev string, off int64, b []byte) error {
	f, err := os.OpenFile("/dev/"+dev, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteAt(b, off); err != nil {
		return err
	}
	return f.Sync()
}

// The boot variables as the kernel shows them: a file each, its name and the namespace's, the attributes before the data.
const (
	efiVars  = "/sys/firmware/efi/efivars/"
	efiBoot  = "-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	efiAttrs = 7 // kept over a boot, and open to the firmware's boot and the OS
)

func (system) EFIVar(name string) ([]byte, error) {
	b, err := os.ReadFile(efiVars + name + efiBoot)
	if err != nil || len(b) < 4 {
		return nil, os.ErrNotExist
	}
	return b[4:], nil
}

func (system) SetEFIVar(name string, data []byte) error {
	// The kernel takes a variable in one write.
	return os.WriteFile(efiVars+name+efiBoot, append(binary.LittleEndian.AppendUint32(nil, efiAttrs), data...), 0o644)
}

const rtcDevice = "/dev/rtc0"

func (system) RTC() (time.Time, error) {
	f, err := os.Open(rtcDevice)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	t, err := unix.IoctlGetRTCTime(int(f.Fd()))
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(int(t.Year)+1900, time.Month(t.Mon)+1, int(t.Mday), int(t.Hour), int(t.Min), int(t.Sec), 0, time.UTC), nil
}

func (system) SetRTC(at time.Time) error {
	f, err := os.OpenFile(rtcDevice, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	at = at.UTC()
	return unix.IoctlSetRTCTime(int(f.Fd()), &unix.RTCTime{Sec: int32(at.Second()), Min: int32(at.Minute()),
		Hour: int32(at.Hour()), Mday: int32(at.Day()), Mon: int32(at.Month()) - 1, Year: int32(at.Year() - 1900)})
}

func main() {
	for _, m := range [][3]string{{"proc", "/proc", "proc"}, {"sysfs", "/sys", "sysfs"}, {"devtmpfs", "/dev", "devtmpfs"},
		{"efivarfs", "/sys/firmware/efi/efivars", "efivarfs"}} {
		_ = os.MkdirAll(m[1], 0o755)
		_ = unix.Mount(m[0], m[1], m[2], 0, "") // already mounted is as good
	}
	tty, err := os.OpenFile(console, os.O_RDWR, 0)
	if err != nil {
		system{}.PowerOff()
		return
	}
	a := agent.New(system{}, tty)

	// The socket is open before the first scan, so a device that appears between them is seen by one or the other.
	uevents, uerr := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, unix.NETLINK_KOBJECT_UEVENT)
	if uerr == nil {
		uerr = unix.Bind(uevents, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1})
	}
	// A driver may take its devices side by side, as that of the disks does, and names each as it comes to it: one at a time, by
	// their places, they have the same names at every boot.
	tellPCI(a, "drivers_autoprobe", "0")
	loadModules(a)
	ents, err := os.ReadDir(pciBus + "devices")
	if err != nil {
		a.Say("probe", err)
	}
	for _, e := range ents {
		tellPCI(a, "drivers_probe", e.Name())
	}
	tellPCI(a, "drivers_autoprobe", "1")
	w := &watcher{a: a, seen: map[string]bool{}}
	if ents, err := os.ReadDir("/dev/input"); err == nil {
		for _, e := range ents {
			w.add("input/" + e.Name())
		}
	}
	if uerr == nil {
		go w.follow(uevents)
		scanUSB(a)
	}
	followLinks(a)

	id, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	a.Ready(strings.TrimSpace(string(id)))
	_ = a.Serve(tty)
	system{}.PowerOff()
}

// tellPCI writes to a file of the PCI bus, and reports a write that fails: the disks may then have other names at the next boot.
func tellPCI(a *agent.Agent, file, text string) {
	if err := os.WriteFile(pciBus+file, []byte(text), 0o200); err != nil {
		a.Say("probe", file, text, err)
	}
}

// loadModules loads the packed modules in the order they were packed, reporting any that the kernel refuses. A module
// the kernel already has is not a failure.
func loadModules(a *agent.Agent) {
	f, err := os.Open("/mod/order")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m, err := os.Open("/mod/" + sc.Text())
		if err != nil {
			a.Say("module", sc.Text(), err)
			continue
		}
		if err := unix.FinitModule(int(m.Fd()), "", 0); err != nil && err != unix.EEXIST {
			a.Say("module", sc.Text(), err)
		}
		m.Close()
	}
}

// watcher reads the input devices for presses of the power key.
type watcher struct {
	a    *agent.Agent
	mu   sync.Mutex
	seen map[string]bool
}

// add watches the device node named by a uevent's DEVNAME, if it is an event device and not yet watched.
func (w *watcher) add(devname string) {
	if !strings.HasPrefix(devname, "input/event") {
		return
	}
	w.mu.Lock()
	dup := w.seen[devname]
	w.seen[devname] = true
	w.mu.Unlock()
	if dup {
		return
	}
	f, err := os.Open("/dev/" + devname)
	if err != nil {
		return
	}
	go func() {
		defer f.Close()
		b := make([]byte, eventSize)
		for {
			if _, err := f.Read(b); err != nil {
				return
			}
			if binary.LittleEndian.Uint16(b[16:]) == evKey && binary.LittleEndian.Uint16(b[18:]) == keyPower &&
				binary.LittleEndian.Uint32(b[20:]) == 1 {
				w.a.Press()
			}
		}
	}()
}

// follow reads the kernel's uevents: the input devices that appear after the first scan, and the block devices on USB.
func (w *watcher) follow(fd int) {
	buf := make([]byte, 8192)
	for {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			return
		}
		if nl, ok := from.(*unix.SockaddrNetlink); !ok || nl.Pid != 0 {
			continue
		}
		ev := agent.ParseUevent(buf[:n])
		if !w.a.Block(ev) && ev.Action == "add" {
			w.add(ev.Devname)
		}
	}
}

// scanUSB reports the block devices on USB that are there already.
func scanUSB(a *agent.Agent) {
	ents, err := os.ReadDir("/sys/block")
	if err != nil {
		return
	}
	for _, e := range ents {
		if dev, err := os.Readlink("/sys/block/" + e.Name()); err == nil {
			a.Block(agent.Uevent{Action: "add", Subsystem: "block", Devtype: "disk", Devname: e.Name(), Devpath: dev})
		}
	}
}
