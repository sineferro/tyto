// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"context"
	"time"

	"github.com/sineferro/tyto/roost"
)

// Judge is the judging of an expect over a Redfish answer or, with client set, a run of the client, with no node.
func Judge(e *roost.Expect, status, exit int, client bool, body []byte, n Bench) (string, int) {
	p := &play{s: &roost.Scenario{}, t: Target{Bench: n}, saved: map[string]saved{"s": {raw: []byte(`"1"`)}}}
	return p.judge(context.Background(), e, reply{status: status, exit: exit, client: client, body: body}, "/redfish/v1/own")
}

// JudgeWorked is Judge with the bytes the judging charged to its budget.
func JudgeWorked(e *roost.Expect, status, exit int, client bool, body []byte, n Bench) (string, int, int64) {
	p := &play{s: &roost.Scenario{}, t: Target{Bench: n}, saved: map[string]saved{"s": {raw: []byte(`"1"`)}}}
	r := reply{status: status, exit: exit, client: client, body: body}
	why, code := p.judge(context.Background(), e, r, "/redfish/v1/own")
	return why, code, p.work
}

// JudgeSpent is Judge with the run's budget for judging already spent.
func JudgeSpent(e *roost.Expect, body []byte) string {
	p := &play{s: &roost.Scenario{}, work: maxWork}
	why, _ := p.judge(context.Background(), e, reply{status: 200, body: body}, "/redfish/v1/own")
	return why
}

// RunTime sets how long a run may take, and returns what it was.
func RunTime(d time.Duration) time.Duration {
	was := maxRunTime
	maxRunTime = d
	return was
}
