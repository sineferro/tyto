// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// withSensor is the small board with one sensor on a bus, at a reading.
func (r *rig) withSensor() (*Controller, *i2c.Sensor) {
	r.t.Helper()
	rec := recipe(30 * time.Minute)
	rec.I2C = []platform.RecipeI2C{{Bus: "aspeed.i2c.bus.4", Address: 0x4a, Kind: platform.PartSensor, Signal: "inlet"}}
	c := r.open(rec)
	s := c.Parts()[0].Device.(*i2c.Sensor)
	s.Set(21.5)
	s.SetSilent(false)
	return c, s
}

// listen is the emulator's side of part i: its socket in the controller's directory, as a real emulator has it before its
// guest runs.
func (r *rig) listen(i int) *net.UnixListener {
	r.t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath(r.dir, i), Net: "unix"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { ln.Close() })
	return ln
}

// accept is the connection the controller makes to the socket, waited for.
func accept(t *testing.T, ln *net.UnixListener) net.Conn {
	t.Helper()
	_ = ln.SetDeadline(time.Now().Add(failsafe))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("the part did not connect: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// noConnection requires that none is waiting at the socket, without waiting for one.
func noConnection(t *testing.T, ln *net.UnixListener) {
	t.Helper()
	_ = ln.SetDeadline(time.Now())
	if conn, err := ln.Accept(); err == nil {
		conn.Close()
		t.Fatal("the part connected before it was time")
	}
}

// ask sends one request as the emulator does, and returns the byte that answers it where it is one that is answered.
func ask(t *testing.T, conn net.Conn, op, data byte) byte {
	t.Helper()
	if _, err := conn.Write([]byte{op, data}); err != nil {
		t.Fatal(err)
	}
	if op != 'W' && op != 'R' && op != 'w' && op != 'r' {
		return 0
	}
	_ = conn.SetReadDeadline(time.Now().Add(failsafe))
	var b [1]byte
	if _, err := io.ReadFull(conn, b[:]); err != nil {
		t.Fatalf("no answer to %c: %v", op, err)
	}
	return b[0]
}

// readsTemperature plays the guest's read of the temperature register and returns its two bytes.
func readsTemperature(t *testing.T, conn net.Conn) [2]byte {
	t.Helper()
	for _, step := range []struct{ op, data byte }{{'W', 0}, {'w', 0}, {'R', 0}} {
		if got := ask(t, conn, step.op, step.data); got != 0 {
			t.Fatalf("%c was refused", step.op)
		}
	}
	got := [2]byte{ask(t, conn, 'r', 0), ask(t, conn, 'r', 0)}
	ask(t, conn, 'n', 0)
	ask(t, conn, 'p', 0)
	return got
}

// ended requires that the controller has closed conn, and waits for it.
func ended(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(failsafe))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection was not closed: %v", err)
	}
}

