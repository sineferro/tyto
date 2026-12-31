// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/vm/efivars"
)

// isoImage holds the signature of an ISO 9660 volume where it is read, and plainImage does not.
func isoImage() []byte {
	b := make([]byte, 40000)
	copy(b[32769:], "CD001")
	return b
}

func plainImage() []byte { return bytes.Repeat([]byte("disk"), 600) }

// slowServer holds each image's request open after its first byte, until the test lets it go or the client goes.
type slowServer struct {
	*httptest.Server
	begun   chan struct{} // told as the first byte of a request has gone
	dropped chan struct{} // told as the client of a request went away
	release chan struct{}
	once    sync.Once
}

func slow(t *testing.T, img []byte) *slowServer {
	t.Helper()
	s := &slowServer{begun: make(chan struct{}, 16), dropped: make(chan struct{}, 16), release: make(chan struct{})}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(img)))
		_, _ = w.Write(img[:1])
		w.(http.Flusher).Flush()
		s.begun <- struct{}{}
		select {
		case <-s.release:
			_, _ = w.Write(img[1:])
		case <-req.Context().Done():
			s.dropped <- struct{}{}
		}
	}))
	t.Cleanup(func() { s.let(); s.Close() })
	return s
}

// silent is a slowServer that sends nothing at all, its head included, until the test lets it go: no byte of it reaches the
// fetch while the test moves the clock, which would move the bound of its silence.
func silent(t *testing.T, img []byte) *slowServer {
	t.Helper()
	s := &slowServer{begun: make(chan struct{}, 16), dropped: make(chan struct{}, 16), release: make(chan struct{})}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		s.begun <- struct{}{}
		select {
		case <-s.release:
			w.Header().Set("Content-Length", fmt.Sprint(len(img)))
			_, _ = w.Write(img)
		case <-req.Context().Done():
			s.dropped <- struct{}{}
		}
	}))
	t.Cleanup(func() { s.let(); s.Close() })
	return s
}

// let has the server finish what it holds.
func (s *slowServer) let() { s.once.Do(func() { close(s.release) }) }

func serves(t *testing.T, img []byte) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(img) }))
	t.Cleanup(s.Close)
	return s
}

// slots is the media of an order: the address of the image that each named slot holds.
func slots(pairs ...string) backend.Attached {
	m := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	if len(m) == 0 {
		return backend.Attached{}
	}
	b, _ := json.Marshal(m)
	return backend.Attached{Media: string(b)}
}

func cut(ports ...string) backend.Attached {
	if len(ports) == 0 {
		return backend.Attached{}
	}
	b, _ := json.Marshal(ports)
	return backend.Attached{Cables: string(b)}
}

func attachedOrder(op backend.Op, start uint64, a backend.Attached) backend.Order {
	return backend.Order{Op: op, Start: start, Attached: a}
}

func startOrder(start uint64, target string, a backend.Attached) backend.Order {
	return backend.Order{Op: backend.Start, Start: start, Boot: backend.Boot{Target: target}, Attached: a}
}

// The commands that give the guest the image in port's place, as the program is asked them.
func quoted(v any) string { b, _ := json.Marshal(v); return string(b) }

func addImage(dir string, port int) string {
	return "blockdev-add " + quoted(map[string]any{"driver": "raw", "node-name": fmt.Sprintf("media%d", port), "read-only": true,
		"file": map[string]any{"driver": "file", "read-only": true,
			"filename": filepath.Join(dir, fmt.Sprintf("media%d.img", port))}})
}

func plugCD(dir string, port int) []string {
	return []string{addImage(dir, port),
		"device_add " + quoted(map[string]any{"driver": "usb-bot", "id": fmt.Sprintf("usb%d", port), "bus": "usb.0",
			"port": fmt.Sprint(port)}),
		"device_add " + quoted(map[string]any{"driver": "scsi-cd", "id": fmt.Sprintf("cd%d", port),
			"bus": fmt.Sprintf("usb%d.0", port), "drive": fmt.Sprintf("media%d", port)}),
		"qom-set " + quoted(map[string]any{"path": fmt.Sprintf("/machine/peripheral/usb%d", port), "property": "attached",
			"value": true})}
}

func plugDisk(dir string, port int) []string {
	return []string{addImage(dir, port),
		"device_add " + quoted(map[string]any{"driver": "usb-storage", "id": fmt.Sprintf("usb%d", port), "bus": "usb.0",
			"port": fmt.Sprint(port), "drive": fmt.Sprintf("media%d", port)})}
}

func unplug(port int) []string {
	return []string{"device_del " + quoted(map[string]any{"id": fmt.Sprintf("usb%d", port)}),
		"blockdev-del " + quoted(map[string]any{"node-name": fmt.Sprintf("media%d", port)})}
}

func greet(rest ...string) []string { return append([]string{"qmp_capabilities"}, rest...) }

func (r *rig) mediaVM() *VM {
	c := r.config()
	c.Cards = cards(2)
	return r.openWith(c)
}

// wantAsked requires the process to have been asked exactly these, with their arguments, since it was last asked.
func wantAsked(t *testing.T, f *fake, want ...string) {
	t.Helper()
	if got := f.SyncFull(); !slices.Equal(got, want) {
		t.Errorf("the process was asked\n%q\nwant\n%q", got, want)
	}
}

