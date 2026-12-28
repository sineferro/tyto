// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/emulated"
)

const (
	linger = time.Minute // how long the firmware runs on once its service answers, to let late units fail
	// consoleCap is the most of the console that is written to Config.Console.
	consoleCap  = 4 << 20
	maxFlash    = 4 << 30
	boundFactor = 2
	// MaxWithin is the longest Config.Within.
	MaxWithin = 30 * time.Minute
	// loaderQuiet is how long a console at the loader's stage is silent before the report tells it: a loader writes as it
	// counts down, loads and hands over, so a minute of nothing is more than a slow loader takes.
	loaderQuiet = time.Minute
)

// Config is what a probe is run with.
type Config struct {
	QEMU      string
	Image     string
	Machine   string           // the emulator's machine type
	Memory    platform.Size    // 0 for the recipe's or the machine's own
	Recipe    *platform.Recipe // how the image is laid out and wired; nil for the image whole at 0 of one flash of its size
	Within    time.Duration    // the run is stopped this long after its start
	NoSandbox bool
	Dir       string // where the run's own files are made and removed; empty for the system's
	Clock     clock.Clock
	Console   io.Writer // given the console's first consoleCap bytes; nil for none
	Log       io.Writer // told the emulator's own messages where it did not start or ended; nil for none
}

// runPrefix names a probe's run directory, followed by the pid of the process that made it.
const runPrefix = "probe-run-"

// Run boots the image and reports on it. An emulator that does not start is a report, not an error; the errors are those
// of package emulated, for what the caller gave.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	rec, err := recipe(cfg)
	if err != nil {
		return nil, err
	}
	prune(cmp.Or(cfg.Dir, os.TempDir()))
	dir, err := os.MkdirTemp(cfg.Dir, fmt.Sprintf("%s%d-", runPrefix, os.Getpid()))
	if err != nil {
		return nil, emulated.ErrDirectory
	}
	defer os.RemoveAll(dir)
	run := *rec
	run.I2C, run.Levels = nil, nil
	run.Storage = slices.DeleteFunc(slices.Clone(rec.Storage), func(s platform.RecipeStorage) bool { return s.Holds != nil })
	if run.ESPI != nil {
		bus := *run.ESPI
		bus.Flash = nil
		run.ESPI = &bus
	}
	macs := map[string][6]byte{}
	for i, p := range run.Network {
		macs[p.Port] = [6]byte{2, 0, 0, 0, 0, byte(i + 1)}
	}
	traced := emulated.Traces(cfg.Clock, cfg.QEMU, emulated.UnansweredEvent, !cfg.NoSandbox, traceWait)
	words := make(chan emulated.Word, 4)
	s := &sink{to: cfg.Console, left: consoleCap, clk: cfg.Clock}
	var log bytes.Buffer
	c, err := open(emulated.Config{QEMU: cfg.QEMU, NoSandbox: cfg.NoSandbox, Directory: dir, Image: cfg.Image,
		Recipe: &run, MACs: func() map[string][6]byte { return macs }, TraceI2C: traced, Clock: cfg.Clock, Log: &log, Console: s,
		Tell: func(w emulated.Word) {
			if w.Kind != emulated.Ready && w.Kind != emulated.Lost && w.Kind != emulated.Unstarted {
				return
			}
			select {
			case words <- w:
			default:
			}
		}})
	report := &Report{recipe: *rec, ignored: ignored(rec)}
	if rec.ESPI != nil {
		report.espi = &readied{not: "the emulator did not start"}
	}
	var lpc uint32
	report.named, report.moreNamed, lpc = imageLines(cfg.Image)
	switch {
	case errors.Is(err, emulated.ErrNoQEMU):
		return report.unstarted("the emulator program is not found or cannot be run", cfg, &log)
	case errors.Is(err, emulated.ErrStart):
		why := "the emulator did not start as the recipe gives it"
		if !cfg.NoSandbox && sandboxStopped(log.Bytes()) {
			why += "; one built without a sandbox needs --no-sandbox"
		}
		return report.unstarted(why, cfg, &log)
	case err != nil:
		return nil, err
	}
	defer c.Close()
	s.start = cfg.Clock.Now()
	c.Start()
	p := newPins(&run)
	w := &traceWatch{}
	if traced {
		w.path = filepath.Join(dir, emulated.TraceFile)
	}
	var lost bool
	var answered int // the restarts there were when the service was last told to answer, or -1 where it never did
	report.stopped, lost, answered = follow(ctx, cfg, c, s, p, w, words)
	report.watched, report.watchedUnknown = watched(c, report.named)
	report.hostPorts, report.hostPortsUnknown = hostPorts(c, lpc)
	report.recipe.PostCodes = report.recipe.PostCodes || report.hostPorts[0] == postPort // the channel that a node writes to
	if w.stop(c) != nil {
		report.inband = Inband{Not: "the trace could not be turned off"}
	} else {
		report.inband = askInband(ctx, cfg, c, s, &run, lost)
		report.inband.Restarted = answered >= 0 && c.Restarts() > answered
	}
	switch {
	case report.espi == nil:
	case c.OnESPI():
		report.espi = &readied{channels: c.ESPIReadied()}
	default:
		report.espi = &readied{not: "this emulator has no host to put on it"}
	}
	end := cfg.Clock.Now()
	stopRun(c)
	report.Interrupted = ctx.Err() != nil
	report.reached, report.end = s.p.reached(), s.p.end()
	report.silent, report.wrote = s.silence(end)
	report.restarts = c.Restarts()
	report.failed, report.moreFailed = s.p.failed, s.p.moreFailed
	report.startedAgain, report.moreStartedAgain, report.startedCut = s.p.again, s.p.moreAgain, s.p.startedCut
	report.missing, report.moreMissing = s.p.missing, s.p.moreMissing
	report.clients = s.p.clients
	report.pins, report.morePins, report.pinsUnknown = p.driven()
	if traced {
		report.addresses(w.path)
		report.traceCut = report.traceCut || w.off
	}
	if lost {
		report.lastWords(cfg, &log)
	}
	report.bound(cfg.Within)
	return report, nil
}

