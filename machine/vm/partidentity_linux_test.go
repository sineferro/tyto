// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine/backend"
)

// cardProgram is the control socket of a program that serves a device: what it was sent, each body in order, and what it answers
// with, 204 until it is told otherwise.
type cardProgram struct {
	mu     sync.Mutex
	sent   []string
	answer func(w http.ResponseWriter, r *http.Request, body string)
	calls  chan string // each call as it comes, where the test takes them
}

func (p *cardProgram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	p.mu.Lock()
	p.sent = append(p.sent, body)
	answer := p.answer
	p.mu.Unlock()
	if r.Method != "POST" || r.URL.Path != "/v0/card/identity" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	p.calls <- body
	if answer == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	answer(w, r, body)
}

// answers has the program answer so from its next call on.
func (p *cardProgram) answers(f func(w http.ResponseWriter, r *http.Request, body string)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = f
}

// took is what the program was sent since the last time.
func (p *cardProgram) took() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.sent
	p.sent = nil
	return out
}

func (p *cardProgram) called(t *testing.T) (body string) {
	t.Helper()
	within(t, "a call of the program", func() { body = <-p.calls })
	return body
}

func status(code int) func(http.ResponseWriter, *http.Request, string) {
	return func(w http.ResponseWriter, _ *http.Request, _ string) { w.WriteHeader(code) }
}

// hangs answers nobody, until who asked has gone.
func hangs(_ http.ResponseWriter, r *http.Request, _ string) { <-r.Context().Done() }

// controls has a program take identities at the control socket named name.
func (r *rig) controls(name string) *cardProgram {
	p := &cardProgram{calls: make(chan string, 1024)}
	s := &http.Server{Handler: p, ReadHeaderTimeout: failsafe}
	l := r.listens(name)
	go func() { _ = s.Serve(l) }()
	r.t.Cleanup(func() { s.Close() })
	return p
}

// numbered is a part's numbers, which a test may change.
type numbered struct {
	mu sync.Mutex
	id PartIdentity
}

func (n *numbered) is(id PartIdentity) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.id = id
}

func (n *numbered) read(part string) PartIdentity {
	n.mu.Lock()
	defer n.mu.Unlock()
	if part != "c" {
		return PartIdentity{Serial: "of " + part}
	}
	return n.id
}

