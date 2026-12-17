// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import "github.com/sineferro/tyto/internal/ipmi"

// Boot is the boot options of the chassis, as Set and Get System Boot Options write and read them.
type Boot interface {
	BootOptions() ipmi.BootOptions
	SetBootOption(c ipmi.BootChange) error
}

// The completion codes that IPMI fixes for the boot commands. Of its third, for a parameter that can only be read, no
// parameter here has a use.
const (
	parameterUnserved = 0x80
	settingAlready    = 0x81
)

// The bits of the boot flags, in their first two bytes.
const (
	flagValid       = 1 << 7
	flagPersistent  = 1 << 6
	flagEFI         = 1 << 5
	deviceMask      = 0x0f << 2
	parameterMarked = 1 << 7
)

var bootCommands = map[Command]entry{
	{ipmi.NetFnChassis, 0x08}: {ipmi.PrivilegeOperator, (*call).setBootOptions},
	{ipmi.NetFnChassis, 0x09}: {ipmi.PrivilegeOperator, (*call).bootOptions},
}

// bootOption is how the data of a parameter is read and written: its size, and what of the value it is. read says whether
// the value may be set so.
type bootOption struct {
	size  int
	read  func(data []byte, c *ipmi.BootChange) bool
	write func(o ipmi.BootOptions) []byte
}

var bootForms = map[uint8]bootOption{
	ipmi.BootProgress: {1, func(data []byte, c *ipmi.BootChange) bool {
		c.Value.InProgress = data[0] == 1
		return data[0] <= 1
	}, func(o ipmi.BootOptions) []byte {
		if o.InProgress {
			return []byte{1}
		}
		return []byte{0}
	}},
	ipmi.BootClearing: {1, func(data []byte, c *ipmi.BootChange) bool {
		c.Value.Clearing = data[0]
		return data[0] < 1<<5
	}, func(o ipmi.BootOptions) []byte { return []byte{o.Clearing} }},
	ipmi.BootAcknowledge: {2, func(data []byte, c *ipmi.BootChange) bool {
		c.Mask, c.Value.Acknowledged = data[0], data[1]
		return true
	}, func(o ipmi.BootOptions) []byte { return []byte{0, o.Acknowledged} }},
	ipmi.BootFlagsOption: {5, func(data []byte, c *ipmi.BootChange) bool {
		c.Value.Flags = ipmi.BootFlags{Valid: data[0]&flagValid != 0, Persistent: data[0]&flagPersistent != 0,
			EFI: data[0]&flagEFI != 0, Device: data[1] & deviceMask >> 2,
			More: [4]byte{data[1] &^ deviceMask, data[2], data[3], data[4]}}
		// The verbosity, the redirection and the mux setting are numbers, of which IPMI gives the last no meaning.
		verbosity, redirection, mux := data[2]>>5&3, data[2]&3, data[3]&7
		return data[0]&^(flagValid|flagPersistent|flagEFI) == 0 && verbosity < 3 && redirection < 3 && mux < 3 &&
			data[3] < 1<<4 && data[4] < 1<<5
	}, func(o ipmi.BootOptions) []byte {
		more := o.Flags.More
		out := []byte{0, o.Flags.Device<<2 | more[0], more[1], more[2], more[3]}
		for _, b := range []struct {
			on  bool
			bit byte
		}{{o.Flags.Valid, flagValid}, {o.Flags.Persistent, flagPersistent}, {o.Flags.EFI, flagEFI}} {
			if b.on {
				out[0] |= b.bit
			}
		}
		return out
	}},
}

// options are the boot options, or the code that refuses a parameter that is none of them.
func (c *call) options(s *session, parameter uint8) (ipmi.BootOptions, uint8) {
	var o ipmi.BootOptions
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
	change := ipmi.BootChange{Parameter: data[0] &^ parameterMarked, Invalid: data[0]&parameterMarked != 0}
	if _, code := c.options(s, change.Parameter); code != 0 {
		return code, nil
	}
	if data = data[1:]; len(data) > 0 {
		form := bootForms[change.Parameter]
		if len(data) != form.size {
			return c.e.cfg.codes.Length, nil
		}
		change.Value = &ipmi.BootOptions{}
		if !form.read(data, &change) {
			return c.e.cfg.codes.Field, nil
		}
		if change.Value.Flags.Persistent {
			if s.level < ipmi.PrivilegeAdministrator {
				return c.e.cfg.codes.Privilege, nil
			}
			c.needs = max(c.needs, ipmi.PrivilegeAdministrator)
		}
	}
	return c.ask(s, func(t Table) error { return t.SetBootOption(change) }), nil
}
