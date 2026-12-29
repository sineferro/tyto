// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/platform"
)

// Report is what a probe saw.
type Report struct {
	reached                 []Reached // in the order of the stages
	end                     Stage     // the stage at the end, since the last restart
	wrote                   bool      // the console wrote something, so that silent says how long ago
	silent                  time.Duration
	stopped                 string   // why the run ended, or why it did not start
	Interrupted             bool     // a signal ended the run
	restarts                int      // resets the firmware made of itself
	failed, missing         []string // units that failed to start, and GPIO lines not found
	moreFailed, moreMissing bool
	startedAgain            []string // units started a second time with no stop between
	moreStartedAgain        bool
	startedCut              bool         // more units were started than are kept, so the list may leave some out
	named                   []Controller // the controllers of lines the image's device trees name lines of
	moreNamed               bool
	watched                 []string             // the main controller's pins the firmware has as inputs that interrupt
	watchedUnknown          string               // why those are not known
	hostPorts               [len(snoopOn)]uint16 // the host's ports the firmware snoops, by channel, 0 for one that is off
	hostPortsUnknown        string               // why those are not known
	pins                    []Pin
	morePins                bool
	pinsUnknown             string // why the pins are not known; empty where a sweep was whole
	naks                    []Address
	naksKnown               bool     // whether the emulator could say which addresses nothing answered
	clients                 []Client // the parts the console says a driver took, which name the driver at an address
	moreNAKs, traceCut      bool
	unparsed                int    // lines of the trace that were not understood
	emulator                []byte // the emulator's own last words, as capped, where it ended or did not start
	inband                  Inband
	espi                    *readied // nil where the recipe has no such bus
	ignored                 []string // the parts of the recipe left out of the run, as they are told

	recipe  platform.Recipe
	noTrace string // why there is no list of addresses, where it is not the emulator's lack of a trace
}

// Furthest is the furthest stage reached.
func (r *Report) Furthest() Stage {
	if len(r.reached) == 0 {
		return StageNone
	}
	return r.reached[len(r.reached)-1].Stage
}

// Answered says that the service root answered.
func (r *Report) Answered() bool { return r.Furthest() == StageRedfish }

func (r *Report) unstarted(why string, cfg Config, log *bytes.Buffer) (*Report, error) {
	r.lastWords(cfg, log)
	r.reached, r.end = []Reached{{Stage: StageQEMU}}, StageQEMU
	r.stopped = why
	const down = "the emulator did not start"
	r.pinsUnknown, r.watchedUnknown, r.hostPortsUnknown = down, down, down
	r.noTrace = "not available: the emulator did not start"
	return r, nil
}

// lastWords keeps the emulator's own messages and tells them to the log.
func (r *Report) lastWords(cfg Config, log *bytes.Buffer) {
	r.emulator = bytes.Clone(log.Bytes())
	if cfg.Log != nil {
		_, _ = cfg.Log.Write(r.emulator)
	}
}

// addresses reads the trace the emulator left at path.
func (r *Report) addresses(path string) {
	r.noTrace = "not available: the trace could not be read"
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return
	}
	f, err := os.Open(path) //nolint:gosec // the probe's own run directory
	if err != nil {
		return
	}
	defer f.Close()
	t := readTrace(f)
	r.naksKnown, r.naks, r.moreNAKs, r.traceCut, r.unparsed = true, t.asked, t.more, t.cut, t.unparsed
}

// bound sets the ready bound of the file to print: room over what an answer took, or else the bound the run used.
func (r *Report) bound(used time.Duration) {
	r.recipe.Ready.Within = used
	for _, x := range r.reached {
		if x.Stage == StageRedfish {
			minutes := (boundFactor*x.At + time.Minute - 1) / time.Minute
			r.recipe.Ready.Within = min(max(minutes, 1)*time.Minute, MaxWithin)
		}
	}
}

func level(b bool) int {
	if b {
		return 1
	}
	return 0
}

