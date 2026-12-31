// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"bytes"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/qemu/child"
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
		args = append([]string{"-sandbox", child.Sandbox}, args...)
	}
	var mu sync.Mutex
	var list bytes.Buffer
	bound := clk.NewTimer(within)
	defer bound.Stop()
	p, err := qemu.Start(child.Command{Path: path, Args: args, Stdout: child.Capped(&mu, &list, maxList)})
	if err != nil {
		return "", false
	}
	defer p.Finish(clk, nil)
	select {
	case <-p.Done():
		return list.String(), true
	case <-bound.C():
		return "", false
	}
}
