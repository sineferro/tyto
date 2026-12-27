// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// journey is a recording of a guest that is given a medium, boots, resets and turns itself off, with what a run holds that
// differs from one run to the next: a time, a name, a count.
const journey = `{"qemu":"11.1.3","guest":"made up"}
{"from":{"QMP":{"capabilities":["oob"],"version":{"package":"","qemu":{"major":11,"micro":3,"minor":1}}}}}
{"to":{"execute":"qmp_capabilities"}}
{"from":{"return":{}}}
{"to":{"execute":"blockdev-change-medium","arguments":{"id":"cd0","filename":"a.iso"}}}
{"from":{"return":{}}}
{"from":{"data":{"offset":7776000,"qom-path":"/machine/rtc"},"event":"RTC_CHANGE"}}
{"console":"@@guest ready 3ed47b81\n"}
{"from":{"event":"RESUME"}}
{"console":"@@guest button poweroff\n"}
{"from":{"data":{"guest":true,"reason":"guest-reset"},"event":"RESET"}}
{"from":{"data":{"guest":true,"reason":"guest-shutdown"},"event":"SHUTDOWN"}}
{"console":"@@guest poweroff\n"}
`

// Lines of journey, by their number in the text: the head is 0 and step i is line i+1.
const (
	lnArgs, lnReply, lnRTC, lnReady, lnResume = 4, 5, 6, 7, 8
	lnLink, lnReset, lnShutdown, lnOff        = 9, 10, 11, 12
)

func recorded(t *testing.T, text string) *Recording {
	t.Helper()
	rec, err := ReadRecording(strings.NewReader(text))
	if err != nil {
		t.Fatalf("the recording under test does not read: %v", err)
	}
	return rec
}

// withLines is journey with edit made of its lines.
func withLines(edit func(lines []string) []string) string {
	lines := strings.SplitAfter(strings.TrimSuffix(journey, "\n"), "\n")
	for i := range lines[:len(lines)-1] {
		lines[i] = strings.TrimSuffix(lines[i], "\n") + "\n"
	}
	lines[len(lines)-1] += "\n"
	return strings.Join(edit(slices.Clone(lines)), "")
}

