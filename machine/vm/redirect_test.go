// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/vm/efivars"
)

// redirected are the arguments of a process that joins exported USB ports, and the ones that are no part of them.
func redirected(args []string) (ours, rest []string) {
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) && (strings.Contains(args[i+1], "id=redir") || strings.Contains(args[i+1], "usb-redir,")) {
			ours = append(ours, args[i], args[i+1])
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return ours, rest
}

func TestRedirects(t *testing.T) {
	t.Run("redirected ports", func(t *testing.T) {
		socks := []string{"/e/node-1/bmc/usb1.sock", "/e,f/usb2.sock"}
		want := []string{
			"-device", "qemu-xhci,id=redir,addr=0x1c,p2=7,p3=7",
			"-chardev", "socket,id=redir1,path=/e/node-1/bmc/usb1.sock,reconnect-ms=500",
			"-device", "usb-redir,chardev=redir1,bus=redir.0,port=1",
			"-chardev", "socket,id=redir2,path=/e,,f/usb2.sock,reconnect-ms=500",
			"-device", "usb-redir,chardev=redir2,bus=redir.0,port=2",
		}
		opened := func(t *testing.T, socks []string) (*rig, *VM, *fake) {
			t.Helper()
			r := newRig(t)
			c := r.config()
			c.Redirects = socks
			v, err := Open(r.settings(), c)
			must(t, err)
			t.Cleanup(v.Close)
			return r, v, r.next()
		}
		t.Run("each host joins every port at its own place, and reconnects; the proof run joins none", func(t *testing.T) {
			r, v, proof := opened(t, socks)
			host := r.start(v, 1)
			proofWant := slices.Clone(want)
			proofWant[3], proofWant[7] = "null,id=redir1", "null,id=redir2"
			for name, args := range map[string][]string{"proof": proof.Args, "host": host.Args} {
				got, rest := redirected(args)
				if w := map[string][]string{"proof": proofWant, "host": want}[name]; !slices.Equal(got, w) {
					t.Errorf("%s: %q, want %q", name, got, w)
				}
				if !slices.Contains(rest, "qemu-xhci,id=usb,addr=0x1d") {
					t.Errorf("%s: the controller of the media is gone: %q", name, rest)
				}
			}
		})
		t.Run("a host with none has no controller for them", func(t *testing.T) {
			_, _, proof := opened(t, nil)
			for _, a := range proof.Args {
				if strings.Contains(a, "redir") {
					t.Errorf("%q is given", a)
				}
			}
		})
		t.Run("a boot that finds nothing joins none", func(t *testing.T) {
			r, v, _ := opened(t, socks)
			v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Nothing: true}})
			if ours, _ := redirected(r.next().Args); len(ours) != 0 {
				t.Errorf("a boot that finds nothing joins %q", ours)
			}
		})
	})
	t.Run("a drive at a redirected port is a boot target by its port", func(t *testing.T) {
		const redirNo = 0x0a
		img := edited(firmwareStore(), func(vars []qemutest.NVVar) []qemutest.NVVar {
			return append(vars, qemutest.Global("Boot000A",
				qemutest.LoadOption("USB CDROM", qemutest.USBPath(redirectSlot), 'a')))
		})
		for _, target := range []string{"Cd", "UsbCd", "Usb"} {
			t.Run(target, func(t *testing.T) {
				r := newRig(t)
				must(t, os.MkdirAll(r.dir, 0o700))
				must(t, os.WriteFile(filepath.Join(r.dir, varsFile), img, 0o600))
				c := r.bootConfig()
				c.Redirects = []string{"/e/usb1.sock", "/e/usb2.sock"}
				b := &bootRig{r, r.openWith(c)}
				b.begin(1, backend.Boot{Target: target})
				if got := qemutest.Numbers(b.standing("BootNext")); !slices.Equal(got, []uint16{redirNo}) {
					t.Errorf("BootNext is %04x, want %04x", got, redirNo)
				}
				if got := b.v.Unmet(); len(got) != 0 {
					t.Errorf("unmet: %q", got)
				}
			})
		}
	})
	t.Run("a redirected port is no image the machine plugged in, and only a joined one is a drive", func(t *testing.T) {
		s := &store{media: []mediaDev{{2, false}}, redirects: 2}
		usb := func(slot, port int) efivars.Path {
			return efivars.PathOf(efivars.Node{Type: typeACPI, Sub: subACPI, Data: []byte{0xd0, 0x41, 3, 0x0a, 0, 0, 0, 0}},
				efivars.Node{Type: typePCI, Sub: subPCI, Data: []byte{0, byte(slot)}},
				efivars.Node{Type: typeMessage, Sub: subUSB, Data: []byte{byte(port - 1), 0}})
		}
		image, ok := s.deviceOf(usb(usbSlot, 2))
		if !ok {
			t.Fatal("the plugged image of port 2 is not found")
		}
		if d, ok := s.deviceOf(usb(redirectSlot, 2)); !ok || d == image {
			t.Errorf("redirected port 2 is %+v, %v; the image is %+v", d, ok, image)
		}
		if d, ok := s.deviceOf(usb(redirectSlot, 3)); ok {
			t.Errorf("port 3, which is not joined, is %+v", d)
		}
		if p, ok := s.pathOf(device{DeviceUSB, MaxMedia + 1}); !ok || !bytes.Equal(p, usb(redirectSlot, 2)) {
			t.Errorf("the path of redirected port 2 is %x", p)
		}
	})
}
