// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const sec = time.Second

// step is a piece of console text and when it arrived.
type step struct {
	at   time.Duration
	text string
}

const (
	banner  = "\r\nU-Boot 2019.04 (Jan 01 2026 - 00:00:00 +0000)\r\n"
	spl     = "U-Boot SPL 2019.04 (Jan 01 2026 - 00:00:00 +0000)\r\n"
	linux   = "[    0.000000] Booting Linux on physical CPU 0xf00\r\n[    0.000000] Linux version 6.6.0\r\n"
	welcome = "Welcome to \x1b[1mOpenBMC\x1b[0m!\r\n"
	prompt  = "\r\nast2600-default login: "
	panicky = "[    9.000000] Kernel panic - not syncing: No working init found.\r\n"
)

// recorded are consoles as a boot prints them, with the stages each should show.
var recorded = []struct {
	name  string
	steps []step
	want  []Reached
	end   Stage
}{
	{"a full boot", []step{{sec, spl}, {2 * sec, banner}, {5 * sec, linux}, {20 * sec, welcome}, {36 * sec, prompt}},
		[]Reached{{StageLoader, sec}, {StageKernel, 5 * sec}, {StageInit, 20 * sec}, {StageLogin, 36 * sec}}, StageLogin},
	{"stopped at the loader's prompt", []step{{sec, banner}, {2 * sec, "Bad FIT kernel image format!\r\nast# "}},
		[]Reached{{StageLoader, sec}}, StageLoader},
	{"a loader that starts the kernel and says no more", []step{{sec, banner}, {2 * sec, "Starting kernel ...\r\n"}},
		[]Reached{{StageLoader, sec}}, StageLoader},
	{"a kernel panic restarting", []step{{sec, banner}, {5 * sec, linux}, {9 * sec, panicky}, {12 * sec, banner + linux}},
		[]Reached{{StageLoader, sec}, {StageKernel, 5 * sec}}, StageKernel},
	{"a kernel panic that ends at the loader's prompt", []step{{sec, banner}, {5 * sec, linux}, {9 * sec, panicky},
		{12 * sec, banner + "ast# "}}, []Reached{{StageLoader, sec}, {StageKernel, 5 * sec}}, StageLoader},
	{"an init that restarts into the kernel alone", []step{{sec, linux}, {2 * sec, welcome}, {3 * sec, linux}},
		[]Reached{{StageKernel, sec}, {StageInit, 2 * sec}}, StageKernel},
	{"a restart that comes back to the prompt", []step{{sec, banner + prompt + "\r\n"}, {2 * sec, banner}, {3 * sec, prompt}},
		[]Reached{{StageLoader, sec}, {StageLogin, sec}}, StageLogin},
	{"a restart whose first line holds a later marker too", []step{{sec, banner + prompt + "\r\n"},
		{2 * sec, "Linux version 6.6.0 Welcome to x\r\n"}},
		[]Reached{{StageLoader, sec}, {StageKernel, 2 * sec}, {StageInit, 2 * sec}, {StageLogin, sec}}, StageInit},
	{"init's lines after the prompt", []step{{sec, banner}, {2 * sec, prompt}, {3 * sec, "\r\nsystemd[1]: Stopped x.\r\n"}},
		[]Reached{{StageLoader, sec}, {StageInit, 3 * sec}, {StageLogin, 2 * sec}}, StageLogin},
	{"an init that is no systemd", []step{{sec, "[    2.0] Run /sbin/init as init process\r\n"}},
		[]Reached{{StageInit, sec}}, StageInit},
	{"a systemd line of its own", []step{{sec, "[   12.0] systemd[1]: Set hostname.\r\n"}}, []Reached{{StageInit, sec}},
		StageInit},
	{"a marker cut in two", []step{{sec, "U-Bo"}, {2 * sec, "ot 2019.04 (x)\r\n"}}, []Reached{{StageLoader, 2 * sec}},
		StageLoader},
	{"binary noise", []step{{sec, "\x00\xff\x1b[\x1b\x9b\x01login\x00U-Boot\x00Linux\xfe\r\n\r\n\x80\x81"}}, nil,
		StageNone},
	{"text that only mentions a prompt", []step{{sec, "note: last login: today\r\n"}}, nil, StageNone},
}

