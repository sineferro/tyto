// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxItems = 64
	maxName  = 64
	// maxStarted is the most units a boot is seen to have started that are kept, to tell one started again.
	maxStarted = 1024
	// maxLine is the most bytes kept of a line of the console; what follows it is passed over.
	maxLine = 1024
)

// Stage is how far a boot got.
type Stage int

// The stages, in the order a boot passes them.
const (
	StageNone    Stage = iota
	StageQEMU          // the emulator did not start
	StageLoader        // U-Boot's banner
	StageKernel        // Linux's first lines
	StageInit          // systemd or init
	StageLogin         // a login prompt
	StageRedfish       // the service root answered
)

var stageNames = [...]string{"none", "qemu", "loader", "kernel", "init", "login", "redfish"}

func (s Stage) String() string { return stageNames[s] }

// Reached is a stage and when, from the start of the firmware, it was first seen.
type Reached struct {
	Stage Stage
	At    time.Duration
}

// Each matches a line's text so far, and what matches a part of a line also matches all of it, so that how the console's
// bytes are cut changes nothing.
var markers = []struct {
	stage Stage
	re    *regexp.Regexp
}{
	{StageLoader, regexp.MustCompile(`U-Boot (SPL )?20[0-9][0-9]\.[0-9][0-9]`)},
	{StageKernel, regexp.MustCompile(`Booting Linux on physical CPU|Linux version [0-9]`)},
	{StageInit, regexp.MustCompile(`systemd\[1\]: |Welcome to |Run /(sbin/)?init as init process`)},
	{StageLogin, regexp.MustCompile(`^([A-Za-z0-9._-]+ )?login: `)},
}

var (
	escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]?`)
	failed  = regexp.MustCompile(`(?:^ *|\[ *FAILED *\] |systemd\[1\]: )Failed to start (.+)$`)
	// A service whose process ends once systemd took it as started is started again by its unit's restart, and systemd
	// says nothing of the end on the console: under load the same end comes before the start is taken, and is a failure.
	started  = regexp.MustCompile(`(?:^\[ *OK *\] |systemd\[1\]: )Started (.+)$`)
	starting = regexp.MustCompile(`(?:^ *|systemd\[1\]: )Starting (.+)$`)
	stopped  = regexp.MustCompile(`(?:^\[ *OK *\] |^ *|systemd\[1\]: )Stopp(?:ed|ing) (.+)$`)
	// systemd greets each boot once, also one whose loader and kernel said nothing the console shows.
	greeting = regexp.MustCompile(`^ *Welcome to `)
	// As the power service and libgpiod's tools say it.
	missing = []*regexp.Regexp{
		regexp.MustCompile(`Failed to find the (\S+) line\b`),
		regexp.MustCompile(`cannot find line '([^']*)'`),
	}
)

// Client is a part on an I2C bus that the console says a driver of the kernel took: the bus's number, the address and the
// driver, as one of drivers or otherDriver.
type Client struct {
	Bus, Addr int
	Driver    string
}

const (
	maxClients  = 256
	otherDriver = "another driver"
)

// drivers are the kernel's drivers of the parts a controller's buses carry that a report names; any other is otherDriver,
// so that no other word of the console reaches it.
var drivers = []string{"adm1275", "at24", "ee1004", "emc2305", "ina2xx", "ina3221", "ipmb-dev", "ir35221", "isl68137",
	"lm25066", "lm75", "ltc2978", "ltc4286", "max31785", "max31790", "max34440", "mp2975", "nct7802", "pca953x", "pca954x",
	"pmbus", "ssif-bmc", "tmp421", "tps53679", "ucd9000", "xdpe12284"}

// bound is the kernel's own prefix of a message of a device, its driver's name and the device's: an I2C part's is its
// bus's number and its address in four digits.
var bound = regexp.MustCompile(`(?:^|\] )([A-Za-z0-9_.-]+) ([0-9]{1,3})-00([0-7][0-9a-f]): `)

// printable is b without escape sequences and what is not printable ASCII.
func printable(b []byte) string {
	b = escapes.ReplaceAll(b, nil)
	out := make([]byte, 0, len(b))
	for _, c := range b {
		switch {
		case c == '\t':
			out = append(out, ' ')
		case c >= 0x20 && c <= 0x7e:
			out = append(out, c)
		}
	}
	return string(out)
}

func cut(s string) string { return s[:min(len(s), maxName)] }

// parser reads a console in pieces of any size, in bounded memory.
type parser struct {
	line                    []byte
	at                      [StageRedfish + 1]time.Duration
	seen                    [StageRedfish + 1]bool
	failed, missing         []string
	moreFailed, moreMissing bool
	// started is the units the boot has started and not stopped, again those of them it started a second time, and
	// startedCut that a start was not kept, so the list may leave a unit out.
	started     map[string]bool
	again       []string
	moreAgain   bool
	startedCut  bool
	clients     []Client
	moreClients bool
	// base is the stage at the end of the last whole line, boot the console's markers seen since the last restart, and
	// inLine those the line so far holds.
	base         Stage
	boot, inLine [StageRedfish + 1]bool
}

