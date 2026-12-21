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

// on says whether hardware h has the computer whose console it is, for a controller that powers the one named.
func (s *IPMISOL) on(h *Hardware, powers string) bool {
	if s.Computer != nil {
		powers = *s.Computer
	}
	_, ok := h.Computers[powers]
	return ok
}
