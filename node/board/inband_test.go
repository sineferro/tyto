// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"context"
	"testing"

	"github.com/sineferro/libhootl/ipmi"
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
	answer := e.HostIPMI().Ask(t.Context(), ipmi.Request{Command: 2, Data: []byte{2}})
	if answer.Completion != 0xd4 || got.Cmd != 2 || !got.Once {
		t.Errorf("the firmware was asked %+v and answered %+v", got, answer)
	}
}
