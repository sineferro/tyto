// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/platform/profile"
)

// IPMISOL is serial over LAN, which the controller serves where its set states it. Each key but Computer and BitRate is what a
// client may set, until it does.
type IPMISOL struct {
	// Computer is the computer whose serial console it is; left out, it is the one that the controller powers.
	Computer *string `yaml:"computer,omitempty"`
	Enabled  *bool   `yaml:"enabled,omitempty"`
	// Level is the lowest level of a session that may activate it.
	Level profile.Level `yaml:"level,omitempty"`
	// Accumulate is how long output waits for more, unless it is SendThreshold characters.
	Accumulate    *time.Duration `yaml:"accumulate,omitempty"`
	SendThreshold *int           `yaml:"sendThreshold,omitempty"`
	// Retries is how often output that no one acknowledges is sent again, each time after RetryInterval.
	Retries       *int           `yaml:"retries,omitempty"`
	RetryInterval *time.Duration `yaml:"retryInterval,omitempty"`
	// BitRate is that of the serial port, which changes nothing here; left out, the controller tells of none.
	BitRate *int `yaml:"bitRate,omitempty"`
}

// firstBitRate is the number that IPMI gives the first of solBitRates.
const firstBitRate = 6

var solBitRates = []int{9600, 19200, 38400, 57600, 115200}

// Rate is the bit rate by its number in IPMI, 0 for none.
func (s *IPMISOL) Rate() uint8 {
	if s.BitRate == nil {
		return 0
	}
	return uint8(firstBitRate + slices.Index(solBitRates, *s.BitRate)) //nolint:gosec // one of them, or the set is refused
}

// Settings are the settings it starts with, each a default where the set does not state it.
func (s *IPMISOL) Settings() ipmi.SOLSettings {
	out := ipmi.SOLSettings{Enabled: s.Enabled == nil || *s.Enabled, Level: ipmi.PrivilegeUser, Accumulate: 20, Threshold: 1,
		Retries: 7, RetryInterval: 10}
	if s.Level != 0 {
		out.Level = s.Level.Privilege()
	}
	// Each is in the bounds that check holds it to.
	//nolint:gosec // and so fits its byte
	for _, v := range []struct {
		to     *uint8
		stated bool
		n      func() int
	}{{&out.Accumulate, s.Accumulate != nil, func() int { return int(*s.Accumulate / ipmi.SOLAccumulateUnit) }},
		{&out.Threshold, s.SendThreshold != nil, func() int { return *s.SendThreshold }},
		{&out.Retries, s.Retries != nil, func() int { return *s.Retries }},
		{&out.RetryInterval, s.RetryInterval != nil, func() int { return int(*s.RetryInterval / ipmi.SOLRetryUnit) }}} {
		if v.stated {
			*v.to = uint8(v.n())
		}
	}
	return out
}

func (s *IPMISOL) check() error {
	between := func(d *time.Duration, least, most, unit time.Duration) bool {
		return d == nil || *d >= least && *d <= most && *d%unit == 0
	}
	const most = 255 // of what IPMI gives a byte
	switch {
	case s.Level != 0 && s.Level.Privilege() < ipmi.PrivilegeUser:
		return errors.New("/ipmi/sol/level: a level under user")
	case !between(s.Accumulate, ipmi.SOLAccumulateUnit, most*ipmi.SOLAccumulateUnit, ipmi.SOLAccumulateUnit):
		return errors.New("/ipmi/sol/accumulate: no multiple of 5ms from 5ms to 1275ms")
	case s.SendThreshold != nil && (*s.SendThreshold < 1 || *s.SendThreshold > most):
		return fmt.Errorf("/ipmi/sol/sendThreshold: a number outside 1 to %d", most)
	case s.Retries != nil && (*s.Retries < 0 || *s.Retries > ipmi.MaxSOLRetries):
		return fmt.Errorf("/ipmi/sol/retries: a number outside 0 to %d", ipmi.MaxSOLRetries)
	case !between(s.RetryInterval, 0, most*ipmi.SOLRetryUnit, ipmi.SOLRetryUnit):
		return errors.New("/ipmi/sol/retryInterval: no multiple of 10ms from 0s to 2550ms")
	case s.BitRate != nil && !slices.Contains(solBitRates, *s.BitRate):
		return errors.New("/ipmi/sol/bitRate: none of the rates that IPMI has a number for, 9600 to 115200")
	}
	return nil
}

// of is the computer whose console it is, for a controller that powers the one named, and whether hardware h has it.
func (s *IPMISOL) of(h *Hardware, powers string) (string, bool) {
	if s.Computer != nil {
		powers = *s.Computer
	}
	_, ok := h.Computers[powers]
	return powers, ok
}

// Console is the computer whose serial console serial over LAN is, of a controller whose set i is in p, empty where it serves
// none.
func (p *Platform) Console(controller string, i *IPMI) string {
	if i == nil || i.SOL == nil {
		return ""
	}
	computer, _ := i.SOL.of(&p.Hardware, p.Hardware.Wiring[controller].Power)
	return computer
}