func (p *parser) feed(at time.Duration, b []byte) {
	for {
		i := bytes.IndexAny(b, "\r\n")
		if i < 0 && len(p.line) == maxLine {
			return
		}
		piece := b
		if i >= 0 {
			piece = b[:i]
		}
		p.line = append(p.line, piece[:min(len(piece), maxLine-len(p.line))]...)
		var text string
		if i >= 0 || p.looking() {
			text = printable(p.line)
			for _, m := range markers {
				if !p.inLine[m.stage] && (i >= 0 || !p.boot[m.stage]) && m.re.MatchString(text) {
					p.inLine[m.stage] = true
					p.mark(m.stage, at)
				}
			}
		}
		if i < 0 {
			return
		}
		p.names(text)
		if p.restart() {
			clear(p.started)
		}
		p.base, p.boot = p.next()
		p.inLine = [StageRedfish + 1]bool{}
		p.line, b = p.line[:0], b[i+1:]
	}
}

// looking says that a marker unseen since the last restart is still to be looked for in the line so far.
func (p *parser) looking() bool {
	for _, m := range markers {
		if !p.boot[m.stage] && !p.inLine[m.stage] {
			return true
		}
	}
	return false
}

// next is the stage and the markers of the boot once the line so far is taken. A loader or a kernel earlier than the stage
// reached is a restart; the lines of init go on after a login prompt, and are none.
func (p *parser) next() (Stage, [StageRedfish + 1]bool) {
	first := p.first()
	if first == StageNone {
		return p.base, p.boot
	}
	base, boot := p.base, p.boot
	if p.restart() {
		base, boot = StageNone, [StageRedfish + 1]bool{}
	}
	for s := first; s <= StageLogin; s++ {
		if p.inLine[s] {
			boot[s], base = true, max(base, s)
		}
	}
	return base, boot
}

// first is the earliest stage the line so far marks.
func (p *parser) first() Stage {
	for s := StageLoader; s <= StageLogin; s++ {
		if p.inLine[s] {
			return s
		}
	}
	return StageNone
}

// restart says that the line so far is of a boot after a restart.
func (p *parser) restart() bool {
	first := p.first()
	return first != StageNone && first <= StageKernel && first < p.base
}

// end is the stage the console was at when it was last read: the furthest since the last restart.
func (p *parser) end() Stage {
	s, _ := p.next()
	return s
}

func (p *parser) mark(s Stage, at time.Duration) {
	if !p.seen[s] {
		p.seen[s], p.at[s] = true, at
	}
}

// answered takes the service root's answer, the furthest a boot gets.
func (p *parser) answered(at time.Duration) {
	p.mark(StageRedfish, at)
	p.base = max(p.base, StageRedfish)
}

// names takes what a whole line names.
func (p *parser) names(text string) {
	if m := failed.FindStringSubmatch(text); m != nil {
		add(&p.failed, &p.moreFailed, strings.TrimRight(m[1], ". "))
	}
	p.units(text)
	if m := bound.FindStringSubmatch(text); m != nil && m[1] != "i2c" {
		p.client(m[1], m[2], m[3])
	}
	for _, re := range missing {
		if m := re.FindStringSubmatch(text); m != nil {
			add(&p.missing, &p.moreMissing, m[1])
		}
	}
}

// units takes what a line says of a unit's start and stop.
func (p *parser) units(text string) {
	if greeting.MatchString(text) {
		clear(p.started)
		return
	}
	unit := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(text); m != nil {
			return cut(strings.TrimSpace(strings.TrimRight(m[1], ". ")))
		}
		return ""
	}
	if name := unit(started); name != "" {
		switch {
		case p.started == nil:
			p.started = map[string]bool{name: true}
		case len(p.started) < maxStarted || p.started[name]:
			p.started[name] = true
		default:
			p.startedCut = true
		}
	} else if name := unit(starting); name != "" && p.started[name] {
		add(&p.again, &p.moreAgain, name)
	} else if name := unit(stopped); name != "" {
		delete(p.started, name)
	}
}

func (p *parser) client(driver, bus, addr string) {
	n, _ := strconv.Atoi(bus)
	a, _ := strconv.ParseUint(addr, 16, 8)
	c := Client{Bus: n, Addr: int(a), Driver: otherDriver}
	if slices.Contains(drivers, driver) {
		c.Driver = driver
	}
	switch {
	case slices.ContainsFunc(p.clients, func(x Client) bool { return x.Bus == c.Bus && x.Addr == c.Addr }):
	case len(p.clients) == maxClients:
		p.moreClients = true
	default:
		p.clients = append(p.clients, c)
	}
}

func add(list *[]string, more *bool, name string) {
	switch name = cut(strings.TrimSpace(name)); {
	case name == "" || slices.Contains(*list, name):
	case len(*list) == maxItems:
		*more = true
	default:
		*list = append(*list, name)
	}
}

func (p *parser) reached() []Reached {
	var out []Reached
	for s, seen := range p.seen {
		if seen {
			out = append(out, Reached{Stage(s), p.at[s]})
		}
	}
	return out
}
