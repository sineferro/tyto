// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/ubootenv"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/testing/testkit"
)

// ahead is how far from the wall clock the live node's controller is set, so that a date the firmware shows is one tyto gave.
const ahead = 400 * 24 * time.Hour

const manager = "/redfish/v1/Managers/bmc"

// emulatedOf is the node's emulated controller.
func (f *liveBMC) emulatedOf() *emulated.Controller { return f.e.n.bmc.(*emulatedBMC).c }

// date is how far the firmware's DateTime is from the wall clock.
func (f *liveBMC) date() (offset, bool) {
	before := time.Now()
	_, body := f.redfish("GET", manager, "")
	after := time.Now()
	s, _ := body["DateTime"].(string)
	at, err := time.Parse(time.RFC3339, s)
	return offsetOf(at, before, after), err == nil
}

// offset is how far the firmware's clock is ahead of the wall clock, as one read bounds it: the firmware stamped its
// answer somewhere between the request and the answer, and its stamp may drop up to a second.
type offset struct{ lo, hi time.Duration }

func offsetOf(at, before, after time.Time) offset {
	return offset{lo: at.Sub(after), hi: at.Add(time.Second).Sub(before)}
}

// within says whether the offset can be want, give or take slack.
func (o offset) within(want, slack time.Duration) bool {
	return o.lo-slack <= want && want <= o.hi+slack
}

// moved bounds how far the firmware's clock moved against the wall clock from o to later.
func (o offset) moved(later offset) offset { return offset{lo: later.lo - o.hi, hi: later.hi - o.lo} }

// dated fails the test unless the firmware's date is what tyto set it to, within 2 s.
func (f *liveBMC) dated(t *testing.T, after string) {
	t.Helper()
	got, ok := f.date()
	if !ok || !got.within(ahead, 2*time.Second) {
		t.Errorf("after %s the firmware's date is %v to %v from the wall clock (read %v), want %v", after, got.lo, got.hi, ok,
			ahead)
	}
}

func (f *liveBMC) up() bool { code, _ := f.redfish("GET", system, ""); return code == 200 }

// offer pushes the update file to the firmware's service and returns the status it answered.
func (f *liveBMC) offer(t *testing.T, update []byte) (int, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), liveBoot) // a whole flash is uploaded
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", f.base+"/redfish/v1/UpdateService/update", bytes.NewReader(update))
	testkit.Must(t, err)
	req.SetBasicAuth("root", "0penBmc")
	req.Header.Set("Content-Type", "application/octet-stream")
	transport := f.client.Transport.(*http.Transport)
	raw, err := transport.DialContext(ctx, "", "")
	testkit.Must(t, err)
	conn := tls.Client(raw, transport.TLSClientConfig)
	deadline, _ := ctx.Deadline()
	testkit.Must(t, conn.SetDeadline(deadline))
	return exchange(conn, req)
}

// push gives the update file to the firmware, which is to take it.
func (f *liveBMC) push(t *testing.T, update []byte) {
	t.Helper()
	code, err := f.offer(t, update)
	testkit.Must(t, err)
	if code >= 300 {
		t.Fatalf("the firmware answered %d to the update", code)
	}
}

// modelled returns once the console of the run there is shows the board's model.
func (f *liveBMC) modelled(t *testing.T, model string) {
	t.Helper()
	f.await(t, "the kernel of the board "+model, 2*liveBoot, func() bool {
		return strings.Contains(f.emulatedOf().ConsoleText(), "Machine model: "+model)
	})
}

// recipeOf is the recipe of the file, which holds one.
func recipeOf(t *testing.T, path string) *platform.Recipe {
	t.Helper()
	b, err := os.ReadFile(path)
	testkit.Must(t, err)
	var e platform.Emulation
	testkit.Must(t, yaml.Unmarshal(b, &e))
	rec, ok := e.For("")
	if !ok {
		t.Fatalf("%s holds no recipe for every level", path)
	}
	return rec
}

// environmentHeld fails the test unless the boot flash holds the variables the recipe's file sets.
func environmentHeld(t *testing.T, flash string, rec *platform.Recipe) {
	t.Helper()
	b, err := os.ReadFile(flash)
	testkit.Must(t, err)
	vars, ok := ubootenv.Read(b[rec.Environment.At : rec.Environment.At+rec.Environment.Size])
	if !ok {
		t.Fatal("the boot flash holds no environment")
	}
	have := map[string]bool{}
	for _, v := range vars {
		have[v.Name] = true
	}
	for _, v := range rec.Environment.Set {
		if !have[v.Name] {
			t.Errorf("the variable %s of the file is not in the boot environment", v.Name)
		}
	}
}

