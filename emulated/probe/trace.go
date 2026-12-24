// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/emulated"
)

// The bounds of what is read of a trace, which a firmware that asks again and again makes as long as the run is.
const (
	traceBytes = 16 << 20
	traceLines = 1 << 18
	traceWait  = 30 * time.Second // how long the emulator may take to list its events
)

// Address is an I2C start that nothing answered, and how often it was seen.
type Address struct {
	Bus   string
	Addr  int
	Recv  bool // a start to receive, not to send
	Count int
}

type trace struct {
	asked    []Address // by bus, address and direction
	more     bool      // there were more than are kept
	cut      bool      // the trace was longer than is read
	unparsed int       // lines that are not one of the event's
}

// unanswered is the event's line, with or without the time stamp the emulator's messages may be given.
var unanswered = regexp.MustCompile(`^(?:[0-9]+@[0-9]+\.[0-9]+:)?` + emulated.UnansweredEvent +
	` bus=([^ ]+) address=0x([0-9a-f]{2}) recv=([01])$`)

// readTrace reads a trace in bounded memory, up to traceBytes and traceLines.
func readTrace(r io.Reader) (t trace) {
	in := bufio.NewReader(r)
	seen := map[Address]int{} // where in t.asked each is, by the address with no count
	read, lines, long := 0, 0, false
	for {
		b, err := in.ReadSlice('\n')
		if len(b) > 0 {
			if read += len(b); read > traceBytes || lines == traceLines {
				t.cut = true
				break
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			long = true
			continue
		}
		if len(b) > 0 || long {
			lines++
			t.line(seen, bytes.TrimSuffix(b, []byte{'\n'}), long)
			long = false
		}
		if err != nil {
			t.cut = !errors.Is(err, io.EOF)
			break
		}
	}
	slices.SortFunc(t.asked, compareAsked)
	return t
}

func (t *trace) line(seen map[Address]int, b []byte, long bool) {
	m := unanswered.FindSubmatch(b)
	if long || m == nil {
		t.unparsed++
		return
	}
	bus := cut(printable(m[1]))
	addr, err := strconv.ParseUint(string(m[2]), 16, 8)
	if bus == "" || err != nil {
		t.unparsed++
		return
	}
	a := Address{Bus: bus, Addr: int(addr), Recv: m[3][0] == '1'}
	i, ok := seen[a]
	switch {
	case ok:
		t.asked[i].Count++
	case len(t.asked) == maxItems:
		t.more = true
	default:
		seen[a] = len(t.asked)
		a.Count = 1
		t.asked = append(t.asked, a)
	}
}

func compareAsked(a, b Address) int {
	return cmp.Or(strings.Compare(a.Bus, b.Bus), cmp.Compare(a.Addr, b.Addr), cmp.Compare(level(a.Recv), level(b.Recv)))
}
