// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/ipmi"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// Boot is the boot options of the chassis, as Set and Get System Boot Options write and read them.
type Boot interface {
	BootOptions() ipmitable.BootOptions
	SetBootOption(c ipmitable.BootChange) error
}

// The completion codes that IPMI fixes for the boot commands. Of its third, for a parameter that can only be read, no
// parameter here has a use.
const (
	parameterUnserved = 0x80
	settingAlready    = 0x81
)

// commitWrite is what asks BootProgress to put in force what was set.
const commitWrite = 2

// parameterMarked is the bit of a parameter's byte that marks it invalid.
const parameterMarked = 1 << 7

var bootCommands = map[Command]entry{
	{ipmitable.NetFnChassis, 0x08}: {rmcp.PrivilegeOperator, (*call).setBootOptions},
	{ipmitable.NetFnChassis, 0x09}: {rmcp.PrivilegeOperator, (*call).bootOptions},
}

// bootOption is how the data of a parameter is read and written: its size, and what of the value it is. read says whether
// the value may be set so.
type bootOption struct {
	size  int
	read  func(data []byte, c *ipmitable.BootChange) bool
	write func(o ipmitable.BootOptions) []byte
}

var bootForms = map[uint8]bootOption{
	ipmi.BootProgress: {1, func(data []byte, c *ipmitable.BootChange) bool {
		c.Value.InProgress = data[0] == 1
		return data[0] <= 1
	}, func(o ipmitable.BootOptions) []byte {
		if o.InProgress {
			return []byte{1}
		}
		return []byte{0}
	}},
	ipmi.BootClearing: {1, func(data []byte, c *ipmitable.BootChange) bool {
		c.Value.Clearing = data[0]
		return data[0] < 1<<5
	}, func(o ipmitable.BootOptions) []byte { return []byte{o.Clearing} }},
	ipmi.BootAcknowledge: {2, func(data []byte, c *ipmitable.BootChange) bool {
		c.Mask, c.Value.Acknowledged = data[0], data[1]
		return true
	}, func(o ipmitable.BootOptions) []byte { return []byte{0, o.Acknowledged} }},
	ipmi.BootFlagsOption: {ipmitable.BootFlagsSize, func(data []byte, c *ipmitable.BootChange) bool {
		f, ok := ipmitable.DecodeBootFlags([ipmitable.BootFlagsSize]byte(data))
		c.Value.Flags = f
		return ok
	}, func(o ipmitable.BootOptions) []byte {
		b := o.Flags.Bytes()
		return b[:]
	}},
}

// options are the boot options, or the code that refuses a parameter that is none of them.
func (c *call) options(s *session, parameter uint8) (ipmitable.BootOptions, uint8) {
	var o ipmitable.BootOptions
	if code := c.ask(s, func(t Table) error { o = t.BootOptions(); return nil }); code != 0 {
		return o, code
	}
	if !o.Serves(parameter) {
		return o, parameterUnserved
	}
	return o, 0
}

// bootOptions is Get System Boot Options. No parameter here has sets or blocks, which a request selects with zeros then.
func (c *call) bootOptions(s *session, data []byte) (uint8, []byte) {
	if len(data) != 3 {
		return c.e.cfg.codes.Length, nil
	}
	parameter := data[0]
	if parameter&parameterMarked != 0 {
		return c.e.cfg.codes.Field, nil
	}
	o, code := c.options(s, parameter)
	if code != 0 {
		return code, nil
	}
	if data[1] != 0 || data[2] != 0 {
		return c.e.cfg.codes.Field, nil
	}
	const version = 1
	return 0, append([]byte{version, o.Invalid>>parameter&1<<7 | parameter}, bootForms[parameter].write(o)...)
}

// setBootOptions is Set System Boot Options. One without data changes only whether the parameter is marked invalid.
func (c *call) setBootOptions(s *session, data []byte) (uint8, []byte) {
	if len(data) == 0 {
		return c.e.cfg.codes.Length, nil
	}
	change := ipmitable.BootChange{Parameter: data[0] &^ parameterMarked, Invalid: data[0]&parameterMarked != 0}
	if _, code := c.options(s, change.Parameter); code != 0 {
		return code, nil
	}
	if data = data[1:]; len(data) > 0 {
		form := bootForms[change.Parameter]
		if len(data) != form.size {
			return c.e.cfg.codes.Length, nil
		}
		// A common controller has nothing to commit, and answers as it does where parameters are being set already.
		if change.Parameter == ipmi.BootProgress && data[0] == commitWrite {
			return settingAlready, nil
		}
		change.Value = &ipmitable.BootOptions{}
		if !form.read(data, &change) {
			return c.e.cfg.codes.Field, nil
		}
	}
	return c.ask(s, func(t Table) error { return t.SetBootOption(change) }), nil
}
