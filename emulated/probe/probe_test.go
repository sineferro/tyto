// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

var epoch = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

const within = 10 * time.Minute

// lingers is how many timers as long as linger are armed once a run lingers: the greetings of its two launches took the others.
const lingers = 3

func TestMain(m *testing.M) {
	qemutest.Main()
	os.Exit(m.Run())
}

// seenConsole is the console file as the probe writes it, which a test waits on: the probe has parsed text once it holds it.
type seenConsole struct {
	mu  sync.Mutex
	b   bytes.Buffer
	sig chan struct{}
}

func (s *seenConsole) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Write(p)
	close(s.sig)
	s.sig = make(chan struct{})
	return len(p), nil
}

func (s *seenConsole) await(t *testing.T, text string) {
	t.Helper()
	for {
		s.mu.Lock()
		have, sig := strings.Contains(s.b.String(), text), s.sig
		s.mu.Unlock()
		if have {
			return
		}
		select {
		case <-sig:
		case <-time.After(qemutest.Failsafe):
			t.Fatalf("the console never held %q", text)
		}
	}
}

// bench is a probe's surroundings, and the probe running on them.
type bench struct {
	t      *testing.T
	prog   *qemutest.Program
	clk    *emutest.Spy
	status atomic.Int32
	svc    *httptest.Server
	seen   *seenConsole
	cfg    Config
	proc   *qemutest.Proc
	done   chan struct{}
	report *Report
	err    error
	ticks  int
	cancel context.CancelFunc
}

func newBench(t *testing.T) *bench {
	t.Helper()
	p := qemutest.NewProgram(t)
	b := &bench{t: t, prog: p, clk: emutest.NewSpy(epoch), seen: &seenConsole{sig: make(chan struct{})},
		done: make(chan struct{})}
	b.status.Store(http.StatusServiceUnavailable)
	b.svc = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(b.status.Load()))
	}))
	t.Cleanup(b.svc.Close)
	// Short, as the run's forward is a socket below it.
	out := filepath.Join(p.Root, "o")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(image, emutest.Image(), 0o600); err != nil {
		t.Fatal(err)
	}
	b.cfg = Config{QEMU: p.Path, Image: image, Machine: "ast2600-evb", Within: within, Dir: out,
		Clock: b.clk, Console: b.seen, NoSandbox: qemutest.NoSandbox}
	return b
}

// start runs the probe, and returns once the firmware runs and the probe's timers are armed.
func (b *bench) start() {
	b.t.Helper()
	b.launch()
	b.running()
}

// launch runs the probe.
func (b *bench) launch() {
	b.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.t.Cleanup(func() { cancel(); <-b.done })
	go func() {
		defer close(b.done)
		b.report, b.err = Run(ctx, b.cfg)
	}()
}

// running returns once the firmware of a probe that was launched runs.
func (b *bench) running() {
	b.t.Helper()
	b.prog.Next() // the proof of the command line
	b.proc = b.prog.Next()
	b.proc.Await("cont")
	b.serve()
	b.ticks = 1
	b.clk.AwaitArms(b.t, pinsEvery, b.ticks)
}

// serve plays the firmware's service on the socket the emulator was told to forward it from.
func (b *bench) serve() {
	b.t.Helper()
	m := regexp.MustCompile(`hostfwd=unix:(.*?)-:443`).FindStringSubmatch(strings.Join(b.proc.Args, " "))
	if m == nil {
		b.t.Fatalf("no forward in %q", b.proc.Args)
	}
	ln, err := net.Listen("unix", m[1])
	if err != nil {
		b.t.Fatal(err)
	}
	b.svc.Listener.Close()
	b.svc.Listener = ln
	b.svc.StartTLS()
}

// sweep has the probe read the pins once.
func (b *bench) sweep() {
	b.t.Helper()
	b.clk.Advance(pinsEvery)
	b.ticks++
	b.clk.AwaitArms(b.t, pinsEvery, b.ticks)
}

func (b *bench) write(text string) {
	b.t.Helper()
	b.proc.Write(text)
	b.seen.await(b.t, text)
}

// finish ends the probe as an interrupt does and returns its report. It moves no clock: a sweep under way while the clock
// passes its monitor's timeout would break the monitor.
func (b *bench) finish() *Report {
	b.t.Helper()
	b.cancel()
	return b.wait()
}

// short is the bound of a test that runs to it, below the monitor's timeout, so that moving the clock to it breaks nothing.
const short = 5 * time.Second

// expire moves the clock to the short bound and returns the report.
func (b *bench) expire() *Report {
	b.t.Helper()
	b.clk.Advance(short)
	return b.wait()
}

// noPins has the machine refuse every pin and the probe find that out, so that a later sweep asks the monitor nothing and
// the clock may move far. It refuses every write of a register too, so that the in-band interfaces it asks end at once.
func (b *bench) noPins() {
	b.t.Helper()
	b.prog.Configure(b.prog.Path, qemutest.Conf{RefusePin: "*", Refuse: "qom-set"})
}

func (b *bench) wait() *Report {
	b.t.Helper()
	select {
	case <-b.done:
	case <-time.After(qemutest.Failsafe):
		b.t.Fatal("the probe did not end")
	}
	if b.err != nil {
		b.t.Fatalf("Run: %v", b.err)
	}
	return b.report
}

func text(r *Report) string {
	var b bytes.Buffer
	r.Write(&b)
	return b.String()
}

// A firmware started over on its environment answers a second time, which puts the end of the run off no further.
func TestFollowLingersOnce(t *testing.T) {
	clk, words := emutest.NewSpy(epoch), make(chan emulated.Word)
	type end struct {
		why      string
		lost     bool
		answered int
	}
	ended := make(chan end, 1)
	go func() {
		why, lost, answered := follow(t.Context(), Config{Within: within, Clock: clk}, nil, &sink{clk: clk},
			&pins{broken: true}, &traceWatch{}, words)
		ended <- end{why, lost, answered}
	}()
	words <- emulated.Word{Kind: emulated.Ready}
	clk.AwaitArms(t, linger, 1)
	clk.Advance(linger / 2)
	words <- emulated.Word{Kind: emulated.Ready, Restarts: 1}
	words <- emulated.Word{Kind: emulated.Ready, Restarts: 1} // taken once the one before has been dealt with
	if n := clk.Armed(linger); n != 1 {
		t.Fatalf("%d waits of %v were begun, want the first answer's alone", n, linger)
	}
	clk.Advance(linger / 2)
	select {
	case got := <-ended:
		if want := (end{"1m0s after the service root first answered", false, 1}); got != want {
			t.Errorf("ended %+v, want %+v", got, want)
		}
	case <-time.After(qemutest.Failsafe):
		t.Fatal("the run did not end")
	}
}

