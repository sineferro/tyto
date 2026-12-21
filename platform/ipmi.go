// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/platform/profile"
)

// IPMI is what a controller holds for the IPMI over LAN it serves. How it answers is its family's to say.
type IPMI struct {
	Channel IPMIChannel `yaml:"channel,omitempty"`
	// EnabledAt is the place, `<path>#<pointer>`, of the boolean that turns it on and off; left out, nothing turns it off.
	EnabledAt *string `yaml:"enabledAt,omitempty"`
	// RestorePolicyAt is the place of what the chassis does when its AC comes back, in DMTF's words; left out, IPMI tells of
	// none.
	RestorePolicyAt *string `yaml:"restorePolicyAt,omitempty"`
	// Firmware is the key, `<kind>[/<class>].<firmware>`, of the firmware whose version Get Device ID gives; left out, it is
	// the one that the controller's own reset realises.
	Firmware *string `yaml:"firmware,omitempty"`
	// Identify is the place that Chassis Identify shows at; left out, IPMI alone shows it.
	Identify *IPMIIdentify `yaml:"identify,omitempty"`
	// Control is the act of each control of Chassis Control.
	Control IPMIControl `yaml:"control,omitempty"`
	// SDR is the sensor data record repository, in order.
	SDR []IPMIRecord `yaml:"sdr,omitempty"`
	// Boot says whose the boot flags are; left out, they are the override that Redfish shows.
	Boot *IPMIBoot `yaml:"boot,omitempty"`
	// FRU is the FRU inventory devices.
	FRU []IPMIFRU `yaml:"fru,omitempty"`
	// LAN is the parameters of the LAN configuration, each as it is by itself where it is left out.
	LAN IPMILAN `yaml:"lan,omitempty"`
	// SEL is the system event log; left out, none is served.
	SEL *IPMISEL `yaml:"sel,omitempty"`
	// SOL is serial over LAN; left out, the controller serves none.
	SOL *IPMISOL `yaml:"sol,omitempty"`
}

// ServesFRU says whether a FRU inventory device of id is among what i serves; a nil i serves none.
func (i *IPMI) ServesFRU(id uint8) bool {
	return i != nil && slices.ContainsFunc(i.FRU, func(f IPMIFRU) bool { return f.ID != nil && *f.ID == id })
}

// The words of IPMIBoot.
const (
	BootJoined  = "joined"
	BootSplit   = "split"
	BootIPMI    = "ipmi"
	BootRedfish = "redfish"
)

var (
	bootStores    = []string{BootJoined, BootSplit}
	bootConsumers = []string{BootIPMI, BootRedfish}
)

// IPMIBoot is how the boot flags stand to the boot override of Redfish: joined with it, or a store of their own, where
// Consumes is the surface whose store a boot takes.
type IPMIBoot struct {
	Store    string `yaml:"store"`
	Consumes string `yaml:"consumes,omitempty"`
}

func (b IPMIBoot) check() error {
	switch {
	case !slices.Contains(bootStores, b.Store):
		return errors.New("/ipmi/boot/store: neither joined nor split")
	case b.Store == BootSplit && !slices.Contains(bootConsumers, b.Consumes):
		return errors.New("/ipmi/boot/consumes: neither ipmi nor redfish, where the stores are split")
	case b.Store == BootJoined && b.Consumes != "":
		return errors.New("/ipmi/boot/consumes: a choice between stores that are joined")
	}
	return nil
}

// IPMIIdentify is a place of the controller's tree that shows the identify state, and the value of each state there, which are
// of one kind. Any value there but Lit says that the chassis does not show itself.
type IPMIIdentify struct {
	At  string   `yaml:"at"`
	Lit LitValue `yaml:"lit"`
	Off LitValue `yaml:"off"`
}

// LitValue is a boolean or a text of 1 to 64 bytes, as JSON writes it.
type LitValue string