// noProcess requires that no process has been started that the test has not taken.
func noProcess(t *testing.T, r *rig) {
	t.Helper()
	select {
	case f := <-r.procs:
		t.Fatalf("a process %d was started", f.PID)
	default:
	}
}

func gone(t *testing.T, s *slowServer) {
	t.Helper()
	select {
	case <-s.dropped:
	case <-time.After(failsafe):
		t.Fatal("the fetch was not given up: the server's client is still there")
	}
}

func filesOf(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	must(t, err)
	var names []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "media") {
			names = append(names, e.Name())
		}
	}
	return names
}

// A fetch holds no order up: where the guest is asked to boot what is still on its way, the launch waits for it, and the order
// has long returned; and whatever else comes ends the wait at once.
func TestMediaFetchNeverHoldsAnOrderUp(t *testing.T) {
	t.Run("a fetch holds no order up", func(t *testing.T) {
		t.Run("a boot request for media returns, and the guest is let go with the image plugged in once it is there",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				srv := slow(t, isoImage())
				within(t, "the start", func() { v.Do(startOrder(1, "Cd", slots("Cd", srv.URL))) })
				<-srv.begun
				noProcess(t, r)
				srv.let()
				f := r.next()
				f.Await("cont")
				wantAsked(t, f, greet(append(plugCD(r.dir, 1), "cont")...)...)
			})
		t.Run("any other boot goes on at once, and the device comes when it is there", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, plainImage())
			within(t, "the start", func() { v.Do(startOrder(1, "Pxe", slots("Usb", srv.URL))) })
			f := r.next()
			wantAsked(t, f, "qmp_capabilities", "cont")
			<-srv.begun
			srv.let()
			f.Await("device_add")
			f.Await("blockdev-add")
			wantAsked(t, f, plugDisk(r.dir, 1)...)
		})
		t.Run("a kill ends the fetch and the wait, and nothing is launched", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, isoImage())
			v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
			<-srv.begun
			within(t, "the kill", func() { v.Do(order(backend.Kill, 1)) })
			gone(t, srv)
			v.settled(liveNone)
			noProcess(t, r)
			if left := filesOf(t, r.dir); len(left) != 0 {
				t.Errorf("files left: %q", left)
			}
		})
		t.Run("a newer start ends the wait, and the fetch if it does not hold the image", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, isoImage())
			v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
			<-srv.begun
			within(t, "the start", func() { v.Do(startOrder(2, "", backend.Attached{})) })
			gone(t, srv)
			f := r.next()
			f.Await("cont")
			wantAsked(t, f, "qmp_capabilities", "cont")
			noProcess(t, r)
		})
		t.Run("a reset ends the wait and launches, the fetch going on where the slot holds the image", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, plainImage())
			a := slots("Usb", srv.URL)
			v.Do(startOrder(1, "Usb", a))
			<-srv.begun
			within(t, "the reset", func() {
				v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Attached: a})
			})
			f := r.next()
			f.Await("cont")
			wantAsked(t, f, "qmp_capabilities", "cont")
			srv.let()
			f.Await("device_add")
			wantAsked(t, f, plugDisk(r.dir, 1)...)
			v.settled(liveProcess + 0)
			noProcess(t, r)
		})
		t.Run("an eject while the launch waits ends the fetch, and the launch goes on without it", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, isoImage())
			v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
			<-srv.begun
			within(t, "the eject", func() { v.Do(attachedOrder(backend.Media, 1, backend.Attached{})) })
			gone(t, srv)
			f := r.next()
			f.Await("cont")
			wantAsked(t, f, "qmp_capabilities", "cont")
			if left := filesOf(t, r.dir); len(left) != 0 {
				t.Errorf("files left: %q", left)
			}
		})
		t.Run("an eject of a fetch that runs under a running guest ends it", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, isoImage())
			v.Do(startOrder(1, "", slots("Cd", srv.URL)))
			f := r.next()
			<-srv.begun
			within(t, "the eject", func() { v.Do(attachedOrder(backend.Media, 1, backend.Attached{})) })
			gone(t, srv)
			wantAsked(t, f, "qmp_capabilities", "cont")
			if left := filesOf(t, r.dir); len(left) != 0 {
				t.Errorf("files left: %q", left)
			}
		})
		t.Run("another image in the slot ends the fetch of the first", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			first, second := slow(t, isoImage()), slow(t, plainImage())
			v.Do(startOrder(1, "", slots("Cd", first.URL)))
			f := r.next()
			<-first.begun
			within(t, "the change", func() { v.Do(attachedOrder(backend.Media, 1, slots("Cd", second.URL))) })
			gone(t, first)
			<-second.begun
			second.let()
			f.Await("device_add")
			wantAsked(t, f, append(greet("cont"), plugDisk(r.dir, 1)...)...)
		})
		t.Run("Close ends the fetch and the wait", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, isoImage())
			v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
			<-srv.begun
			within(t, "Close", v.Close)
			gone(t, srv)
			noProcess(t, r)
			noneLeft(t)
			if left := filesOf(t, r.dir); len(left) != 0 {
				t.Errorf("files left: %q", left)
			}
		})
		t.Run("Close ends the fetch under a running guest", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := slow(t, isoImage())
			v.Do(startOrder(1, "", slots("Cd", srv.URL)))
			f := r.next()
			<-srv.begun
			within(t, "Close", v.Close)
			gone(t, srv)
			<-f.Gone
			noneLeft(t)
		})
		t.Run("the wait is a minute of the VM's clock, and the fetch goes on after it", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			v.lim.idle = 24 * time.Hour
			srv := slow(t, isoImage())
			v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
			<-srv.begun
			must(t, r.clk.BlockUntil(3, failsafe)) // the fetch's two bounds, and the wait
			r.clk.Advance(59 * time.Second)
			if n := r.clk.Waiters(); n != 3 {
				t.Fatalf("%d timers are armed at 59 s, want the wait's among them", n)
			}
			noProcess(t, r)
			r.clk.Advance(time.Second)
			f := r.next()
			f.Await("cont")
			wantAsked(t, f, "qmp_capabilities", "cont")
			srv.let()
			f.Await("qom-set")
			wantAsked(t, f, plugCD(r.dir, 1)...)
		})
		t.Run("a stall ends the fetch, and the launch, with the word for it", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := silent(t, isoImage())
			v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
			<-srv.begun
			must(t, r.clk.BlockUntil(3, failsafe))
			r.clk.Advance(30 * time.Second)
			f := r.next()
			f.Await("cont")
			wantAsked(t, f, "qmp_capabilities", "cont")
			want := []string{NoTarget, slotWord("Cd", MediaStalled)}
			if got := v.Unmet(); !slices.Equal(got, want) {
				t.Errorf("Unmet = %q, want %q", got, want)
			}
		})
		t.Run("a pause while the launch waits has the guest launched stopped, and a press, NMI or typing reach nothing",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				srv := slow(t, isoImage())
				v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
				<-srv.begun
				for _, op := range []backend.Op{backend.Pause, backend.Press, backend.NMI} {
					within(t, "the order", func() { v.Do(order(op, 1)) })
				}
				v.Do(backend.Order{Op: backend.Type, Start: 1, Data: "x"})
				srv.let()
				f := r.next()
				v.Do(order(backend.NMI, 1)) // after the launch, which holds the orders up while it runs
				wantAsked(t, f, greet(append(plugCD(r.dir, 1), "inject-nmi")...)...)
				v.Do(order(backend.Resume, 1))
				wantAsked(t, f, "cont")
			})
		t.Run("a guest that the program refused to let go is still paused, and is let go when that is asked again",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				r.configure(fakeConf{Refuse: "cont"})
				srv := slow(t, isoImage())
				v.Do(startOrder(1, "Cd", slots("Cd", srv.URL)))
				<-srv.begun
				v.Do(order(backend.Pause, 1))
				srv.let()
				f := r.next()
				v.Do(order(backend.Resume, 1)) // after the launch, which holds the orders up while it runs
				v.Do(order(backend.Resume, 1))
				wantAsked(t, f, greet(append(plugCD(r.dir, 1), "cont", "cont")...)...)
			})
		// The launch may look for the images in the moment between the first image's going and the second's coming, which
		// a run of the case meets about half the time; so it is run again.
		t.Run("another image put in the slot while the launch waits is waited for in turn", func(t *testing.T) {
			for range 16 {
				r := newRig(t)
				v := r.mediaVM()
				first, second := slow(t, isoImage()), slow(t, isoImage())
				v.Do(startOrder(1, "Cd", slots("Cd", first.URL)))
				<-first.begun
				v.Do(attachedOrder(backend.Media, 1, slots("Cd", second.URL)))
				gone(t, first)
				<-second.begun
				v.Do(order(backend.NMI, 1)) // after a launch that the change let go, if there is one
				v.mu.Lock()
				launched := v.cur != nil
				v.mu.Unlock()
				if launched {
					t.Fatal("the guest was launched while the image it is to start from was on its way")
				}
				second.let()
				f := r.next()
				f.Await("cont")
				wantAsked(t, f, greet(append(plugCD(r.dir, 1), "cont")...)...)
				if got := v.Unmet(); len(got) != 0 {
					t.Errorf("Unmet = %q", got)
				}
			}
		})
		t.Run("a boot asked from media that is there goes on, though another image is on its way", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			cd, usb := serves(t, isoImage()), slow(t, plainImage())
			a := slots("Cd", cd.URL, "Usb", usb.URL)
			v.Do(startOrder(1, "", a))
			f := r.next()
			f.Await("qom-set")
			<-usb.begun
			v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Target: "Cd"}, Attached: a})
			v.mu.Lock()
			launched := v.cur != nil
			v.mu.Unlock()
			if !launched {
				t.Fatal("the launch waits for an image that the boot does not start from")
			}
			wantAsked(t, r.next(), greet(append(plugCD(r.dir, 1), "cont")...)...)
		})
		t.Run("a boot asked by an option of media waits for its image", func(t *testing.T) {
			r := newRig(t)
			c := r.config()
			c.Options = []BootOption{{"Boot0007", DeviceCD}}
			v := r.openWith(c)
			srv := slow(t, isoImage())
			v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Target: "UefiBootNext", Next: "Boot0007"},
				Attached: slots("Cd", srv.URL)})
			<-srv.begun
			srv.let()
			f := r.next()
			f.Await("cont")
			wantAsked(t, f, greet(append(plugCD(r.dir, 1), "cont")...)...)
		})
		t.Run("a fetch may be silent for 30 s and go on for 30 minutes of the VM's clock, and no longer", func(t *testing.T) {
			for _, c := range []struct {
				what     string
				quiet    bool // the fetch's silence is not what ends it
				advance  time.Duration
				overdone bool
			}{
				{"silent for less", false, 29 * time.Second, false},
				{"silent for as long", false, 30 * time.Second, true},
				{"going on for less", true, 30*time.Minute - time.Second, false},
				{"going on for as long", true, 30 * time.Minute, true},
			} {
				t.Run(c.what, func(t *testing.T) {
					r := newRig(t)
					v := r.mediaVM()
					if c.quiet {
						v.lim.idle = 24 * time.Hour
					}
					f := r.start(v, 1)
					srv := silent(t, isoImage())
					v.Do(attachedOrder(backend.Media, 1, slots("Cd", srv.URL)))
					<-srv.begun
					must(t, r.clk.BlockUntil(2, failsafe)) // the fetch's two bounds
					r.clk.Advance(c.advance)
					srv.let()
					fetched(t, v)
					var want []string
					if c.overdone {
						want = []string{slotWord("Cd", MediaStalled)}
					}
					if got := v.Unmet(); !slices.Equal(got, want) {
						t.Errorf("Unmet = %q, want %q", got, want)
					}
					// A fetch that ends well has plugged its image by then.
					var plugged []string
					if !c.overdone {
						plugged = plugCD(r.dir, 1)
					}
					wantAsked(t, f, plugged...)
				})
			}
		})
		t.Run("an eject returns once the fetch it ends has ended", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			r.start(v, 1)
			srv := slow(t, isoImage())
			v.Do(attachedOrder(backend.Media, 1, slots("Cd", srv.URL)))
			<-srv.begun
			v.mu.Lock()
			s := v.slots["Cd"]
			v.mu.Unlock()
			v.Do(attachedOrder(backend.Media, 1, backend.Attached{}))
			select {
			case <-s.done:
			default:
				t.Error("the eject returned while its fetch went on")
			}
		})
	})
}