// sandboxStopped says whether the emulator's own messages blame its sandbox: an option it was built without, or a filter the
// kernel refused. Any other refusal it states is told in its last messages, and the flag would mislead.
func sandboxStopped(said []byte) bool {
	return bytes.Contains(said, []byte("-sandbox")) || bytes.Contains(said, []byte("seccomp"))
}

// follow reads the pins and watches the trace until the run is to stop, and says why, whether the emulator ended, and how
// many restarts there were when the service was last told to answer, or -1 where it did not.
func follow(ctx context.Context, cfg Config, c *emulated.Controller, s *sink, p *pins, w *traceWatch,
	words <-chan emulated.Word) (why string, lost bool, answered int) {
	bound := cfg.Clock.NewTimer(cfg.Within)
	defer bound.Stop()
	tick := cfg.Clock.NewTimer(pinsEvery)
	defer func() { tick.Stop() }()
	var after <-chan time.Time
	answered = -1
	for {
		select {
		case <-ctx.Done():
			return "interrupted", false, answered
		case <-bound.C():
			return "the bound passed", false, answered
		case <-after:
			return linger.String() + " after the service root first answered", false, answered
		case word := <-words:
			switch word.Kind {
			case emulated.Ready:
				s.answered()
				answered = word.Restarts
				if after == nil { // a start over on the boot environment is told as ready again
					t := cfg.Clock.NewTimer(linger)
					defer t.Stop()
					after = t.C()
				}
			case emulated.Lost:
				return "the emulator ended", true, answered
			default:
				return "the boot environment could not be written", false, answered
			}
		case <-tick.C():
			if w.check(c) != nil {
				return "the trace could not be turned off past what is read of it", false, answered
			}
			p.sweep(c)
			tick = cfg.Clock.NewTimer(pinsEvery)
		}
	}
}

