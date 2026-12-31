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
	var got ipmi.Request
	var once bool
	e := &Controller{c: &emulated.Controller{}, recipe: &platform.Recipe{KCS: 3},
		ask: func(_ context.Context, rq ipmi.Request, only bool) (ipmi.Answer, error) {
			got, once = rq, only
			return ipmi.Answer{Completion: 0xd4}, nil
		}}
	answer := e.HostIPMI().Ask(t.Context(), ipmi.Request{Command: 2, Data: []byte{2}})
	if answer.Completion != 0xd4 || got.Command != 2 || !once {
		t.Errorf("the firmware was asked %+v, once = %v, and answered %+v", got, once, answer)
	}
}
