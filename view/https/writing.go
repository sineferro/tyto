// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"sync"
	"time"
)

// writing is the write deadline of one answer: the socket guard, renewed for each part, until something waits for the
// answer; what is left of it then has one guard in all.
type writing struct {
	conn  interface{ SetWriteDeadline(time.Time) error }
	guard time.Duration

	mu      sync.Mutex // orders hurry against a renewal, so that none undoes the last deadline
	hurried bool
}

// renew gives the next part a guard of its own, unless the answer is hurried.
func (w *writing) renew() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hurried {
		return nil
	}
	return w.conn.SetWriteDeadline(time.Now().Add(w.guard))
}

// hurry cuts the answer unless the client takes the rest of it within one guard from now.
func (w *writing) hurry() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hurried = true
	_ = w.conn.SetWriteDeadline(time.Now().Add(w.guard))
}
