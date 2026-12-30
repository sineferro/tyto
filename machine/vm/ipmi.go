// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/unixsocket"
	"github.com/sineferro/tyto/internal/bmcext"
	"github.com/sineferro/tyto/internal/qemu"
)

const (
	ipmiSocket = "ipmi.sock"
	maxSocket  = unixsocket.MaxPath
	// guestWait is how long a request of the guest is left to be answered. The program answers the guest with a timeout after
	// 4 s, and a request that is still asked then only holds up the next, whoever asks it.
	guestWait = 3500 * time.Millisecond
)

// noBusWords are what Config.Warn is told of a controller at the SMBus of a machine that has none.
const noBusWords = "the guest has no IPMI interface: the platform's is on an SMBus, " +
	"which a host of its architecture has none of"

// IPMI is the guest's interface to a controller of its own: a KCS port, on the ISA bus of a PC and the PCI bus of an Arm
// machine, or, with an Address, an SMBus device. An Arm machine has no SMBus: Config.Warn is told, and the guest gets none.
// The guest's requests are asked of the controller through Ask, one at a time, and what it answers is the guest's answer.
type IPMI struct {
	Address int // of the SMBus device, 0x08 to 0x77; 0 is the KCS port
	// Ask sends the request to the controller and returns its answer: the completion code and the data after it. A request that
	// fails is given the completion code that says so, and no data. It must end when ctx does.
	Ask func(ctx context.Context, netFn, lun, cmd uint8, data []byte) (code uint8, reply []byte)
}

// valid says whether i can be given: the controller to ask, and an address the bus has.
func (i *IPMI) valid() bool {
	return i == nil || i.Ask != nil && (i.Address == 0 || i.Address >= 0x08 && i.Address <= 0x77)
}

// ipmiArgs are the program's arguments for the guest's IPMI interface: a socket it listens at, where the external controller
// is us, and the interface on it, which is the device kcs unless it is on the SMBus.
func ipmiArgs(i *IPMI, kcs, dir string) []string {
	if i == nil {
		return nil
	}
	device := kcs + ",bmc=bmc0"
	if i.Address != 0 {
		device = fmt.Sprintf("smbus-ipmi,address=0x%02x,bmc=bmc0", i.Address)
	}
	return []string{"-chardev", "socket,id=ipmi0,path=" + qemu.Quote(filepath.Join(dir, ipmiSocket)) + ",server=on,wait=off",
		"-device", "ipmi-bmc-extern,id=bmc0,chardev=ipmi0", "-device", device}
}

// bridge carries the guest's requests to the controller and its answers back, over the program's socket, until the process ends.
// It is made once the program has greeted and not before, since the program ends where it is connected to before its machine
// is built.
func (v *VM) bridge(p *proc) {
	i := v.cfg.IPMI
	conn, err := new(net.Dialer).Dial("unix", filepath.Join(v.cfg.Directory, ipmiSocket))
	if err != nil {
		v.logMu.Lock()
		_, _ = io.WriteString(v.cfg.Log, "the guest's IPMI interface could not be reached: it gets no answers in this start\n")
		v.logMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.goroutine(func() {
		select {
		case <-p.client.Done():
		case <-ctx.Done():
		}
		cancel()
		conn.Close()
	})
	v.goroutine(func() {
		defer cancel()
		rd := bmcext.NewReader(conn)
		for {
			f, err := rd.Next()
			switch {
			case errors.Is(err, bmcext.ErrFrame) || errors.Is(err, bmcext.ErrTooLong):
				continue
			case err != nil:
				return
			case f.Command:
				continue
			}
			m, err := bmcext.Parse(f.Data)
			if err != nil || len(m.Body) < 2 {
				continue
			}
			if _, err := conn.Write(bmcext.Append(nil, v.answer(ctx, i, m).Frame())); err != nil {
				return
			}
		}
	})
}

// answer is the message that answers the guest's request m, asked of the controller for guestWait at most.
func (v *VM) answer(ctx context.Context, i *IPMI, m bmcext.Message) bmcext.Message {
	ctx, cancel := clock.WithTimeout(ctx, v.cfg.Clock, guestWait)
	defer cancel()
	netFn, lun := m.Body[0]>>2, m.Body[0]&3
	code, data := i.Ask(ctx, netFn, lun, m.Body[1], m.Body[2:])
	return bmcext.Message{ID: m.ID, Body: append([]byte{(netFn+1)<<2 | lun, m.Body[1], code}, data...)}
}