func list(w io.Writer, what string, names []string, more bool) {
	if len(names) == 0 && !more {
		fmt.Fprintf(w, "%s: none\n", what)
		return
	}
	fmt.Fprintf(w, "%s:\n", what)
	for _, n := range names {
		fmt.Fprintf(w, "  %s\n", n)
	}
	if more {
		fmt.Fprintln(w, "  and more, not listed")
	}
}

func (r *Report) pinLines() (out []string) {
	for _, p := range r.pins {
		line := fmt.Sprintf("%s: rest %d, last %d, changes seen %d", p.Name, level(p.Rest), level(p.Last), p.Changes)
		if n := r.nameOf(p.Name); n != "" {
			line += ", named " + n
		}
		out = append(out, line)
	}
	return out
}

// nameOf is the device tree's name of the main controller's pin.
func (r *Report) nameOf(pin string) string {
	for _, c := range r.named {
		for _, n := range c.Names {
			if c.Kind == KindMain && n.Pin == pin {
				return n.Name
			}
		}
	}
	return ""
}

func (r *Report) watchedLines() (out []string) {
	for _, p := range r.watched {
		if n := r.nameOf(p); n != "" {
			p += ", named " + n
		}
		out = append(out, p)
	}
	return out
}

func (r *Report) hostPortLines() (out []string) {
	for _, p := range r.hostPorts {
		if p != 0 {
			out = append(out, fmt.Sprintf("0x%02x", p))
		}
	}
	return out
}

// namedLines is the named lines under the controller of each, by pin on the main one and by offset on the others.
func (r *Report) namedLines() (out []string) {
	for _, c := range r.named {
		out = append(out, c.Node+", "+c.Kind+":")
		for _, n := range c.Names {
			out = append(out, fmt.Sprintf("  %s %s", cmp.Or(n.Pin, strconv.Itoa(n.Index)), n.Name))
		}
		if c.More {
			out = append(out, "  and more, not listed")
		}
	}
	return out
}

// againLines is the units started again, and what the list leaves out.
func (r *Report) againLines() []string {
	out := slices.Clone(r.startedAgain)
	if r.moreStartedAgain {
		out = append(out, "and more, not listed")
	}
	if r.startedCut {
		out = append(out, startedCut)
	}
	return out
}

// addressLines is the addresses under the bus of each, and what the list leaves out.
func (r *Report) addressLines() (out []string) {
	bus := ""
	for _, a := range r.naks {
		if a.Bus != bus {
			bus = a.Bus
			out = append(out, bus+":")
		}
		way := "send"
		if a.Recv {
			way = "receive"
		}
		line := fmt.Sprintf("  0x%02x %s, times: %d", a.Addr, way, a.Count)
		if d := r.driverAt(a); d != "" {
			line += ", " + d
		}
		out = append(out, line)
	}
	return out
}

// driverAt is the driver the console bound at the address, where the emulator's name of its bus ends in the kernel's number
// of it. An address of such a bus that no driver took is one a program asked for, as one that scans a bus does.
func (r *Report) driverAt(a Address) string {
	i := strings.LastIndexByte(a.Bus, '.')
	n := a.Bus[i+1:]
	bus, err := strconv.Atoi(n)
	if i < 0 || err != nil || strings.TrimLeft(n, "0123456789") != "" {
		return ""
	}
	for _, c := range r.clients {
		if c.Bus == bus && c.Addr == a.Addr {
			return "driver " + c.Driver
		}
	}
	return noDriver
}

const (
	drove         = "pins of the main gpio controller the firmware drove"
	askedFor      = "i2c addresses asked for and not answered"
	noDriver      = "no driver on the console"
	startedAgain  = "units started again with no stop between"
	startedCut    = "more units were started than are kept: later starts are not followed"
	loaderStopped = "the console has been silent for a minute or more at the loader's stage: the boot stopped there, or its " +
		"kernel writes to another console"
	watches     = "inputs of the main gpio controller the firmware watches for edges"
	snooped     = "i/o ports of the host the firmware watches for post codes"
	unavailable = "not available: this emulator has no trace of them"
	readiedHead = "channels of the eSPI bus the firmware readied"
	ignoredHead = "parts of the recipe the probe cannot run without the platform tree, left out of the run"
)

