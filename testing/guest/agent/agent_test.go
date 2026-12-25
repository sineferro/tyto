// SPDX-License-Identifier: BSD-3-Clause

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSystem struct {
	mu      sync.Mutex
	off     int
	reboots int
	nmis    uint64
	err     error
	dmi     map[string]string
	disks   []Disk
	nics    []NIC
	nicErr  error
	diskErr error
	pci     []PCIFunction
	pciErr  error
	vfs     map[string]int
	media   map[string][]byte
	wrote   []string
	rtc     time.Time
	rtcErr  error
	efi     map[string][]byte
	efiErr  error
}

func (f *fakeSystem) PowerOff()               { f.mu.Lock(); f.off++; f.mu.Unlock() }
func (f *fakeSystem) Reboot()                 { f.mu.Lock(); f.reboots++; f.mu.Unlock() }
func (f *fakeSystem) RTC() (time.Time, error) { return f.rtc, f.rtcErr }
func (f *fakeSystem) SetRTC(at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rtc = at
	return f.rtcErr
}
func (f *fakeSystem) EFIVar(name string) ([]byte, error) {
	b, ok := f.efi[name]
	if !ok {
		return nil, errors.New("absent")
	}
	return b, nil
}
func (f *fakeSystem) SetEFIVar(name string, data []byte) error {
	if f.efiErr == nil {
		f.efi[name] = data
	}
	return f.efiErr
}
func (f *fakeSystem) NMIs() (uint64, error) {
	return f.nmis, f.err
}
func (f *fakeSystem) DMI(field string) (string, error) {
	v, ok := f.dmi[field]
	if !ok {
		return "", errors.New("unreadable")
	}
	return v, nil
}
func (f *fakeSystem) Disks() ([]Disk, error)      { return f.disks, f.diskErr }
func (f *fakeSystem) NICs() ([]NIC, error)        { return f.nics, f.nicErr }
func (f *fakeSystem) PCI() ([]PCIFunction, error) { return f.pci, f.pciErr }
func (f *fakeSystem) SetFunctions(place string, n int) error {
	if _, ok := f.vfs[place]; !ok {
		return errors.New("absent")
	}
	f.vfs[place] = n
	return nil
}
func (f *fakeSystem) Watch(place string, watching func()) error {
	if _, ok := f.vfs[place]; !ok {
		return errors.New("absent")
	}
	watching()
	return f.pciErr
}
func (f *fakeSystem) DiskRead(dev string, off int64, n int) ([]byte, error) {
	b, ok := f.media[dev]
	if !ok || off < 0 || off > int64(len(b)) {
		return nil, errors.New("unreadable")
	}
	return b[off:min(int64(len(b)), off+int64(n))], nil
}
func (f *fakeSystem) DiskWrite(dev string, off int64, p []byte) error {
	f.wrote = append(f.wrote, fmt.Sprintf("%s@%d=%s", dev, off, p))
	return f.diskErr
}

// lockedBuffer is what the console is: one writer at a time is the caller's business, and a torn line shows.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func serve(t *testing.T, sys *fakeSystem, input string) string {
	t.Helper()
	var out lockedBuffer
	a := New(sys, &out)
	if err := a.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("serve: %v", err)
	}
	return out.String()
}

