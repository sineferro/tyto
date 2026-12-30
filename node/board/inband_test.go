// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"context"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated"
)

// What the host's software asks may be to cycle the power, so the firmware gets it once.
func TestGuestAsksOnce(t *testing.T) {
	var got emulated.Request
	e := &Controller{c: &emulated.Controller{}, recipe: &platform.Recipe{KCS: 3},
		ask: func(_ context.Context, rq emulated.Request) (emulated.Reply, error) {
			got = rq
			return emulated.Reply{Code: 0xd4}, nil
		}}
	code, _ := e.HostIPMI().Ask(t.Context(), 0, 0, 2, []byte{2})
	if code != 0xd4 || got.Cmd != 2 || !got.Once {
		t.Errorf("the firmware was asked %+v and answered %#x", got, code)
	}
}
