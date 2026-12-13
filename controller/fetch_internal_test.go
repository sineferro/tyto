// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"testing"
	"time"
)

// A proxy is pinned on the transport, not through the environment: net/http reads the environment once a process, so a
// test that sets it may come too late to see it read.
func TestFetchTransport(t *testing.T) {
	f := &Fetch{Protocols: []string{"HTTPS"}, Limit: 42 * time.Second}
	tr := f.transport()
	if tr.Proxy != nil || tr.TLSHandshakeTimeout != f.Limit {
		t.Errorf("a fetch's transport takes a proxy (%v) or gives its handshake %v, want none and the limit, %v",
			tr.Proxy != nil, tr.TLSHandshakeTimeout, f.Limit)
	}
}
