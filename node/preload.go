// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"errors"
	"time"
)

// ErrPreload is an entry that the node's schedule refused to take.
var ErrPreload = errors.New("node: the schedule refused an entry it was loaded with")

// Entry is an act to load into a node's schedule, with its body, due After the load on the node clock.
type Entry struct {
	After time.Duration
	Act   string
	Body  []byte
}

// Preload loads entries into n's schedule in the order given, each as the operator's schedule-add does: by its wait from
// now on the node clock, an entry of no wait made before the next is loaded. It stops at the first entry the schedule
// refuses, and those before it stay loaded, the ones of no wait already made.
func Preload(n *Node, entries []Entry) error {
	for _, e := range entries {
		added, err := json.Marshal(struct {
			After string          `json:"after"`
			Act   string          `json:"act"`
			Body  json.RawMessage `json:"body"`
		}{e.After.String(), e.Act, e.Body})
		if err != nil {
			return ErrPreload
		}
		if status, _ := n.make("schedule-add", added); status/100 != 2 {
			return ErrPreload
		}
	}
	return nil
}