func TestRun(t *testing.T) {
	t.Run("a run's report", func(t *testing.T) {
		t.Run("a boot's stages have their times, and the run ends 60s after the service root answers", func(t *testing.T) {
			b := newBench(t)
			b.status.Store(http.StatusOK)
			b.noPins()
			b.start()
			b.sweep()
			b.write(banner)
			b.clk.AwaitArms(t, time.Second, 1)
			b.clk.Advance(2 * time.Second) // the poll asks, and the answer is told
			b.clk.AwaitArms(t, linger, lingers)
			b.write(prompt)
			b.clk.Advance(linger)
			r := b.wait()
			answered := 2*time.Second + pinsEvery
			want := []Reached{{StageLoader, pinsEvery}, {StageRedfish, answered}, {StageLogin, answered}}
			slices.SortFunc(want, func(a, z Reached) int { return int(a.Stage - z.Stage) })
			if !slices.Equal(r.reached, want) || r.Furthest() != StageRedfish || !r.Answered() || r.end != StageRedfish {
				t.Errorf("reached %v, last %v, answered %t", r.reached, r.Furthest(), r.Answered())
			}
			if out := text(r); !strings.Contains(out, "stopped: 1m0s after the service root first answered") ||
				!strings.Contains(out, "redfish  2.1s") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("the silence at the end is measured from the console's last bytes, ended by a newline or not", func(t *testing.T) {
			const within, later = 3 * time.Minute, 30 * time.Second
			b := newBench(t)
			b.cfg.Within = within
			b.noPins()
			b.start()
			b.sweep()
			b.write(banner)
			b.clk.Advance(later)
			b.write("ast# ")
			b.clk.Advance(within - pinsEvery - later)
			r := b.wait()
			silent := within - pinsEvery - later
			if !r.wrote || r.silent != silent {
				t.Errorf("wrote %t, silent %v, want %v", r.wrote, r.silent, silent)
			}
			if out := text(r); !strings.Contains(out, "stage at the end: loader\n") ||
				!strings.Contains(out, "console silent at the end: 149.9s\nthe console has been silent for a minute or more "+
					"at the loader's stage: the boot stopped there, or its kernel writes to another console\n") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("only a loader silent past the bound is told as one", func(t *testing.T) {
			for _, c := range []struct {
				name           string
				r              Report
				silence, quiet bool
			}{
				{"a loader silent for the bound", Report{end: StageLoader, wrote: true, silent: loaderQuiet}, true, true},
				{"a loader silent a little less", Report{end: StageLoader, wrote: true, silent: loaderQuiet - time.Millisecond},
					true, false},
				{"a kernel silent for long", Report{end: StageKernel, wrote: true, silent: time.Hour}, true, false},
				{"a console that wrote nothing", Report{}, false, false},
			} {
				out := text(&c.r)
				silence, quiet := strings.Contains(out, "console silent at the end: "), strings.Contains(out, loaderStopped)
				if silence != c.silence || quiet != c.quiet {
					t.Errorf("%s:\n%s", c.name, out)
				}
			}
		})
		t.Run("a kernel that restarts is counted, up to the bound", func(t *testing.T) {
			b := newBench(t)
			b.cfg.Within = short
			b.start()
			b.write(linux + panicky)
			b.proc.GuestReset()
			b.proc.GuestReset()
			b.proc.Sync()
			b.sweep()
			b.sweep()
			r := b.expire()
			out := text(r)
			if r.restarts != 2 || r.Answered() || r.Furthest() != StageKernel || !strings.Contains(out, "stopped: the bound") ||
				!strings.Contains(out, "furthest stage: kernel\nstage at the end: kernel\n") {
				t.Errorf("restarts %d, furthest %v:\n%s", r.restarts, r.Furthest(), out)
			}
		})
		t.Run("the units and lines the console names are in the report, at most 64 of each", func(t *testing.T) {
			b := newBench(t)
			b.start()
			var all strings.Builder
			for i := range maxItems + 1 {
				fmt.Fprintf(&all, "Failed to start u%d.\r\nFailed to find the l%d line\r\n", i, i)
				fmt.Fprintf(&all, "[  OK  ] Started s%d.\r\n         Starting s%d...\r\n", i, i)
			}
			b.write(all.String())
			out := text(b.finish())
			for _, want := range []string{"units that failed to start:\n  u0\n", "  u63\n  and more, not listed\n",
				startedAgain + ":\n  s0\n", "  s63\n  and more, not listed\n",
				"gpio lines not found:\n  l0\n", "  l63\n  and more, not listed\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("no %q in:\n%s", want, out)
				}
			}
			for _, r := range []*Report{{startedCut: true}, {startedAgain: []string{"a"}, startedCut: true}} {
				out := text(r)
				if strings.Contains(out, startedAgain+": none") || strings.Contains(out, "and more, not listed") ||
					!strings.Contains(out, startedAgain+":\n") || !strings.Contains(out, "  "+startedCut+"\n") {
					t.Errorf("a cut list of units started again:\n%s", out)
				}
			}
			if out := text(&Report{}); !strings.Contains(out, startedAgain+": none\n") || strings.Contains(out, startedCut) {
				t.Errorf("no unit started again:\n%s", out)
			}
			one := &Report{missing: []string{"a"}, moreMissing: true}
			if out := text(one); !strings.Contains(out, "gpio lines not found:\n  a\n  and more, not listed\n") {
				t.Errorf("lines alone left out:\n%s", out)
			}
		})
		t.Run("an emulator that ends stops the run, and its last words are kept and told, not printed", func(t *testing.T) {
			b := newBench(t)
			var log bytes.Buffer
			b.cfg.Log = &log
			b.start()
			b.proc.Tell(map[string]any{"stderr": "qemu: hardware error\n"})
			b.proc.Tell(map[string]any{"die": 1})
			r := b.wait()
			if r.Answered() || !strings.Contains(text(r), "stopped: the emulator ended") {
				t.Errorf("the report:\n%s", text(r))
			}
			if !strings.Contains(string(r.emulator), "qemu: hardware error") ||
				!strings.Contains(log.String(), "hardware error") || strings.Contains(text(r), "hardware error") {
				t.Errorf("kept %q, told %q:\n%s", r.emulator, log.String(), text(r))
			}
		})
		t.Run("an emulator the probe stopped leaves no last words", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.proc.Tell(map[string]any{"stderr": "qemu: a warning\n"})
			b.proc.Sync()
			if r := b.finish(); r.emulator != nil {
				t.Errorf("kept %q", r.emulator)
			}
		})
		t.Run("an interrupt stops the run with its own word", func(t *testing.T) {
			b := newBench(t)
			b.status.Store(http.StatusOK)
			b.start()
			b.clk.AwaitArms(t, time.Second, 1)
			b.clk.Advance(time.Second)
			b.clk.AwaitArms(t, linger, lingers)
			b.cancel()
			r := b.wait()
			if !r.Interrupted || !r.Answered() || !strings.Contains(text(r), "stopped: interrupted\n") {
				t.Errorf("interrupted %t:\n%s", r.Interrupted, text(r))
			}
		})
		t.Run("a run that ends at the bound is not interrupted", func(t *testing.T) {
			b := newBench(t)
			b.cfg.Within = short
			b.start()
			if r := b.expire(); r.Interrupted || !strings.Contains(text(r), "stopped: the bound passed\n") {
				t.Errorf("interrupted %t:\n%s", r.Interrupted, text(r))
			}
		})
		t.Run("a boot environment that cannot be written stops the run", func(t *testing.T) {
			b := newBench(t)
			image := make([]byte, 32<<10)
			env := image[16<<10 : 20<<10]
			copy(env[4:], "fw="+strings.Repeat("v", len(env)-40))
			binary.LittleEndian.PutUint32(env, crc32.ChecksumIEEE(env[4:]))
			if err := os.WriteFile(b.cfg.Image, image, 0o600); err != nil {
				t.Fatal(err)
			}
			e, err := platform.ParseEmulation([]byte(givenFile))
			if err != nil {
				t.Fatal(err)
			}
			b.cfg.Recipe = &e.Recipes[0]
			b.launch()
			r := b.wait()
			want := "stopped: the boot environment could not be written"
			if r.Answered() || len(b.prog.Procs) != 1 || !strings.Contains(text(r), want) {
				t.Errorf("%d launched:\n%s", len(b.prog.Procs), text(r))
			}
		})
		t.Run("a run directory that an ended process left is removed, and no other", func(t *testing.T) {
			b := newBench(t)
			// The directory's name is never read as a pattern.
			b.cfg.Dir = filepath.Join(b.prog.Root, "o[")
			if err := os.Mkdir(b.cfg.Dir, 0o700); err != nil {
				t.Fatal(err)
			}
			ended := exec.Command("true")
			if err := ended.Run(); err != nil {
				t.Fatal(err)
			}
			stale := filepath.Join(b.cfg.Dir, fmt.Sprintf("probe-run-%d-x", ended.Process.Pid))
			live := filepath.Join(b.cfg.Dir, fmt.Sprintf("probe-run-%d-y", os.Getpid()))
			other := filepath.Join(b.cfg.Dir, fmt.Sprintf("%d-other", ended.Process.Pid))
			// Signalling pid 1 is refused to all but root: a live process that cannot be asked is left alone.
			theirs := filepath.Join(b.cfg.Dir, "probe-run-1-z")
			// A probe of another pid namespace sharing the directory: its pid is of no process here, and it holds its lock.
			locked := filepath.Join(b.cfg.Dir, fmt.Sprintf("probe-run-%d-w", ended.Process.Pid))
			for _, d := range []string{stale, live, other, theirs, locked} {
				if err := os.MkdirAll(filepath.Join(d, "in"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			hold, err := os.Open(locked)
			if err != nil {
				t.Fatal(err)
			}
			defer hold.Close()
			if err := syscall.Flock(int(hold.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			b.start()
			b.finish()
			for d, want := range map[string]bool{stale: false, live: true, other: true, theirs: true, locked: true} {
				if _, err := os.Stat(d); (err == nil) != want {
					t.Errorf("%s stands = %t, want %t", filepath.Base(d), err == nil, want)
				}
			}
		})
		t.Run("the run is removed with the files it made", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.finish()
			if left, err := os.ReadDir(b.cfg.Dir); err != nil || len(left) != 0 {
				t.Errorf("%d entries are left, %v", len(left), err)
			}
		})
	})
}

func TestConsoleFileCap(t *testing.T) {
	var kept bytes.Buffer
	s := &sink{to: &kept, left: consoleCap, clk: emutest.NewSpy(epoch), start: epoch}
	for range 3 {
		if n, err := s.Write(make([]byte, consoleCap/2+1)); n != consoleCap/2+1 || err != nil {
			t.Fatalf("Write: %d, %v", n, err)
		}
	}
	if kept.Len() != consoleCap {
		t.Errorf("the file holds %d bytes, not %d", kept.Len(), consoleCap)
	}
	none := &sink{left: consoleCap, clk: emutest.NewSpy(epoch), start: epoch}
	if n, err := none.Write([]byte("x")); n != 1 || err != nil {
		t.Errorf("Write with no file: %d, %v", n, err)
	}
}

func TestPins(t *testing.T) {
	t.Run("T-EMUC-092", func(t *testing.T) {
		t.Run("the pins that changed have their levels at rest and last, and a refused pin is passed over", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, qemutest.Conf{RefusePin: "gpioA0"})
			b.cfg.Recipe = &platform.Recipe{Storage: []platform.RecipeStorage{{As: "flash", Size: 32 << 10,
				Pieces: []platform.RecipePiece{{}}}}, Network: []platform.RecipePort{{Port: "eth0", Serves: true}},
				Lines: map[string]platform.Line{"power-good": {Pin: "gpioC0", Active: "low"},
					"power-out": {Pin: "gpioD0", Active: "low"}, "reset-out": {Pin: "gpioD1", Active: "low"},
					"nmi-out": {Pin: "gpioD2", Active: "low"}}}
			b.start()
			b.proc.AwaitPin("gpioD0", true)
			b.sweep()
			b.proc.SetPin("gpioB2", true)
			b.proc.SetPin("gpioAC7", true)
			b.proc.SetPin("gpioC0", false) // an input of the file's: tyto's own, and not the firmware's
			for _, name := range []string{"gpioD0", "gpioD1", "gpioD2", "gpioZ7", "gpioAA0", "gpioAB0"} {
				b.proc.SetPin(name, name > "gpioD2" || name < "gpioD0")
			}
			b.sweep()
			b.proc.SetPin("gpioAC7", false)
			b.sweep()
			r := b.finish()
			want := []Pin{{"gpioB2", false, true, 1}, {"gpioD0", true, false, 1}, {"gpioD1", true, false, 1},
				{"gpioD2", true, false, 1}, {"gpioZ7", false, true, 1}, {"gpioAA0", false, true, 1}, {"gpioAB0", false, true, 1},
				{"gpioAC7", false, false, 2}}
			if r.pinsUnknown != "" {
				t.Errorf("not known: %s", r.pinsUnknown)
			}
			if !slices.Equal(r.pins, want) {
				t.Errorf("pins %v, want %v", r.pins, want)
			}
			if out := text(r); !strings.Contains(out, "gpioB2: rest 0, last 1, changes seen 1\n") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("a pin the machine refused is not asked for again", func(t *testing.T) {
			b := newBench(t)
			b.noPins()
			b.start()
			b.sweep()
			if saw := b.proc.Sync(); !slices.Contains(saw, "qom-get") {
				t.Fatalf("no pin was asked: %q", saw)
			}
			b.sweep()
			if saw := b.proc.Sync(); slices.Contains(saw, "qom-get") {
				t.Errorf("asked again: %q", saw)
			}
			b.finish()
		})
		t.Run("a run with no whole sweep does not know the pins", func(t *testing.T) {
			b := newBench(t)
			b.start()
			r := b.finish()
			want := "pins of the main gpio controller the firmware drove: not known: no sweep completed\n"
			if !strings.Contains(text(r), want) || !strings.Contains(string(r.File()), "# "+want) {
				t.Errorf("the report:\n%s\nthe file:\n%s", text(r), r.File())
			}
		})
		t.Run("a run with a whole sweep and nothing driven says none", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.sweep()
			if r := b.finish(); !strings.Contains(text(r), "the firmware drove: none\n") {
				t.Errorf("the report:\n%s", text(r))
			}
		})
		t.Run("a monitor that stops answering a sweep leaves the pins not known", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, qemutest.Conf{Hang: "qom-get"})
			b.start()
			timeouts := b.clk.Armed(10 * time.Second)
			b.clk.Advance(pinsEvery)
			b.clk.AwaitArms(t, 10*time.Second, timeouts+1)
			b.clk.Advance(10 * time.Second)
			r := b.wait()
			if len(r.pins) != 0 || !strings.Contains(text(r), "drove: not known: the monitor stopped answering\n") {
				t.Errorf("pins %v:\n%s", r.pins, text(r))
			}
		})
		t.Run("a reading that a reset came before is thrown away", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.proc.SetPin("gpioA0", true)
			b.sweep()
			b.proc.Glitch()
			b.sweep()
			b.proc.SetPin("gpioA0", true)
			b.sweep()
			b.proc.SetPin("gpioB0", true)
			b.sweep()
			if r := b.finish(); !slices.Equal(r.pins, []Pin{{"gpioB0", false, true, 1}}) {
				t.Errorf("pins %v", r.pins)
			}
		})
		t.Run("at most 64 of the pins are listed, and said", func(t *testing.T) {
			for _, n := range []int{maxItems, maxItems + 1} {
				p := newPins(&platform.Recipe{})
				p.swept = true
				for i := range n {
					p.all[i].changed = true
				}
				if out, more, _ := p.driven(); len(out) != maxItems || more != (n > maxItems) {
					t.Errorf("%d driven: %d listed, more %t", n, len(out), more)
				}
			}
			b := newBench(t)
			b.start()
			b.sweep()
			for i := range maxItems + 1 {
				b.proc.SetPin(fmt.Sprintf("gpio%c%d", 'A'+i/8, i%8), true)
			}
			b.sweep()
			if out := text(b.finish()); !strings.Contains(out,
				"gpioH7: rest 0, last 1, changes seen 1\n  and more, not listed\n") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("a sweep or a look at the trace with no emulator running leaves nothing spoiled", func(t *testing.T) {
			idle := &emulated.Controller{}
			p := newPins(&platform.Recipe{})
			p.sweep(idle)
			if _, _, unknown := p.driven(); unknown != "no sweep completed" {
				t.Errorf("the pins: %q", unknown)
			}
			path := filepath.Join(t.TempDir(), "trace")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, traceBytes+1); err != nil {
				t.Fatal(err)
			}
			if err := (&traceWatch{path: path}).check(idle); err != nil {
				t.Errorf("the trace: %v", err)
			}
		})
		unanswered := qemutest.Conf{Events: "i2c_recv\n" + emulated.UnansweredEvent + "\ni2c_send\n"}
		asked := []string{"-trace", "i2c_start_unanswered,file=i2c.trace"}
		for _, c := range []struct {
			name   string
			events string
		}{
			{"lists no such event", "i2c_recv\ni2c_send\n"},
			{"lists only an event with a longer name", emulated.UnansweredEvent + "_more\n"},
			{"names it past the bound on its list", strings.Repeat("x\n", 1<<19) + emulated.UnansweredEvent + "\n"},
		} {
			t.Run("an emulator that "+c.name+" is not asked to trace, and the list is not available", func(t *testing.T) {
				b := newBench(t)
				b.prog.Configure(b.prog.Path, qemutest.Conf{Events: c.events})
				b.start()
				if slices.Contains(b.proc.Args, "-trace") {
					t.Errorf("args %q", b.proc.Args)
				}
				r := b.finish()
				want := "i2c addresses asked for and not answered: not available: this emulator has no trace of them"
				if r.naksKnown || !strings.Contains(text(r), want) || !strings.Contains(string(r.File()), "# "+want) {
					t.Errorf("the report:\n%s", text(r))
				}
			})
		}
		t.Run("an emulator run without a sandbox is asked for its events without one", func(t *testing.T) {
			b := newBench(t)
			b.cfg.NoSandbox = true
			b.start()
			help, err := os.ReadFile(b.prog.Path + ".help")
			if err != nil || strings.Contains(string(help), "-sandbox") {
				t.Errorf("asked with %s, %v", help, err)
			}
			b.finish()
		})
		t.Run("the events are asked of the emulator with its sandbox's flag, and the trace is left in the run's directory",
			func(t *testing.T) {
				b := newBench(t)
				b.prog.Configure(b.prog.Path, unanswered)
				b.start()
				help, err := os.ReadFile(b.prog.Path + ".help")
				if err != nil {
					t.Fatalf("the events were not asked for: %v", err)
				}
				if got := strings.Contains(string(help), `"-sandbox","on,`); got == qemutest.NoSandbox {
					t.Errorf("asked with %s", help)
				}
				if i := slices.Index(b.proc.Args, "-trace"); i < 0 || !slices.Equal(b.proc.Args[i:i+2], asked) {
					t.Errorf("args %q", b.proc.Args)
				}
				if filepath.Dir(b.proc.Dir) != b.cfg.Dir {
					t.Errorf("the emulator runs in %q, not under %q", b.proc.Dir, b.cfg.Dir)
				}
				b.finish()
			})
		t.Run("an emulator that does not end its list is passed over at the bound", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, qemutest.Conf{Events: unanswered.Events, Hang: "trace"})
			b.launch()
			b.clk.AwaitArms(t, traceWait, 1)
			b.clk.Advance(traceWait)
			b.running()
			if slices.Contains(b.proc.Args, "-trace") {
				t.Errorf("args %q", b.proc.Args)
			}
			b.finish()
		})
		t.Run("the trace's addresses are listed by bus, with their counts, and in the file", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, unanswered)
			b.start()
			b.trace(line("i2c.4", 0x4a, 0) + "junk secret\n" + line("i2c.11", 0x0b, 1) + line("i2c.4", 0x0b, 0) +
				line("i2c.4", 0x4a, 0))
			r := b.finish()
			want := []Address{{"i2c.11", 0x0b, true, 1}, {"i2c.4", 0x0b, false, 1}, {"i2c.4", 0x4a, false, 2}}
			if !r.naksKnown || !slices.Equal(r.naks, want) || r.unparsed != 1 || r.moreNAKs || r.traceCut {
				t.Errorf("known %t, %v, unparsed %d", r.naksKnown, r.naks, r.unparsed)
			}
			none := ", no driver on the console\n"
			list := "  i2c.11:\n    0x0b receive, times: 1" + none + "  i2c.4:\n    0x0b send, times: 1" + none +
				"    0x4a send, times: 2" + none
			if out := text(r); !strings.Contains(out, "not answered:\n"+list) || !strings.Contains(out, "not understood: 1\n") ||
				strings.Contains(out, "secret") {
				t.Errorf("the report:\n%s", out)
			}
			if file := string(r.File()); !strings.Contains(file, "#   i2c.4:\n#     0x0b send, times: 1"+none) {
				t.Errorf("the file:\n%s", file)
			}
			loads(t, "boot", r.File())
		})
		t.Run("a trace past what is read of it is turned off, and the list said to be cut", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, unanswered)
			b.start()
			b.trace(line("i2c.4", 0x4a, 0))
			b.sweep()
			if saw := b.proc.Sync(); slices.Contains(saw, "trace-event-set-state") {
				t.Fatalf("a short trace was turned off: %q", saw)
			}
			if err := os.Truncate(filepath.Join(b.proc.Dir, emulated.TraceFile), traceBytes); err != nil {
				t.Fatal(err)
			}
			b.sweep()
			if saw := b.proc.Sync(); slices.Contains(saw, "trace-event-set-state") {
				t.Fatalf("a trace that is read whole was turned off: %q", saw)
			}
			if err := os.Truncate(filepath.Join(b.proc.Dir, emulated.TraceFile), traceBytes+1); err != nil {
				t.Fatal(err)
			}
			b.sweep()
			b.proc.Await("trace-event-set-state")
			if saw := b.proc.SyncFull(); !slices.Contains(saw, `trace-event-set-state {"enable":false,"name":"`+
				emulated.UnansweredEvent+`"}`) {
				t.Errorf("asked %q", saw)
			}
			b.sweep()
			if saw := b.proc.Sync(); slices.Contains(saw, "trace-event-set-state") {
				t.Errorf("turned off again: %q", saw)
			}
			r := b.finish()
			if !r.traceCut || !strings.Contains(text(r), "the trace was longer than is read") {
				t.Errorf("the report:\n%s", text(r))
			}
		})
		t.Run("a trace the monitor will not turn off stops the run", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, qemutest.Conf{Events: unanswered.Events, Refuse: "trace-event-set-state"})
			b.start()
			b.trace("")
			if err := os.Truncate(filepath.Join(b.proc.Dir, emulated.TraceFile), traceBytes+1); err != nil {
				t.Fatal(err)
			}
			b.clk.Advance(pinsEvery)
			out := text(b.wait())
			if !strings.Contains(out, "stopped: the trace could not be turned off") ||
				!strings.HasSuffix(out, "in-band interfaces: not asked: the trace could not be turned off\n") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("an empty trace lists none", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, unanswered)
			b.start()
			b.trace("")
			r := b.finish()
			if out := text(r); !r.naksKnown || !strings.Contains(out, "not answered: none\n") ||
				strings.Contains(out, "not understood") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("a trace that is not there is not available, and says so", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, unanswered)
			b.start()
			r := b.finish()
			if r.naksKnown || !strings.Contains(text(r), "not available: the trace could not be read") {
				t.Errorf("the report:\n%s", text(r))
			}
		})
		t.Run("more addresses than are kept, and a trace past the bound, are said", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, unanswered)
			b.start()
			var many strings.Builder
			for i := range maxItems + 1 {
				many.WriteString(line("i2c.0", i, 0))
			}
			many.WriteString(strings.Repeat(line("i2c.0", 0, 0), traceLines))
			b.trace(many.String())
			r := b.finish()
			if out := text(r); !strings.Contains(out, "and more, not listed") ||
				!strings.Contains(out, "the trace was longer than is read") {
				t.Errorf("the report:\n%s", out[max(0, len(out)-300):])
			}
		})
	})
	t.Run("T-EMUC-180", func(t *testing.T) {
		t.Run("a pin that toggles has each change between whole sweeps counted", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.sweep()
			for i := range 5 {
				b.proc.SetPin("gpioP7", i%2 == 0)
				b.sweep()
			}
			b.proc.SetPin("gpioZ0", true)
			b.sweep()
			b.sweep()
			r := b.finish()
			want := []Pin{{"gpioP7", false, true, 5}, {"gpioZ0", false, true, 1}}
			if !slices.Equal(r.pins, want) || !strings.Contains(text(r), "gpioP7: rest 0, last 1, changes seen 5\n") {
				t.Errorf("pins %v:\n%s", r.pins, text(r))
			}
		})
		t.Run("a level a reset put back to rest is not a change of the firmware's", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.sweep()
			b.proc.SetPin("gpioZ0", true)
			b.sweep()
			b.proc.Glitch()
			b.sweep()
			b.proc.SetPin("gpioZ0", true)
			b.sweep()
			if r := b.finish(); !slices.Equal(r.pins, []Pin{{"gpioZ0", false, true, 1}}) {
				t.Errorf("pins %v", r.pins)
			}
		})
		t.Run("a pin seen back at rest after each restart counts only the firmware driving it again", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.sweep()
			b.proc.SetPin("gpioZ0", true)
			b.sweep()
			for range 3 {
				b.proc.Glitch()
				b.sweep()
				b.proc.SetPin("gpioZ0", false)
				b.sweep()
				b.sweep()
				b.proc.SetPin("gpioZ0", true)
				b.sweep()
			}
			if r := b.finish(); !slices.Equal(r.pins, []Pin{{"gpioZ0", false, true, 4}}) {
				t.Errorf("pins %v", r.pins)
			}
		})
	})
}