// fetched waits until every fetch of the VM has ended, whatever it came to.
func fetched(t *testing.T, v *VM) {
	t.Helper()
	within(t, "the fetches", func() {
		for done := v.fetching(); done != nil; done = v.fetching() {
			<-done
		}
	})
}

// counted is a server of one image that counts the requests it was given.
func counted(t *testing.T, img []byte) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	var mu sync.Mutex
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		_, _ = w.Write(img)
	}))
	t.Cleanup(s.Close)
	return s, &n
}

func TestMediaDevices(t *testing.T) {
	t.Run("an image is plugged in as a CD or a USB disk", func(t *testing.T) {
		t.Run("an image is plugged in while the guest runs: a CD where it holds the signature, else a USB disk",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				f := r.start(v, 1)
				cd, disk := serves(t, isoImage()), serves(t, plainImage())
				v.Do(attachedOrder(backend.Media, 1, slots("Cd", cd.URL)))
				f.Await("qom-set")
				wantAsked(t, f, plugCD(r.dir, 1)...)
				v.Do(attachedOrder(backend.Media, 1, slots("Cd", cd.URL, "Usb", disk.URL)))
				f.AwaitN("device_add", 1)
				wantAsked(t, f, plugDisk(r.dir, 2)...)
				data, err := os.ReadFile(filepath.Join(r.dir, "media2.img"))
				must(t, err)
				if !bytes.Equal(data, plainImage()) {
					t.Errorf("the image on file holds %d bytes, not what the server sent", len(data))
				}
			})
		t.Run("an eject takes the device out, waits for the program to say it is gone, and takes the image out",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				f := r.start(v, 1)
				srv := serves(t, isoImage())
				v.Do(attachedOrder(backend.Media, 1, slots("Cd", srv.URL)))
				f.Await("qom-set")
				f.Sync()
				within(t, "the eject", func() { v.Do(attachedOrder(backend.Media, 1, backend.Attached{})) })
				wantAsked(t, f, unplug(1)...)
				if left := filesOf(t, r.dir); len(left) != 0 {
					t.Errorf("files left: %q", left)
				}
			})
		t.Run("an eject of a device the program does not say is gone goes on once the bound of the clock is up",
			func(t *testing.T) {
				r := newRig(t)
				r.configure(fakeConf{Keep: true})
				v := r.mediaVM()
				f := r.start(v, 1)
				srv := serves(t, isoImage())
				v.Do(attachedOrder(backend.Media, 1, slots("Cd", srv.URL)))
				f.Await("qom-set")
				f.Sync()
				done := make(chan struct{})
				go func() { v.Do(attachedOrder(backend.Media, 1, backend.Attached{})); close(done) }()
				f.Await("device_del")
				must(t, r.clk.BlockUntil(1, failsafe))
				select {
				case <-done:
					t.Fatal("the eject went on before its bound")
				default:
				}
				r.clk.Advance(5 * time.Second)
				<-done
				wantAsked(t, f, unplug(1)...)
			})
		t.Run("a slot keeps its port while it holds an image, and a port that is freed is the next one taken",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				f := r.start(v, 1)
				a, b, c := serves(t, isoImage()), serves(t, plainImage()), serves(t, plainImage())
				v.Do(attachedOrder(backend.Media, 1, slots("A", a.URL)))
				f.Await("qom-set")
				v.Do(attachedOrder(backend.Media, 1, slots("A", a.URL, "B", b.URL)))
				f.AwaitN("device_add", 3)
				wantAsked(t, f, slices.Concat(plugCD(r.dir, 1), plugDisk(r.dir, 2))...)
				v.Do(attachedOrder(backend.Media, 1, slots("B", b.URL)))
				wantAsked(t, f, unplug(1)...)
				v.Do(attachedOrder(backend.Media, 1, slots("B", b.URL, "C", c.URL)))
				f.AwaitN("device_add", 1)
				wantAsked(t, f, plugDisk(r.dir, 1)...)
				// Another image in B is B's own port again, though A's is free.
				v.Do(attachedOrder(backend.Media, 1, slots("B", a.URL, "C", c.URL)))
				f.Await("qom-set")
				wantAsked(t, f, slices.Concat(unplug(2), plugCD(r.dir, 2))...)
			})
		t.Run("a guest that is given a new process has what is there plugged in before it is let go, and fetches nothing again",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				srv, hits := counted(t, isoImage())
				a := slots("Cd", srv.URL)
				v.Do(startOrder(1, "Cd", a))
				f := r.next()
				f.Await("cont")
				wantAsked(t, f, greet(append(plugCD(r.dir, 1), "cont")...)...)
				v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Target: "Pxe"}, Attached: a})
				g := r.next()
				wantAsked(t, g, greet(append(plugCD(r.dir, 1), "cont")...)...)
				if *hits != 1 {
					t.Errorf("the image was fetched %d times", *hits)
				}
			})
		t.Run("a kill takes the images, their files and the words about them", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := serves(t, isoImage())
			v.Do(startOrder(1, "", slots("Cd", srv.URL, "Bad", "ftp://192.0.2.1/x")))
			f := r.next()
			fetched(t, v)
			f.Await("qom-set")
			if len(v.Unmet()) == 0 {
				t.Fatal("no word of the image that could not be fetched")
			}
			v.Do(order(backend.Kill, 1))
			if got, left := v.Unmet(), filesOf(t, r.dir); len(got) != 0 || len(left) != 0 {
				t.Errorf("Unmet = %q, files %q after the kill", got, left)
			}
		})
		t.Run("an order of a start that has gone changes nothing", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			r.start(v, 1)
			r.start(v, 2)
			srv, hits := counted(t, isoImage())
			v.Do(attachedOrder(backend.Media, 1, slots("Cd", srv.URL)))
			v.Do(attachedOrder(backend.Cable, 1, cut("nica")))
			fetched(t, v)
			if *hits != 0 {
				t.Errorf("the image was fetched %d times", *hits)
			}
		})
		t.Run("a guest that is to find nothing is given no device", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := serves(t, isoImage())
			v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Nothing: true},
				Attached: backend.Attached{Media: slots("Cd", srv.URL).Media, Cables: cut("nica").Cables}})
			f := r.next()
			f.Await("cont")
			fetched(t, v)
			v.Do(attachedOrder(backend.Cable, 1, cut("nicb")))
			wantAsked(t, f, "qmp_capabilities", "cont")
		})
		t.Run("the files that a run that died left are removed at Open, and nothing else", func(t *testing.T) {
			r := newRig(t)
			must(t, os.MkdirAll(r.dir, 0o700))
			for _, name := range []string{"media1.part", "media2.img", "order-kernel", "order-initramfs", "order-kernel.keep",
				"media.txt", "media9.img.keep", "disk0.raw"} {
				must(t, os.WriteFile(filepath.Join(r.dir, name), []byte("x"), 0o600))
			}
			r.mediaVM()
			ents, err := os.ReadDir(r.dir)
			must(t, err)
			var got []string
			for _, e := range ents {
				got = append(got, e.Name())
			}
			for _, gone := range []string{"media1.part", "media2.img", "order-kernel", "order-initramfs"} {
				if slices.Contains(got, gone) {
					t.Errorf("%s was left", gone)
				}
			}
			for _, kept := range []string{"media.txt", "media9.img.keep", "disk0.raw"} {
				if !slices.Contains(got, kept) {
					t.Errorf("%s was removed", kept)
				}
			}
		})
		t.Run("a plug that the program refuses is taken out again and said, until a plug of the image works", func(t *testing.T) {
			r := newRig(t)
			r.configure(fakeConf{Refuse: "device_add"})
			v := r.mediaVM()
			f := r.start(v, 1)
			srv := serves(t, plainImage())
			a := slots("Usb", srv.URL)
			v.Do(attachedOrder(backend.Media, 1, a))
			fetched(t, v)
			wantAsked(t, f, append(plugDisk(r.dir, 1), unplug(1)...)...)
			if got, want := v.Unmet(), []string{slotWord("Usb", MediaStore)}; !slices.Equal(got, want) {
				t.Errorf("Unmet = %q, want %q", got, want)
			}
			r.configure(fakeConf{})
			v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Target: "Pxe"}, Attached: a})
			wantAsked(t, r.next(), greet(append(plugDisk(r.dir, 1), "cont")...)...)
			if got := v.Unmet(); len(got) != 0 {
				t.Errorf("Unmet = %q once the image was given", got)
			}
		})
		t.Run("a new process is given the images in the order of their ports", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			cd, disk := serves(t, isoImage()), serves(t, plainImage())
			a := slots("A", cd.URL, "B", disk.URL, "C", cd.URL, "D", disk.URL)
			v.Do(startOrder(1, "", a))
			f := r.next()
			fetched(t, v)
			f.AwaitN("device_add", 6)
			// Each new process, for the slots are held in no order that one could be given them by.
			for n := uint64(1); n <= 8; n++ {
				v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: n, Boot: backend.Boot{Target: "Pxe"}, Attached: a})
				wantAsked(t, r.next(), greet(append(slices.Concat(plugCD(r.dir, 1), plugDisk(r.dir, 2), plugCD(r.dir, 3),
					plugDisk(r.dir, 4)), "cont")...)...)
			}
		})
		t.Run("a slot whose image changes keeps its port, though a new slot sorts ahead of it", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			f := r.start(v, 1)
			cd, disk := serves(t, isoImage()), serves(t, plainImage())
			v.Do(attachedOrder(backend.Media, 1, slots("B", disk.URL)))
			f.Await("device_add")
			f.Sync()
			v.Do(attachedOrder(backend.Media, 1, slots("A", disk.URL, "B", cd.URL)))
			fetched(t, v)
			got := f.SyncFull()
			cdFirst := slices.Concat(plugCD(r.dir, 1), plugDisk(r.dir, 2))
			diskFirst := slices.Concat(plugDisk(r.dir, 2), plugCD(r.dir, 1))
			if len(got) < 2 || !slices.Equal(got[:2], unplug(1)) ||
				!slices.Equal(got[2:], cdFirst) && !slices.Equal(got[2:], diskFirst) {
				t.Errorf("the process was asked\n%q\nwant B's image at its port, 1, and A's at 2", got)
			}
		})
		t.Run("an image is a boot target once it is fetched, and none once it is ejected", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			r.start(v, 1)
			srv := serves(t, isoImage())
			a := slots("Cd", srv.URL)
			v.Do(attachedOrder(backend.Media, 1, a))
			fetched(t, v)
			v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Target: "Cd"}, Attached: a})
			r.next()
			if got := v.Unmet(); len(got) != 0 {
				t.Errorf("Unmet = %q with the image there", got)
			}
			v.Do(attachedOrder(backend.Media, 1, backend.Attached{}))
			v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 2, Boot: backend.Boot{Target: "Cd"}})
			r.next()
			if got := v.Unmet(); !slices.Equal(got, []string{NoTarget}) {
				t.Errorf("Unmet = %q once the image was ejected, want %q", got, NoTarget)
			}
		})
		// For the race detector, which sees the two meet about half the time.
		t.Run("an eject and Close at once", func(t *testing.T) {
			for range 8 {
				r := newRig(t)
				v := r.mediaVM()
				f := r.start(v, 1)
				srv := serves(t, isoImage())
				v.Do(attachedOrder(backend.Media, 1, slots("Cd", srv.URL)))
				f.Await("qom-set")
				done := make(chan struct{})
				go func() { v.Do(attachedOrder(backend.Media, 1, backend.Attached{})); close(done) }()
				within(t, "Close", v.Close)
				<-done
			}
		})
		t.Run("Close removes the images", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			srv := serves(t, isoImage())
			v.Do(startOrder(1, "", slots("Cd", srv.URL)))
			f := r.next()
			fetched(t, v)
			f.Await("qom-set")
			v.Close()
			if left := filesOf(t, r.dir); len(left) != 0 {
				t.Errorf("files left: %q", left)
			}
		})
	})
}

