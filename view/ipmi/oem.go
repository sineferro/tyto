// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"errors"
	"slices"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

// OEM is what Config.OEM reads and does, each command by its place there.
type OEM interface {
	// OEMAnswer is what the command answers after its group, of as many bytes as fit an answer with it.
	OEMAnswer(row int) []byte
	// RunOEM does what a command Runs, with the bytes of the request that follow its Data. ipmitable.ErrGuard refuses it with the
	// command's Guard.
	RunOEM(row int, value []byte) error
}

// OEMCommand is a row of the OEM and group-extension commands: the requests that it takes, and the level they need.
type OEMCommand struct {
	ipmi.OEMMatch
	Level ipmi.Privilege
	Code  uint8 // the completion code of what it answers
	Runs  bool  // it does something, and answers once that is done
	Guard uint8
}

// oem is the command of Config.OEM that takes a request.
func (c *call) oem(m rmcp.Message) (e entry, ok bool) {
	rows := c.e.cfg.oem
	n := slices.IndexFunc(rows, func(r OEMCommand) bool { return r.Takes(m.NetFn, m.Command, m.Data) })
	if n < 0 {
		return e, false
	}
	row := rows[n]
	return entry{row.Level, func(c *call, s *session, data []byte) (uint8, []byte) {
		var out []byte
		guarded := false
		code := c.ask(s, func(t Table) error {
			if row.Runs {
				if err := t.RunOEM(n, data[len(row.Group)+len(row.Data):]); err != nil {
					guarded = errors.Is(err, ipmitable.ErrGuard)
					return err
				}
			}
			out = t.OEMAnswer(n)
			return nil
		})
		switch {
		case guarded:
			return row.Guard, nil
		case code != 0:
			return code, nil
		}
		return row.Code, out
	}}, true
}
