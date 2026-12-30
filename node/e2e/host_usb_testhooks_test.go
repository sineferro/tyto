// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node"
)

// The journey of the SDK image's BMC with a host in a virtual machine: the firmware's own virtual media, over its web socket
// and its NBD, reaches the guest as a USB drive. It is pending where the environment names no ARM emulator, image or host
// emulator. The image's account is the one its documentation gives.
const (
	sdkRecipe  = "../../emulated/testdata/sdk.yaml"
	mediaBound = 5 * time.Minute // for the firmware's service, at a start or after its reset
)

// mediaRecipe is the SDK image's emulation file with its virtual hub exported, without its parts of the I2C buses, whose
// signals the counted platform does not have.
func mediaRecipe(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(sdkRecipe)
	testkit.Must(t, err)
	head, rest, ok := strings.Cut(string(b), "    i2c:")
	_, ready, ok2 := strings.Cut(rest, "    ready:")
	if !ok || !ok2 {
		t.Fatal("the SDK image's file has no parts before its ready bound")
	}
	return head + "    usb: {hub: /machine/soc/vhub, driver: aspeed.vhub-hub, ports: 3}\n    ready:" + ready
}

// nbdMedia is one insertion of an image by the firmware's own interface: the web socket it takes, on which the client is
// the server of NBD.
type nbdMedia struct {
	conn net.Conn
	r    *bufio.Reader
	img  []byte
	wmu  sync.Mutex
	rest []byte // of the frame read last
	done chan struct{}
}

// insert opens the media socket of the firmware at addr and serves img to it until eject or the firmware's end of it.
func insert(t *testing.T, addr string, img []byte) *nbdMedia {
	t.Helper()
	own := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the firmware's own
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Minute}, "tcp", addr, own)
	testkit.Must(t, err)
	// A wedged service fails the handshake with a word, not the run's timeout; served reads wait while the media is in.
	testkit.Must(t, conn.SetDeadline(time.Now().Add(time.Minute)))
	req := "GET /vm/0/0 HTTP/1.1\r\nHost: " + addr + "\r\nOrigin: https://" + addr + "\r\nUpgrade: websocket\r\n" +
		"Connection: Upgrade\r\nSec-WebSocket-Key: AAAAAAAAAAAAAAAAAAAAAA==\r\nSec-WebSocket-Version: 13\r\n" +
		"Authorization: Basic cm9vdDowcGVuQm1j\r\n\r\n"
	_, err = io.WriteString(conn, req)
	testkit.Must(t, err)
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	testkit.Must(t, err)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the media socket answered %d", resp.StatusCode)
	}
	testkit.Must(t, conn.SetDeadline(time.Time{}))
	m := &nbdMedia{conn: conn, r: r, img: img, done: make(chan struct{})}
	go func() {
		defer close(m.done)
		_ = m.serve() // it ends with the socket, which the test or the firmware closes
	}()
	t.Cleanup(m.eject)
	return m
}

// eject closes the socket, which takes the image out.
func (m *nbdMedia) eject() {
	_ = m.send(8, []byte{3, 0xe8})
	m.conn.Close()
	<-m.done
}

// send writes one frame, masked with a mask of zeros, which leaves the bytes as they are.
func (m *nbdMedia) send(op byte, b []byte) error {
	h := []byte{0x80 | op}
	switch n := len(b); {
	case n < 126:
		h = append(h, 0x80|byte(n))
	case n < 1<<16:
		h = binary.BigEndian.AppendUint16(append(h, 0x80|126), uint16(n))
	default:
		h = binary.BigEndian.AppendUint64(append(h, 0x80|127), uint64(n))
	}
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if err := m.conn.SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
		return err
	}
	_, err := m.conn.Write(append(append(h, 0, 0, 0, 0), b...))
	return err
}