func (b *bench) trace(text string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.proc.Dir, emulated.TraceFile), []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// loads writes file into a test roost's platform tree as the BMC's emulation file and loads it as roost check does.
func loads(t *testing.T, tree string, file []byte) *platform.Recipe {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testing/roost/platforms/"+tree)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "emulation"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "emulation", "bmc.yaml"), file, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := platform.LoadBundles(os.DirFS(dir), []string{"b1"})
	if err != nil {
		t.Fatalf("the printed file is refused: %v\n%s", err, file)
	}
	r, ok := p[0].Emulation["bmc"].For("")
	if !ok {
		t.Fatal("no recipe for every level")
	}
	return r
}

func TestPrintedFile(t *testing.T) {
	t.Run("T-EMUC-093", func(t *testing.T) {
		t.Run("a run that answered: the storage, port and a bound with room over its answer", func(t *testing.T) {
			b := newBench(t)
			b.status.Store(http.StatusOK)
			b.cfg.Memory = 512 << 20
			b.noPins()
			b.start()
			b.sweep()
			b.clk.AwaitArms(t, time.Second, 1)
			b.clk.Advance(2 * time.Second) // below the poll's own bound, which a longer move would pass
			b.clk.AwaitArms(t, linger, lingers)
			b.clk.Advance(linger)
			r := b.wait()
			rec := loads(t, "boot", r.File())
			if strings.Contains(string(r.File()), "did not answer") {
				t.Errorf("the file:\n%s", r.File())
			}
			if rec.Machine.Type != "ast2600-evb" || rec.Machine.Memory != 512<<20 || len(rec.Storage) != 1 ||
				rec.Storage[0].As != "flash" || rec.Storage[0].Size != platform.Size(len(emutest.Image())) ||
				len(rec.Network) != 1 || rec.Network[0] != (platform.RecipePort{Port: "eth0", Serves: true}) ||
				rec.Ready.Within != time.Minute {
				t.Errorf("the file reads as %+v", rec)
			}
		})
		t.Run("the bound has room over the answer's time, within 30 minutes", func(t *testing.T) {
			for at, want := range map[time.Duration]time.Duration{0: time.Minute, 30 * time.Second: time.Minute,
				100 * time.Second: 4 * time.Minute, 20 * time.Minute: MaxWithin} {
				r := &Report{reached: []Reached{{StageRedfish, at}}}
				if r.bound(within); r.recipe.Ready.Within != want {
					t.Errorf("an answer at %v: %v, want %v", at, r.recipe.Ready.Within, want)
				}
			}
		})
		t.Run("what the lists leave out is said in the file too, and an empty one says none", func(t *testing.T) {
			r := &Report{naksKnown: true, moreNAKs: true, traceCut: true}
			file := string(r.File())
			for _, want := range []string{"the firmware drove: none\n", "#   and more, not listed\n",
				"#   the trace was longer than is read"} {
				if !strings.Contains(file, want) {
					t.Errorf("no %q in:\n%s", want, file)
				}
			}
		})
		t.Run("the run has the bound and the memory asked for, else the given memory", func(t *testing.T) {
			b := newBench(t)
			e, err := platform.ParseEmulation([]byte(givenFile))
			if err != nil {
				t.Fatal(err)
			}
			b.cfg.Recipe = &e.Recipes[0]
			b.cfg.Recipe.Machine.Memory = 256 << 20
			rec, err := recipe(b.cfg)
			if err != nil || rec.Ready.Within != within || rec.Machine.Memory != 256<<20 {
				t.Errorf("%+v, %v", rec, err)
			}
		})
		t.Run("a run that did not answer: the bound as used, and the pins driven as comments", func(t *testing.T) {
			b := newBench(t)
			b.start()
			b.sweep()
			b.proc.SetPin("gpioB2", true)
			b.sweep()
			r := b.finish()
			if rec := loads(t, "boot", r.File()); rec.Ready.Within != within {
				t.Errorf("ready within %v", rec.Ready.Within)
			}
			note := "# The service root did not answer within the 10m0s this run had: the bound below is that, and may be " +
				"too short.\n"
			if file := string(r.File()); !strings.Contains(file, "#   gpioB2: rest 0, last 1, changes seen 1") ||
				!strings.Contains(file, note) {
				t.Errorf("the file:\n%s", r.File())
			}
		})
		t.Run("a given file's recipe is run without its parts and printed with them", func(t *testing.T) {
			b := newBench(t)
			e, err := platform.ParseEmulation([]byte(givenFile))
			if err != nil {
				t.Fatal(err)
			}
			b.cfg.Recipe = &e.Recipes[0]
			b.start()
			if slices.ContainsFunc(b.proc.Args, func(a string) bool { return strings.Contains(a, "i2c-extern") }) {
				t.Errorf("parts are served: %q", b.proc.Args)
			}
			got := loads(t, "relay", b.finish().File())
			if got.Environment == nil || len(got.Environment.Set) != 2 || got.Environment.Set[1].Value.MAC != "eth0" ||
				got.Lines["power-out"].Pin != "gpioG0" || len(got.I2C) != 1 || got.Machine.Type != "ast2600-evb" {
				t.Errorf("the file reads as %+v", got)
			}
		})
		t.Run("a given file's parts that need the tree are left out of the run, said so, and printed", func(t *testing.T) {
			b := newBench(t)
			e, err := platform.ParseEmulation([]byte(givenTreeParts))
			if err != nil {
				t.Fatal(err)
			}
			b.cfg.Recipe = &e.Recipes[0]
			b.start()
			if slices.ContainsFunc(b.proc.Args, func(a string) bool { return strings.Contains(a, "flash1.img") }) {
				t.Errorf("the held flash is attached: %q", b.proc.Args)
			}
			r := b.finish()
			want := ignoredHead + ":\n  pmbus part at i2c/1\n  pldm part at i2c/2\n  cpld-config part at i2c/3\n" +
				"  held flash at storage/1\n"
			if !strings.Contains(text(r), want) {
				t.Errorf("no %q in:\n%s", want, text(r))
			}
			printed, err := platform.ParseEmulation(r.File())
			if err != nil {
				t.Fatalf("the printed file: %v", err)
			}
			got := printed.Recipes[0]
			if len(got.I2C) != 4 || got.I2C[1].Kind != platform.PartPMBus || got.I2C[2].Kind != platform.PartPLDM ||
				got.I2C[3].Kind != platform.PartCPLDConfig || len(got.Storage) != 2 || got.Storage[1].Holds == nil {
				t.Errorf("the printed file reads as %+v", got)
			}
		})
		t.Run("a given file with no such part says nothing is left out", func(t *testing.T) {
			b := newBench(t)
			e, err := platform.ParseEmulation([]byte(givenFile))
			if err != nil {
				t.Fatal(err)
			}
			b.cfg.Recipe = &e.Recipes[0]
			b.start()
			if out := text(b.finish()); strings.Contains(out, ignoredHead) {
				t.Errorf("an ignored part is told:\n%s", out)
			}
		})
	})
}

