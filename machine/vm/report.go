// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/libhootl/qemu/child"
)

// What a program in the guest depends on: the port's name, by which udev has it as /dev/virtio-ports/tyto.state, and the number
// that each line gives as its format, which is another only where a reader of this one would go wrong.
const (
	StatePort   = "tyto.state"
	stateFormat = 1
)

const (
	reportFD = child.FilesFD // the descriptor that the child finds its end of the port's stream on
	reportID = "state"       // the port's name in the program's events

	redialEvery = 1000 // milliseconds between two tries of the program at the socket of a console or a port

	firstPort = 2 // the number of the first of Config.Ports, after a console's and that of the machine's state
)

// MaxPorts is the most ports that Config.Ports may have, which are all that the controller has beside two of ours.
const MaxPorts = 31 - firstPort

// Port is a virtio serial port of the guest, which Linux has as /dev/virtio-ports/ and its name.
type Port struct {
	Name   string
	Socket string // the unix socket at which another program listens
}

// portName is what a port's name may be: what udev leaves as it is in the name of a device, and is no path of its own.
var portName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+=@-]{0,63}$`)

// PortError is the ErrSettings of ports of which one has a name that it cannot have, or that another has.
type PortError struct{ Name string }

func (e *PortError) Error() string {
	return "vm: no name for a port of its own: " + strconv.Quote(e.Name)
}
func (*PortError) Unwrap() error { return ErrSettings }

// CheckPorts says whether a guest can have the ports, with ErrSettings if not, and a PortError for a name.
func CheckPorts(ports []Port) error {
	if len(ports) > MaxPorts {
		return ErrSettings
	}
	taken := map[string]bool{StatePort: true}
	for _, p := range ports {
		if taken[p.Name] || !portName.MatchString(p.Name) {
			return &PortError{p.Name}
		}
		taken[p.Name] = true
	}
	return nil
}

// portArgs give the guest a virtio-serial controller where it has a port of it: the one of the machine's state, on the descriptor
// reportFD, a console at the socket of that path, and more ports.
func portArgs(state bool, console string, ports []Port) []string {
	if !state && console == "" && len(ports) == 0 {
		return nil
	}
	socket := func(id, path string) string {
		return "socket,id=" + id + ",path=" + quote(path) + ",reconnect-ms=" + strconv.Itoa(redialEvery)
	}
	args := []string{"-device", "virtio-serial-pci,id=ports" + guestPCI.option(statePort, 0)}
	if state {
		args = append(args, "-chardev", "socket,id=state0,fd="+strconv.Itoa(reportFD),
			"-device", "virtserialport,bus=ports.0,nr=1,chardev=state0,id="+reportID+",name="+StatePort)
	}
	if console != "" { // at the number that the program keeps for a console
		args = append(args, "-chardev", socket("con1", console), "-device", "virtconsole,bus=ports.0,nr=0,chardev=con1")
	}
	for i, p := range ports {
		id := "port" + strconv.Itoa(i)
		args = append(args, "-chardev", socket(id, p.Socket), "-device",
			"virtserialport,bus=ports.0,nr="+strconv.Itoa(firstPort+i)+",chardev="+id+",name="+quote(p.Name))
	}
	return args
}

// State is what a guest is told of its machine, each by its key.
type State struct {
	All        map[string]string // the text of what can be read
	Unreadable map[string]string // why what the machine has and nobody can read now cannot be
	Facts      map[string]string // what the roost states of the machine and is no state of it
}

// The port carries one JSON object a line: the first after an opening is a whole, and each one after it a change, which has what
// is another now, with null for a key that is no more.
type (
	whole struct {
		Format     int                `json:"format"`
		All        map[string]*string `json:"all"`
		Unreadable map[string]*string `json:"unreadable"`
		Facts      map[string]*string `json:"facts"`
	}
	change struct {
		Format     int                `json:"format"`
		Set        map[string]*string `json:"set,omitempty"`
		Unreadable map[string]*string `json:"unreadable,omitempty"`
		Facts      map[string]*string `json:"facts,omitempty"`
	}
)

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
	conn, theirs, err := child.Pair()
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
func (r *report) tell(state func() (State, <-chan struct{}), gone <-chan struct{}) {
	var told *State
	last := 0
	for {
		open, opening := r.now()
		if opening != last {
			last, told = opening, nil
			onEnd(r.theirs, takeBack)
		}
		var changed <-chan struct{}
		if open {
			var is State
			is, changed = state()
			if b := lineOf(told, is); b != nil && !r.write(b, opening) {
				changed = nil // nobody to tell until the next opening, which wakes
			}
			told = &is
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
func lineOf(was *State, is State) []byte {
	if was == nil {
		b, _ := json.Marshal(whole{stateFormat, changes(nil, is.All), changes(nil, is.Unreadable), changes(nil, is.Facts)})
		return slices.Concat([]byte("\n"), b, []byte("\n")) // of texts alone, which cannot fail
	}
	c := change{stateFormat, changes(was.All, is.All), changes(was.Unreadable, is.Unreadable), changes(was.Facts, is.Facts)}
	if len(c.Set)+len(c.Unreadable)+len(c.Facts) == 0 {
		return nil
	}
	b, _ := json.Marshal(c)
	return append(b, '\n')
}

// changes is what is another in is than in was, with nil for a key that is no more.
func changes(was, is map[string]string) map[string]*string {
	out := map[string]*string{}
	for k, v := range is {
		if old, had := was[k]; !had || old != v {
			out[k] = &v
		}
	}
	for k := range was {
		if _, has := is[k]; !has {
			out[k] = nil
		}
	}
	return out
}

// drop reads what the guest writes to the port and forgets it, so that a guest that writes does not wait for ever.
func (r *report) drop() { _, _ = io.Copy(io.Discard, r.conn) }
