// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/internal/qemu"
)

// What a program in the guest depends on: the port's name, by which udev has it as /dev/virtio-ports/tyto.state, and the number
// that each line gives as its format, which is another only where a reader of this one would go wrong.
const (
	StatePort   = "tyto.state"
	stateFormat = 1
)

const (
	reportFD = 5       // the descriptor that the child finds its end of the port's stream on
	reportID = "state" // the port's name in the program's events
)

// reportArgs give the guest a virtio-serial controller with the port, on the descriptor reportFD.
func reportArgs() []string {
	return []string{"-chardev", "socket,id=state0,fd=" + strconv.Itoa(reportFD),
		"-device", "virtio-serial-pci,id=ports" + guestPCI.option(statePort, 0),
		"-device", "virtserialport,bus=ports.0,nr=1,chardev=state0,id=" + reportID + ",name=" + StatePort}
}

// line is what the port carries, one JSON object a line. The first after an opening has the whole state in All, and each one
// after it in Set what is another now, with null for a key that is no more.
type line struct {
	Format int                `json:"format"`
	All    map[string]string  `json:"all,omitzero"`
	Set    map[string]*string `json:"set,omitzero"`
}

// report is the port of one process, and who has it open.
type report struct {
	conn   net.Conn
	theirs *os.File // the program's end, which we keep to take back what no guest has read

	mu       sync.Mutex
	open     bool
	openings int           // moves with each opening and closing
	wake     chan struct{} // told of each
}

// newReport makes the stream of a port, and its other end, which the program is to inherit.
func newReport() (*report, []*os.File, error) {
	conn, theirs, err := qemu.Pair()
	if err != nil {
		return nil, nil, err
	}
	fd, err := unix.FcntlInt(theirs.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		conn.Close()
		theirs.Close()
		return nil, nil, err
	}
	return &report{conn: conn, theirs: os.NewFile(uintptr(fd), "stream"), wake: make(chan struct{}, 1)},
		[]*os.File{theirs}, nil
}

// close ends the stream, and with it whoever reads or writes it. A process with no port has nothing to close.
func (r *report) close() {
	if r != nil {
		r.conn.Close()
		r.theirs.Close()
	}
}

// event takes the program's word that the guest opened a port or closed it. The program holds such words back to one a second
// and then tells the last, so an opening may come with no closing before it: it is another opening all the same. A line that is
// being written is given up, as whom it was for is gone.
func (r *report) event(data json.RawMessage) {
	var d struct {
		ID   string
		Open bool
	}
	if r == nil || json.Unmarshal(data, &d) != nil || d.ID != reportID {
		return
	}
	r.mu.Lock()
	r.open = d.Open
	r.openings++
	_ = r.conn.SetWriteDeadline(time.Unix(1, 0))
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// now is whether a guest has the port open, and the number of the last opening or closing.
func (r *report) now() (open bool, opening int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.open, r.openings
}

// write writes b for the guest of that opening, and says whether it has it all: not if the guest is gone, or the program is.
func (r *report) write(b []byte, opening int) bool {
	r.mu.Lock()
	still := r.openings == opening
	if still {
		_ = r.conn.SetWriteDeadline(time.Time{})
	}
	r.mu.Unlock()
	if !still {
		return false
	}
	_, err := r.conn.Write(b)
	return err == nil
}

// tell writes the state to whoever has the port open until the process is gone: all of it at each opening, then what became
// another since the line before, however often it did while that was being read.
func (r *report) tell(state func() (map[string]string, <-chan struct{}), gone <-chan struct{}) {
	var told map[string]string
	last := 0
	for {
		open, opening := r.now()
		if opening != last {
			last, told = opening, nil
			onEnd(r.theirs, takeBack)
		}
		var changed <-chan struct{}
		if open {
			var is map[string]string
			is, changed = state()
			if b := lineOf(told, is); b != nil && !r.write(b, opening) {
				changed = nil // nobody to tell until the next opening, which wakes
			}
			told = is
		}
		select {
		case <-changed:
		case <-r.wake:
		case <-gone:
			return
		}
	}
}

// lineOf is the line that takes a reader from the state was to the state is, nil where they are the same; with no state before,
// all of it, after an empty line: that ends what is left in the port of a line that another reader did not take.
func lineOf(was, is map[string]string) []byte {
	if was == nil {
		b, _ := json.Marshal(line{Format: stateFormat, All: is}) // texts alone, which cannot fail
		return slices.Concat([]byte("\n"), b, []byte("\n"))
	}
	set := map[string]*string{}
	for k, v := range is {
		if old, had := was[k]; !had || old != v {
			set[k] = &v
		}
	}
	for k := range was {
		if _, has := is[k]; !has {
			set[k] = nil
		}
	}
	if len(set) == 0 {
		return nil
	}
	b, _ := json.Marshal(line{Format: stateFormat, Set: set})
	return append(b, '\n')
}

// drop reads what the guest writes to the port and forgets it, so that a guest that writes does not wait for ever.
func (r *report) drop() { _, _ = io.Copy(io.Discard, r.conn) }