// midWriting says whether flash is in the middle of taking image: a block that image fills is erased, in the part of the
// flash that only an update writes. The running firmware writes its file system and its boot environment there itself, so a
// change of the flash is no sign of an update.
func midWriting(flash, image []byte, env *platform.RecipeEnv) bool {
	erased := func(b []byte) bool { return !slices.ContainsFunc(b, func(c byte) bool { return c != 0xff }) }
	for at := 0; at+eraseSize <= min(rwfsAt, len(flash), len(image)); at += eraseSize {
		if from, to := int(env.At), int(env.At+env.Size); at < to && from < at+eraseSize {
			continue
		}
		if erased(flash[at:at+eraseSize]) && !erased(image[at:at+eraseSize]) {
			return true
		}
	}
	return false
}

func TestEmulatedLiveClockAndFlash(t *testing.T) {
	// The steps share one boot and one flash, each taking it as the one before left it.
	parent := t
	var fw *liveBMC
	var image []byte
	var flash string
	var rec *platform.Recipe
	boot := func(t *testing.T) *liveBMC {
		t.Helper()
		if fw == nil || parent.Failed() {
			t.Skip("the steps before did not leave a firmware to go on with")
		}
		return fw
	}
	t.Run("T-EMUC-030", func(t *testing.T) {
		qemu, path := liveSettings(t, liveImage)
		var err error
		image, err = os.ReadFile(path)
		testkit.Must(t, err)
		recipe := filepath.Join("..", "emulated", "testdata", "sdk.yaml")
		rec = recipeOf(t, recipe)
		var dir string
		days := dayLines(time.Now().Add(ahead))
		started := latchOn(days...)
		f := bootMachine(parent, "host", qemu, path, recipe, started, func(n *Node) {
			n.current().SetTime(n.clk.Now().Add(ahead))
			dir = n.bmc.(*emulatedBMC).c.Directory()
		})
		fw, flash = f, filepath.Join(dir, "flash0.img")
		if !started.seen() {
			t.Errorf("the kernel did not start with the date: no %q on the console", days[0])
		}
		f.dated(t, "the start")
	})
	t.Run("T-EMUC-031", func(t *testing.T) {
		f := boot(t)
		code, _ := f.redfish("POST", manager+"/Actions/Manager.Reset", `{"ResetType":"GracefulRestart"}`)
		if code >= 300 {
			t.Fatalf("the firmware answered %d to the manager's reset", code)
		}
		f.await(t, "the firmware gone", liveSettle, func() bool { return !f.up() })
		f.await(t, "the firmware back", liveBoot, f.up)
		f.dated(t, "the manager's reset")
	})
	t.Run("T-EMUC-032", func(t *testing.T) {
		f := boot(t)
		first, ok := f.date()
		time.Sleep(time.Minute) // the two clocks are what is compared
		second, again := f.date()
		if moved := first.moved(second); !ok || !again || !moved.within(0, time.Second) {
			t.Errorf("over 60 s the firmware's clock moved %v to %v against the machine's (read %v, %v)", moved.lo, moved.hi,
				ok, again)
		}
	})
	t.Run("T-EMUC-040", func(t *testing.T) {
		f := boot(t)
		next, err := relabelled(image)
		testkit.Must(t, err)
		f.push(t, updateOf(t, next))
		f.modelled(t, "AST2600 NEW")
	})
	t.Run("T-EMUC-041", func(t *testing.T) {
		f := boot(t)
		f.await(t, "the firmware's service at the same address", liveBoot, f.up)
		environmentHeld(t, flash, rec)
		f.follows(t, "the update", "Off")
		f.reset(t, "On")
		f.follows(t, "On", "On")
		until(t, f.e, "the host on", powerIs(machine.PowerOn))
	})
	t.Run("T-EMUC-042", func(t *testing.T) {
		f := boot(t)
		f.push(t, updateOf(t, image))
		f.await(t, "the flash to be written", 2*liveBoot, func() bool {
			now, err := os.ReadFile(flash)
			return err == nil && midWriting(now, image, rec.Environment)
		})
		operated(t, f.e.n, "ac-loss", feedA)
		cut, err := os.ReadFile(flash)
		testkit.Must(t, err)
		if !midWriting(cut, image, rec.Environment) {
			t.Fatal("the writing was not cut in its middle")
		}
		log := f.e.n.cfg.Log.(*guardedBuffer)
		from := len(log.String())
		operated(t, f.e.n, "ac-restore", feedA)
		f.await(t, "the start given up as not ready", rec.Ready.Within+liveBoot,
			func() bool { return strings.Contains(log.String()[from:], "is not ready") })
		if f.up() {
			t.Error("a flash cut in its writing boots")
		}
		adminWant(t, f.e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
	})
	t.Run("T-EMUC-043", func(t *testing.T) {
		f := boot(t)
		adminWant(t, f.e.n, 204, "POST", "/admin/v1/controller/factory-default", bmcBody)
		f.modelled(t, "AST2600 EVB")
		f.await(t, "the firmware's service", liveBoot, f.up)
		environmentHeld(t, flash, rec)
	})
}

// A read's latency is no movement of the firmware's clock: only one that no latency explains fails.
func TestLiveClockOffset(t *testing.T) {
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	read := func(fw time.Time, sent time.Duration, took time.Duration) offset {
		before := at.Add(sent)
		return offsetOf(fw, before, before.Add(took))
	}
	for _, c := range []struct {
		name         string
		first, again offset
		steady       bool
	}{
		{"quick reads", read(at, 0, 10*time.Millisecond), read(at.Add(time.Minute), time.Minute, 10*time.Millisecond), true},
		{"a slow second read", read(at, 0, 10*time.Millisecond), read(at.Add(time.Minute), time.Minute, 3*time.Second), true},
		{"a whole second dropped", read(at, 0, 0), read(at.Add(time.Minute-time.Second), time.Minute, 0), true},
		{"three seconds lost", read(at, 0, 10*time.Millisecond),
			read(at.Add(time.Minute-3*time.Second), time.Minute, 10*time.Millisecond), false},
		{"three seconds gained", read(at, 0, 10*time.Millisecond),
			read(at.Add(time.Minute+3*time.Second), time.Minute, 10*time.Millisecond), false},
	} {
		if got := c.first.moved(c.again).within(0, time.Second); got != c.steady {
			t.Errorf("%s: steady %v, want %v", c.name, got, c.steady)
		}
	}
	if !read(at.Add(ahead), 0, 2*time.Second).within(ahead, 2*time.Second) {
		t.Error("a slow read of the date set refused")
	}
	if read(at.Add(ahead+5*time.Second), 0, 10*time.Millisecond).within(ahead, 2*time.Second) {
		t.Error("a date 5 s off taken")
	}
}

// A flash is in the middle of taking an image only while a block that the image fills, and that only an update writes, is
// erased: the running firmware's own writes to its file system and its boot environment are no update.
func TestMidWriting(t *testing.T) {
	env := &platform.RecipeEnv{At: 0x140000, Size: 0x20000}
	image := bytes.Repeat([]byte{0x5a}, 0x4000000)
	erase := func(b []byte, at, n int) []byte { copy(b[at:at+n], bytes.Repeat([]byte{0xff}, n)); return b }
	for _, c := range []struct {
		name  string
		flash []byte
		mid   bool
	}{
		{"the image whole", bytes.Clone(image), false},
		{"another image whole", bytes.Repeat([]byte{0xa5}, len(image)), false},
		{"its file system written", erase(bytes.Clone(image), rwfsAt, 4*eraseSize), false},
		{"its environment erased", erase(bytes.Clone(image), int(env.At), int(env.Size)), false},
		{"its boot loader erased", erase(bytes.Clone(image), 0, eraseSize), true},
		{"written up to its last image block", erase(bytes.Clone(image), rwfsAt-eraseSize, eraseSize), true},
	} {
		if got := midWriting(c.flash, image, env); got != c.mid {
			t.Errorf("%s: in the middle of the writing %v, want %v", c.name, got, c.mid)
		}
	}
	if !midWriting(erase(bytes.Clone(image), 0, len(image)), image, env) {
		t.Error("a flash erased whole taken for a written one")
	}
	gap := erase(bytes.Clone(image), fitAt, eraseSize)
	if midWriting(erase(bytes.Clone(gap), fitAt, eraseSize), gap, env) {
		t.Error("a block the image leaves erased taken for one still to write")
	}
}