func committed(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "machine", "vm", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A journey's run is held to its recording by what the code relies on, so that a run on another day is the same and a run
// that went another way is not.
func TestDiffer(t *testing.T) {
	t.Run("a recording is held to what the code relies on", func(t *testing.T) {
		t.Run("a recording equals itself", func(t *testing.T) {
			for name, text := range map[string]string{"journey": journey, "made up": MadeUp, "boot": committed(t, "boot.rec"),
				"nmi": committed(t, "nmi.rec"), "hang": committed(t, "hang.rec"), "level": committed(t, "level.rec"),
				"media": committed(t, "media.rec")} {
				if err := Differ(recorded(t, text), recorded(t, text)); err != nil {
					t.Errorf("%s differs from itself: %v", name, err)
				}
			}
		})
		t.Run("one whose times, names, counts and noise differ is the same run", func(t *testing.T) {
			noisy := withLines(func(l []string) []string {
				l[lnRTC] = `{"from":{"data":{"offset":7776007,"qom-path":"/machine/other/rtc"},"event":"RTC_CHANGE"}}` + "\n"
				l[lnReady] = `{"console":"@@guest ready 9c2a11f0\n"}` + "\n"
				l = slices.Insert(l, lnLink+1, l[lnLink], l[lnLink], `{"console":"a line of the guest's own\n"}`+"\n",
					`{"typed":"nmi\n"}`+"\n")
				return slices.Insert(l, lnRTC+1, l[lnRTC], l[lnRTC])
			})
			if err := Differ(recorded(t, journey), recorded(t, noisy)); err != nil {
				t.Errorf("a run that differs only in what a run does not keep to differs: %v", err)
			}
			if err := Differ(recorded(t, noisy), recorded(t, journey)); err != nil {
				t.Errorf("and the other way about: %v", err)
			}
			nmi := committed(t, "nmi.rec")
			timed := strings.NewReplacer(`"offset":-1`, `"offset":3`, "@@guest nmi 1", "@@guest nmi 2").Replace(nmi)
			if timed == nmi {
				t.Fatal("the committed recording holds nothing to vary")
			}
			if err := Differ(recorded(t, nmi), recorded(t, timed)); err != nil {
				t.Errorf("the committed recording, with its times and counts changed: %v", err)
			}
		})
		// The RTC's jitter, a card's filter changes, the guest's carrier and USB reports, one a reset cut short, and the pause
		// after a shutdown come as the guest's timing has them.
		t.Run("what the guest's timing makes of a run is no part of it, and a set of the clock is", func(t *testing.T) {
			drift := `{"from":{"data":{"offset":-2,"qom-path":"/machine/rtc"},"event":"RTC_CHANGE"}}` + "\n"
			filter := `{"from":{"data":{"name":"nic0","path":"/machine/peripheral/nic0"},"event":"NIC_RX_FILTER_CHANGED"}}` + "\n"
			noisy := withLines(func(l []string) []string {
				l = slices.Insert(l, lnReady+1, filter, drift, filter)
				return slices.Insert(l, lnArgs, drift)
			})
			if err := Differ(recorded(t, journey), recorded(t, noisy)); err != nil {
				t.Errorf("noise that a run adds differs: %v", err)
			}
			if err := Differ(recorded(t, noisy), recorded(t, journey)); err != nil {
				t.Errorf("and noise that a run leaves out: %v", err)
			}
			link := `{"console":"@@guest link eth0 up\n"}` + "\n"
			carrier := withLines(func(l []string) []string { return slices.Insert(l, lnReply, link, link) })
			if err := Differ(recorded(t, journey), recorded(t, carrier)); err != nil {
				t.Errorf("the guest's reports of a carrier differ: %v", err)
			}
			usb := `{"console":"@@guest usb add sdb disk\n"}` + "\n"
			plugged := withLines(func(l []string) []string { return slices.Insert(l, lnReply, usb) })
			if err := Differ(recorded(t, journey), recorded(t, plugged)); err != nil {
				t.Errorf("the guest's reports of a USB device differ: %v", err)
			}
			cut := withLines(func(l []string) []string {
				return slices.Insert(l, lnResume, `{"console":"@@guest lin\u001b[2JBdsDxe: loading\n"}`+"\n")
			})
			if err := Differ(recorded(t, journey), recorded(t, cut)); err != nil {
				t.Errorf("a report that a reset cut short differs: %v", err)
			}
			paused := withLines(func(l []string) []string {
				return slices.Insert(l, lnShutdown+1, `{"from":{"event":"STOP"}}`+"\n")
			})
			if err := Differ(recorded(t, journey), recorded(t, paused)); err != nil {
				t.Errorf("the program's pause after the guest's shutdown differs: %v", err)
			}
			unset := withLines(func(l []string) []string { return slices.Delete(l, lnRTC, lnRTC+1) })
			if err := Differ(recorded(t, journey), recorded(t, unset)); !errors.Is(err, ErrDiffer) {
				t.Errorf("a run whose guest never set its clock: got %v, want a difference", err)
			}
		})
		t.Run("the guest's report of a clock set and the event of it are the same in either order", func(t *testing.T) {
			ack := `{"console":"@@guest setrtc 0\n"}` + "\n"
			before := withLines(func(l []string) []string { return slices.Insert(l, lnRTC, ack) })
			after := withLines(func(l []string) []string { return slices.Insert(l, lnRTC+1, ack) })
			if err := Differ(recorded(t, before), recorded(t, after)); err != nil {
				t.Errorf("the order of the report and the event differs: %v", err)
			}
			if err := Differ(recorded(t, journey), recorded(t, after)); err == nil {
				t.Error("a report of a clock set that the other run does not have is no difference")
			}
		})
		t.Run("a command's reply and the events of the command under way are the same in either order", func(t *testing.T) {
			event := `{"from":{"data":{"device":"usb1","path":"/machine/peripheral/usb1"},"event":"DEVICE_DELETED"}}` + "\n"
			at := func(i int) *Recording {
				return recorded(t, withLines(func(l []string) []string { return slices.Insert(l, i, event) }))
			}
			if err := Differ(at(lnReply+1), at(lnReply)); err != nil {
				t.Errorf("an event before the reply of its command differs from one after it: %v", err)
			}
			if err := Differ(at(lnReply+1), at(lnArgs)); !errors.Is(err, ErrDiffer) {
				t.Errorf("an event before the command itself is no difference: %v", err)
			}
		})
		differs := func(t *testing.T, text, want string) {
			t.Helper()
			err := Differ(recorded(t, journey), recorded(t, text))
			if !errors.Is(err, ErrDiffer) || err.Error() != want {
				t.Errorf("got %v, want %q", err, want)
			}
		}
		t.Run("a run cut short differs, at the step it ended", func(t *testing.T) {
			cut := withLines(func(l []string) []string { return l[:lnShutdown] })
			differs(t, cut, "recording differs: step 10: short")
		})
		t.Run("two events swapped differ", func(t *testing.T) {
			swapped := withLines(func(l []string) []string {
				l[lnReset], l[lnShutdown] = l[lnShutdown], l[lnReset]
				return l
			})
			differs(t, swapped, "recording differs: step 9: event")
		})
		t.Run("a reply left out differs", func(t *testing.T) {
			differs(t, withLines(func(l []string) []string { return slices.Delete(l, lnReply, lnReply+1) }),
				"recording differs: step 4: reply")
		})
		t.Run("a reply that is an error in place of a return differs", func(t *testing.T) {
			failed := withLines(func(l []string) []string {
				l[lnReply] = `{"from":{"error":{"class":"GenericError","desc":"no"}}}` + "\n"
				return l
			})
			differs(t, failed, "recording differs: step 4: reply")
		})
		t.Run("a command's argument changed differs, and so does one left out", func(t *testing.T) {
			differs(t, withLines(func(l []string) []string {
				l[lnArgs] = strings.Replace(l[lnArgs], "a.iso", "b.iso", 1)
				return l
			}), "recording differs: step 3: command")
			differs(t, withLines(func(l []string) []string { return slices.Delete(l, lnArgs, lnArgs+1) }),
				"recording differs: step 3: command")
		})
		t.Run("a path that a command names is held to its file, and not to the directory of the run", func(t *testing.T) {
			at := func(dir string) string {
				return withLines(func(l []string) []string {
					add := `{"to":{"execute":"blockdev-add","arguments":{"file":{"filename":"` + dir + `/media1.img"}}}}`
					l[lnArgs] = add + "\n"
					return l
				})
			}
			if err := Differ(recorded(t, at("/tmp/run-1/node-1")), recorded(t, at("/var/run-2/node-1"))); err != nil {
				t.Errorf("the same file in another directory differs: %v", err)
			}
			other := strings.Replace(at("/tmp/run-1"), "media1", "media2", 1)
			if err := Differ(recorded(t, at("/tmp/run-1")), recorded(t, other)); err == nil {
				t.Error("another file in the same directory is the same")
			}
		})
		t.Run("another command differs", func(t *testing.T) {
			differs(t, withLines(func(l []string) []string {
				l[lnArgs] = `{"to":{"execute":"system_reset"}}` + "\n"
				return l
			}), "recording differs: step 3: command")
		})
		t.Run("an event of another name, or with another reason, differs", func(t *testing.T) {
			differs(t, withLines(func(l []string) []string {
				l[lnResume] = `{"from":{"event":"STOP"}}` + "\n"
				return l
			}), "recording differs: step 7: event")
			differs(t, withLines(func(l []string) []string {
				l[lnShutdown] = strings.Replace(l[lnShutdown], "guest-shutdown", "host-qmp-quit", 1)
				return l
			}), "recording differs: step 10: event")
			differs(t, withLines(func(l []string) []string {
				l[lnShutdown] = strings.Replace(l[lnShutdown], `"guest":true`, `"guest":false`, 1)
				return l
			}), "recording differs: step 10: event")
		})
		t.Run("a device deleted is held to its id, so that two deleted at once are two steps", func(t *testing.T) {
			deleted := func(ids ...string) string {
				return withLines(func(l []string) []string {
					for _, id := range slices.Backward(ids) {
						l = slices.Insert(l, lnShutdown, `{"from":{"data":{"device":"`+id+`","path":"/machine/peripheral/`+id+
							`"},"event":"DEVICE_DELETED"}}`+"\n")
					}
					return l
				})
			}
			for _, c := range []struct{ want, got []string }{{[]string{"cd1", "usb1"}, []string{"usb1"}},
				{[]string{"usb1"}, []string{"cd1"}}} {
				if err := Differ(recorded(t, deleted(c.want...)), recorded(t, deleted(c.got...))); !errors.Is(err, ErrDiffer) {
					t.Errorf("%v deleted against %v: got %v, want a difference", c.got, c.want, err)
				}
			}
			if err := Differ(recorded(t, deleted("cd1", "usb1")), recorded(t, deleted("cd1", "usb1", "usb1"))); err != nil {
				t.Errorf("a deletion told again at once differs: %v", err)
			}
		})
		t.Run("a guest that reports another kind of thing differs, and so does one that reports one more", func(t *testing.T) {
			differs(t, withLines(func(l []string) []string {
				l[lnLink] = `{"console":"@@guest nmi 0\n"}` + "\n"
				return l
			}), "recording differs: step 8: console")
			more := withLines(func(l []string) []string {
				return slices.Insert(l, lnOff+1, `{"console":"@@guest button\n"}`+"\n")
			})
			differs(t, more, "recording differs: step 12: long")
		})
		t.Run("the firmware's start of a boot is a report of its own", func(t *testing.T) {
			boot := `{"console":"BdsDxe: starting Boot0001 \"disk\" from PciRoot(0x0)\n"}` + "\n"
			with := withLines(func(l []string) []string {
				l[lnReady] = boot
				return l
			})
			if err := Differ(recorded(t, with), recorded(t, with)); err != nil {
				t.Fatal(err)
			}
			differs(t, with, "recording differs: step 6: console")
		})
		t.Run("another guest differs", func(t *testing.T) {
			differs(t, strings.Replace(journey, `"guest":"made up"`, `"guest":"another"`, 1), "recording differs: guest")
		})
		t.Run("another release of the program alone does not differ", func(t *testing.T) {
			other := strings.Replace(journey, `"qemu":"11.1.3"`, `"qemu":"11.1.4"`, 1)
			if other == journey {
				t.Fatal("the journey names no such release")
			}
			if err := Differ(recorded(t, journey), recorded(t, other)); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("a committed recording with a command left out differs", func(t *testing.T) {
			nmi := committed(t, "nmi.rec")
			cut := strings.Replace(nmi, `{"to":{"execute":"inject-nmi"}}`+"\n", "", 1)
			if cut == nmi {
				t.Fatal("the committed recording holds no such command")
			}
			if err := Differ(recorded(t, nmi), recorded(t, cut)); !errors.Is(err, ErrDiffer) {
				t.Errorf("got %v, want a difference", err)
			}
		})
		t.Run("an error never quotes what the steps held", func(t *testing.T) {
			secret := withLines(func(l []string) []string {
				l[lnArgs] = strings.Replace(l[lnArgs], "a.iso", "PLANTED-ARGUMENT", 1)
				return l
			})
			if err := Differ(recorded(t, journey), recorded(t, secret)); err == nil || strings.Contains(err.Error(), "PLANTED") {
				t.Errorf("got %v", err)
			}
		})
	})
}