func TestParts(t *testing.T) {
	t.Run("the clock chip keeps the controller's time", func(t *testing.T) {
		// The clock chip is given the controller's time and tells it what the firmware set, with the monitor held up.
		r := newRig(t)
		rec := recipe(30 * time.Minute)
		rec.I2C = []platform.RecipeI2C{{Bus: "aspeed.i2c.bus.6", Address: 0x6f, Kind: platform.PartClock, Chip: "nct3018y"}}
		cfg := r.config(rec)
		sets := make(chan time.Time, 4)
		cfg.Time = func() time.Time { return time.Date(2031, 5, 6, 7, 8, 9, 0, time.UTC) }
		cfg.TimeSet = func(at time.Time) { sets <- at }
		c := r.openWith(cfg)
		ln := r.listen(0)
		r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "system_reset"})
		f := r.start(c)
		conn := accept(t, ln)
		c.Reset()
		f.Await("system_reset")
		for _, step := range []struct{ op, data, want byte }{{'W', 0, 0}, {'w', 2, 0}, {'R', 0, 0}, {'r', 0, 0x08}, {'p', 0, 0},
			{'W', 0, 0}, {'w', 2, 0}, {'w', 0x30, 0}, {'p', 0, 0}, {'W', 0, 0}} {
			if got := ask(t, conn, step.op, step.data); got != step.want {
				t.Fatalf("%c %02x answered %02x, want %02x", step.op, step.data, got, step.want)
			}
		}
		select {
		case at := <-sets:
			if want := time.Date(2031, 5, 6, 7, 30, 9, 0, time.UTC); !at.Equal(want) {
				t.Errorf("set to %v, want %v", at, want)
			}
		default:
			t.Error("no set had been given when the start after the write was answered")
		}
	})
	t.Run("T-EMUC-062", func(t *testing.T) {
		r := newRig(t)
		read := map[string]string{"vin": "v", "vout": "v", "iout": "v", "pin": "v", "temp": "v"}
		rec := recipe(30 * time.Minute)
		rec.I2C = []platform.RecipeI2C{{Bus: "aspeed.i2c.bus.4", Address: 0x4a, Kind: platform.PartSensor, Signal: "inlet"},
			{Bus: "aspeed.i2c.bus.1", Address: 0x22, Kind: platform.PartPMBus, Chip: "mp5990", Signals: read,
				Mux: &platform.RecipeMux{Address: 0x70, Channel: new(0)}}}
		c := r.open(rec)
		sensor := c.Parts()[0].Device.(*i2c.Sensor)
		sensor.Set(21.5)
		sensor.SetSilent(false)
		power := c.Parts()[1].Device.(*i2c.PMBus)
		power.SetSilent(false)
		power.Set(i2c.PMBusState{On: true, Value: [i2c.Readings]float64{i2c.VIN: 12},
			Valid: [i2c.Readings]bool{i2c.VIN: true}})
		ln, second := r.listen(0), r.listen(1)
		r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "system_reset"})
		f := r.start(c)
		conn, pconn := accept(t, ln), accept(t, second)
		c.Reset()
		f.Await("system_reset") // the order is in flight, and no answer to it will come
		volts := func() (got [2]byte) {
			for _, step := range [][2]byte{{'W', 0}, {'w', 0x88}, {'R', 0}} {
				if a := ask(t, pconn, step[0], step[1]); a != 0 {
					t.Fatalf("%c answered %02x", step[0], a)
				}
			}
			got = [2]byte{ask(t, pconn, 'r', 0), ask(t, pconn, 'r', 0)}
			ask(t, pconn, 'p', 0)
			return got
		}
		if got := volts(); got != [2]byte{0x80, 0x01} {
			t.Errorf("read %x of the input volts while the monitor was held up", got)
		}
		if got := readsTemperature(t, conn); got != [2]byte{0x15, 0x80} {
			t.Errorf("read %x while the monitor was held up", got)
		}
		sensor.Set(-25.5)
		if got := readsTemperature(t, conn); got != [2]byte{0xe6, 0x80} {
			t.Errorf("read %x of a value pushed while the monitor was held up", got)
		}
		r.noWord()
		if !f.Alive() {
			t.Error("the emulator is gone")
		}
	})
	t.Run("T-EMUC-063", func(t *testing.T) {
		r := newRig(t)
		c, _ := r.withSensor()
		ln := r.listen(0)
		f := r.start(c)
		conn := accept(t, ln)
		ask(t, conn, 'W', 0)
		// The emulator's bound for an answer passes, and it cuts the connection off.
		conn.Close()
		r.clk.AwaitArms(t, redialEvery, 1)
		noConnection(t, ln)
		r.clk.Advance(redialEvery)
		conn = accept(t, ln)
		if got := readsTemperature(t, conn); got != [2]byte{0x15, 0x80} {
			t.Errorf("read %x after the part was connected again", got)
		}
		// The firmware runs on: it was neither lost nor reset by it, and its monitor still takes orders.
		c.Reset()
		f.Await("system_reset")
		r.noWord()
		if !f.Alive() {
			t.Error("the emulator is gone")
		}
	})
}

func TestPartLife(t *testing.T) {
	t.Run("a part connects at each start and its connection ends with the run", func(t *testing.T) {
		r := newRig(t)
		c, _ := r.withSensor()
		ln := r.listen(0)
		r.start(c)
		first := accept(t, ln)
		c.Stop()
		ended(t, first)
		r.awaitIdle() // nothing waits to connect again
		r.start(c)
		if got := readsTemperature(t, accept(t, ln)); got != [2]byte{0x15, 0x80} {
			t.Errorf("read %x at the second start", got)
		}
	})
	t.Run("a reset leaves the connection as it was", func(t *testing.T) {
		r := newRig(t)
		c, _ := r.withSensor()
		ln := r.listen(0)
		f := r.start(c)
		conn := accept(t, ln)
		c.Reset()
		f.Await("system_reset")
		if got := readsTemperature(t, conn); got != [2]byte{0x15, 0x80} {
			t.Errorf("read %x after a reset", got)
		}
		noConnection(t, ln)
	})
	t.Run("a connection that waits to be made again ends with the run", func(t *testing.T) {
		r := newRig(t)
		c, _ := r.withSensor()
		ln := r.listen(0)
		r.start(c)
		accept(t, ln).Close()
		r.clk.AwaitArms(t, redialEvery, 1)
		c.Stop()
		r.awaitIdle()
	})
	t.Run("a part whose socket is not there yet is tried again after a pause, and only then", func(t *testing.T) {
		r := newRig(t)
		c, _ := r.withSensor()
		r.start(c)
		r.clk.AwaitArms(t, redialEvery, 1)
		ln := r.listen(0)
		noConnection(t, ln)
		r.clk.Advance(redialEvery)
		if got := readsTemperature(t, accept(t, ln)); got != [2]byte{0x15, 0x80} {
			t.Errorf("read %x", got)
		}
	})
	t.Run("an emulator that accepts and closes is met once for each pause", func(t *testing.T) {
		r := newRig(t)
		c, _ := r.withSensor()
		ln := r.listen(0)
		r.start(c)
		for n := 1; n <= 3; n++ {
			accept(t, ln).Close()
			r.clk.AwaitArms(t, redialEvery, n)
			noConnection(t, ln)
			r.clk.Advance(redialEvery)
		}
	})
	t.Run("Close ends the connection", func(t *testing.T) {
		r := newRig(t)
		c, _ := r.withSensor()
		ln := r.listen(0)
		r.start(c)
		conn := accept(t, ln)
		c.Close()
		ended(t, conn)
	})
}