func truncate(b *bench, size int64) {
	b.t.Helper()
	if err := os.Truncate(b.cfg.Image, size); err != nil {
		b.t.Fatal(err)
	}
}

const givenFile = `apiVersion: roost/v1
kind: Emulation
recipes:
  - machine: {type: other-bmc}
    storage:
      - {as: flash, size: 32KiB, pieces: [{at: 0}]}
    environment:
      at: 16KiB
      size: 4KiB
      set: {bootcmd: "run x", ethaddr: {mac: eth0}}
    network: [{port: eth0, serves: true}]
    lines: {power-out: {pin: gpioG0, active: low}}
    i2c: [{bus: i2c.4, address: 0x4a, kind: sensor, signal: chassis.power0}]
`

// givenTreeParts has a part of each kind, and a held flash, that the probe cannot run without the platform tree.
const givenTreeParts = `apiVersion: roost/v1
kind: Emulation
recipes:
  - machine: {type: other-bmc}
    storage:
      - {as: flash, size: 32KiB, pieces: [{at: 0}]}
      - {as: flash, index: 2, size: 64MiB, holds: {component: bios, firmware: fw, format: ffs}}
    network: [{port: eth0, serves: true}]
    i2c:
      - {bus: i2c.4, address: 0x4a, kind: sensor, signal: chassis.power0}
      - {bus: i2c.1, address: 0x22, kind: pmbus, chip: mp5990, of: efuse0,
         signals: {vin: efuse0.vin, vout: efuse0.vout, iout: efuse0.iout, pin: efuse0.pin, temp: efuse0.temp}}
      - {bus: i2c.1, address: 0x1d, kind: pldm, controller: 0x10, of: gpu1, firmware: fw, iana: 32473,
         uuid: 6f9c2b7e-1a4d-4c3b-9f2e-5d8a1b0c7e43, component: 1}
      - {bus: i2c.14, address: 0x40, kind: cpld-config, chip: lcmxo3lf-4300c, of: gpu1, firmware: fw}
`

