// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/testing/local"
)

// replayingWith is replaying on the test roost's families, with edit applied to the node's settings.
func replayingWith(t *testing.T, s *importer.Store, edit func(*rig)) *replay {
	t.Helper()
	return replayingOn(t, s, local.TestRoost(t), edit)
}

// The two resources the pin cases write on, and the values they pin them to: the system's power state, which is a
// string, and the relayed port counter, which is a number the capture holds as a float.