func TestConsoleStages(t *testing.T) {
	t.Run("T-EMUC-090", func(t *testing.T) {
		for _, c := range recorded {
			t.Run(c.name, func(t *testing.T) {
				var p parser
				for _, s := range c.steps {
					p.feed(s.at, []byte(s.text))
				}
				if got := p.reached(); !slices.Equal(got, c.want) || p.end() != c.end {
					t.Errorf("reached %v and at the end %v, want %v and %v", got, p.end(), c.want, c.end)
				}
			})
		}
		t.Run("a console that never stops keeps nothing past the caps", func(t *testing.T) {
			var p parser
			for i := range 2 * maxItems {
				p.feed(sec, []byte(fmt.Sprintf("Failed to start unit %d.\r\nFailed to find the L%d line\r\n", i, i)))
				p.feed(sec, []byte(strings.Repeat("x", 4000)+"\r\n"+strings.Repeat("y", 4000)))
				p.feed(sec, []byte("\r\n"))
			}
			if len(p.failed) != maxItems || len(p.missing) != maxItems || len(p.line) > maxLine || !p.moreFailed ||
				!p.moreMissing {
				t.Errorf("holds %d units, %d lines, %d bytes of a line", len(p.failed), len(p.missing), len(p.line))
			}
		})
		t.Run("a line that never ends costs nothing once the bytes kept of it are full", func(t *testing.T) {
			var p parser
			piece := []byte(strings.Repeat("U-Boot 2019.04 x", 256))
			p.feed(sec, piece)
			if n := testing.AllocsPerRun(1000, func() { p.feed(sec, piece) }); n != 0 {
				t.Errorf("%v allocations a piece", n)
			}
		})
		t.Run("a line once every stage of the boot is seen is not looked at before it ends", func(t *testing.T) {
			var p parser
			p.feed(sec, []byte(spl+banner+linux+welcome+prompt+"\r\n"))
			if n := testing.AllocsPerRun(maxLine/2, func() { p.feed(sec, []byte("x")) }); n != 0 {
				t.Errorf("%v allocations a byte", n)
			}
		})
		t.Run("a stage is found in a line past the bytes kept of one before it", func(t *testing.T) {
			var p parser
			p.feed(sec, []byte(strings.Repeat("x", 3*maxLine)+"\r\n"+banner))
			if got := p.reached(); len(got) != 1 || got[0].Stage != StageLoader {
				t.Errorf("reached %v", got)
			}
		})
	})
}