func TestMediaTooMany(t *testing.T) {
	t.Run("more media than the slots hold", func(t *testing.T) {
		r := newRig(t)
		v := r.mediaVM()
		srv := serves(t, plainImage())
		f := r.start(v, 1)
		v.Do(attachedOrder(backend.Media, 1, slots("a", srv.URL, "b", srv.URL, "c", srv.URL, "d", srv.URL, "e", srv.URL)))
		fetched(t, v)
		f.AwaitN("device_add", MaxMedia)
		if got, want := v.Unmet(), []string{slotWord("e", MediaMany)}; !slices.Equal(got, want) {
			t.Errorf("Unmet = %q, want %q", got, want)
		}
		f.Sync()
		v.Do(attachedOrder(backend.Media, 1, slots("b", srv.URL, "c", srv.URL, "d", srv.URL, "e", srv.URL)))
		fetched(t, v)
		wantAsked(t, f, append(unplug(1), plugDisk(r.dir, 1)...)...)
		if got := v.Unmet(); len(got) != 0 {
			t.Errorf("Unmet = %q once the slot that had no room found it", got)
		}
	})
}

// An image that could not be given is said to be, in the fixed word for the cause, naming its slot and never its address; the
// word stays until the slot changes, and the guest goes on.
func TestMediaWords(t *testing.T) {
	t.Run("T-HOST-055", func(t *testing.T) {
		notFound := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(notFound.Close)
		// An address that is held, so that no server that a test starts meanwhile takes its port, and that ends each
		// connection at once.
		curt, err := net.Listen("tcp", "127.0.0.1:0")
		must(t, err)
		t.Cleanup(func() { curt.Close() })
		go func() {
			for {
				c, err := curt.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		refused := "http://" + curt.Addr().String() + "/private-path"
		// declares is a server that declares an image of n bytes and breaks off after one.
		declares := func(n int64) string {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", fmt.Sprint(n))
				_, _ = w.Write([]byte("x"))
			}))
			t.Cleanup(srv.Close)
			return srv.URL + "/private-path"
		}
		for _, c := range []struct {
			what, addr, cause string
			prepare           func(r *rig, v *VM)
		}{
			{"a scheme that is not served", "ftp://192.0.2.1/private-path", MediaScheme, nil},
			{"an address that refuses", refused, MediaRefused, nil},
			{"an answer that is no image", notFound.URL + "/private-path", MediaAnswer, nil},
			{"an image that is too large", "", MediaLarge, func(r *rig, v *VM) { v.lim.max = 100 }},
			{"an image declared past 16 GiB", declares(16<<30 + 1), MediaLarge, nil},
			{"an image declared at 16 GiB, which breaks off", declares(16 << 30), MediaAnswer, nil},
			{"an image that cannot be stored", "", MediaStore, func(r *rig, v *VM) {
				must(r.t, os.Mkdir(filepath.Join(r.dir, "media1.part"), 0o700))
			}},
		} {
			t.Run(c.what, func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				addr := c.addr
				if addr == "" {
					addr = serves(t, plainImage()).URL + "/private-path"
				}
				if c.prepare != nil {
					c.prepare(r, v)
				}
				f := r.start(v, 1)
				v.Do(attachedOrder(backend.Media, 1, slots("Slot", addr)))
				fetched(t, v)
				want := []string{slotWord("Slot", c.cause)}
				if got := v.Unmet(); !slices.Equal(got, want) {
					t.Fatalf("Unmet = %q, want %q", got, want)
				}
				if strings.Contains(strings.Join(v.Unmet(), "|"), "private-path") ||
					strings.Contains(strings.Join(v.Unmet(), "|"), "127.0.0.1") {
					t.Errorf("the word quotes the address: %q", v.Unmet())
				}
				v.Do(attachedOrder(backend.Cable, 1, slots("Slot", addr)))
				if got := v.Unmet(); !slices.Equal(got, want) {
					t.Errorf("another order took the word: Unmet = %q", got)
				}
				v.Do(attachedOrder(backend.Media, 1, backend.Attached{}))
				if got := v.Unmet(); len(got) != 0 {
					t.Errorf("Unmet = %q after the eject", got)
				}
				if got := f.Sync(); len(got) != 0 {
					t.Errorf("the process was asked %q", got)
				}
			})
		}
	})
}