// Write prints the report.
func (r *Report) Write(w io.Writer) {
	if len(r.ignored) > 0 {
		list(w, ignoredHead, r.ignored, false)
	}
	fmt.Fprintln(w, "stages reached:")
	for _, x := range r.reached {
		if x.Stage == StageQEMU {
			fmt.Fprintf(w, "  %-8s did not start\n", x.Stage)
			continue
		}
		fmt.Fprintf(w, "  %-8s %.1fs\n", x.Stage, x.At.Seconds())
	}
	fmt.Fprintf(w, "furthest stage: %s\nstage at the end: %s\nstopped: %s\nrestarts: %d\n", r.Furthest(), r.end, r.stopped,
		r.restarts)
	if r.wrote {
		fmt.Fprintf(w, "console silent at the end: %.1fs\n", r.silent.Seconds())
		if r.end == StageLoader && r.silent >= loaderQuiet {
			fmt.Fprintln(w, loaderStopped)
		}
	}
	list(w, "units that failed to start", r.failed, r.moreFailed)
	list(w, startedAgain, r.againLines(), false)
	list(w, "gpio lines not found", r.missing, r.moreMissing)
	list(w, "gpio lines the image's device tree names", r.namedLines(), r.moreNamed)
	if r.watchedUnknown != "" {
		fmt.Fprintf(w, "%s: not known: %s\n", watches, r.watchedUnknown)
	} else {
		list(w, watches, r.watchedLines(), false)
	}
	if r.hostPortsUnknown != "" {
		fmt.Fprintf(w, "%s: not known: %s\n", snooped, r.hostPortsUnknown)
	} else {
		list(w, snooped, r.hostPortLines(), false)
	}
	r.writePins(w, r.morePins)
	r.writeAddresses(w)
	if r.espi != nil {
		if r.espi.not != "" {
			fmt.Fprintf(w, "%s: not known: %s\n", readiedHead, r.espi.not)
		} else {
			list(w, readiedHead, r.espi.channels, false)
		}
	}
	r.inband.write(w)
}

// readied is the channels of the eSPI bus that the firmware readied, or why they are not known.
type readied struct {
	not      string
	channels []string
}

// writePins writes the pins the firmware drove, and with more that there were others.
func (r *Report) writePins(w io.Writer, more bool) {
	if r.pinsUnknown != "" {
		fmt.Fprintf(w, "%s: not known: %s\n", drove, r.pinsUnknown)
		return
	}
	list(w, drove, r.pinLines(), more)
}

func (r *Report) writeAddresses(w io.Writer) {
	if !r.naksKnown {
		fmt.Fprintf(w, "%s: %s\n", askedFor, cmp.Or(r.noTrace, unavailable))
		return
	}
	list(w, askedFor, r.addressLines(), r.moreNAKs)
	if r.traceCut {
		fmt.Fprintln(w, "  the trace was longer than is read: later starts are not counted")
	}
	if r.unparsed > 0 {
		fmt.Fprintf(w, "  lines of the trace not understood: %d\n", r.unparsed)
	}
}

// File is an emulation file as far as the run tells: what the image was run with, and as comments what it drove and asked
// for.
func (r *Report) File() []byte {
	var b, said bytes.Buffer
	b.WriteString("# What tyto fw probe ran the image with. Lines, parts and what only the board says are left to write.\n")
	if !r.Answered() {
		fmt.Fprintf(&b, "# The service root did not answer within the %v this run had: the bound below is that, and may be "+
			"too short.\n", r.recipe.Ready.Within)
	}
	r.writePins(&said, false)
	r.writeAddresses(&said)
	for l := range strings.Lines(said.String()) {
		b.WriteString("# " + l)
	}
	out, err := yaml.Marshal(emulationOf(r.recipe))
	if err != nil {
		return nil // a recipe that was parsed always marshals
	}
	b.Write(out)
	return b.Bytes()
}