func TestConsoleWants(t *testing.T) {
	t.Run("T-EMUC-091", func(t *testing.T) {
		long := strings.Repeat("A", 100)
		for _, c := range []struct {
			name, text      string
			failed, missing []string
		}{
			{"a unit that systemd says failed",
				"[\x1b[0;1;31mFAILED\x1b[0m] Failed to start \x1b[0;1;39mPower Control\x1b[0m.\r\n",
				[]string{"Power Control"}, nil},
			{"a unit of systemd's own log line", "[   40.1] systemd[1]: Failed to start Clear one time boot.\r\n",
				[]string{"Clear one time boot"}, nil},
			{"a unit named twice", "Failed to start A.\r\nFailed to start A.\r\n", []string{"A"}, nil},
			{"a line a service did not find", "Failed to find the POWER_OUT line\r\n", nil, []string{"POWER_OUT"}},
			{"a line a gpio tool did not find", "gpioget: cannot find line 'PS_PWROK'\r\n", nil, []string{"PS_PWROK"}},
			{"a message of no unit", "app: we Failed to start the timer\r\n", nil, nil},
			{"control bytes and high bytes in a name", "Failed to start Bad\x07\x00\x1b]0;\x7f\xc3\xa9Unit.\r\n",
				[]string{"Bad]0;Unit"}, nil},
			{"a long name", "Failed to start " + long + ".\r\nFailed to find the " + long + " line\r\n",
				[]string{long[:64]}, []string{long[:64]}},
			{"a name of nothing that prints", "Failed to start \x01\x02.\r\n", nil, nil},
			{"a name of blanks", "cannot find line '  '\r\n", nil, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				var p parser
				p.feed(sec, []byte(c.text))
				if !slices.Equal(p.failed, c.failed) || !slices.Equal(p.missing, c.missing) {
					t.Errorf("failed %q and missing %q, want %q and %q", p.failed, p.missing, c.failed, c.missing)
				}
			})
		}
		for _, c := range []struct {
			name, text string
			want       []string
		}{
			{"a unit started again once started",
				"[\x1b[0;32m  OK  \x1b[0m] Started \x1b[0;1;39mPower Control\x1b[0m.\r\n" +
					"         Starting \x1b[0;1;39mPower Control\x1b[0m...\r\n", []string{"Power Control"}},
			{"in systemd's own log lines", "[ 9.1] systemd[1]: Started A.\r\n[ 9.5] systemd[1]: Starting A...\r\n",
				[]string{"A"}},
			{"a unit started once", "         Starting A...\r\n[  OK  ] Started A.\r\n", nil},
			{"a unit stopped and started again",
				"[  OK  ] Started A.\r\n         Stopping A...\r\n[  OK  ] Stopped A.\r\n         Starting A...\r\n", nil},
			{"a unit started again in a boot after a restart", linux + "[  OK  ] Started A.\r\n" + banner + linux +
				"         Starting A...\r\n", nil},
			{"a unit started again after systemd greets a boot the console shows no restart of",
				linux + "[  OK  ] Started A.\r\n" + welcome + "         Starting A...\r\n", nil},
			{"a greeting not systemd's", "[  OK  ] Started A.\r\napp: Welcome to A\r\n         Starting A...\r\n",
				[]string{"A"}},
			{"a start no unit's", "app: Started A.\r\n         Starting A...\r\n", nil},
			{"a second start no unit's", "[  OK  ] Started A.\r\napp: Starting A...\r\n", nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				var p parser
				p.feed(sec, []byte(c.text))
				if !slices.Equal(p.again, c.want) {
					t.Errorf("started again %q, want %q", p.again, c.want)
				}
			})
		}
		t.Run("past the units started that are kept, the list is said to be cut, not to have more", func(t *testing.T) {
			var p parser
			for i := range maxStarted {
				p.feed(sec, []byte(fmt.Sprintf("[  OK  ] Started u%d.\r\n", i)))
			}
			p.feed(sec, []byte("         Starting u0...\r\n"))
			if p.moreAgain || p.startedCut || !slices.Equal(p.again, []string{"u0"}) {
				t.Fatalf("started again %q, more %t, cut %t", p.again, p.moreAgain, p.startedCut)
			}
			p.feed(sec, []byte("[  OK  ] Started past.\r\n         Starting past...\r\n"))
			if p.moreAgain || !p.startedCut || !slices.Equal(p.again, []string{"u0"}) {
				t.Errorf("past those kept: started again %q, more %t, cut %t", p.again, p.moreAgain, p.startedCut)
			}
		})
		t.Run("at most 64 of each, and said", func(t *testing.T) {
			var p parser
			for i := range maxItems + 1 {
				if p.moreFailed || p.moreMissing {
					t.Fatalf("more were said to be left out at %d", i)
				}
				p.feed(sec, []byte(fmt.Sprintf("Failed to start u%d.\r\nFailed to find the l%d line\r\n", i, i)))
				p.feed(sec, []byte(fmt.Sprintf("[  OK  ] Started s%d.\r\n         Starting s%d...\r\n", i, i)))
			}
			if len(p.failed) != maxItems || len(p.missing) != maxItems || len(p.again) != maxItems || !p.moreFailed ||
				!p.moreMissing || !p.moreAgain {
				t.Errorf("%d units and %d lines", len(p.failed), len(p.missing))
			}
		})
	})
}

