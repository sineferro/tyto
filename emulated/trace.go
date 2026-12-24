// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/qemu"
)

const (
	// UnansweredEvent is the trace event of an emulator that tells of each I2C start that nothing answered.
	UnansweredEvent = "i2c_start_unanswered"
	// TraceFile is the file in the controller's directory that the emulator writes those to.
	TraceFile = "i2c.trace"
)

// maxEvents is the most that is read of an emulator's list of its events, which is some hundred KiB.
const maxEvents = 1 << 20

// Traces says whether the emulator at path lists event among its trace events. One that has not listed them within the
// bound does not.
func Traces(clk clock.Clock, path, event string, sandboxed bool, within time.Duration) bool {
	args := []string{"-no-user-config", "-display", "none", "-trace", "help"}
	if sandboxed {
		args = append([]string{"-sandbox", qemu.Sandbox}, args...)
	}
	p, children := qemu.New(path, args, nil)
	defer p.HangUp()
	var mu sync.Mutex
	var list bytes.Buffer
	p.Cmd.Stdout = qemu.Capped(&mu, &list, maxEvents)
	bound := clk.NewTimer(within)
	defer bound.Stop()
	go p.Run(children)
	<-p.Started
	if p.Err != nil {
		p.Kill()
		return false
	}
	// The program's end is all that ends this stream: nothing is written to it by one that only lists.
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = io.Copy(io.Discard, p.Monitor)
	}()
	select {
	case <-ended:
	case <-bound.C():
		p.Kill()
		return false
	}
	p.Kill() // the program is waited for, and its list is whole, only once this returns
	return slices.Contains(strings.Split(list.String(), "\n"), event)
}