// recipe is what the run uses, held to the rules an emulation file is.
func recipe(cfg Config) (*platform.Recipe, error) {
	if cfg.Within <= 0 || cfg.Within > MaxWithin {
		return nil, fmt.Errorf("%w: a bound that is not above 0 and within %v", emulated.ErrSettings, MaxWithin)
	}
	st, err := os.Stat(cfg.Image)
	if err != nil || !st.Mode().IsRegular() {
		return nil, emulated.ErrImage
	}
	var r platform.Recipe
	if cfg.Recipe != nil {
		r = *cfg.Recipe
	} else {
		if st.Size() == 0 || st.Size() > maxFlash {
			return nil, emulated.ErrImageSize
		}
		r.Storage = []platform.RecipeStorage{{As: platform.StorageFlash, Size: platform.Size(st.Size()),
			Pieces: []platform.RecipePiece{{}}}}
		r.Network = []platform.RecipePort{{Port: "eth0", Serves: true}}
	}
	r.Machine.Type = cfg.Machine
	if cfg.Memory != 0 {
		r.Machine.Memory = cfg.Memory
	}
	r.Ready.Within = cfg.Within
	r.Storage = slices.Clone(r.Storage)
	b, err := yaml.Marshal(emulationOf(r))
	if err != nil {
		return nil, emulated.ErrSettings
	}
	e, err := platform.ParseEmulation(b)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", emulated.ErrSettings, err)
	}
	return &e.Recipes[0], nil
}

// ignored is each part of r that the run leaves out because it needs the platform tree, by its kind and place in r.
func ignored(r *platform.Recipe) (out []string) {
	for i, x := range r.I2C {
		if x.Kind == platform.PartPMBus || x.Kind == platform.PartPLDM || x.Kind == platform.PartCPLDConfig {
			out = append(out, fmt.Sprintf("%s part at i2c/%d", x.Kind, i))
		}
	}
	for i, s := range r.Storage {
		if s.Holds != nil {
			out = append(out, fmt.Sprintf("held flash at storage/%d", i))
		}
	}
	if r.ESPI != nil && r.ESPI.Flash != nil {
		out = append(out, "chipset's flash at espi/flash")
	}
	return out
}

func emulationOf(r platform.Recipe) platform.Emulation {
	return platform.Emulation{Header: platform.Header{APIVersion: yamlfile.APIVersion, Kind: "Emulation"},
		Recipes: []platform.Recipe{r}}
}

// sink takes the console as it is read: it parses it and keeps its first bytes.
type sink struct {
	mu    sync.Mutex
	p     parser
	to    io.Writer
	left  int
	clk   clock.Clock
	start time.Time
	last  time.Time // when the console last wrote; zero where it wrote nothing
}

func (s *sink) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	if len(b) > 0 {
		s.last = now
	}
	s.p.feed(now.Sub(s.start), b)
	if keep := b[:min(len(b), s.left)]; s.to != nil && len(keep) > 0 {
		s.left -= len(keep)
		_, _ = s.to.Write(keep)
	}
	return len(b), nil
}

// silence is how long the console had written nothing at end, and whether it ever wrote.
func (s *sink) silence(end time.Time) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last.IsZero() {
		return 0, false
	}
	return max(end.Sub(s.last), 0), true
}

func (s *sink) answered() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p.answered(s.clk.Now().Sub(s.start))
}

// traceWatch turns the trace off once it is longer than is read of it, so that a firmware that asks without end does not
// fill the disk.
type traceWatch struct {
	path string // empty for no trace
	off  bool   // before its end, so the report tells of a cut
}

func (w *traceWatch) check(c *emulated.Controller) error {
	if st, err := os.Stat(w.path); err != nil || st.Size() <= traceBytes {
		return nil
	}
	if err := w.stop(c); err != nil {
		return err
	}
	w.off = true
	return nil
}

// stop turns the trace off before the in-band interfaces are asked, keeping what it holds: the host's own starts on the
// SSIF's bus would read as addresses the firmware asked for.
func (w *traceWatch) stop(c *emulated.Controller) error {
	if w.path == "" || w.off {
		return nil
	}
	if err := c.Untrace(); err != nil && !errors.Is(err, emulated.ErrIdle) {
		return err
	}
	return nil
}

// prune removes the run directories under parent that a process which has ended left. The controller's lock on its
// directory is asked too: a probe in another pid namespace that shares parent has a pid that names no process here.
func prune(parent string) {
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), runPrefix)
		if !ok {
			continue
		}
		dir := filepath.Join(parent, e.Name())
		pid, _, _ := strings.Cut(rest, "-")
		if n, err := strconv.Atoi(pid); err == nil && n > 0 && errors.Is(syscall.Kill(n, 0), syscall.ESRCH) && !locked(dir) {
			_ = os.RemoveAll(dir)
		}
	}
}

// locked is whether another holds a lock on dir.
func locked(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}
