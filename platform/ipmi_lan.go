// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"encoding/json"
	"errors"
	"fmt"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/ipmi"
)

// IPMILAN is the parameters of the LAN configuration that a set may state.
type IPMILAN struct {
	Address          *IPMILANParameter `yaml:"address,omitempty"`
	Source           *IPMILANParameter `yaml:"source,omitempty"`
	MAC              *IPMILANParameter `yaml:"mac,omitempty"`
	Mask             *IPMILANParameter `yaml:"mask,omitempty"`
	Header           *IPMILANParameter `yaml:"header,omitempty"`
	ARPControl       *IPMILANParameter `yaml:"arpControl,omitempty"`
	ARPInterval      *IPMILANParameter `yaml:"arpInterval,omitempty"`
	Gateway          *IPMILANParameter `yaml:"gateway,omitempty"`
	GatewayMAC       *IPMILANParameter `yaml:"gatewayMAC,omitempty"`
	BackupGateway    *IPMILANParameter `yaml:"backupGateway,omitempty"`
	BackupGatewayMAC *IPMILANParameter `yaml:"backupGatewayMAC,omitempty"`
	Community        *IPMILANParameter `yaml:"community,omitempty"`
	VLAN             *IPMILANParameter `yaml:"vlan,omitempty"`
	VLANPriority     *IPMILANParameter `yaml:"vlanPriority,omitempty"`
}

// IPMILANParameter is a parameter: a place of the controller's tree, or a value that never changes.
type IPMILANParameter struct {
	// At is the place of the value, and EnabledAt that of whether a VLAN is on, which no other parameter has.
	At        *string `yaml:"at,omitempty"`
	EnabledAt *string `yaml:"enabledAt,omitempty"`
	// Settable lets Set LAN Configuration Parameters write the place.
	Settable bool `yaml:"settable,omitempty"`
	// Value is the constant, of a VLAN the id of one that is on, and 0 for none.
	Value *LANValue `yaml:"value,omitempty"`
}

// LANValue is a text or a whole number, as JSON writes it.
type LANValue string

// UnmarshalYAML reads a LANValue.
func (l *LANValue) UnmarshalYAML(n *yaml.Node) error {
	var v any
	if err := n.Decode(&v); err != nil {
		return err
	}
	switch v.(type) {
	case int, string:
		b, err := json.Marshal(v)
		*l = LANValue(b)
		return err
	}
	return errLANValue
}

var errLANValue = errors.New("platform: a parameter's value that is no text and no whole number")

// LANRow is a parameter that a set may state: its key, its number, and what the set states of it, nil for nothing.
type LANRow struct {
	Key    string
	Number uint8
	Stated *IPMILANParameter
}

// Rows are the parameters in the order of their numbers.
func (l IPMILAN) Rows() []LANRow {
	return []LANRow{{"address", ipmi.LANAddress, l.Address}, {"source", ipmi.LANSource, l.Source}, {"mac", ipmi.LANMAC, l.MAC},
		{"mask", ipmi.LANMask, l.Mask}, {"header", ipmi.LANHeader, l.Header}, {"arpControl", ipmi.LANARPControl, l.ARPControl},
		{"arpInterval", ipmi.LANARPInterval, l.ARPInterval}, {"gateway", ipmi.LANGateway, l.Gateway},
		{"gatewayMAC", ipmi.LANGatewayMAC, l.GatewayMAC}, {"backupGateway", ipmi.LANBackupGateway, l.BackupGateway},
		{"backupGatewayMAC", ipmi.LANBackupGatewayMAC, l.BackupGatewayMAC}, {"community", ipmi.LANCommunity, l.Community},
		{"vlan", ipmi.LANVLAN, l.VLAN}, {"vlanPriority", ipmi.LANVLANPriority, l.VLANPriority}}
}

// Constant is the data of a value that never changes, if the parameter may have it.
func (r LANRow) Constant() ([]byte, bool) {
	value := json.RawMessage(*r.Stated.Value)
	if r.Number == ipmi.LANVLAN {
		on := "true"
		if string(value) == "0" {
			on = "false"
		}
		return ipmi.ReadLAN(r.Number, value, json.RawMessage(on))
	}
	return ipmi.ReadLAN(r.Number, value)
}

func (l IPMILAN) check() error {
	taken := map[string]bool{}
	for _, r := range l.Rows() {
		if r.Stated == nil {
			continue
		}
		if err := r.check(); err != nil {
			return fmt.Errorf("/ipmi/lan/%s%w", r.Key, err)
		}
		for _, at := range []*string{r.Stated.At, r.Stated.EnabledAt} {
			if at != nil && taken[*at] {
				return fmt.Errorf("/ipmi/lan/%s/at: a place that is stated already", r.Key)
			} else if at != nil {
				taken[*at] = true
			}
		}
	}
	return nil
}

// check is the fault of a parameter by itself, after its key.
func (r LANRow) check() error {
	p := r.Stated
	switch {
	case (p.At == nil) == (p.Value == nil):
		return errors.New(": neither a place nor a value, or both")
	case p.Settable && p.At == nil:
		return errors.New("/settable: a value that never changes")
	case p.At != nil && !isPlace(*p.At):
		return fmt.Errorf("/at: %w", errNoPlace)
	case (p.EnabledAt != nil) != (r.Number == ipmi.LANVLAN && p.At != nil):
		return errors.New("/enabledAt: for the place of a VLAN, and for that alone")
	case p.EnabledAt != nil && !isPlace(*p.EnabledAt):
		return fmt.Errorf("/enabledAt: %w", errNoPlace)
	}
	if p.EnabledAt != nil {
		id, _ := PlaceOf(p.At)
		if on, _ := PlaceOf(p.EnabledAt); on != id {
			return errors.New("/enabledAt: a place of another resource")
		}
	}
	if p.Value != nil {
		if _, ok := r.Constant(); !ok {
			return errors.New("/value: none that the parameter may have")
		}
	}
	return nil
}