func TestNotStarted(t *testing.T) {
	t.Run("a run that does not start", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			spoil func(*bench)
			word  string
		}{
			{"an emulator that is missing", func(b *bench) { b.cfg.QEMU += "-nothing" }, "cannot be run"},
			{"an emulator that dies at once", func(b *bench) {
				b.prog.Configure(b.prog.Path, qemutest.Conf{Die: "qemu: secret words\n"})
			}, "did not start"},
		} {
			t.Run(c.name+" is the stage qemu, with a word and a file", func(t *testing.T) {
				b := newBench(t)
				var log bytes.Buffer
				b.cfg.Log = &log
				c.spoil(b)
				r, err := Run(context.Background(), b.cfg)
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if r.Furthest() != StageQEMU || r.Answered() || !strings.Contains(text(r), c.word) || len(r.File()) == 0 {
					t.Errorf("last %v:\n%s", r.Furthest(), text(r))
				}
				loads(t, "boot", r.File())
				if r.end != StageQEMU || !strings.Contains(text(r), "drove: not known: the emulator did not start\n") {
					t.Errorf("at the end %v:\n%s", r.end, text(r))
				}
				if !strings.Contains(text(r), "not answered: not available: the emulator did not start") {
					t.Errorf("the report:\n%s", text(r))
				}
				if strings.Contains(text(r), "secret words") {
					t.Error("the report quotes the emulator")
				}
			})
		}
		t.Run("an emulator that dies at once has its words kept and told, and the flag to try only where its sandbox stopped it",
			func(t *testing.T) {
				for _, c := range []struct {
					name        string
					unsandboxed bool
					words       string
					hint        bool
				}{
					{"built without one", qemutest.NoSandbox, "qemu: -sandbox on: not enabled\n", !qemutest.NoSandbox},
					{"refused by the kernel", qemutest.NoSandbox, "qemu: seccomp filter not loaded\n", !qemutest.NoSandbox},
					{"a flash too small", qemutest.NoSandbox, "qemu: secret words: requires 2 bytes, provides 1\n", false},
					{"run outside it", true, "qemu: -sandbox on: not enabled\n", false},
				} {
					b := newBench(t)
					var log bytes.Buffer
					b.cfg.Log, b.cfg.NoSandbox = &log, c.unsandboxed
					b.prog.Configure(b.prog.Path, qemutest.Conf{Die: c.words})
					r, err := Run(context.Background(), b.cfg)
					if err != nil {
						t.Fatalf("%s: Run: %v", c.name, err)
					}
					if !bytes.Equal(r.emulator, []byte(c.words)) || log.String() != c.words {
						t.Errorf("%s: kept %q, told %q", c.name, r.emulator, log.String())
					}
					if !strings.HasPrefix(r.stopped, "the emulator did not start as the recipe gives it") ||
						strings.Contains(r.stopped, "--no-sandbox") != c.hint || strings.Contains(r.stopped, "qemu") {
						t.Errorf("%s: %q", c.name, r.stopped)
					}
				}
			})
		t.Run("the largest bound and flash are taken", func(t *testing.T) {
			b := newBench(t)
			b.cfg.Within = MaxWithin
			if err := os.Truncate(b.cfg.Image, maxFlash); err != nil {
				t.Fatal(err)
			}
			if _, err := recipe(b.cfg); err != nil {
				t.Error(err)
			}
		})
		for _, c := range []struct {
			name  string
			spoil func(*bench)
			want  error
		}{
			{"an image that is not there", func(b *bench) { b.cfg.Image += "-nothing" }, emulated.ErrImage},
			{"a machine name outside the form", func(b *bench) { b.cfg.Machine = "a,b" }, emulated.ErrSettings},
			{"a memory that is no whole MiB", func(b *bench) { b.cfg.Memory = 1000 }, emulated.ErrSettings},
			{"a bound over 30 minutes", func(b *bench) { b.cfg.Within = time.Hour }, emulated.ErrSettings},
			{"a bound of nothing", func(b *bench) { b.cfg.Within = 0 }, emulated.ErrSettings},
			{"an image that is empty", func(b *bench) { truncate(b, 0) }, emulated.ErrImageSize},
			{"an image past the largest flash", func(b *bench) { truncate(b, maxFlash+1) }, emulated.ErrImageSize},
			{"an image that is a pipe", func(b *bench) {
				b.cfg.Image += "-pipe"
				if err := syscall.Mkfifo(b.cfg.Image, 0o600); err != nil {
					b.t.Fatal(err)
				}
			}, emulated.ErrImage},
			{"an image that does not fit the given storage", func(b *bench) {
				b.cfg.Recipe = &platform.Recipe{Storage: []platform.RecipeStorage{{As: "flash", Size: 16,
					Pieces: []platform.RecipePiece{{}}}}, Network: []platform.RecipePort{{Port: "eth0", Serves: true}}}
			}, emulated.ErrImageSize},
		} {
			t.Run(c.name+" is refused", func(t *testing.T) {
				b := newBench(t)
				c.spoil(b)
				if r, err := Run(context.Background(), b.cfg); !errors.Is(err, c.want) || r != nil {
					t.Errorf("Run: %v, %v; want %v", r, err, c.want)
				}
			})
		}
	})
}