func TestCables(t *testing.T) {
	down := func(k int, out bool) string {
		return "set_link " + quoted(map[string]any{"name": fmt.Sprintf("nic%d", k), "up": !out})
	}
	t.Run("a cable pulled is the link down", func(t *testing.T) {
		t.Run("a cable pulled is the card's link down, and one put back is up, and only a change is a command",
			func(t *testing.T) {
				r := newRig(t)
				v := r.mediaVM()
				f := r.start(v, 1)
				v.Do(attachedOrder(backend.Cable, 1, cut("nica")))
				v.Do(attachedOrder(backend.Cable, 1, cut("nica")))
				wantAsked(t, f, down(0, true))
				v.Do(attachedOrder(backend.Cable, 1, cut("nica", "nicb")))
				wantAsked(t, f, down(1, true))
				v.Do(attachedOrder(backend.Cable, 1, backend.Attached{}))
				wantAsked(t, f, down(0, false), down(1, false))
			})
		t.Run("a link that the program would not set is set with the next order", func(t *testing.T) {
			r := newRig(t)
			r.configure(fakeConf{Refuse: "set_link"})
			v := r.mediaVM()
			f := r.start(v, 1)
			v.Do(attachedOrder(backend.Cable, 1, cut("nica")))
			v.Do(attachedOrder(backend.Cable, 1, cut("nica")))
			wantAsked(t, f, down(0, true), down(0, true))
		})
		t.Run("a port that no card stands for does nothing", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			f := r.start(v, 1)
			v.Do(attachedOrder(backend.Cable, 1, cut("elsewhere", "")))
			wantAsked(t, f)
		})
		t.Run("a new process starts with the cables as they are, before its guest runs", func(t *testing.T) {
			r := newRig(t)
			v := r.mediaVM()
			v.Do(backend.Order{Op: backend.Start, Start: 1, Attached: cut("nicb")})
			f := r.next()
			wantAsked(t, f, "qmp_capabilities", down(1, true), "cont")
			v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Attached: cut("nicb")})
			wantAsked(t, f, "system_reset")
			v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 2, Boot: backend.Boot{Target: "Pxe"}, Attached: cut("nicb")})
			wantAsked(t, r.next(), "qmp_capabilities", down(1, true), "cont")
		})
	})
}

