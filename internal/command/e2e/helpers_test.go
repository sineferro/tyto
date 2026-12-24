// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"

	"github.com/sineferro/roost/characterize"
	"github.com/sineferro/roost/testing/authortest"
	"github.com/sineferro/tyto/internal/command"
	"github.com/sineferro/tyto/internal/roostcheck"
)

// The helpers shared with roost's own tests of the aids, under the names the tests use.
type fragment = authortest.Printed

const (
	ownHead   = authortest.OwnHead
	twiceHead = authortest.TwiceHead
	otherHead = authortest.OtherHead

	coveredFamily = authortest.CoveredFamily
)

var (
	probed       = authortest.ProbedRoost
	fragments    = authortest.ReadPrinted
	of           = authortest.Of
	yamlOf       = authortest.YAMLOf
	readFile     = authortest.ReadFile
	writeFile    = authortest.WriteFile
	edited       = authortest.Edit
	answering    = authortest.Answering
	answeringAll = authortest.AnsweringAll
	applied      = authortest.ApplyPrinted
	judged       = authortest.Judged
	machineOnly  = authortest.MachineOnly
	powerOf      = authortest.PowerOf
)

// asked is r as tyto's own commands make it: in tyto's name, and with a node to start.
func asked(r characterize.Request) characterize.Request {
	r.Program, r.Starts = command.Program, roostcheck.Models
	return r
}

func scaffold(ctx context.Context, r characterize.Request) (characterize.Result, error) {
	return characterize.Scaffold(ctx, asked(r))
}

func find(r characterize.Request) ([]characterize.Gaps, error) { return characterize.Find(asked(r)) }

func propose(r characterize.Request) ([]characterize.Proposals, error) {
	return characterize.Propose(asked(r))
}