func TestCommands(t *testing.T) {
	t.Run("ready names the boot", func(t *testing.T) {
		var out lockedBuffer
		New(&fakeSystem{}, &out).Ready("1234-abcd")
		if got, want := out.String(), "@@guest ready 1234-abcd\n"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("nmi reports the count", func(t *testing.T) {
		if got, want := serve(t, &fakeSystem{nmis: 7}, "nmi\n"), "@@guest nmi 7\n"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("nmi unreadable is said", func(t *testing.T) {
		got := serve(t, &fakeSystem{err: errors.New("x")}, "nmi\n")
		if want := "@@guest nmi unavailable\n"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("poweroff and reboot act once, after saying so", func(t *testing.T) {
		sys := &fakeSystem{}
		got := serve(t, sys, "poweroff\nreboot\n")
		if want := "@@guest poweroff\n@@guest reboot\n"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if sys.off != 1 || sys.reboots != 1 {
			t.Fatalf("poweroffs %d, reboots %d; want 1 each", sys.off, sys.reboots)
		}
	})
	t.Run("an unknown or empty command is answered or passed", func(t *testing.T) {
		sys := &fakeSystem{}
		got := serve(t, sys, "\nfrobnicate now\r\n")
		if want := "@@guest unknown\n"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if sys.off != 0 || sys.reboots != 0 {
			t.Fatal("an unknown command acted")
		}
	})
	t.Run("a line too long ends the serving", func(t *testing.T) {
		var out lockedBuffer
		err := New(&fakeSystem{}, &out).Serve(strings.NewReader(strings.Repeat("x", maxLine+1) + "\n"))
		if err == nil {
			t.Fatal("an overlong line was served")
		}
	})
}

func TestButton(t *testing.T) {
	t.Run("a press powers off unless ignored", func(t *testing.T) {
		sys := &fakeSystem{}
		var out lockedBuffer
		New(sys, &out).Press()
		if want := "@@guest button 1 poweroff\n"; out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}
		if sys.off != 1 {
			t.Fatalf("poweroffs %d, want 1", sys.off)
		}
	})
	t.Run("ignore keeps the guest up and counts presses", func(t *testing.T) {
		sys := &fakeSystem{}
		var out lockedBuffer
		a := New(sys, &out)
		if err := a.Serve(strings.NewReader("ignore\n")); err != nil {
			t.Fatal(err)
		}
		a.Press()
		a.Press()
		want := "@@guest ignoring\n@@guest button 1 ignored\n@@guest button 2 ignored\n"
		if out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}
		if sys.off != 0 {
			t.Fatal("an ignored press powered off")
		}
	})
	t.Run("reports from many goroutines stay whole lines", func(t *testing.T) {
		var out lockedBuffer
		a := New(&fakeSystem{}, &out)
		a.ignoring.Store(true)
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(a.Press)
		}
		wg.Wait()
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		if len(lines) != 50 {
			t.Fatalf("%d lines, want 50", len(lines))
		}
		seen := map[string]bool{}
		for _, l := range lines {
			if !strings.HasPrefix(l, "@@guest button ") || !strings.HasSuffix(l, " ignored") || seen[l] {
				t.Fatalf("bad or repeated line %q", l)
			}
			seen[l] = true
		}
	})
}

func TestParse(t *testing.T) {
	for _, c := range []struct {
		name, line, kind string
		args             []string
		ok               bool
	}{
		{"plain", "@@guest ready abc", "ready", []string{"abc"}, true},
		{"after firmware text", "\x1b[2J\x1b[01;01H@@guest nmi 3\r", "nmi", []string{"3"}, true},
		{"no arguments", "@@guest poweroff", "poweroff", nil, true},
		{"kernel line", "[    0.1] Linux version", "", nil, false},
		{"prefix alone", "@@guest ", "", nil, false},
		{"a quoted value keeps its spaces", `@@guest smbios "a b" c "d\"e"`, "smbios", []string{"a b", "c", `d"e`}, true},
		{"an empty quoted value is an argument", `@@guest smbios "" x`, "smbios", []string{"", "x"}, true},
		{"a quote that never ends is plain text", `@@guest smbios "a b`, "smbios", []string{`"a`, "b"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			kind, args, ok := Parse(c.line)
			if kind != c.kind || ok != c.ok || strings.Join(args, " ") != strings.Join(c.args, " ") {
				t.Fatalf("Parse(%q) = %q %q %v", c.line, kind, args, ok)
			}
		})
	}
}

func TestParseNMI(t *testing.T) {
	const sample = `            CPU0       CPU1
   0:         10          0   IO-APIC   2-edge      timer
 NMI:          3          4   Non-maskable interrupts
 LOC:      12345      67890   Local timer interrupts
 PMI:          9          9   Performance monitoring interrupts
`
	if n, ok := ParseNMI(sample); !ok || n != 7 {
		t.Fatalf("ParseNMI = %d %v, want 7 true", n, ok)
	}
	if n, ok := ParseNMI(" NMI: 3 4 text 5\n"); !ok || n != 7 {
		t.Fatalf("a count after the text was added: %d %v", n, ok)
	}
	for _, bad := range []string{"", " PMI:          9          9   x\n", " NMI:   x   y   Non-maskable interrupts\n"} {
		if n, ok := ParseNMI(bad); ok {
			t.Fatalf("ParseNMI(%q) = %d true", bad, n)
		}
	}
}

func TestParsePlace(t *testing.T) {
	for path, want := range map[string]string{
		"../../../devices/pci0000:00/0000:00:1f.0":                           "0000:00/1f.0",
		"../../../devices/pci0000:40/0000:40:01.0/0000:41:00.0/0000:42:0a.3": "0000:40/01.0/00.0/0a.3",
	} {
		if got := ParsePlace(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"@@guest ready abc", "x@@guest ", "@@guest  a  b", "", "@@guest"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		kind, args, ok := Parse(s)
		if ok && (kind == "" || strings.ContainsAny(kind, " \t\r\n")) {
			t.Fatalf("Parse(%q) kind %q args %q", s, kind, args)
		}
	})
}

func FuzzParseNMI(f *testing.F) {
	f.Add(" NMI:          3          4   Non-maskable interrupts\n")
	f.Add("NMI:")
	f.Add(" NMI: 18446744073709551615 1\n")
	f.Fuzz(func(t *testing.T, s string) { ParseNMI(s) })
}

func TestIdentityCommands(t *testing.T) {
	t.Run("smbios reports the fields in order, quoted, and an unreadable one as empty", func(t *testing.T) {
		sys := &fakeSystem{dmi: map[string]string{"sys_vendor": "Maker Inc", "product_name": "Box 1", "product_serial": "S 1"}}
		got := serve(t, sys, "smbios\n")
		want := `@@guest smbios "Maker Inc" "Box 1" "S 1"` + strings.Repeat(` ""`, len(DMIFields)-3) + "\n"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		_, args, _ := Parse(strings.TrimSpace(got))
		if len(args) != len(DMIFields) || args[0] != "Maker Inc" || args[2] != "S 1" {
			t.Errorf("parsed %q", args)
		}
	})
	t.Run("disks reports name, serial and size of each, in one line", func(t *testing.T) {
		sys := &fakeSystem{disks: []Disk{{"nvme0n1", "A B", 1 << 30}, {"nvme1n1", "C", 512}}}
		got := serve(t, sys, "disks\n")
		if want := `@@guest disks "nvme0n1" "A B" 1073741824 "nvme1n1" "C" 512` + "\n"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("no disks is the bare word, and an unreadable list is said", func(t *testing.T) {
		if got, want := serve(t, &fakeSystem{}, "disks\n"), "@@guest disks\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if got, want := serve(t, &fakeSystem{diskErr: errors.New("x")}, "disks\n"), "@@guest disks unavailable\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("macs reports name and address of each interface, in one line, and says when it cannot", func(t *testing.T) {
		sys := &fakeSystem{nics: []NIC{{"eth0", "52:54:00:12:34:56"}, {"eth1", "52:54:00:12:34:57"}}}
		want := `@@guest macs "eth0" "52:54:00:12:34:56" "eth1" "52:54:00:12:34:57"` + "\n"
		if got := serve(t, sys, "macs\n"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if got, want := serve(t, &fakeSystem{}, "macs\n"), "@@guest macs\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if got, want := serve(t, &fakeSystem{nicErr: errors.New("x")}, "macs\n"), "@@guest macs unavailable\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("watch says when it began and how it ended", func(t *testing.T) {
		sys := &fakeSystem{vfs: map[string]int{"0000:00/08.0/00.0": 0}}
		const line = "watch 0000:00/08.0/00.0\n"
		got := serve(t, sys, "watch\n"+line)
		sys.pciErr = errors.New("it stopped")
		got += serve(t, sys, line)
		want := "@@guest watched failed\n@@guest watching\n@@guest watched\n@@guest watching\n@@guest watched failed\n"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("functions has as many turned on at the place, or says why not", func(t *testing.T) {
		sys := &fakeSystem{vfs: map[string]int{"0000:00/08.0/00.0": 0}}
		got := serve(t, sys, "functions 0000:00/08.0/00.0 9\nfunctions 0000:00/09.0 1\nfunctions 0000:00/08.0/00.0 -1\n"+
			"functions 0000:00/08.0/00.0\n")
		if want := "@@guest functions 9\n@@guest functions failed\n@@guest usage\n@@guest usage\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if n := sys.vfs["0000:00/08.0/00.0"]; n != 9 {
			t.Errorf("%d are on, want 9", n)
		}
	})
	t.Run("pci reports each function's place, numbers and links, in one line, and says when it cannot", func(t *testing.T) {
		sys := &fakeSystem{pci: []PCIFunction{{"0000:00/1f.0", "aaaa:0001", "060100", "0000:0000", "02", "", ""},
			{"0000:40/01.0/00.0", "bbbb:0002", "030200", "bbbb:0003", "a1", "16.0x8", "32.0x16"}}}
		want := "@@guest pci 0000:00/1f.0=aaaa:0001,060100,0000:0000,02,, " +
			"0000:40/01.0/00.0=bbbb:0002,030200,bbbb:0003,a1,16.0x8,32.0x16\n"
		if got := serve(t, sys, "pci\n"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if got, want := serve(t, &fakeSystem{pciErr: errors.New("x")}, "pci\n"), "@@guest pci unavailable\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("a marker is written at an offset and read back as quoted text", func(t *testing.T) {
		sys := &fakeSystem{media: map[string][]byte{"nvme0n1": []byte("0123456789")}}
		got := serve(t, sys, "diskwrite nvme0n1 4096 marker-1\ndiskread nvme0n1 2 5\n")
		want := "@@guest diskwrote nvme0n1 4096\n" + `@@guest diskread nvme0n1 2 "23456"` + "\n"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if len(sys.wrote) != 1 || sys.wrote[0] != "nvme0n1@4096=marker-1" {
			t.Errorf("wrote %q", sys.wrote)
		}
	})
	t.Run("a failed write or read says so", func(t *testing.T) {
		sys := &fakeSystem{diskErr: errors.New("x")}
		got := serve(t, sys, "diskwrite nvme0n1 0 m\ndiskread nvme9n1 0 1\n")
		if want := "@@guest diskwrote failed\n@@guest diskread failed\n"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("a bad device or number is refused before the system is asked", func(t *testing.T) {
		sys := &fakeSystem{}
		for _, line := range []string{"diskwrite ../etc/x 0 m", "diskwrite sda 0 m", "diskwrite nvme0n1 -1 m",
			"diskwrite nvme0n1 x m", "diskwrite nvme0n1 0", "diskread nvme0n1 0 0", "diskread nvme0n1 0 99999",
			"diskread nvme0n1 0", "diskread /dev/nvme0n1 0 1"} {
			if got := serve(t, sys, line+"\n"); got != "@@guest usage\n" {
				t.Errorf("%q answered %q", line, got)
			}
		}
		if len(sys.wrote) != 0 {
			t.Errorf("wrote %q", sys.wrote)
		}
	})
}

func TestBoots(t *testing.T) {
	sys := &fakeSystem{efi: map[string][]byte{"BootCurrent": {2, 0}, "BootOrder": {0x1a, 0, 2, 0, 3, 0, 9},
		"Boot001A": {1, 0, 0, 0, 2, 0, 'd', 0, 0, 0, 0xab, 0xcd, 'x'}, "Boot0002": {1, 0, 0, 0, 9, 0, 0, 0, 0x12},
		"Boot0003": {1, 0, 0, 0, 2, 0, 'd', 0}}}
	if got, want := serve(t, sys, "boots\nsetboots 0002 001A\n"),
		"@@guest boots 0002=12 001A=abcd 0002=12 0003=\n@@guest setboots 0002 001A\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := sys.efi["BootOrder"]; !bytes.Equal(got, []byte{2, 0, 0x1a, 0}) {
		t.Errorf("wrote % x", got)
	}
	sys.efiErr = errors.New("read-only")
	if got, want := serve(t, sys, "setboots 0002\nsetboots\nsetboots x\n"),
		"@@guest setboots failed\n@@guest usage\n@@guest usage\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := serve(t, &fakeSystem{}, "boots\n"), "@@guest boots unavailable\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRTC(t *testing.T) {
	t.Run("rtc reports the clock in seconds, and setrtc sets it", func(t *testing.T) {
		sys := &fakeSystem{rtc: time.Unix(1700000000, 5)}
		if got, want := serve(t, sys, "rtc\nsetrtc 1900000000\nrtc\n"),
			"@@guest rtc 1700000000\n@@guest setrtc 1900000000\n@@guest rtc 1900000000\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("a clock that cannot be read or set, and a word that is no number, are reported as failed", func(t *testing.T) {
		sys := &fakeSystem{rtcErr: errors.New("x")}
		if got, want := serve(t, sys, "rtc\nsetrtc 5\n"), "@@guest rtc unavailable\n@@guest setrtc failed\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		sys = &fakeSystem{rtc: time.Unix(7, 0)}
		if got, want := serve(t, sys, "setrtc soon\nsetrtc\n"), "@@guest setrtc failed\n@@guest setrtc failed\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if !sys.rtc.Equal(time.Unix(7, 0)) {
			t.Errorf("the clock is %v after the refused sets", sys.rtc)
		}
	})
}

func TestParseUevent(t *testing.T) {
	for _, c := range []struct {
		name, in string
		want     Uevent
	}{
		{"a block device", "add@/devices/pci0000:00/0000:00:1d.0/usb1/1-1/host6/target6:0:0/6:0:0:0/block/sr0\x00ACTION=add\x00" +
			"DEVPATH=/devices/pci0000:00/0000:00:1d.0/usb1/1-1/host6/target6:0:0/6:0:0:0/block/sr0\x00SUBSYSTEM=block\x00" +
			"DEVNAME=sr0\x00DEVTYPE=disk\x00SEQNUM=9\x00",
			Uevent{Action: "add", Subsystem: "block", Devtype: "disk", Devname: "sr0",
				Devpath: "/devices/pci0000:00/0000:00:1d.0/usb1/1-1/host6/target6:0:0/6:0:0:0/block/sr0"}},
		{"an input device", "add@/x\x00ACTION=add\x00SUBSYSTEM=input\x00DEVNAME=input/event3\x00", Uevent{Action: "add",
			Subsystem: "input", Devname: "input/event3"}},
		{"the first of a key wins", "ACTION=add\x00ACTION=remove\x00", Uevent{Action: "add"}},
		{"no keys", "", Uevent{}},
		{"a member with no value or no name", "ACTION\x00=x\x00DEVNAME=\x00", Uevent{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ParseUevent([]byte(c.in)); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func FuzzParseUevent(f *testing.F) {
	f.Add([]byte("add@/x\x00ACTION=add\x00DEVPATH=/y\x00SUBSYSTEM=block\x00DEVNAME=sr0\x00DEVTYPE=disk\x00"))
	f.Add([]byte("ACTION=\x00=\x00\x00DEVNAME"))
	f.Fuzz(func(t *testing.T, b []byte) {
		ev := ParseUevent(b)
		for _, v := range []string{ev.Action, ev.Subsystem, ev.Devtype, ev.Devname, ev.Devpath} {
			if len(v) > len(b) || strings.ContainsRune(v, 0) {
				t.Fatalf("%q reads %+v", b, ev)
			}
		}
	})
}

func TestUSBAndLinkReports(t *testing.T) {
	usb := func(sys, devpath, name, action string) Uevent {
		return Uevent{Action: action, Subsystem: sys, Devtype: "disk", Devname: name, Devpath: devpath}
	}
	const onUSB, elsewhere = "/devices/pci0000:00/0000:00:1d.0/usb1/1-1/host6/block/", "/devices/pci0000:00/0000:00:11.0/nvme/"
	t.Run("a block device on USB is reported as it comes and goes, a CD by its name", func(t *testing.T) {
		var out lockedBuffer
		a := New(&fakeSystem{}, &out)
		for _, ev := range []Uevent{usb("block", onUSB+"sr0", "sr0", "add"), usb("block", onUSB+"sda", "sda", "add"),
			usb("block", onUSB+"sda", "sda", "remove"), usb("block", onUSB+"sr0", "sr0", "remove")} {
			if !a.Block(ev) {
				t.Errorf("%+v was not taken", ev)
			}
		}
		want := "@@guest usb add sr0 cd\n@@guest usb add sda disk\n@@guest usb remove sda disk\n@@guest usb remove sr0 cd\n"
		if out.String() != want {
			t.Errorf("got %q, want %q", out.String(), want)
		}
	})
	t.Run("another device, a partition and another action are none of its business", func(t *testing.T) {
		var out lockedBuffer
		a := New(&fakeSystem{}, &out)
		part := usb("block", onUSB+"sda1", "sda1", "add")
		part.Devtype = "partition"
		for _, ev := range []Uevent{usb("block", elsewhere+"nvme0n1", "nvme0n1", "add"), part,
			usb("block", onUSB+"sda", "sda", "change"), usb("input", onUSB+"sda", "sda", "add")} {
			if a.Block(ev) {
				t.Errorf("%+v was taken", ev)
			}
		}
		if out.String() != "" {
			t.Errorf("reported %q", out.String())
		}
	})
	t.Run("a link is reported by its interface and its carrier", func(t *testing.T) {
		var out lockedBuffer
		a := New(&fakeSystem{}, &out)
		a.Link("eth0", false)
		a.Link("eth0", true)
		if want := "@@guest link eth0 down\n@@guest link eth0 up\n"; out.String() != want {
			t.Errorf("got %q, want %q", out.String(), want)
		}
	})
}