func TestSlotIdentity(t *testing.T) {
	const (
		in, back = `{"c":20}`, `{"c":21}`
		out      = `{}`
		first    = `{"serialNumber":"S-1","partNumber":"P-1","mac":"02:00:5e:00:10:01","guid":"02:00:5e:03:00:00:10:01",` +
			`"nodeGuid":"02:00:5e:03:00:00:10:00"}`
		second = `{"serialNumber":"S-2"}`

		unanswered = "slot 2 without its device, as no program answers at its control socket"
		untaken    = "slot 2 without its device, as its program did not take the identity of the part"
		inUse      = "slot 2 without its device, as another connection has it still"
	)
	whole := PartIdentity{Serial: "S-1", PartNumber: "P-1", MAC: "02:00:5e:00:10:01", GUID: "02:00:5e:03:00:00:10:01",
		NodeGUID: "02:00:5e:03:00:00:10:00"}
	// set is a VM whose slot 2 has the part c and a control socket, at which the program answers unless there is none.
	set := func(t *testing.T, functions int, listens ...string) (*rig, *VM, *cardProgram, *numbered) {
		t.Helper()
		r := newRig(t)
		var program *cardProgram
		for _, name := range listens {
			if name == "control" {
				program = r.controls(name)
			} else {
				r.listens(name)
			}
		}
		at := func(name string) string { return filepath.Join(r.root, name) }
		c := r.config()
		c.Slots = Slots{2: {Socket: at("card"), Part: "c", Control: at("control")}}
		if functions > 0 {
			c.Slots[2] = Slot{Socket: at("card"), Part: "c", Control: at("control"), Functions: Functions{functions, at("f%f")}}
		}
		numbers := &numbered{id: whole}
		c.PartIdentity = numbers.read
		return r, r.openWith(c), program, numbers
	}
	has := func(f *fake) bool { return strings.Contains(strings.Join(f.Args, " "), "slotdev2") }
	started := func(t *testing.T, r *rig) *fake {
		t.Helper()
		f := r.next()
		f.Sync()
		return f
	}
	wantTook := func(t *testing.T, p *cardProgram, want ...string) {
		t.Helper()
		if got := p.took(); !slices.Equal(got, want) {
			t.Errorf("the program was sent\n%q, want\n%q", got, want)
		}
	}
	// unmet has the slots looked at, which tells no program anything before its time, and then wants the slot's word, and one
	// timer where there is one.
	unmet := func(t *testing.T, r *rig, v *VM, want ...string) {
		t.Helper()
		tended(t, v)
		if len(want) > 0 {
			must(t, r.clk.BlockUntil(1, failsafe))
		}
		if got := v.Unmet(); !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
	}

	t.Run("T-HOST-118", func(t *testing.T) {
		r, v, p, numbers := set(t, 0, "card", "control")
		wantTook(t, p) // of the run that proved the settings
		reached, goOn := make(chan struct{}), make(chan struct{})
		p.answers(func(w http.ResponseWriter, _ *http.Request, _ string) {
			reached <- struct{}{}
			<-goOn
			w.WriteHeader(http.StatusNoContent)
		})
		done := make(chan struct{})
		go func() { v.Do(partOrder(backend.Start, 1, in)); close(done) }()
		within(t, "the call at the start", func() { <-reached })
		select {
		case <-r.procs:
			t.Fatal("the host started before the program had answered")
		default:
		}
		goOn <- struct{}{}
		f := started(t, r)
		within(t, "the start", func() { <-done })
		if !has(f) {
			t.Error("the host has no device in the slot")
		}
		wantTook(t, p, first)
		r.clk.Advance(defaultLimits.run)
		numbers.is(PartIdentity{Serial: "S-2"}) // before the order, as the machine has it
		v.Do(partOrder(backend.Part, 1, back))
		within(t, "the call at the swap", func() { <-reached })
		if got := f.SyncFull(); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "device_add") }) {
			t.Errorf("the device was put in before the program had answered: %q", got)
		}
		goOn <- struct{}{}
		f.Await("device_add")
		wantTook(t, p, second)
		unmet(t, r, v)
	})
	t.Run("a slot whose part is out, and a boot that finds nothing, tell nobody", func(t *testing.T) {
		r, v, p, _ := set(t, 0, "card", "control")
		v.Do(partOrder(backend.Start, 1, out))
		started(t, r)
		o := partOrder(backend.Reset, 1, in)
		o.Resets, o.Boot = 1, backend.Boot{Nothing: true}
		p.answers(status(http.StatusConflict)) // of a device that comes in between
		v.Do(o)
		started(t, r)
		p.took()
		o.Resets = 2
		v.Do(o)
		wantTook(t, p)
	})
	t.Run("what a program says to each identity", func(t *testing.T) {
		const serial, part, mac, guid, node = `{"serialNumber":"S-1"}`, `{"partNumber":"P-1"}`, `{"mac":"02:00:5e:00:10:01"}`,
			`{"guid":"02:00:5e:03:00:00:10:01"}`, `{"nodeGuid":"02:00:5e:03:00:00:10:00"}`
		// lacks has the program have no place for the members named.
		lacks := func(names ...string) func(string) int {
			return func(body string) int {
				if slices.ContainsFunc(names, func(n string) bool { return strings.Contains(body, `"`+n+`"`) }) {
					return http.StatusUnprocessableEntity
				}
				return http.StatusNoContent
			}
		}
		noPlace := func(what string) string { return "slot 2: its device has no place for the " + what + " of c\n" }
		for name, c := range map[string]struct {
			says func(string) int
			sent []string
			word string
			log  string
		}{
			"no address": {lacks("mac", "guid", "nodeGuid"), []string{first, serial, part, mac, guid, node}, "",
				noPlace("MAC address") + noPlace("GUID") + noPlace("node GUID")},
			"no part number": {lacks("partNumber"), []string{first, serial, part, mac, guid, node}, "", noPlace("part number")},
			"no serial number": {lacks("serialNumber"), []string{first, serial}, untaken,
				"slot 2: the program at its control socket answered 422: \"no \\\"such\\\"\"\n"},
			"a member that is refused alone": {func(body string) int {
				return map[string]int{first: 422, mac: 400}[body] + map[bool]int{true: 204}[body == serial || body == part]
			}, []string{first, serial, part, mac}, untaken,
				"slot 2: the program at its control socket answered 400: \"no \\\"such\\\"\"\n"},
			"a wrong body": {func(string) int { return 400 }, []string{first}, untaken,
				"slot 2: the program at its control socket answered 400: \"no \\\"such\\\"\"\n"},
			"no such call": {func(string) int { return 404 }, []string{first}, untaken,
				"slot 2: the program at its control socket answered 404: \"no \\\"such\\\"\"\n"},
			"another success": {func(string) int { return 200 }, []string{first}, untaken,
				"slot 2: the program at its control socket answered 200: \"no \\\"such\\\"\"\n"},
		} {
			t.Run(name, func(t *testing.T) {
				r, v, p, _ := set(t, 0, "card", "control")
				p.answers(func(w http.ResponseWriter, _ *http.Request, body string) {
					code := c.says(body)
					w.WriteHeader(code)
					if code != http.StatusNoContent {
						_, _ = io.WriteString(w, `no "such"`)
					}
				})
				v.Do(partOrder(backend.Start, 1, in))
				f := started(t, r)
				if has(f) != (c.word == "") {
					t.Errorf("the host has the device = %t", has(f))
				}
				if c.word == "" {
					unmet(t, r, v)
				} else {
					unmet(t, r, v, c.word)
					wantTook(t, p, c.sent...)
					r.clk.Advance(defaultLimits.eject)
					for range c.sent {
						p.called(t)
					}
					for range c.sent { // those of the second try, which the log does not repeat
						p.called(t)
					}
					unmet(t, r, v, c.word)
				}
				wantTook(t, p, c.sent...)
				if got := r.log.String(); got != c.log {
					t.Errorf("the log has %q, want %q", got, c.log)
				}
			})
		}
	})
	t.Run("a program that does not answer holds the host's start up for a bounded time, and joins later", func(t *testing.T) {
		r, v, p, _ := set(t, 0, "card", "control")
		p.answers(hangs)
		done := make(chan struct{})
		go func() { v.Do(partOrder(backend.Start, 1, in)); close(done) }()
		p.called(t)
		must(t, r.clk.BlockUntil(1, failsafe))
		r.clk.Advance(defaultLimits.control)
		f := started(t, r)
		within(t, "the start", func() { <-done })
		if has(f) {
			t.Error("the host has the device")
		}
		unmet(t, r, v, unanswered)
		p.answers(nil)
		r.clk.Advance(defaultLimits.eject)
		f.Await("device_add")
	})
	t.Run("a program that is not there keeps no host from starting", func(t *testing.T) {
		for absent, word := range map[string]string{"card": "slot 2 with no program at its socket", "control": unanswered} {
			there := map[string]string{"card": "control", "control": "card"}[absent]
			r, v, _, _ := set(t, 0, there)
			v.Do(partOrder(backend.Start, 1, in))
			f := started(t, r)
			if has(f) {
				t.Errorf("without its %s the host has the device", absent)
			}
			unmet(t, r, v, word)
			if absent == "card" {
				r.listens("card")
			} else {
				r.controls("control")
			}
			r.clk.Advance(defaultLimits.eject)
			f.Await("device_add")
		}
	})
	t.Run("a device that is connected still is waited for as the host starts, and told soon again", func(t *testing.T) {
		r, v, p, _ := set(t, 0, "card", "control")
		p.answers(status(http.StatusConflict))
		done := make(chan struct{})
		go func() { v.Do(partOrder(backend.Start, 1, in)); close(done) }()
		p.called(t)
		must(t, r.clk.BlockUntil(2, failsafe)) // the time to answer, and the wait
		p.answers(nil)
		r.clk.Advance(defaultLimits.again)
		f := started(t, r)
		within(t, "the start", func() { <-done })
		if !has(f) {
			t.Error("the host has no device")
		}
		r.clk.Advance(defaultLimits.run)
		p.answers(status(http.StatusConflict))
		p.called(t)
		v.Do(partOrder(backend.Part, 1, back))
		p.called(t)
		within(t, "the word for the slot", func() {
			for len(v.Unmet()) == 0 {
				runtime.Gosched()
			}
		})
		must(t, r.clk.BlockUntil(1, failsafe))
		p.answers(nil)
		r.clk.Advance(defaultLimits.again) // which alone has the slot looked at
		f.Await("device_add")
		unmet(t, r, v)
		wantTook(t, p, first, first, first, first)
	})
	t.Run("a device that stays connected is left out of the host's start", func(t *testing.T) {
		r, v, p, _ := set(t, 0, "card", "control")
		p.answers(status(http.StatusConflict))
		done := make(chan struct{})
		go func() { v.Do(partOrder(backend.Start, 1, in)); close(done) }()
		tries := int(defaultLimits.control / defaultLimits.again)
		for i := range tries {
			p.called(t)
			if i == tries-1 { // the time is up while this one is not answered
				break
			}
			must(t, r.clk.BlockUntil(2, failsafe))
			if i == tries-2 {
				p.answers(hangs)
			}
			r.clk.Advance(defaultLimits.again)
		}
		r.clk.Advance(defaultLimits.again)
		if has(started(t, r)) {
			t.Error("the host has the device")
		}
		within(t, "the start", func() { <-done })
		unmet(t, r, v, inUse)
	})
	t.Run("a device with virtual functions is told at a start alone, and its slot says until when it is out", func(t *testing.T) {
		r, v, p, _ := set(t, 1, "card", "f1", "control")
		p.answers(status(http.StatusBadRequest))
		v.Do(partOrder(backend.Start, 1, in))
		if has(started(t, r)) {
			t.Error("the host has the device")
		}
		v.Do(partOrder(backend.Part, 1, in))
		if got, want := v.Unmet(), []string{untaken + ", until the host's next start"}; !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
		p.answers(nil)
		v.Do(partOrder(backend.Start, 2, in))
		if !has(started(t, r)) {
			t.Error("the host has no device at its next start")
		}
		unmet(t, r, v)
		wantTook(t, p, first, first)
		p.answers(status(http.StatusBadRequest))
		v.Do(partOrder(backend.Start, 3, in))
		started(t, r)
		v.Do(partOrder(backend.Part, 3, back)) // another part than the one that the program refused
		tended(t, v)
		if got := v.Unmet(); len(got) != 1 || !strings.HasSuffix(got[0], "as it has virtual functions") {
			t.Errorf("unmet %q", got)
		}
		p.took()
		v.Do(partOrder(backend.Start, 4, out))
		started(t, r)
		v.Do(partOrder(backend.Part, 4, `{"c":0}`)) // one that was out from the first
		tended(t, v)
		if got := v.Unmet(); len(got) != 1 || !strings.HasSuffix(got[0], "as it has virtual functions") {
			t.Errorf("unmet %q", got)
		}
		wantTook(t, p)
	})
	t.Run("a virtual function that no program serves leaves the device out", func(t *testing.T) {
		r, v, p, _ := set(t, 1, "card", "control")
		v.Do(partOrder(backend.Start, 1, in))
		if has(started(t, r)) {
			t.Error("the host has the device")
		}
		want := []string{"slot 2 with no program at the socket of its virtual function 1, until the host's next start"}
		if got := v.Unmet(); !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
		wantTook(t, p)
	})
	t.Run("a part that is another by the time that its program answers is told before it is put in", func(t *testing.T) {
		r, v, p, numbers := set(t, 0, "card", "control")
		v.Do(partOrder(backend.Start, 1, out))
		f := started(t, r)
		goOn := make(chan struct{})
		p.answers(func(w http.ResponseWriter, _ *http.Request, _ string) { <-goOn; w.WriteHeader(http.StatusNoContent) })
		v.Do(partOrder(backend.Part, 1, in))
		p.called(t)
		numbers.is(PartIdentity{Serial: "S-2"})
		v.Do(partOrder(backend.Part, 1, back))
		goOn <- struct{}{}
		p.called(t)
		if got := f.SyncFull(); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "device_add") }) {
			t.Errorf("the device of the part before was put in: %q", got)
		}
		goOn <- struct{}{}
		f.Await("device_add")
		wantTook(t, p, first, second)
	})
	t.Run("the end of a host ends the call that is made for it, and the next host's comes after that", func(t *testing.T) {
		r := newRig(t)
		r.listens("card")
		p := r.controls("control")
		c := r.config()
		c.Slots = Slots{2: {Socket: filepath.Join(r.root, "card"), Part: "c", Control: filepath.Join(r.root, "control")}}
		var reads []string
		reading, again := make(chan struct{}), make(chan struct{})
		c.PartIdentity = func(string) PartIdentity {
			reads = append(reads, "")
			if len(reads) > 1 {
				if len(reads) == 2 { // the host that ends may ask once more before the next one does
					close(again)
				}
				return PartIdentity{Serial: "S-2"}
			}
			close(reading)
			select {
			case <-again:
				t.Error("two calls are made at once")
			case <-time.After(100 * time.Millisecond): // only a VM that is wrong is not given the time that it needs
			}
			return whole
		}
		p.answers(func(w http.ResponseWriter, r *http.Request, body string) {
			if body == second {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			hangs(w, r, body)
		})
		v := r.openWith(c)
		v.Do(partOrder(backend.Start, 1, out))
		started(t, r)
		v.Do(partOrder(backend.Part, 1, in))
		within(t, "the first call", func() { <-reading })
		within(t, "the next start", func() {
			v.Do(order(backend.Kill, 1))
			v.Do(partOrder(backend.Start, 2, back))
		})
		if !has(started(t, r)) {
			t.Error("the next host has no device")
		}
	})
	t.Run("the VM closes though a program does not answer", func(t *testing.T) {
		for _, parts := range []string{in, out} {
			r, v, p, _ := set(t, 0, "card", "control")
			p.answers(hangs)
			done := make(chan struct{})
			go func() { v.Do(partOrder(backend.Start, 1, parts)); close(done) }()
			if parts == out {
				started(t, r)
				within(t, "the start", func() { <-done })
				v.Do(partOrder(backend.Part, 1, in))
			}
			p.called(t)
			within(t, "Close", v.Close)
			within(t, "the start", func() { <-done })
		}
	})
	t.Run("no more is read of an answer than the log has", func(t *testing.T) {
		r, v, p, _ := set(t, 0, "card", "control")
		p.answers(func(w http.ResponseWriter, r *http.Request, _ string) {
			w.WriteHeader(http.StatusBadRequest)
			for r.Context().Err() == nil {
				_, _ = io.WriteString(w, strings.Repeat("x", 4096))
			}
		})
		within(t, "the start", func() { v.Do(partOrder(backend.Start, 1, in)) })
		unmet(t, r, v, untaken)
		if got := strings.Count(r.log.String(), "x"); got != maxSaid {
			t.Errorf("the log has %d bytes of the answer, want %d", got, maxSaid)
		}
	})
	t.Run("an answer whose head does not end is none", func(t *testing.T) {
		r, v, p, _ := set(t, 0, "card", "control")
		p.answers(func(w http.ResponseWriter, _ *http.Request, _ string) {
			w.Header().Set("X", strings.Repeat("x", 4*maxSaidHead))
			w.WriteHeader(http.StatusNoContent)
		})
		v.Do(partOrder(backend.Start, 1, in))
		started(t, r)
		unmet(t, r, v, unanswered)
	})
	t.Run("a control socket needs who knows the part, and is no other's", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.Slots = Slots{1: {Socket: "/r/a", Part: "c", Control: "/r/b"}}
		if _, err := Open(r.settings(), c); !errors.Is(err, ErrSettings) {
			t.Errorf("without the numbers of parts: Open = %v", err)
		}
		c.PartIdentity = new(numbered).read
		for _, slots := range []Slots{{1: {Socket: "/r/a", Part: "c", Control: "/r//a"}},
			{1: {Socket: "/r/a", Part: "c", Control: "/r/b"}, 2: {Socket: "/r/b"}},
			{1: {Socket: "/r/a", Part: "c", Control: "/r/b"}, 2: {Socket: "/r/c", Part: "d", Control: "/r/b"}}} {
			c.Slots = slots
			if _, err := Open(r.settings(), c); !errors.Is(err, ErrShared) {
				t.Errorf("%v: Open = %v", slots, err)
			}
		}
	})
}
