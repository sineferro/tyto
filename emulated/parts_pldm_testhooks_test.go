// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"io"
	"net"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated/mctp"
)

func TestFirmwareDeviceRuns(t *testing.T) {
	// the running device takes a frame at its target and writes its answer as a controller of the bus
	t.Run("the running device answers a frame", func(t *testing.T) {
		r := newRig(t)
		rec := recipe(30 * time.Minute)
		rec.I2C = pldmBoard().I2C
		c := r.open(rec)
		target := r.listen(0)
		master, err := net.ListenUnix("unix", &net.UnixAddr{Name: controllerPath(r.dir, 0), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { master.Close() })
		r.start(c)
		in := accept(t, target)
		packet := mctp.Packet{SrcEID: 8, SOM: true, EOM: true, TagOwner: true, Payload: []byte{mctp.TypeControl, 0x81, 2}}
		frame, err := mctp.Frame{Dest: 0x1d, Src: 0x10, Packet: packet}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := ask(t, in, 'W', 0); got != 0 {
			t.Fatal("the address was refused")
		}
		for _, b := range frame {
			if got := ask(t, in, 'w', b); got != 0 {
				t.Fatal("a byte was refused")
			}
		}
		ask(t, in, 'p', 0)
		out := accept(t, master)
		var written []byte
		for {
			var req [2]byte
			_ = out.SetReadDeadline(time.Now().Add(failsafe))
			if _, err := io.ReadFull(out, req[:]); err != nil {
				t.Fatal(err)
			}
			if req[0] == 'p' {
				break
			}
			if req[0] == 'w' {
				written = append(written, req[1])
			} else if req != [2]byte{'W', 0x10} {
				t.Fatalf("the start is %c %#x", req[0], req[1])
			}
			if _, err := out.Write([]byte{0}); err != nil {
				t.Fatal(err)
			}
		}
		f, err := mctp.DecodeFrame(0x10, written)
		if err != nil || f.Src != 0x1d || f.Packet.DestEID != 8 || string(f.Packet.Payload) != "\x00\x01\x02\x00\x00\x00\x00" {
			t.Errorf("the answer is %+v, %v", f, err)
		}
	})
}
