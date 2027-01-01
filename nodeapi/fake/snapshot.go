// SPDX-License-Identifier: BSD-3-Clause

package fake

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// saved is a snapshot. As a tyto node's it holds the instant that it was taken at, so two are alike only while the clock stands.
type saved struct {
	Now   time.Time                `json:"now"`
	State map[string]nodeapi.Value `json:"state"`
	Store string                   `json:"store"`

	First   map[string]string `json:"first"`
	Renewed map[string]bool   `json:"renewed"`
	Frozen  bool              `json:"frozen"`
}

// Store gives the node's controllers something to hold apart from the machine, which no change of the machine shows.
func (n *Node) Store(text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.store = text
}

// Occupy has a request of a client under way for d of the node's clock. Of that clock's ways to pass only a clock-advance ends
// it.
func (n *Node) Occupy(d time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.busy = n.now().Add(d)
}

func (n *Node) Snapshot(ctx context.Context) (json.RawMessage, error) {
	return call(ctx, n, func() (json.RawMessage, error) {
		if n.cfg.Bare {
			return nil, &nodeapi.Refusal{Status: 404}
		}
		return n.saved()
	})
}

func (n *Node) saved() (json.RawMessage, error) {
	return json.Marshal(saved{n.now(), n.state, n.store, n.first, n.renewed, n.frozen})
}

// RefuseSnapshots has the node refuse one as one that runs a computer as a process does, with a word, "" to end that.
func (n *Node) RefuseSnapshots(reason string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refuses = reason
}

// RefuseRestores has the node refuse each restore with a word, though it says of the snapshot that it is right, as where the
// node changed in between.
func (n *Node) RefuseRestores(reason string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refusesRestores = reason
}

func (n *Node) take(b takeBody) answer {
	a := done
	n.name, n.shot, n.wrong = b.Name, nil, nil
	if n.refuses != "" {
		a = answer{status: 409, reason: n.refuses}
		n.wrong = a.err()
	} else {
		n.shot, n.wrong = n.saved()
	}
	return a
}

// Taken gives the last that a snapshot-take took.
func (n *Node) Taken(ctx context.Context, name string) (json.RawMessage, error) {
	return call(ctx, n, func() (json.RawMessage, error) {
		if name != n.name {
			return nil, answer{status: 409, reason: "not-taken"}.err()
		}
		return n.shot, n.wrong
	})
}

// Restore records each difference as a change, and leaves the schedule. While a request is under way it waits, and is done after
// that even where its caller has gone.
func (n *Node) Restore(ctx context.Context, snapshot json.RawMessage) error {
	_, err := callUntil(ctx, n, func() (none struct{}, rest later[struct{}], err error) {
		s, err := n.restorable(snapshot)
		if err != nil {
			return none, nil, err
		}
		if n.refusesRestores != "" {
			return none, nil, answer{status: 409, reason: n.refusesRestores}.err()
		}
		if n.busy.IsZero() {
			n.restore(s)
			return none, nil, nil
		}
		restored := make(chan struct{})
		n.restores = append(n.restores, func() { n.restore(s); close(restored) })
		return none, func(ended <-chan struct{}) (struct{}, error) {
			select {
			case <-restored:
			case <-ctx.Done():
			case <-ended:
				return none, nodeapi.ErrNoAnswer
			}
			return none, nil
		}, nil
	})
	return err
}

// Restorable waits for nothing.
func (n *Node) Restorable(ctx context.Context, snapshot json.RawMessage) error {
	_, err := call(ctx, n, func() (saved, error) { return n.restorable(snapshot) })
	return err
}

func (n *Node) restorable(snapshot json.RawMessage) (s saved, err error) {
	if n.cfg.Bare {
		return s, &nodeapi.Refusal{Status: 404}
	}
	if json.Unmarshal(snapshot, &s) != nil || s.State == nil {
		return s, answer{status: 400, reason: "not-snapshot"}.err()
	}
	return s, nil
}

func (n *Node) restore(s saved) {
	for _, k := range slices.Sorted(maps.Keys(n.state)) {
		if _, ok := s.State[k]; !ok {
			n.remove(k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.State)) {
		n.write(k, s.State[k])
	}
	n.store = s.Store
	ring(&n.stirred)
	n.first, n.renewed, n.frozen = s.First, s.Renewed, s.Frozen
}
