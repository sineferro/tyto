// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/internal/qemu"
)

const (
	// UnansweredEvent is the trace event of an emulator that tells of each I2C start that nothing answered.
	UnansweredEvent = "i2c_start_unanswered"
	// TraceFile is the file in the controller's directory that the emulator writes those to.
	TraceFile = "i2c.trace"
)

// maxList is the most that is read of a list an emulator writes of itself: that of its events is some hundred KiB.
const maxList = 1 << 20

// Traces says whether the emulator at path lists event among its trace events. One that has not listed them within the
// bound does not.
func Traces(clk clock.Clock, path, event string, sandboxed bool, within time.Duration) bool {
	list, _ := lists(clk, path, []string{"-trace", "help"}, sandboxed, within)
	return slices.Contains(strings.Split(list, "\n"), event)
}

// lists is what the emulator at path writes about itself when run with ask, and whether it did so and ended within the bound.
func lists(clk clock.Clock, path string, ask []string, sandboxed bool, within time.Duration) (string, bool) {
	args := append([]string{"-no-user-config", "-display", "none"}, ask...)
	if sandboxed {
		args = append([]string{"-sandbox", qemu.Sandbox}, args...)
	}
	p := qemu.New(path, args, nil)
	defer p.HangUp()
	var mu sync.Mutex
	var list bytes.Buffer
	p.Cmd.Stdout = qemu.Capped(&mu, &list, maxList)
	bound := clk.NewTimer(within)
	defer bound.Stop()
	go p.Run()
	<-p.Started
	if p.Err != nil {
		p.Kill()
		return "", false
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
		return "", false
	}
	p.Kill() // the program is waited for, and its list is whole, only once this returns
	return list.String(), true
}
