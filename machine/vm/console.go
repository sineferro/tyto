// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/machine"
)

const (
	maxTyped   = 4 << 10  // the most text typed that the guest has not read, past which what is typed is lost
	maxText    = 64 << 10 // the most console text held for the machine; the oldest goes first
	maxWrote   = 4 << 10  // the most console text told to the machine at once
	maxSettle  = 1 << 20  // the most console text taken ahead of an event: a guest that writes without end must not hold it up
	lastWords  = time.Second
	readBuffer = 4 << 10
)

// typing is the text typed at a process's console that its guest has not read: what the program's end of the stream holds, and
// what the stream had no room for, which a goroutine of its own writes as the guest reads. So a guest that reads none holds no
// order up, the two together are held to the bound, and a reset or power loss takes all of it back.
type typing struct {
	mu   sync.Mutex
	text []byte // what the stream had no room for
	end  *os.File
	tap  func(string) // is told what there was room for, before the guest can read it
	wake chan struct{}
}

func newTyping(end *os.File, tap func(string)) *typing {
	return &typing{end: end, tap: tap, wake: make(chan struct{}, 1)}
}

// add types text, or none of it where there is no room for it.
func (t *typing) add(text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	unread := 0
	t.ends(func(fd int) {
		unread, _, _ = unix.Recvfrom(fd, make([]byte, maxTyped), unix.MSG_PEEK|unix.MSG_DONTWAIT)
	})
	if max(unread, 0)+len(t.text)+len(text) > maxTyped {
		return
	}
	t.tap(text)
	t.text = append(t.text, text...)
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// clear drops what the guest has not read.
func (t *typing) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = nil
	t.ends(func(fd int) {
		buf := make([]byte, readBuffer)
		for {
			n, _, err := unix.Recvfrom(fd, buf, unix.MSG_DONTWAIT)
			if err != unix.EINTR && (err != nil || n == 0) {
				return
			}
		}
	})
}

// ends runs f on the program's end of the stream, unless that is closed, as it is once the process has gone.
func (t *typing) ends(f func(fd int)) {
	if rc, err := t.end.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) { f(int(fd)) }) //nolint:gosec // a descriptor of ours
	}
}

// put writes what waits to our end of the stream, fd, as far as it takes it, and says whether that was all.
func (t *typing) put(fd uintptr) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(t.text) > 0 {
		n, err := syscall.Write(int(fd), t.text) //nolint:gosec // a descriptor of ours
		switch err {
		case nil:
			t.text = t.text[n:]
		case syscall.EINTR:
		case syscall.EAGAIN:
			return false
		default:
			t.text = nil
		}
	}
	return true
}

// typeTo writes what is typed to the console of p until the process is gone or the console closed.
func (v *VM) typeTo(p *proc) {
	for {
		select {
		case <-p.typed.wake:
		case <-p.exited:
			return
		}
		if p.rc.Write(p.typed.put) != nil {
			return
		}
	}
}

// pull reads from the console of p what it holds, and takes it, with the reads that others make held off until it has: so
// what each takes comes in the order of the console's text. It waits for text, and says whether the console goes on.
func (p *proc) pull(buf []byte, take func([]byte)) bool {
	var n int
	var rerr error
	err := p.rc.Read(func(fd uintptr) bool {
		p.reading.Lock()
		defer p.reading.Unlock()
		n, rerr = syscall.Read(int(fd), buf) //nolint:gosec // a descriptor of ours
		switch {
		case rerr == syscall.EINTR || rerr == syscall.EAGAIN:
			return false
		case rerr == nil && n > 0:
			take(buf[:n])
		}
		return true
	})
	return err == nil && rerr == nil && n > 0
}

// settle takes all that the console of p holds at this moment, as far as the bound, and then calls f with the console's
// reads held off, so that what f does is after all the text that came before it, and before all that comes after.
func (p *proc) settle(buf []byte, take func([]byte), f func()) {
	p.reading.Lock()
	defer p.reading.Unlock()
	_ = p.rc.Control(func(fd uintptr) {
		for taken := 0; taken < maxSettle; {
			n, err := syscall.Read(int(fd), buf) //nolint:gosec // a descriptor of ours
			if err == syscall.EINTR {
				continue
			}
			if n <= 0 || err != nil {
				return
			}
			take(buf[:n])
			taken += n
		}
	})
	f()
}

// read takes the console of p as it comes, until it ends.
func (v *VM) read(p *proc) {
	buf := make([]byte, readBuffer)
	for p.pull(buf, func(b []byte) { v.output(p, b) }) {
	}
}

// output takes text from the console of p: it is the console's output for the machine, and the lookout reads it for the
// firmware's word on its boot. It is told to the machine in the order it came, with the guest's other words, and is bounded.
// A handover has the order that the guest has read back, once the word of the handover is queued.
func (v *VM) output(p *proc, b []byte) {
	v.tapConsole(p, b)
	if p.start == proofStart {
		return
	}
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	v.say(p, b)
	handed := false
	p.look.feed(b, func(f finding) {
		v.opened(p)
		v.push(told{act: machine.GuestBoot{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets,
			Found: f == handover, Ungiven: p.ungiven, OrderUngiven: p.noOrder}, p: p})
		handed = handed || f == handover
	})
	v.opened(p)
	p.taken = p.taken || p.look.began
	v.mu.Unlock()
	if handed {
		v.readBack(p.start)
	}
}

// opened tells the machine that the firmware opened the setup that the boot asked for, the VM's lock held, once. A setup or a
// menu that the boot did not ask for is a person's, and none of the machine's.
func (v *VM) opened(p *proc) {
	if !p.look.setup {
		return
	}
	p.look.setup = false
	if p.setup {
		p.setup = false
		v.push(told{act: machine.GuestBoot{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets, Setup: true}, p: p})
	}
}

// say queues text for the machine, the lock held. It joins the text that waits last, and the oldest text goes where more than
// the bound waits.
func (v *VM) say(p *proc, b []byte) {
	if n := len(v.queue); n > 0 && v.queue[n-1].act == nil && v.queue[n-1].p == p {
		v.queue[n-1].text = append(v.queue[n-1].text, b...)
	} else {
		v.queue = append(v.queue, told{text: append([]byte(nil), b...), p: p})
	}
	v.held += len(b)
	for i := 0; v.held > maxText && i < len(v.queue); i++ {
		if t := &v.queue[i]; t.act == nil {
			drop := min(len(t.text), v.held-maxText)
			t.text = t.text[drop:]
			v.held -= drop
		}
	}
	v.queue = slicesDeleteEmpty(v.queue)
	v.cond.Broadcast()
}

// slicesDeleteEmpty is q without the text that was dropped whole.
func slicesDeleteEmpty(q []told) []told {
	out := q[:0]
	for _, t := range q {
		if t.act != nil || len(t.text) > 0 {
			out = append(out, t)
		}
	}
	clear(q[len(out):])
	return out
}

// lastWordsOf waits, within the bound, for the console of p to be read to its end, which the end of the process brings. It is
// for a process that has gone or been killed, and without it the text it wrote last would be lost with our end of the console.
func (v *VM) lastWordsOf(p *proc) {
	v.mu.Lock()
	done := p.drained
	v.mu.Unlock()
	if done == nil {
		return
	}
	t := v.cfg.Clock.NewTimer(lastWords)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C():
	}
}