// read takes the next n bytes of the stream that the frames carry.
func (m *nbdMedia) read(n int) ([]byte, error) {
	for len(m.rest) < n {
		var h [2]byte
		if _, err := io.ReadFull(m.r, h[:]); err != nil {
			return nil, err
		}
		size := uint64(h[1] & 0x7f)
		if size >= 126 {
			ext := make([]byte, 2)
			if size == 127 {
				ext = make([]byte, 8)
			}
			if _, err := io.ReadFull(m.r, ext); err != nil {
				return nil, err
			}
			size = 0
			for _, b := range ext {
				size = size<<8 | uint64(b)
			}
		}
		if size > 1<<22 {
			return nil, errors.New("a frame past the bound")
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(m.r, data); err != nil {
			return nil, err
		}
		switch h[0] & 0x0f {
		case 8:
			return nil, io.EOF
		case 9:
			if err := m.send(10, data); err != nil {
				return nil, err
			}
		case 0, 1, 2:
			m.rest = append(m.rest, data...)
		}
	}
	out := m.rest[:n]
	m.rest = m.rest[n:]
	return out, nil
}

// serve is the NBD server of the image: the fixed newstyle negotiation and then reads.
func (m *nbdMedia) serve() error {
	const (
		flags    = 3 // has flags, read only
		optReply = 0x3e889045565a9
	)
	be := binary.BigEndian
	if err := m.send(2, be.AppendUint16([]byte("NBDMAGICIHAVEOPT"), 3)); err != nil {
		return err
	}
	client, err := m.read(4)
	if err != nil {
		return err
	}
	zeroes := be.Uint32(client)&2 == 0
	size := be.AppendUint16(be.AppendUint64(nil, uint64(len(m.img))), flags)
	for negotiating := true; negotiating; {
		h, err := m.read(16)
		if err != nil {
			return err
		}
		opt := be.Uint32(h[8:])
		if _, err := m.read(int(min(be.Uint32(h[12:]), 4096))); err != nil {
			return err
		}
		reply := func(kind uint32, data []byte) error {
			b := be.AppendUint32(be.AppendUint32(be.AppendUint64(nil, optReply), opt), kind)
			return m.send(2, append(be.AppendUint32(b, uint32(len(data))), data...))
		}
		switch opt {
		case 1: // export name
			if zeroes {
				size = append(size, make([]byte, 124)...)
			}
			if err := m.send(2, size); err != nil {
				return err
			}
			negotiating = false
		case 6, 7: // info, go
			if err := reply(3, append([]byte{0, 0}, size...)); err != nil {
				return err
			}
			if err := reply(1, nil); err != nil {
				return err
			}
			negotiating = opt != 7
		default:
			if err := reply(1<<31|1, nil); err != nil {
				return err
			}
		}
	}
	for {
		h, err := m.read(28)
		if err != nil {
			return err
		}
		kind, handle, off, n := be.Uint16(h[6:]), bytes.Clone(h[8:16]), be.Uint64(h[16:]), be.Uint32(h[24:])
		var data []byte
		var fault uint32
		switch {
		case kind == 2: // disconnect
			return nil
		case kind == 0 && n <= 1<<25:
			data = make([]byte, n)
			if off < uint64(len(m.img)) {
				copy(data, m.img[off:])
			}
		case kind != 3: // anything that writes; a flush has nothing to do
			fault = 1
		}
		b := append(be.AppendUint32(be.AppendUint32(nil, 0x67446698), fault), handle...)
		if err := m.send(2, append(b, data...)); err != nil {
			return err
		}
	}
}

func TestHostRedirectedMedia(t *testing.T) {
	arm, image := os.Getenv("TYTO_TEST_QEMU_ARM"), os.Getenv("TYTO_TEST_BMC_IMAGE")
	if arm == "" || image == "" {
		t.Skip("PENDING: TYTO_TEST_QEMU_ARM and TYTO_TEST_BMC_IMAGE name no emulator and image; no firmware is booted")
	}
	qemu, img := realHost(t)
	cfg := hostRig(t, qemu, img, machines.Write("platforms/counted/emulation/bmc.yaml", mediaRecipe(t)))
	dir, err := os.MkdirTemp("", "emu-") // short, for it holds the names of sockets
	testkit.Must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg.Emulate = &node.EmulatedBMC{QEMU: arm, Directory: dir, Image: image}
	h := serveHostOn(t, cfg, img, "", clock.Real())
	h.console.wait("ready")

	addr := h.n.RedfishAddr().String()
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the firmware's own certificate
	ask := func(ctx context.Context, method, path, body string) (int, []byte) {
		req, err := http.NewRequestWithContext(ctx, method, "https://"+addr+path, strings.NewReader(body))
		testkit.Must(t, err)
		req.SetBasicAuth("root", "0penBmc")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			return 0, nil
		}
		return resp.StatusCode, got
	}
	call := func(method, path, body string) int {
		code, _ := ask(t.Context(), method, path, body)
		return code
	}
	// booted is when the firmware says it last started: the zero time where it does not answer, or leaves the time out, as a
	// service still starting may.
	booted := func() time.Time {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		code, body := ask(ctx, "GET", "/redfish/v1/Managers/bmc", "")
		if code != http.StatusOK {
			return time.Time{}
		}
		var m struct{ LastResetTime time.Time }
		if json.Unmarshal(body, &m) != nil {
			return time.Time{}
		}
		return m.LastResetTime
	}
	answers := func() {
		t.Helper()
		for deadline := time.Now().Add(mediaBound); call("GET", "/redfish/v1/Managers", "") != http.StatusOK; {
			if time.Now().After(deadline) {
				t.Fatal("the firmware's service never answered")
			}
			time.Sleep(time.Second)
		}
	}
	usb := func(action string) {
		t.Helper()
		if got := h.console.wait("usb"); len(got) != 3 || got[0] != action {
			t.Fatalf("the guest reported %q, want a drive's %s", got, action)
		}
	}
	media := make([]byte, 4<<20)
	for i := range media {
		media[i] = byte(i * 7 % 251)
	}

	t.Run("T-EMUC-072", func(t *testing.T) {
		answers()
		h.console.drop("usb")
		m := insert(t, addr, media)
		usb("add")
		t.Run("read whole, by its hash", func(t *testing.T) {
			t.Skip("PENDING: the test guest reads no USB block device: its diskread takes NVMe namespaces alone, and 256 bytes")
		})
		m.eject()
		usb("remove")
		insert(t, addr, media)
		usb("add")
		before := booted()
		if before.IsZero() {
			t.Fatal("the firmware tells no time of its last start before its reset")
		}
		const reset = "/redfish/v1/Managers/bmc/Actions/Manager.Reset"
		if code := call("POST", reset, `{"ResetType":"GracefulRestart"}`); code/100 != 2 {
			t.Fatalf("the reset = %d", code)
		}
		usb("remove")
		// The firmware's media does not outlive its reset: the client gives it again, and the drive is back.
		// Its service being gone may not show: the guest can report the drive's removal late in the reset, and a request sent
		// meanwhile may be held until the service is back. The seconds leave room for how the firmware rounds the time.
		for deadline := time.Now().Add(mediaBound); booted().Before(before.Add(5 * time.Second)); {
			if time.Now().After(deadline) {
				t.Fatal("the firmware never started again")
			}
			time.Sleep(time.Second)
		}
		insert(t, addr, media)
		usb("add")
		// An AC cycle ends the controller's emulator, and the host's power with it; once both are back the host joins the
		// new emulator's sockets, and the drive that the client gives again reaches it.
		adminWant(t, h.n, 204, "POST", "/admin/v1/machine/ac-cycle", whole)
		answers()
		const on = "/redfish/v1/Systems/system/Actions/ComputerSystem.Reset"
		if code := call("POST", on, `{"ResetType":"On"}`); code/100 != 2 {
			t.Fatalf("the power on = %d", code)
		}
		h.console.wait("ready")
		h.console.drop("usb")
		insert(t, addr, media)
		usb("add")
	})
	t.Run("T-EMUC-074", func(t *testing.T) {
		t.Skip("PENDING: the test guest has no driver of a USB network card (usbnet, cdc_ether, cdc_ncm and rndis_host are " +
			"not among its modules), and the image's network gadget is untried")
	})
}
