// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

var epoch = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

const (
	failsafe = qemutest.Failsafe
	kib      = 1 << 10
	macText  = "02:00:00:aa:bb:cc"
)

// service is the firmware's service as the test plays it: a TLS server that answers the service root as told, and sends
// a client on to location where one is set.
type service struct {
	*httptest.Server
	status   atomic.Int32
	location atomic.Pointer[string]
	hits     chan struct{}
}

func newService(t *testing.T) *service {
	s := &service{hits: make(chan struct{}, 1<<16)}
	s.status.Store(http.StatusServiceUnavailable)
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/redfish/v1/" || r.Method != http.MethodGet {
			t.Errorf("the service was asked %s %s", r.Method, r.URL.Path)
		}
		if r.TLS.ServerName != "" {
			t.Errorf("the service was asked as %q", r.TLS.ServerName)
		}
		select {
		case s.hits <- struct{}{}:
		default:
		}
		if l := s.location.Load(); l != nil {
			w.Header().Set("Location", *l)
		}
		w.WriteHeader(int(s.status.Load()))
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // a poll the controller gives up on is no fault of the service
	t.Cleanup(s.Close)
	return s
}

// at starts the service on the controller's forward, once.
func (s *service) at(t *testing.T, c *Controller) {
	t.Helper()
	if s.URL != "" {
		return
	}
	ln, err := net.Listen("unix", c.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	s.Listener.Close()
	s.Listener = ln
	s.StartTLS()
}

// hit waits until the service has been asked once more than it was.
func (s *service) hit(t *testing.T) {
	t.Helper()
	await.Within(t, s.hits, "a request to the service")
}

type told struct {
	Word
	at time.Time // the clock's time as the word was told
}

// rig is a controller's surroundings: the fake program, a directory, a clock, a service, the words queued and told, and
// the console's text as the controller took it.
type rig struct {
	t     *testing.T
	prog  *qemutest.Program
	clk   *clocktest.Spy
	svc   *service
	dir   string
	image string
	log   await.Output
	words chan told
	kcs   *kcsBMC // the firmware's side of the KCS channel, where a test plays it
	mute  bool    // no service is played at the forward, where the test plays its own

	mu      sync.Mutex
	queued  []Word        // every word the controller queued, in order
	taken   int           // how many of them the test has taken as told
	console []byte        // the console's text as the controller last took it
	sig     chan struct{} // closed, and made anew, at each word queued and each text taken
}

func newRig(t *testing.T) *rig {
	t.Helper()
	p := qemutest.NewProgram(t)
	r := &rig{t: t, prog: p, clk: clocktest.NewSpy(epoch), svc: newService(t), dir: filepath.Join(p.Root, "bmc"),
		words: make(chan told, 64), sig: make(chan struct{})}
	r.image = filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(r.image, emutest.Image(), 0o640); err != nil {
		t.Fatal(err)
	}
	return r
}

// recipe is a small board, as loaded: a boot flash of 32 KiB with its environment in the middle, a second of 8 KiB, an
// eMMC of 1 MiB.
func recipe(within time.Duration) *platform.Recipe {
	return &platform.Recipe{
		Machine: platform.RecipeMachine{Type: "ast2600-evb"},
		Storage: []platform.RecipeStorage{
			{As: "flash", Index: indexed(0), Size: 32 * kib, Pieces: []platform.RecipePiece{{At: 4 * kib}, {At: 0, Length: kib}}},
			{As: "flash", Index: indexed(2), Size: 8 * kib},
			{As: "emmc", Index: indexed(2), Size: 1 << 20, Pieces: []platform.RecipePiece{{At: 512, Length: kib}}},
		},
		Environment: &platform.RecipeEnv{At: 16 * kib, Size: 4 * kib, Set: platform.EnvSet{
			{Name: "bootcmd", Value: platform.EnvValue{Text: "run x"}},
			{Name: "ethaddr", Value: platform.EnvValue{MAC: "eth0"}},
		}},
		Network: []platform.RecipePort{{Port: "eth0", Serves: true}},
		Ready:   platform.RecipeReady{Within: within},
	}
}

func (r *rig) config(rec *platform.Recipe) Config {
	cfg := Config{QEMU: r.prog.Path, Directory: r.dir, Image: r.image, Recipe: rec, MACs: at(macOne),
		Clock: r.clk, Log: &r.log, Tell: func(w Word) {
			if !ofReset(w) { // every reset of the firmware's tells one, which the tests of those words take themselves
				r.words <- told{w, r.clk.Now()}
			}
		}}
	cfg.onQueued = func(w Word) {
		if !ofReset(w) {
			r.note(func() { r.queued = append(r.queued, w) })
		}
	}
	cfg.onConsole = func(b []byte) { r.note(func() { r.console = b }) }
	return cfg
}

// ofReset says whether w tells of a reset and of nothing that came of it.
func ofReset(w Word) bool { return w.Kind == Restarted || w.Kind == StartedOver }

// note records what f does, and wakes what waits on the rig.
func (r *rig) note(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
	close(r.sig)
	r.sig = make(chan struct{})
}

// await returns once done, read under the rig's lock, holds.
func (r *rig) await(what string, done func() bool) {
	r.t.Helper()
	for {
		r.mu.Lock()
		ok, sig := done(), r.sig
		r.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-sig:
		case <-time.After(failsafe):
			r.t.Fatalf("%s never came", what)
		}
	}
}

