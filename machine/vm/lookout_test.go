// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

const (
	nvme  = `PciRoot(0x0)/Pci(0x11,0x0)/NVMe(0x1,00-00-00-00-00-00-00-00)`
	shell = `Fv(7CB8BDC9-F8EB-4F34-AAEA-3EE4AF6516A1)/FvFile(7C04A583-9E3E-4F1C-AD65-E05268D0B4D1)`
	menu  = `Fv(7CB8BDC9-F8EB-4F34-AAEA-3EE4AF6516A1)/FvFile(462CAA21-7614-4503-836E-8AB6F4662331)`
	pxe   = `PciRoot(0x0)/Pci(0x2,0x0)/MAC(525400123456,0x1)/IPv4(0.0.0.0,TCP,DHCP,0.0.0.0,0.0.0.0,0.0.0.0)`
	virt  = `PciRoot(0x0)/Pci(0x3,0x0)`
	wipe  = "\x1b[2J\x1b[01;01H\x1b[=3h\x1b[2J\x1b[01;01H"
)

func starting(n, name, path string) string {
	return `BdsDxe: starting Boot` + n + ` "` + name + `" from ` + path + "\r\n"
}

func failed(what, n, name, path string) string {
	return `BdsDxe: failed to ` + what + ` Boot` + n + ` "` + name + `" from ` + path + ": Not Found\r\n"
}

func loading(n, name, path string) string {
	return `BdsDxe: loading Boot` + n + ` "` + name + `" from ` + path + "\r\n"
}

const none = "BdsDxe: No bootable option or device was found.\r\n"

// A pattern of chunk sizes that goes round the text; 0 is the whole of it.
var chunkings = [][]int{{0}, {1}, {2, 3}, {7}, {64, 1}}

func chunked(text string, sizes []int) []string {
	if sizes[0] == 0 {
		return []string{text}
	}
	var out []string
	for i := 0; text != ""; i++ {
		n := min(sizes[i%len(sizes)], len(text))
		out, text = append(out, text[:n]), text[n:]
	}
	return out
}

func found(l *lookout, chunks []string) (got []finding) {
	for _, c := range chunks {
		l.feed([]byte(c), func(f finding) { got = append(got, f) })
	}
	return got
}

