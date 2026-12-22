// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"os"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/platform"
)

// Report is what a probe saw.
type Report struct {
	Reached                 []Reached // in the order of the stages
	End                     Stage     // the stage at the end, since the last restart
	Stopped                 string    // why the run ended, or why it did not start
	Interrupted             bool      // a signal ended the run
	Restarts                int       // resets the firmware made of itself
	Failed, Missing         []string  // units that failed to start, and GPIO lines not found
	MoreFailed, MoreMissing bool
	Pins                    []Pin
	MorePins                bool
	PinsUnknown             string // why the pins are not known; empty where a sweep was whole
	NAKs                    []Address
	NAKsKnown               bool // whether the emulator could say which addresses nothing answered
	MoreNAKs, TraceCut      bool
	Unparsed                int    // lines of the trace that were not understood
	Emulator                []byte // the emulator's own last words, as capped, where it ended or did not start

	recipe  platform.Recipe
	noTrace string // why there is no list of addresses, where it is not the emulator's lack of a trace
}

// Furthest is the furthest stage reached.
func (r *Report) Furthest() Stage {
	if len(r.Reached) == 0 {
		return StageNone
	}
	return r.Reached[len(r.Reached)-1].Stage
}

// Answered says that the service root answered.
func (r *Report) Answered() bool { return r.Furthest() == StageRedfish }

func (r *Report) unstarted(why string, cfg Config, log *bytes.Buffer) (*Report, error) {
	r.lastWords(cfg, log)
	r.Reached, r.End = []Reached{{Stage: StageQEMU}}, StageQEMU
	r.Stopped = why
	r.PinsUnknown = "the emulator did not start"
	r.noTrace = "not available: the emulator did not start"
	return r, nil
}

// lastWords keeps the emulator's own messages and tells them to the log.
func (r *Report) lastWords(cfg Config, log *bytes.Buffer) {
	r.Emulator = bytes.Clone(log.Bytes())
	if cfg.Log != nil {
		_, _ = cfg.Log.Write(r.Emulator)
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
	r.NAKsKnown, r.NAKs, r.MoreNAKs, r.TraceCut, r.Unparsed = true, t.asked, t.more, t.cut, t.unparsed
}

// bound sets the ready bound of the file to print: room over what an answer took, or else the bound the run used.
func (r *Report) bound(used time.Duration) {
	r.recipe.Ready.Within = used
	for _, x := range r.Reached {
		if x.Stage == StageRedfish {
			minutes := (boundFactor*x.At + time.Minute - 1) / time.Minute
			r.recipe.Ready.Within = min(max(minutes, 1)*time.Minute, maxReady)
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
	if len(names) == 0 {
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
	for _, p := range r.Pins {
		out = append(out, fmt.Sprintf("%s: rest %d, last %d", p.Name, level(p.Rest), level(p.Last)))
	}
	return out
}

// addressLines is the addresses under the bus of each, and what the list leaves out.
func (r *Report) addressLines() (out []string) {
	bus := ""
	for _, a := range r.NAKs {
		if a.Bus != bus {
			bus = a.Bus
			out = append(out, bus+":")
		}
		way := "send"
		if a.Recv {
			way = "receive"
		}
		out = append(out, fmt.Sprintf("  0x%02x %s, times: %d", a.Addr, way, a.Count))
	}
	return out
}

func (r *Report) traceNotes() (out []string) {
	if r.TraceCut {
		out = append(out, "the trace was longer than is read: later starts are not counted")
	}
	if r.Unparsed > 0 {
		out = append(out, fmt.Sprintf("lines of the trace not understood: %d", r.Unparsed))
	}
	return out
}

// noAddresses is why there is no list of them.
func (r *Report) noAddresses() string { return cmp.Or(r.noTrace, unavailable) }

const (
	drove       = "pins of the main gpio controller the firmware drove"
	askedFor    = "i2c addresses asked for and not answered"
	unavailable = "not available: this emulator has no trace of them"
)

// Write prints the report.
func (r *Report) Write(w io.Writer) {
	fmt.Fprintln(w, "stages reached:")
	for _, x := range r.Reached {
		if x.Stage == StageQEMU {
			fmt.Fprintf(w, "  %-8s did not start\n", x.Stage)
			continue
		}
		fmt.Fprintf(w, "  %-8s %.1fs\n", x.Stage, x.At.Seconds())
	}
	fmt.Fprintf(w, "furthest stage: %s\nstage at the end: %s\nstopped: %s\nrestarts: %d\n", r.Furthest(), r.End, r.Stopped,
		r.Restarts)
	list(w, "units that failed to start", r.Failed, r.MoreFailed)
	list(w, "gpio lines not found", r.Missing, r.MoreMissing)
	if r.PinsUnknown != "" {
		fmt.Fprintf(w, "%s: not known: %s\n", drove, r.PinsUnknown)
	} else {
		list(w, drove, r.pinLines(), r.MorePins)
	}
	if !r.NAKsKnown {
		fmt.Fprintf(w, "%s: %s\n", askedFor, r.noAddresses())
		return
	}
	list(w, askedFor, r.addressLines(), r.MoreNAKs)
	for _, n := range r.traceNotes() {
		fmt.Fprintf(w, "  %s\n", n)
	}
}

// File is an emulation file as far as the run tells: what the image was run with, and as comments what it drove and asked
// for.
func (r *Report) File() []byte {
	var b bytes.Buffer
	b.WriteString("# What tyto fw probe ran the image with. Lines, parts and what only the board says are left to write.\n")
	comment := func(what string, lines []string) {
		if len(lines) == 0 {
			fmt.Fprintf(&b, "# %s: none\n", what)
			return
		}
		fmt.Fprintf(&b, "# %s:\n", what)
		for _, l := range lines {
			fmt.Fprintf(&b, "#   %s\n", l)
		}
	}
	if !r.Answered() {
		fmt.Fprintf(&b, "# The service root did not answer within the %v this run had: the bound below is that, and may be "+
			"too short.\n", r.recipe.Ready.Within)
	}
	if r.PinsUnknown != "" {
		fmt.Fprintf(&b, "# %s: not known: %s\n", drove, r.PinsUnknown)
	} else {
		comment(drove, r.pinLines())
	}
	if r.NAKsKnown {
		lines := r.addressLines()
		if r.MoreNAKs {
			lines = append(lines, "and more, not listed")
		}
		comment(askedFor, lines)
		for _, n := range r.traceNotes() {
			fmt.Fprintf(&b, "#   %s\n", n)
		}
	} else {
		fmt.Fprintf(&b, "# %s: %s\n", askedFor, r.noAddresses())
	}
	out, err := yaml.Marshal(emulationOf(r.recipe))
	if err != nil {
		return nil // a recipe that was parsed always marshals
	}
	b.Write(out)
	return b.Bytes()
}
