// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"io"

	"github.com/sineferro/roost/program/exit"
)

// written is a command's standard output, which keeps the first write that failed: a reader of the output, a make
// target reading a digest or a file of JSON, must not take output cut short for a success.
type written struct {
	w   io.Writer
	err error
}

func (o *written) Write(p []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	n, err := o.w.Write(p)
	o.err = err
	return n, err
}

// or is err, unless a write failed, which ends the command as an internal error.
func (o *written) or(err error) error {
	if o.err != nil {
		return &exit.Error{Kind: exit.Internal, Err: o.err}
	}
	return err
}