func TestDriversAtAddresses(t *testing.T) {
	traced := qemutest.Conf{Events: emulated.UnansweredEvent + "\n"}
	t.Run("T-EMUC-182", func(t *testing.T) {
		t.Run("an unanswered address has the driver the console bound there, by the bus's number", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, traced)
			b.start()
			b.write("[    3.2] pca953x 0-0041: failed writing register\r\n[    3.3] vendorchip 1-0022: probe failed\r\n")
			b.trace(line("aspeed.i2c.bus.0", 0x41, 0) + line("aspeed.i2c.bus.10", 0x41, 0) + line("aspeed.i2c.bus.1", 0x22, 1) +
				line("aspeed.i2c.bus.0", 0x50, 1))
			r := b.finish()
			out, file := text(r), string(r.File())
			for _, want := range []string{
				"  aspeed.i2c.bus.0:\n    0x41 send, times: 1, driver pca953x\n" +
					"    0x50 receive, times: 1, no driver on the console\n",
				"  aspeed.i2c.bus.1:\n    0x22 receive, times: 1, driver another driver\n",
				"  aspeed.i2c.bus.10:\n    0x41 send, times: 1, no driver on the console\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("the report lacks %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, "vendorchip") || !strings.Contains(file, "#     0x41 send, times: 1, driver pca953x\n") {
				t.Errorf("the report:\n%s\nthe file:\n%s", out, file)
			}
		})
		t.Run("a bus whose name ends in no number is joined to no driver", func(t *testing.T) {
			b := newBench(t)
			b.prog.Configure(b.prog.Path, traced)
			b.start()
			b.write("pca953x 0-0041: x\r\n")
			b.trace(line("mux.0x", 0x41, 0) + line("i2c-0", 0x41, 0))
			if out := text(b.finish()); strings.Contains(out, "driver") {
				t.Errorf("the report:\n%s", out)
			}
		})
	})
}