// awaitQueued returns once the controller has queued n words in all.
func (r *rig) awaitQueued(n int) {
	r.t.Helper()
	r.await("a word queued", func() bool { return len(r.queued) >= n })
}

// awaitConsole returns the console's text once the controller has taken marker from it.
func (r *rig) awaitConsole(marker string) []byte {
	r.t.Helper()
	r.await("the console's "+marker, func() bool { return bytes.Contains(r.console, []byte(marker)) })
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.console
}

// open opens a controller, whose proof process has gone by the time it returns, and closes it when the test ends.
func (r *rig) open(rec *platform.Recipe) *Controller { return r.openWith(r.config(rec)) }

func (r *rig) openWith(cfg Config) *Controller {
	r.t.Helper()
	c, err := Open(cfg)
	if err != nil {
		r.t.Fatalf("Open: %v", err)
	}
	r.t.Cleanup(c.Close)
	if !r.mute {
		r.svc.at(r.t, c)
	}
	if proof := r.prog.Next(); proof.Alive() {
		r.t.Fatal("the proof of the command line left its process")
	}
	return c
}

// start starts the controller and returns the process it ran, once that has been given the order to run.
func (r *rig) start(c *Controller) *qemutest.Proc {
	r.t.Helper()
	c.Start()
	f := r.prog.Next()
	f.Await("cont")
	f.Sync()
	return f
}

// running is start, returned once the run has armed its poll, which it does once the monitor has answered its order to run:
// an advance of the clock before then could time the answer out and end the run.
func (r *rig) running(c *Controller) *qemutest.Proc {
	r.t.Helper()
	f := r.start(c)
	r.clk.AwaitArms(r.t, pollEvery, 1)
	return f
}

// word is the next word told, waited for.
func (r *rig) word() told {
	r.t.Helper()
	select {
	case w := <-r.words:
		r.mu.Lock()
		r.taken++
		r.mu.Unlock()
		return w
	case <-time.After(failsafe):
		r.t.Fatal("no word told")
		return told{}
	}
}

// noWord requires that the controller has queued no word beyond those the test has taken. The caller has first reached
// the point by which a word would have been queued.
func (r *rig) noWord() {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queued) > r.taken {
		r.t.Fatalf("queued %+v", r.queued[r.taken:])
	}
}

// quiet closes the controller, by which every goroutine that could queue a word has ended, and requires that none was
// queued beyond those the test has taken.
func (r *rig) quiet(c *Controller) {
	r.t.Helper()
	c.Close()
	r.noWord()
}

// consoleFile is what the controller kept of its console, or nil where it kept nothing.
func (r *rig) consoleFile() []byte {
	b, err := os.ReadFile(filepath.Join(r.dir, "console.log"))
	if err != nil {
		return nil
	}
	return b
}

// rawEnv is a boot environment as U-Boot keeps it, made by hand: the entries, an empty one to end them, zeros to size, and
// the CRC of what follows it.
func rawEnv(size int, entries ...string) []byte {
	b := make([]byte, size)
	at := 4
	for _, e := range entries {
		at += copy(b[at:], e) + 1
	}
	binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(b[4:]))
	return b
}

// reCRC makes b's CRC hold for what it now says.
func reCRC(b []byte) []byte {
	binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(b[4:]))
	return b
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func platformImage(sha string) platform.RecipeImage { return platform.RecipeImage{SHA256: sha} }

func contains(s, sub string) bool { return strings.Contains(s, sub) }