// The console text of a firmware, whole and in pieces of every size, says where its boot got, by where the paths lead and never
// by the names. Nothing to boot is said once, and after a handover no more is until the lookout is armed again or the entry it
// started has failed.
func TestLookoutFindings(t *testing.T) {
	longest := starting("0001", strings.Repeat("n", maxLine-len(starting("0001", "", nvme))+2), nvme)[:maxLine] + "\n"
	t.Run("T-HOST-032", func(t *testing.T) {
		for _, c := range []struct {
			name string
			text string
			want []finding
		}{
			{"a handover to a disk", wipe + loading("0001", "Disk 1", nvme) + starting("0001", "Disk 1", nvme),
				[]finding{handover}},
			{"a handover to a disk with no partition", starting("0001", "Disk 1", virt), []finding{handover}},
			{"a handover to the network", starting("0002", "Net 1", pxe), []finding{handover}},
			{"a handover of lines ending in a line feed alone", strings.ReplaceAll(starting("0001", "Disk", nvme), "\r", ""),
				[]finding{handover}},
			{"a handover to the shell", wipe + loading("0001", "Shell", shell) + starting("0001", "Shell", shell),
				[]finding{nothing}},
			{"a shell by the case of its file", starting("0001", "Shell", strings.Replace(shell, "7C04A583", "7c04a583", 1)),
				[]finding{nothing}},
			{"a handover to setup", starting("0001", "Setup", menu), nil},
			{"a handover to setup, then to a disk the menu chose",
				starting("0001", "Setup", menu) + starting("0002", "Disk", nvme), []finding{handover}},
			{"an entry that failed to load, then a good one",
				loading("0001", "Net 1", pxe) + failed("load", "0001", "Net 1", pxe) + starting("0002", "Disk", nvme),
				[]finding{handover}},
			{"an entry that failed to start, and the shell after it",
				starting("0001", "Setup", menu) + failed("start", "0001", "Setup", menu) + starting("0002", "Shell", shell),
				[]finding{nothing}},
			{"a start of the shell that fails, then a disk",
				starting("0001", "Shell", shell) + failed("start", "0001", "Shell", shell) + starting("0002", "Disk", nvme),
				[]finding{nothing, handover}},
			{"a failure of another entry arms nothing",
				starting("0001", "Disk", nvme) + failed("start", "0002", "Net 1", pxe) + starting("0003", "Shell", shell),
				[]finding{handover}},
			{"a failure to load arms nothing",
				starting("0001", "Disk", nvme) + failed("load", "0001", "Disk", nvme) + starting("0002", "Shell", shell),
				[]finding{handover}},
			{"nothing to boot", wipe + none, []finding{nothing}},
			{"the guest's handover line after the first", starting("0001", "Disk", nvme) + starting("0001", "Disk", nvme) +
				starting("0002", "Shell", shell) + none, []finding{handover}},
			{"a disk that a person picks in the shell", starting("0001", "Shell", shell) + starting("0002", "Disk", nvme) +
				starting("0003", "Disk 2", nvme), []finding{nothing, handover}},
			{"a disk that a person picks once nothing was found", none + starting("0001", "Setup", menu) +
				starting("0002", "Disk", nvme), []finding{nothing, handover}},
			{"nothing to boot, and the shell after it, is said once", none + starting("0001", "Shell", shell) + none,
				[]finding{nothing}},
			{"a disk named as the shell", starting("0001", "EFI Internal Shell", nvme), []finding{handover}},
			{"a shell named as a disk", starting("0001", "Disk 1", shell), []finding{nothing}},
			{"a name that holds a path", starting("0001", `Disk" from `+shell+` "`, nvme), []finding{handover}},
			{"escape codes in the middle of a line",
				"BdsDxe: sta\x1b[1;32mrting Boot0001 \"Disk\" f\x1b]0;title\x07rom " + nvme + "\r\n", []finding{handover}},
			{"an escape closed by a string terminator", "\x1b]0;title\x1b\\BdsDxe: starting Boot0001 \"D\" from " + nvme + "\n",
				[]finding{handover}},
			{"an escape with an intermediate byte", "\x1b(BBdsDxe: starting Boot0001 \"D\" from " + nvme + "\n",
				[]finding{handover}},
			{"an escape left open by a line feed", "\x1b\n" + starting("0001", "D", nvme), []finding{handover}},
			{"a sequence that never ends", "\x1b[" + strings.Repeat("9", 500) + starting("0001", "D", nvme), []finding{handover}},
			{"a string that never ends", "\x1b]" + strings.Repeat("x", 500) + "\n" + starting("0001", "D", nvme),
				[]finding{handover}},
			{"control characters inside the line", "BdsDxe: sta\x00rt\x08ing Boot0001 \"D\" from " + nvme + "\n",
				[]finding{handover}},
			{"a line that is too long, then a good one",
				starting("0001", strings.Repeat("n", 3000), nvme) + starting("0002", "Disk", nvme), []finding{handover}},
			{"a line that is too long and has no end", starting("0001", strings.Repeat("n", 3000), nvme), nil},
			{"a line the text before it is too long for", strings.Repeat("x", 3000) + "BdsDxe: " + none, nil},
			{"a line of the longest size", longest, []finding{handover}},
			{"a start with no path", "BdsDxe: starting Boot0001 \"D\" from \n", nil},
			{"a start with no from", "BdsDxe: starting Boot0001 \"D\"\n", nil},
			{"a start of no entry", "BdsDxe: starting BootXYZ1 \"D\" from " + nvme + "\n", nil},
			{"a start whose entry is cut short", "BdsDxe: starting Boot00", nil},
			{"a line with no end", "BdsDxe: starting Boot0001 \"D\" from " + nvme, nil},
			{"text of no firmware", "starting Boot0001 \"D\" from " + nvme + "\nBdsDxe starting\n", nil},
			{"nothing", "", nil},
		} {
			for _, sizes := range chunkings {
				t.Run(c.name, func(t *testing.T) {
					l := &lookout{}
					l.arm()
					if got := found(l, chunked(c.text, sizes)); !slices.Equal(got, c.want) {
						t.Errorf("in pieces of %v: found %v, want %v", sizes, got, c.want)
					}
				})
			}
		}
	})
	t.Run("a guest that was given a kernel", func(t *testing.T) {
		banner := "UEFI firmware (version 1 built at 12:00:00 on Jan  1 2026)\r\n"
		for _, c := range []struct {
			name string
			text string
			want []finding
		}{
			{"a kernel that starts", banner + wipe + "EFI stub: Booting Linux Kernel...\r\n", []finding{handover}},
			{"what the firmware says before is no kernel's", banner + wipe, nil},
			{"nor is a line after a colour", "\x1b[0m" + banner, nil},
			{"nor is an empty line", wipe + " \r\n\r\n", nil},
			{"a firmware that goes to its menu", banner + wipe + loading("0000", "Menu", menu) + starting("0000", "Menu", menu),
				[]finding{refusal}},
			{"a firmware that goes to a disk", wipe + loading("0001", "Disk", nvme) + starting("0001", "Disk", nvme),
				[]finding{refusal}},
			{"a firmware that has nothing to boot", wipe + none, []finding{refusal}},
			{"a kernel that crashes at once on x86-64", wipe +
				"!!!! X64 Exception Type - 06(#UD - Invalid Opcode)  CPU Apic ID - 00000000 !!!!\r\nRIP  - 0\r\n",
				[]finding{refusal}},
			{"a kernel that crashes at once on Arm", banner + wipe + "\r\n\r\nSynchronous Exception at 0x0000000041D0FA70\r\n",
				[]finding{refusal}},
			{"a guest that writes a firmware's words later", wipe + "a kernel\r\n" + loading("0001", "Disk", nvme) +
				starting("0001", "Disk", nvme) + none, []finding{handover}},
		} {
			for _, sizes := range chunkings {
				t.Run(c.name, func(t *testing.T) {
					l := &lookout{kernel: true}
					l.arm()
					if got := found(l, chunked(c.text, sizes)); !slices.Equal(got, c.want) {
						t.Errorf("in pieces of %v: found %v, want %v", sizes, got, c.want)
					}
				})
			}
		}
	})
	t.Run("a lookout that was not armed finds nothing", func(t *testing.T) {
		if got := found(&lookout{}, []string{starting("0001", "Disk", nvme) + none}); got != nil {
			t.Errorf("found %v", got)
		}
	})
	t.Run("arming forgets the line in hand and looks again", func(t *testing.T) {
		l := &lookout{}
		l.arm()
		found(l, []string{"BdsDxe: starting Boot0001 \"D\" fr"})
		l.arm()
		if got := found(l, []string{"om " + nvme + "\n"}); got != nil {
			t.Errorf("the rest of a line from before the arming found %v", got)
		}
		found(l, []string{starting("0001", "Disk", nvme)})
		l.arm()
		if got := found(l, []string{starting("0002", "Disk", nvme)}); !slices.Equal(got, []finding{handover}) {
			t.Errorf("after the arming found %v", got)
		}
	})
	t.Run("what it holds is bounded", func(t *testing.T) {
		l := &lookout{}
		l.arm()
		for range 50 {
			found(l, []string{strings.Repeat("a", 997), "\x1b[" + strings.Repeat("1", 100), "\x1b]" + strings.Repeat("2", 1000)})
			if len(l.line) > maxLine {
				t.Fatalf("the lookout holds a line of %d bytes", len(l.line))
			}
		}
	})
}