func TestNamedLines(t *testing.T) {
	t.Run("T-EMUC-184", func(t *testing.T) {
		t.Run("the report lists the lines the image's device tree names, and names the main pins", func(t *testing.T) {
			b := newBench(t)
			b.boardImage()
			b.start()
			b.sweep()
			b.proc.SetPin("gpioN7", true)
			b.proc.SetPin("gpioA1", true)
			b.sweep()
			r := b.finish()
			out, file := text(r), string(r.File())
			for _, want := range []string{"  gpioA1: rest 0, last 1, changes seen 1\n",
				"  gpioN7: rest 0, last 1, changes seen 1, named HEARTBEAT_N\n",
				"gpio lines the image's device tree names:\n  /ahb/apb/gpio@1e780800, gpio controller:\n    2 SECOND_0\n" +
					"  /ahb/apb/gpio@1e780000, gpio controller, the main one:\n    gpioB0 BATTERY\n    gpioN7 HEARTBEAT_N\n" +
					"  /ahb/apb/sgpiom@1e780500, serial gpio controller, which the emulator does not have:\n    1 PWRGD_CPU0\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("the report lacks %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, "secret") ||
				!strings.Contains(file, "#   gpioN7: rest 0, last 1, changes seen 1, named HEARTBEAT_N\n") {
				t.Errorf("the report:\n%s\nthe file:\n%s", out, file)
			}
		})
		t.Run("an image with no device tree says none", func(t *testing.T) {
			b := newBench(t)
			b.start()
			if out := text(b.finish()); !strings.Contains(out, "gpio lines the image's device tree names: none\n") {
				t.Errorf("the report:\n%s", out)
			}
		})
	})
}

