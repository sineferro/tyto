// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/platform/profile"
)

// IPMI is what a controller holds for the IPMI over LAN it serves. How it answers is its family's to say.
type IPMI struct {
	Channel IPMIChannel `yaml:"channel,omitempty"`
	// EnabledAt is the place, `<path>#<pointer>`, of the boolean that turns it on and off; left out, nothing turns it off.
	EnabledAt *string `yaml:"enabledAt,omitempty"`
}

// IPMIChannel is the LAN channel.
type IPMIChannel struct {
	Number *uint8        `yaml:"number,omitempty"`
	Limit  profile.Level `yaml:"limit,omitempty"` // the highest level a session on it may have
}

// InEffect is the channel's number and limit, each a default where the set does not state it.
func (c IPMIChannel) InEffect() (number uint8, limit profile.Level) {
	number, limit = ipmi.DefaultChannel, profile.NoAccess+profile.Level(ipmi.DefaultLimit)
	if c.Number != nil {
		number = *c.Number
	}
	return number, cmp.Or(c.Limit, limit)
}

// check refuses a number or a limit that no LAN channel has, or that would read as left out, by its place in the set.
func (i *IPMI) check() error {
	if n := i.Channel.Number; n != nil && (*n < 1 || *n > ipmi.MaxChannel) {
		return fmt.Errorf("/ipmi/channel/number: a channel number outside 1 to %d", ipmi.MaxChannel)
	}
	if i.Channel.Limit == profile.NoAccess {
		return errors.New("/ipmi/channel/limit: a level no session has")
	}
	path, pointer := i.Switch()
	if i.EnabledAt != nil && (!strings.HasPrefix(path, "/") || !atPath(path) || !atPointer(pointer)) {
		return errors.New("/ipmi/enabledAt: no place, which is a path and the pointer of a member")
	}
	return nil
}

// Switch is the path and the pointer of EnabledAt, empty where it is left out.
func (i *IPMI) Switch() (path, pointer string) {
	if i.EnabledAt == nil {
		return "", ""
	}
	path, pointer, _ = strings.Cut(*i.EnabledAt, "#")
	return path, pointer
}