func FuzzLookout(f *testing.F) {
	for _, s := range []string{wipe + starting("0001", "Disk", nvme), starting("0001", "Shell", shell) + none,
		starting("0001", "Setup", menu) + failed("start", "0001", "Setup", menu) + starting("0002", "Disk", pxe),
		"\x1b]0;t\x07BdsDxe: starting Boot0001 \"D\" from " + virt + "\n", "\x1b[" + strings.Repeat("1", 100),
		"BdsDxe: " + none} {
		f.Add([]byte(s), uint8(3))
	}
	f.Fuzz(func(t *testing.T, b []byte, size uint8) {
		whole := &lookout{}
		whole.arm()
		var want []finding
		whole.feed(b, func(f finding) { want = append(want, f) })
		l := &lookout{}
		l.arm()
		var got []finding
		for rest := b; len(rest) > 0; {
			n := min(int(size)%17+1, len(rest))
			l.feed(rest[:n], func(f finding) { got = append(got, f) })
			if len(l.line) > maxLine || cap(l.line) > 2*maxLine+8 {
				t.Fatalf("the lookout holds %d bytes", len(l.line))
			}
			rest = rest[n:]
		}
		if !slices.Equal(got, want) {
			t.Fatalf("whole it found %v, in pieces of %d %v", want, int(size)%17+1, got)
		}
		// The lookout only drops bytes, escapes and controls among them, so the firmware's prefix may be split by them.
		if !holdsInOrder(b, "BdsDxe: ") && len(want) > 0 {
			t.Fatalf("found %v in text that names no firmware", want)
		}
	})
}

// holdsInOrder says whether the bytes of s appear in b in order, with any others between them.
func holdsInOrder(b []byte, s string) bool {
	for i := 0; i < len(s); i++ {
		at := bytes.IndexByte(b, s[i])
		if at < 0 {
			return false
		}
		b = b[at+1:]
	}
	return true
}