func TestMediaBootTargets(t *testing.T) {
	t.Run("boot targets name the media", func(t *testing.T) {
		have := &store{media: []mediaDev{{port: 1}, {port: 2, cd: true}, {port: 4}, {port: 3, cd: true}}}
		for _, c := range []struct {
			target string
			want   device
		}{{"Cd", device{DeviceCD, 0}}, {"UsbCd", device{DeviceCD, 0}}, {"Usb", device{DeviceUSB, 0}}} {
			if got, ok := have.target(nil, c.target, ""); !ok || got != c.want {
				t.Errorf("%s is %+v, %v, want %+v", c.target, got, ok, c.want)
			}
		}
		for _, none := range []*store{{}, {media: []mediaDev{{port: 1}}}, {media: []mediaDev{{port: 1, cd: true}}}} {
			for target, kind := range map[string]Device{"Cd": DeviceCD, "Usb": DeviceUSB} {
				want := len(none.media) == 1 && none.media[0].cd == (kind == DeviceCD)
				if got, ok := none.target(nil, target, ""); ok != want {
					t.Errorf("%s over %+v is %+v, %v", target, none.media, got, ok)
				}
			}
		}
		// Each image's own entry is the one that the firmware writes for the port, and leads back to the image.
		for i, m := range have.media {
			d, _ := have.mediaAt(m.port)
			path, ok := have.pathOf(d)
			if got, found := have.deviceOf(path); !ok || !found || got != d {
				t.Errorf("image %d: the path % x is %+v, %v, want %+v", i, []byte(path), got, ok, d)
			}
			if nodes, _ := path.Nodes(); len(nodes) != 3 || nodes[2].Data[0] != byte(m.port-usbPortBase) {
				t.Errorf("image %d: the path % x does not name the port", i, []byte(path))
			}
		}
		// An image the VM does not have has no path, and so no entry.
		for _, d := range []device{{DeviceCD, 0}, {DeviceUSB, 0}} {
			if p, ok := (&store{}).pathOf(d); ok || p != nil {
				t.Errorf("%+v with no image has the path % x, %v; want none", d, []byte(p), ok)
			}
		}
		// A port that no image holds, another root, a function that is not the first and a wrong interface are no device of ours.
		root := efivars.Node{Type: typeACPI, Sub: subACPI, Data: []byte{0xd0, 0x41, 0x03, 0x0a, 0, 0, 0, 0}}
		another := efivars.Node{Type: typeACPI, Sub: subACPI, Data: []byte{0xd0, 0x41, 0x03, 0x0a, 0x40, 0, 0, 0}}
		pci := func(fn byte) efivars.Node { return efivars.Node{Type: typePCI, Sub: subPCI, Data: []byte{fn, 0x1d}} }
		usb := func(port, iface byte) efivars.Node {
			return efivars.Node{Type: typeMessage, Sub: subUSB, Data: []byte{port, iface}}
		}
		// What the firmware writes of an image goes on past the port: the storage class's unit, and for a CD its boot image.
		unit := efivars.Node{Type: typeMessage, Sub: subUnit, Data: []byte{0}}
		cdrom := efivars.Node{Type: typeMedia, Sub: subCDROM, Data: make([]byte, 20)}
		for _, m := range have.media {
			want, _ := have.mediaAt(m.port)
			at := usb(byte(m.port-usbPortBase), 0) //nolint:gosec // 1 to 4
			tails := [][]efivars.Node{{unit}}
			if m.cd {
				tails = append(tails, []efivars.Node{unit, cdrom}, []efivars.Node{cdrom})
			}
			for _, tail := range tails {
				p := efivars.PathOf(append([]efivars.Node{root, pci(0), at}, tail...)...)
				if got, ok := have.deviceOf(p); !ok || got != want {
					t.Errorf("the firmware's path % x is %+v, %v, want %+v", []byte(p), got, ok, want)
				}
			}
		}
		for name, p := range map[string]efivars.Path{
			"no image":       efivars.PathOf(root, pci(0), usb(5, 0)),
			"another root":   efivars.PathOf(another, pci(0), usb(0, 0)),
			"another number": efivars.PathOf(root, pci(1), usb(0, 0)),
			"an interface":   efivars.PathOf(root, pci(0), usb(0, 1)),
		} {
			if got, ok := have.deviceOf(p); ok {
				t.Errorf("%s is %+v", name, got)
			}
		}
	})
}

