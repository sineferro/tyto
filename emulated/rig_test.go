// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

var macOne = [6]byte{2, 0, 0, 0xaa, 0xbb, 0xcc}

// children are the programs that this test binary plays when it is run under their name.
var children = map[string]func(){}

func TestMain(m *testing.M) {
	qemutest.Main()
	if run, ok := children[filepath.Base(os.Args[0])]; ok {
		run()
		return
	}
	os.Exit(m.Run())
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
	// more is closed at the next write, where something waits for one.
	more chan struct{}
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.more != nil {
		close(l.more)
		l.more = nil
	}
	return l.b.Write(p)
}

// await returns once text was written.
func (l *lockedBuffer) await(t *testing.T, text string) {
	t.Helper()
	for {
		l.mu.Lock()
		if l.more == nil {
			l.more = make(chan struct{})
		}
		held, more := l.b.String(), l.more
		l.mu.Unlock()
		if strings.Contains(held, text) {
			return
		}
		select {
		case <-more:
		case <-time.After(qemutest.Failsafe):
			t.Fatalf("%q was never written:\n%s", text, held)
		}
	}
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// indexed is i, as the drive's index a loaded recipe carries.
func indexed(i int) *int { return &i }

// at is a board whose port eth0 has the address mac.
func at(mac [6]byte) func() map[string][6]byte {
	return func() map[string][6]byte { return map[string][6]byte{"eth0": mac} }
}