func FuzzConsole(f *testing.F) {
	for _, c := range recorded {
		var all strings.Builder
		for _, s := range c.steps {
			all.WriteString(s.text)
		}
		f.Add([]byte(all.String()), 7)
	}
	f.Add([]byte("Failed to start x.\nFailed to find the y line\ngpioget: cannot find line 'z'\n"), 1)
	f.Add([]byte("[  OK  ] Started x.\n  Stopping x...\n[  OK  ] Started y.\n  Starting y...\n"), 2)
	f.Add([]byte("[ 3.0] pca953x 0-0041: x\nvendorchip 12-0011: y\ni2c 3-0020: z\n"), 3)
	f.Fuzz(func(t *testing.T, text []byte, chunk int) {
		var whole, parts parser
		whole.feed(sec, text)
		n := max(1, chunk%97)
		for b := text; len(b) > 0; b = b[min(n, len(b)):] {
			parts.feed(sec, b[:min(n, len(b))])
		}
		if !slices.Equal(whole.failed, parts.failed) || !slices.Equal(whole.missing, parts.missing) ||
			!slices.Equal(whole.again, parts.again) ||
			!slices.Equal(whole.reached(), parts.reached()) || whole.end() != parts.end() ||
			!slices.Equal(whole.clients, parts.clients) {
			t.Fatalf("the chunking changes what is read")
		}
		for _, name := range slices.Concat(whole.failed, whole.missing, whole.again) {
			unprintable := func(r rune) bool { return r < 0x20 || r > 0x7e }
			if name == "" || len(name) > maxName || strings.ContainsFunc(name, unprintable) {
				t.Fatalf("a name of %d bytes outside the bounds", len(name))
			}
		}
		for _, c := range whole.clients {
			if !slices.Contains(drivers, c.Driver) && c.Driver != otherDriver || c.Addr > 0x7f {
				t.Fatalf("a part outside the vocabulary or the bus's addresses")
			}
		}
		if len(whole.failed) > maxItems || len(whole.missing) > maxItems || len(whole.again) > maxItems ||
			len(whole.started) > maxStarted || len(whole.line) > maxLine || len(whole.clients) > maxClients {
			t.Fatal("past the caps")
		}
	})
}

func TestConsoleDrivers(t *testing.T) {
	t.Run("T-EMUC-181", func(t *testing.T) {
		for _, c := range []struct {
			name, text string
			want       []Client
		}{
			{"a driver's message of its part", "at24 4-0050: supply vcc not found, using dummy regulator\r\n",
				[]Client{{4, 0x50, "at24"}}},
			{"after the kernel's time stamp", "[    3.250000] pca953x 0-0041: failed writing register\r\n",
				[]Client{{0, 0x41, "pca953x"}}},
			{"a driver outside the list is named by a fixed word", "[    4.0] vendorchip 12-0011: probe failed\r\n",
				[]Client{{12, 0x11, otherDriver}}},
			{"the bus's own word is no driver", "[    2.0] i2c 3-0020: Fixed dependency cycle(s)\r\n", nil},
			{"a message of the bus itself", "i2c i2c-4: new_device: Instantiated device 24c02 at 0x50\r\n", nil},
			{"the first driver of a part is kept", "lm75 8-0048: hwmon0\r\ntmp421 8-0048: x\r\n",
				[]Client{{8, 0x48, "lm75"}}},
			{"an address past the bus's seven bits", "at24 4-0090: x\r\nat24 4-00f0: x\r\n", nil},
			{"a name in a longer word", "xat24 4-0050: x\r\n", []Client{{4, 0x50, otherDriver}}},
		} {
			t.Run(c.name, func(t *testing.T) {
				var p parser
				p.feed(sec, []byte(c.text))
				if !slices.Equal(p.clients, c.want) {
					t.Errorf("clients %v, want %v", p.clients, c.want)
				}
			})
		}
		t.Run("at most 256 parts, and said", func(t *testing.T) {
			var p parser
			for bus := range 3 {
				for addr := 0x08; addr < 0x08+100; addr++ {
					p.feed(sec, []byte(fmt.Sprintf("at24 %d-%04x: x\r\n", bus, addr)))
				}
			}
			if len(p.clients) != maxClients || !p.moreClients {
				t.Errorf("%d parts, more %t", len(p.clients), p.moreClients)
			}
		})
	})
}