// An order of the boot options that names media whose image is not in is owed: it is put in at the first launch that has the
// image, and said until then.
func TestMediaOrder(t *testing.T) {
	t.Run("an order naming media not yet in is owed", func(t *testing.T) {
		const cdOption = "Boot000E"
		r := newRig(t)
		c := r.bootConfig()
		c.Options = append(c.Options, BootOption{cdOption, DeviceCD})
		b := &bootRig{r, r.openWith(c)}
		boot := backend.Boot{Written: 1, Entries: `["` + cdOption + `","` + diskOption + `"]`}
		for n := uint64(1); n <= 2; n++ {
			b.v.Do(backend.Order{Op: backend.Start, Start: n, Boot: boot})
			r.next()
			if got := b.v.Unmet(); !slices.Equal(got, []string{NoOption}) {
				t.Fatalf("start %d: Unmet = %q, want %q", n, got, NoOption)
			}
			if n == 1 {
				b.kill(1)
			}
		}
		srv := serves(t, isoImage())
		a := slots("Cd", srv.URL)
		b.v.Do(attachedOrder(backend.Media, 2, a))
		fetched(t, b.v)
		boot.Target = "Cd"
		b.v.Do(backend.Order{Op: backend.Reset, Start: 2, Resets: 1, Boot: boot, Attached: a})
		r.next()
		if got := b.v.Unmet(); len(got) != 0 {
			t.Errorf("Unmet = %q with the image in", got)
		}
		if order, next := b.order(), qemutest.Numbers(b.standing("BootNext")); len(order) == 0 || len(next) != 1 ||
			order[0] != next[0] {
			t.Errorf("the order is %04x, want the CD's entry, %04x, first", order, next)
		}
	})
}