// UnmarshalYAML reads a LitValue.
func (l *LitValue) UnmarshalYAML(n *yaml.Node) error {
	var v any
	if err := n.Decode(&v); err != nil {
		return err
	}
	if text, ok := v.(string); ok && (text == "" || len(text) > 64) {
		return errLitValue
	}
	switch v.(type) {
	case bool, string:
		b, err := json.Marshal(v)
		*l = LitValue(b)
		return err
	}
	return errLitValue
}

var errLitValue = errors.New("an identify value that is no boolean and no text of 1 to 64 bytes")

// IPMIControl are the acts of the controls that IPMI has of a chassis, each a default where it is left out.
type IPMIControl struct {
	Down       *ResetAct `yaml:"down,omitempty"`
	Up         *ResetAct `yaml:"up,omitempty"`
	Cycle      *ResetAct `yaml:"cycle,omitempty"`
	HardReset  *ResetAct `yaml:"hardReset,omitempty"`
	Diagnostic *ResetAct `yaml:"diagnostic,omitempty"`
	Soft       *ResetAct `yaml:"soft,omitempty"`
}

// ControlRow is a control by its key, the act it does, and whether the set states that.
type ControlRow struct {
	Name   string
	Act    ResetAct
	Stated bool
}

// Rows are the controls in the order that IPMI numbers them.
func (c IPMIControl) Rows() []ControlRow {
	row := func(name string, stated *ResetAct, otherwise ResetAct) ControlRow {
		if stated != nil {
			return ControlRow{name, *stated, true}
		}
		return ControlRow{name, otherwise, false}
	}
	return []ControlRow{row("down", c.Down, ActOff), row("up", c.Up, ActOn), row("cycle", c.Cycle, ActDCCycle),
		row("hardReset", c.HardReset, ActHostReset), row("diagnostic", c.Diagnostic, ActNMI),
		row("soft", c.Soft, ActShutdown)}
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
	for _, p := range []struct {
		name string
		at   *string
	}{{"enabledAt", i.EnabledAt}, {"restorePolicyAt", i.RestorePolicyAt}} {
		if p.at != nil && !isPlace(*p.at) {
			return fmt.Errorf("/ipmi/%s: %w", p.name, errNoPlace)
		}
	}
	if d := i.Identify; d != nil {
		switch {
		case !isPlace(d.At):
			return fmt.Errorf("/ipmi/identify/at: %w", errNoPlace)
		case d.Lit == "" || d.Off == "" || d.Lit == d.Off:
			return errors.New("/ipmi/identify: no value for lit or for off, or one value for both")
		case (d.Lit[0] == '"') != (d.Off[0] == '"'):
			return errors.New("/ipmi/identify: a text and a boolean, which no one property holds")
		case i.EnabledAt != nil && *i.EnabledAt == d.At || i.RestorePolicyAt != nil && *i.RestorePolicyAt == d.At:
			return errors.New("/ipmi/identify/at: the place of another key")
		}
	}
	if i.Boot != nil {
		if err := i.Boot.check(); err != nil {
			return err
		}
	}
	if err := i.LAN.check(); err != nil {
		return err
	}
	if i.SOL != nil {
		if err := i.SOL.check(); err != nil {
			return err
		}
	}
	for _, r := range i.Control.Rows() {
		if !slices.Contains(ResetActs, r.Act) {
			return fmt.Errorf("/ipmi/control/%s: no act that a reset does", r.Name)
		}
	}
	if _, err := i.Records(); err != nil {
		return err
	}
	_, err := i.Devices()
	return err
}

var errNoPlace = errors.New("no place, which is a path and the pointer of a member")

var isPlace = profile.IsPlace

// PlaceOf is the path and the pointer of a place that a set's ipmi names, empty where it is left out.
func PlaceOf(at *string) (path, pointer string) {
	if at == nil {
		return "", ""
	}
	path, pointer, _ = strings.Cut(*at, "#")
	return path, pointer
}
