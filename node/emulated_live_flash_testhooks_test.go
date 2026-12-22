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
func (f *liveBMC) date() (time.Duration, bool) {
	_, body := f.redfish("GET", manager, "")
	s, _ := body["DateTime"].(string)
	at, err := time.Parse(time.RFC3339, s)
	return time.Until(at), err == nil
}

// dated fails the test unless the firmware's date is what tyto set it to, within 2 s.
func (f *liveBMC) dated(t *testing.T, after string) {
	t.Helper()
	got, ok := f.date()
	if !ok || (got-ahead).Abs() > 2*time.Second {
		t.Errorf("after %s the firmware's date is %v from the wall clock (read %v), want %v", after, got, ok, ahead)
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
		if !ok || !again || (second-first).Abs() > time.Second {
			t.Errorf("over 60 s the firmware's clock moved %v against the machine's (read %v, %v)", second-first, ok, again)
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
		before, err := os.ReadFile(flash)
		testkit.Must(t, err)
		f.push(t, updateOf(t, image))
		f.await(t, "the flash to be written", 2*liveBoot, func() bool {
			now, err := os.ReadFile(flash)
			return err == nil && !bytes.Equal(now, before)
		})
		operated(t, f.e.n, "ac-loss", feedA)
		cut, err := os.ReadFile(flash)
		testkit.Must(t, err)
		if bytes.Equal(cut, before) || bytes.Equal(cut[:len(image)], image) {
			t.Fatal("the writing was not cut in its middle")
		}
		log := f.e.n.cfg.Log.(*guardedBuffer)
		operated(t, f.e.n, "ac-restore", feedA)
		f.await(t, "the start given up as not ready", rec.Ready.Within+liveBoot,
			func() bool { return strings.Contains(log.String(), "is not ready") })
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
