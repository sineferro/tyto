// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package vm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
)

// Tap records the processes that run a host: a line for the head, then for each message sent, each one received, each
// stretch of console text and each text typed at the console, in the order they were seen. A line is one JSON object,
// {"to": message}, {"from": message}, {"console": text} or {"typed": text}, and the head is {"qemu": version, "guest": the
// guest's name}, written first, as soon as the program's greeting gives its version. Message ids and timestamps are left
// out. The run that proves the settings is not recorded.
type Tap struct {
	Out     io.Writer
	Guest   string       // names the guest that ran, in the head
	Console func([]byte) // is given the console text as it comes, if set

	mu      sync.Mutex
	headed  bool
	waiting [][]byte // lines that came before the head, which comes first
}

// seams are what a test may set in a Config.
type seams struct{ Tap *Tap }

func (v *VM) tapConn(p *proc) net.Conn {
	if v.cfg.Tap == nil || p.start == proofStart {
		return p.qmp
	}
	return &tapped{Conn: p.qmp, t: v.cfg.Tap}
}

func (v *VM) tapConsole(p *proc, b []byte) {
	if t := v.cfg.Tap; t != nil && p.start != proofStart {
		t.line(map[string]any{"console": string(b)})
		if t.Console != nil {
			t.Console(b)
		}
	}
}

func (v *VM) tapTyped(text string) {
	if t := v.cfg.Tap; t != nil {
		t.line(map[string]any{"typed": text})
	}
}

func (t *Tap) line(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.headed {
		t.waiting = append(t.waiting, append(b, '\n'))
		return
	}
	_, _ = t.Out.Write(append(b, '\n'))
}

// tapped is a monitor's stream that keeps a copy of each line that crosses it.
type tapped struct {
	net.Conn
	t       *Tap
	in, out bytes.Buffer
}

func (c *tapped) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.copy("from", &c.in, b[:n])
	return n, err
}

func (c *tapped) Write(b []byte) (int, error) {
	c.copy("to", &c.out, b)
	return c.Conn.Write(b)
}

func (c *tapped) copy(dir string, pending *bytes.Buffer, b []byte) {
	pending.Write(b)
	for {
		i := bytes.IndexByte(pending.Bytes(), '\n')
		if i < 0 {
			return
		}
		line := pending.Next(i + 1)
		var m map[string]json.RawMessage
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		delete(m, "id")
		delete(m, "timestamp")
		if g, ok := m["QMP"]; ok {
			c.head(g)
		}
		c.t.line(map[string]any{dir: m})
	}
}

// head writes the head of the recording, once, when the first greeting says which program ran.
func (c *tapped) head(greeting json.RawMessage) {
	var g struct {
		Version struct {
			Qemu struct{ Major, Minor, Micro int }
		}
	}
	if json.Unmarshal(greeting, &g) != nil {
		return
	}
	q := g.Version.Qemu
	head, _ := json.Marshal(map[string]string{"qemu": fmt.Sprintf("%d.%d.%d", q.Major, q.Minor, q.Micro), "guest": c.t.Guest})
	c.t.mu.Lock()
	defer c.t.mu.Unlock()
	if c.t.headed {
		return
	}
	c.t.headed = true
	_, _ = c.t.Out.Write(append(head, '\n'))
	for _, b := range c.t.waiting {
		_, _ = c.t.Out.Write(b)
	}
	c.t.waiting = nil
}

// Type types text at the console of the process that runs the host, as a person at its serial port would, and records it.
func (v *VM) Type(text string) error {
	v.tapTyped(text)
	v.mu.Lock()
	p := v.cur
	v.mu.Unlock()
	if p == nil {
		return ErrStart
	}
	_, err := p.console.Write([]byte(text))
	return err
}

// PID is the process that runs the host, 0 where none does.
func (v *VM) PID() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.cur == nil {
		return 0
	}
	select {
	case <-v.cur.started:
	default:
		return 0
	}
	if v.cur.err != nil {
		return 0
	}
	return v.cur.cmd.Process.Pid
}
