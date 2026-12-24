// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"io"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/tyto/internal/qemu"
	"github.com/sineferro/tyto/internal/qemu/qmp"
)

// maxStderr bounds what is kept of a program's standard error: it is for finding why one did not start.
const maxStderr = qemu.MaxStderr

// proc is one run of the program, with the ends of its two streams that are ours. The fields below the line belong to
// the VM's lock.
type proc struct {
	*qemu.Process
	start   uint64
	cmd     *exec.Cmd
	qmp     net.Conn // like console, nil where the streams could not be made
	console net.Conn

	offset  time.Duration // how far ahead of the node's time its RTC was started
	resets  uint64        // how many resets the machine had ordered of the start when the boot that runs began
	ordered uint64        // the same once the reset under way has happened, if one is
	turning chan struct{} // closed as the reset that was asked of the program happens; nil where none is under way

	client  *qmp.Client
	ours    bool          // the VM ended it, so its end is no loss
	off     bool          // its guest is off, or it is gone
	out     bool          // an order or Close took it out of the VM, so a word of it that Tell refused is owed no more
	stopped bool          // the VM stopped its guest, which has not been let go
	nothing bool          // its guest was given no devices and a copy of the variables, to find nothing to boot
	asked   bool          // its boot was asked something in the variables, where it stands until the firmware takes it
	taken   bool          // the firmware has been seen to start an entry
	ungiven bool          // its boot could not be given its request, as the variables were unusable
	noOrder bool          // nor the order written last
	setup   bool          // its boot was asked to open the firmware's setup, which has not been told
	look    lookout       // reads its console for the firmware's word on its boot
	drained chan struct{} // closed once its console was read to its end; nil where it is not read

	down map[int]bool // the cards whose link it was given down, which the device lock holds

	rc      syscall.RawConn // our end of the console, for reading
	reading sync.Mutex      // held while a read of the console is taken, so that reads are taken in order
	theirs  *os.File        // the program's end of the console, which we keep to take back what its guest has not read
	typed   *typing         // what is typed at its console
}

// newProc makes the streams and the command of a run of path, and the child's ends of the streams, which run closes. One
// whose streams cannot be made fails as it is run, as one does that cannot be started.
func newProc(path string, args []string, stderr io.Writer, start uint64) (*proc, []*os.File) {
	q, children := qemu.New(path, args, stderr)
	return &proc{Process: q, start: start, cmd: q.Cmd, qmp: q.Monitor, console: q.Console, theirs: q.Theirs}, children
}

// pair is a connected pair of stream sockets: one end for us, and one for the child to inherit.
func pair() (net.Conn, *os.File, error) { return qemu.Pair() }
