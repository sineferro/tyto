// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"testing"

	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
)

// TestConnectionCaps holds the caps that platform data is judged by to those the listeners keep.
func TestConnectionCaps(t *testing.T) {
	if https.DefaultConns != platform.DefaultConns || https.MaxConns != platform.MaxConns {
		t.Errorf("the listener keeps %d and %d, platform data states %d and %d", https.DefaultConns, https.MaxConns,
			platform.DefaultConns, platform.MaxConns)
	}
	if ipmi.DefaultSessions != platform.DefaultSessions {
		t.Errorf("the IPMI server keeps %d sessions, platform data states %d", ipmi.DefaultSessions, platform.DefaultSessions)
	}
}
