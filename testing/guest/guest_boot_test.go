// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/guest/agent"
)

// bootLimit bounds each wait on the guest: a boot under emulation without hardware help is slow, a lost one is not
// waited for beyond this.
const bootLimit = 90 * time.Second

// machine is a QEMU running the guest, the serial port and the monitor of which are descriptors it inherits.
type machine struct {
	t      *testing.T
	cmd    *exec.Cmd
	serial net.Conn
	lines  *bufio.Reader
	qmp    net.Conn
	qlines *bufio.Reader
	done   chan struct{}
}

// pair returns a connection and the file for the other end, which a child inherits.
func pair(t *testing.T) (net.Conn, *os.File) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	ours := os.NewFile(uintptr(fds[0]), "ours")
	defer ours.Close()
	conn, err := net.FileConn(ours)
	if err != nil {
		t.Fatal(err)
	}
	return conn, os.NewFile(uintptr(fds[1]), "theirs")
}

func startMachine(t *testing.T, qemu, disk string) *machine {
	t.Helper()
	share := filepath.Join(filepath.Dir(qemu), "..", "share", "qemu")
	// A comma in a path would be doubled for QEMU, and a test's name has some.
	scratch, err := os.MkdirTemp("", "guest-vm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	vars := filepath.Join(scratch, "vars.fd")
	tmpl, err := os.ReadFile(filepath.Join(share, "edk2-i386-vars.fd"))
	if err != nil {
		t.Fatalf("firmware variables: %v", err)
	}
	if err := os.WriteFile(vars, tmpl, 0o600); err != nil {
		t.Fatal(err)
	}
	m := &machine{t: t, done: make(chan struct{})}
	var serialEnd, qmpEnd *os.File
	m.serial, serialEnd = pair(t)
	m.qmp, qmpEnd = pair(t)
	m.lines, m.qlines = bufio.NewReader(m.serial), bufio.NewReader(m.qmp)
	m.cmd = exec.Command(qemu,
		"-nodefaults", "-no-user-config", "-display", "none", "-machine", "q35,accel=kvm:tcg", "-cpu", "max",
		"-m", "512", "-smp", "2",
		"-drive", "if=pflash,unit=0,format=raw,readonly=on,file="+filepath.Join(share, "edk2-x86_64-code.fd"),
		"-drive", "if=pflash,unit=1,format=raw,file="+vars,
		"-drive", "if=none,id=disk,format=raw,readonly=on,file="+disk, "-device", "nvme,drive=disk,serial=guest0",
		"-chardev", "socket,id=serial,fd=3", "-serial", "chardev:serial",
		"-chardev", "socket,id=qmp,fd=4", "-mon", "chardev=qmp,mode=control")
	m.cmd.Stderr = testWriter{t}
	m.cmd.ExtraFiles = []*os.File{serialEnd, qmpEnd}
	if err := m.cmd.Start(); err != nil {
		t.Fatalf("starting QEMU: %v", err)
	}
	serialEnd.Close()
	qmpEnd.Close()
	go func() { m.cmd.Wait(); close(m.done) }()
	t.Cleanup(func() {
		m.cmd.Process.Kill() // by the PID we started; a dead one is no error that matters
		<-m.done
		m.serial.Close()
		m.qmp.Close()
	})
	// the monitor takes commands once it has been told to
	var greeting map[string]any
	m.readJSON(&greeting)
	if _, ok := greeting["QMP"]; !ok {
		t.Fatalf("no QMP greeting: %v", greeting)
	}
	m.execute("qmp_capabilities")
	return m
}

func (m *machine) readJSON(v any) {
	m.t.Helper()
	m.qmp.SetReadDeadline(time.Now().Add(bootLimit))
	line, err := m.qlines.ReadBytes('\n')
	if err != nil {
		m.t.Fatalf("reading the monitor: %v", err)
	}
	if err := json.Unmarshal(line, v); err != nil {
		m.t.Fatalf("monitor line: %v", err)
	}
}

// execute runs a monitor command and waits for its answer, passing over events.
func (m *machine) execute(name string) {
	m.t.Helper()
	fmt.Fprintf(m.qmp, "{\"execute\": %q}\n", name)
	for {
		var msg map[string]json.RawMessage
		m.readJSON(&msg)
		if _, ok := msg["error"]; ok {
			m.t.Fatalf("%s was refused", name)
		}
		if _, ok := msg["return"]; ok {
			return
		}
	}
}

// report reads the console until the guest reports kind, and returns its arguments.
func (m *machine) report(kind string) []string {
	m.t.Helper()
	m.serial.SetReadDeadline(time.Now().Add(bootLimit))
	for {
		line, err := m.lines.ReadString('\n')
		if err != nil {
			m.t.Fatalf("waiting for %q: %v", kind, err)
		}
		k, args, ok := agent.Parse(line)
		if ok && k == "module" {
			m.t.Fatalf("the guest could not load a module: %q", args)
		}
		if ok && k == "probe" {
			m.t.Fatalf("the guest could not have its drivers take the devices in order: %q", args)
		}
		if ok && k == kind {
			return args
		}
	}
}

func (m *machine) say(command string) {
	m.t.Helper()
	if _, err := fmt.Fprintln(m.serial, command); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) waitExit() {
	m.t.Helper()
	select {
	case <-m.done:
	case <-time.After(bootLimit):
		m.t.Fatal("QEMU still running after the guest powered off")
	}
}

func TestBoot(t *testing.T) { t.Run("T-HOST-122", bootGuest) }

func bootGuest(t *testing.T) {
	qemu := os.Getenv("TYTO_TEST_QEMU")
	if qemu == "" {
		t.Skip("PENDING: TYTO_TEST_QEMU does not name a QEMU binary; the guest is not booted")
	}
	start := time.Now()
	img, err := Build(context.Background(), "ttyS0", testWriter{t})
	if err != nil {
		t.Fatalf("building the guest: %v", err)
	}
	info, _ := os.Stat(img.Path)
	t.Logf("image %s, %d bytes, built or found in %v", img.Digest, info.Size(), time.Since(start))

	t.Run("the guest comes up, counts NMIs, ignores the button, reboots and powers off", func(t *testing.T) {
		m := startMachine(t, qemu, img.Path)
		began := time.Now()
		first := m.report("ready")
		t.Logf("ready after %v", time.Since(began))
		if len(first) != 1 || len(first[0]) < 32 {
			t.Fatalf("ready arguments %q name no boot", first)
		}

		m.say("nmi")
		before := m.report("nmi")
		m.execute("inject-nmi")
		m.say("nmi")
		after := m.report("nmi")
		if before[0] == "unavailable" || after[0] == "unavailable" || before[0] == after[0] {
			t.Fatalf("NMI count %v, then %v after one injected", before, after)
		}

		m.say("ignore")
		m.report("ignoring")
		m.execute("system_powerdown")
		if got := m.report("button"); strings.Join(got, " ") != "1 ignored" {
			t.Fatalf("button report %q", got)
		}
		m.say("nmi") // an answer to this follows anything a release of the button would have reported
		m.report("nmi")
		m.execute("system_powerdown")
		if got := m.report("button"); strings.Join(got, " ") != "2 ignored" {
			t.Fatalf("second button report %q", got)
		}
		m.say("nmi") // still up, and answering
		m.report("nmi")

		m.say("reboot")
		m.report("reboot")
		second := m.report("ready")
		if second[0] == first[0] {
			t.Fatalf("a rebooted guest has the same boot id %q", second[0])
		}
		m.say("poweroff")
		m.report("poweroff")
		m.waitExit()
	})

	t.Run("a press of the button powers the guest off", func(t *testing.T) {
		m := startMachine(t, qemu, img.Path)
		m.report("ready")
		m.execute("system_powerdown")
		if got := m.report("button"); strings.Join(got, " ") != "1 poweroff" {
			t.Fatalf("button report %q", got)
		}
		m.waitExit()
	})
}

// testWriter sends a tool's words to the test's log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