// boardImage has the bench's image hold the device tree of board.
func (b *bench) boardImage() {
	b.t.Helper()
	image := emutest.Image()
	copy(image[len(image)/2:], build(board))
	if err := os.WriteFile(b.cfg.Image, image, 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func TestWatchedInputs(t *testing.T) {
	t.Run("T-EMUC-185", func(t *testing.T) {
		word := func(at, v uint32) (string, string) {
			return fmt.Sprintf("xp /1wx %#x", at), fmt.Sprintf("%016x: %#08x\r\n", at, v)
		}
		t.Run("the inputs with their interrupt on are listed, by their names", func(t *testing.T) {
			b := newBench(t)
			b.boardImage()
			b.start()
			b.proc.Monitor("0000000000000000: 0x00000000\r\n")
			for _, w := range [][2]uint32{{0x1e780004, 0x100}, {0x1e780008, 0x300}, {0x1e7800e8, 0x8000}, {0x1e7801ec, 1}} {
				b.proc.MonitorFor(word(w[0], w[1]))
			}
			r := b.finish()
			want := watches + ":\n  gpioB1\n  gpioN7, named HEARTBEAT_N\n"
			if !slices.Equal(r.watched, []string{"gpioB1", "gpioN7"}) || !strings.Contains(text(r), want) {
				t.Errorf("watched %q:\n%s", r.watched, text(r))
			}
		})
		t.Run("an answer of the monitor that is no word leaves them not known", func(t *testing.T) {
			b := newBench(t)
			b.boardImage()
			b.start()
			b.proc.Monitor("Cannot access memory\r\n")
			if r := b.finish(); len(r.watched) != 0 ||
				!strings.Contains(text(r), watches+": not known: the monitor did not read the controller's registers\n") {
				t.Errorf("watched %q:\n%s", r.watched, text(r))
			}
		})
		t.Run("an image with no main controller does not have them asked", func(t *testing.T) {
			b := newBench(t)
			b.start()
			r := b.finish()
			why := "the image's device tree names no line of the main gpio controller"
			if !strings.Contains(text(r), watches+": not known: "+why+"\n") {
				t.Errorf("the report:\n%s", text(r))
			}
		})
	})
}

func TestHostPorts(t *testing.T) {
	t.Run("T-EMUC-190", func(t *testing.T) {
		snoops := func(b *bench, on, ports uint32) {
			b.proc.Monitor("0000000000000000: 0x00000000\r\n")
			b.proc.MonitorFor("xp /1wx 0x1e789080", fmt.Sprintf("000000001e789080: %#08x\r\n", on))
			b.proc.MonitorFor("xp /1wx 0x1e789090", fmt.Sprintf("000000001e789090: %#08x\r\n", ports))
		}
		for _, c := range []struct {
			name      string
			on, ports uint32
			want      string
			key       bool
		}{
			{"the POST port on the first channel", 0x3, 0x80, ":\n  0x80\n", true},
			{"both channels", 0xf, 0x00820080, ":\n  0x80\n  0x82\n", true},
			{"the POST port on the second channel alone", 0xc, 0x00800000, ":\n  0x80\n", false},
			{"another port", 0x3, 0x3f8, ":\n  0x3f8\n", false},
			{"a port that is not enabled", 0x2, 0x80, ": none\n", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				b := newBench(t)
				b.boardImage()
				b.start()
				snoops(b, c.on, c.ports)
				r := b.finish()
				if !strings.Contains(text(r), snooped+c.want) || strings.Contains(string(r.File()), "post-codes: true") != c.key {
					t.Errorf("want %q, and the key %t:\n%s\n%s", c.want, c.key, text(r), r.File())
				}
			})
		}
		t.Run("a controller of the SoC that names no line says it as well", func(t *testing.T) {
			b := newBench(t)
			image := emutest.Image()
			copy(image[len(image)/2:], build(dtNode{kids: []dtNode{{name: "gpio@1e780000", compatible: "aspeed,ast2600-gpio"}}}))
			if err := os.WriteFile(b.cfg.Image, image, 0o600); err != nil {
				t.Fatal(err)
			}
			b.start()
			snoops(b, 3, 0x80)
			if r := b.finish(); !strings.Contains(text(r), snooped+":\n  0x80\n") {
				t.Errorf("the report:\n%s", text(r))
			}
		})
		t.Run("a monitor that does not read them leaves them not known", func(t *testing.T) {
			b := newBench(t)
			b.boardImage()
			b.start()
			b.proc.Monitor("Cannot access memory\r\n")
			if r := b.finish(); !strings.Contains(text(r), snooped+": not known: the monitor did not read their registers\n") {
				t.Errorf("the report:\n%s", text(r))
			}
		})
		t.Run("an image that does not name its SoC has them not asked", func(t *testing.T) {
			b := newBench(t)
			b.start()
			if out := text(b.finish()); !strings.Contains(out, snooped+": not known: the image's device tree does not say") {
				t.Errorf("the report:\n%s", out)
			}
		})
	})
}
