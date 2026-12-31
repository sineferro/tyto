// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// settings are a Config with its defaults filled in and its rules checked, and what is built once from it.
type settings struct {
	guid        [16]byte
	channel     uint8
	limit       ipmi.Privilege
	suites      []offered
	suiteLimits bool
	maxSessions int
	timeout     time.Duration
	types       uint8
	login       uint8
	hide        bool
	drops       bool
	whole       bool
	notices     bool
	status      Statuses
	codes       Codes
	commands    map[ipmi.Command]entry
	records     []byte // of every suite offered, as Get Channel Cipher Suites lists them
	algorithms  []byte // of every suite offered, each once
	came        func(c ipmi.Command, inSession bool) (Fault, bool)
	later       func(time.Duration, func(bool) []byte)
	opened      func(int) bool
	ran         func(Ran)
	ended       func() uint64
	table       func(may func() error) Table // nil for none
	device      ipmitable.Device
	repository  repository
	invalid     InvalidSensor
	mostRead    int
	sol         *SOL
	oem         []OEMCommand
}

// offered is a suite and the highest level it is said to be for, zero where it has no limit.
type offered struct {
	rmcp.Suite
	limit ipmi.Privilege
}

// told is the level that the LAN configuration gives for the suite. One without a limit has a common controller's default.
func (o offered) told() ipmi.Privilege { return cmp.Or(o.limit, ipmi.PrivilegeAdministrator) }

// held is the highest level that a login with the suite may have, whatever the channel allows.
func (s *settings) held(o offered) ipmi.Privilege {
	if !s.suiteLimits {
		return ipmi.PrivilegeOEM
	}
	return cmp.Or(o.limit, ipmi.PrivilegeOEM)
}

func refused(rule string) error { return fmt.Errorf("%w: %s", ErrConfig, rule) }

// DefaultSessions is the most sessions open at once where none is given: platform data's own cap, which a node's test holds
// equal to this.
const DefaultSessions = 15

func newSettings(cfg Config) (settings, error) {
	s := settings{
		guid:        cfg.GUID,
		channel:     cmp.Or(cfg.Channel, 1),
		limit:       cmp.Or(cfg.Limit, ipmi.PrivilegeAdministrator),
		maxSessions: cmp.Or(cfg.Sessions, DefaultSessions),
		timeout:     cmp.Or(cfg.Timeout, time.Minute),
		login:       0x04,
		hide:        cfg.HideUsers,
		suiteLimits: cfg.SuiteLimits,
		came:        cfg.Came,
		later:       cfg.Later,
		opened:      cfg.Opened,
		ran:         cfg.Ran,
		ended:       cfg.Ended,
		table:       cfg.Table,
		device:      cfg.Device,
		repository:  newRepository(cfg.Records),
		invalid:     InvalidSensor{Unavailable: true, Scanning: true},
		mostRead:    cmp.Or(cfg.MostRead, defaultMostRead),
		sol:         cfg.SOL,
		oem:         cfg.OEM,
		drops:       cfg.LogAddsDropped,
		whole:       cfg.LogReadsWhole,
		notices:     cfg.SOLNotices,
		status: Statuses{
			NoSuite:     cmp.Or(cfg.Statuses.NoSuite, rmcp.StatusNoSuiteMatch),
			NoResources: cmp.Or(cfg.Statuses.NoResources, rmcp.StatusNoResources),
			Level:       cmp.Or(cfg.Statuses.Level, rmcp.StatusInvalidRole),
			UnknownUser: cmp.Or(cfg.Statuses.UnknownUser, rmcp.StatusUnauthorizedName),
			Disabled:    cmp.Or(cfg.Statuses.Disabled, rmcp.StatusUnauthorizedName),
			NameLength:  cmp.Or(cfg.Statuses.NameLength, rmcp.StatusInvalidNameLength),
			Privilege:   cmp.Or(cfg.Statuses.Privilege, rmcp.StatusUnauthorizedRole),
			Integrity:   cmp.Or(cfg.Statuses.Integrity, rmcp.StatusInvalidCheckValue),
		},
		codes: Codes{
			Unserved:     cmp.Or(cfg.Codes.Unserved, 0xc1),
			Privilege:    cmp.Or(cfg.Codes.Privilege, 0xd4),
			Length:       cmp.Or(cfg.Codes.Length, 0xc7),
			Field:        cmp.Or(cfg.Codes.Field, 0xcc),
			Busy:         cmp.Or(cfg.Codes.Busy, 0xc0),
			State:        cmp.Or(cfg.Codes.State, 0xd5),
			Range:        cmp.Or(cfg.Codes.Range, 0xc9),
			Absent:       cmp.Or(cfg.Codes.Absent, 0xcb),
			SamePassword: cfg.Codes.SamePassword,
			NoDevice:     cmp.Or(cfg.Codes.NoDevice, 0xcb),
			Full:         cmp.Or(cfg.Codes.Full, 0xc4),
		},
	}
	if cfg.InvalidSensor != nil {
		s.invalid = *cfg.InvalidSensor
	}
	switch {
	case s.channel > ipmi.MaxChannel:
		return s, refused("channel")
	case s.limit > ipmi.PrivilegeOEM:
		return s, refused("channel limit")
	case s.maxSessions < 1 || s.maxSessions > ipmi.MaxSessions:
		return s, refused("number of sessions")
	case s.timeout < 0:
		return s, refused("timeout")
	case s.mostRead < 1 || s.mostRead > defaultMostRead:
		return s, refused("bytes of a read")
	case cfg.Came != nil && cfg.Later == nil:
		return s, refused("faults with nothing to hold a request back")
	case s.sol != nil && (s.sol.Console == nil || s.sol.Port == nil || s.sol.Send == nil || cfg.Table == nil):
		return s, refused("a console with a part of it missing, or without a table")
	case s.oem != nil && cfg.Table == nil:
		return s, refused("OEM commands without a table")
	case s.sol != nil && s.sol.BitRate != 0 && (s.sol.BitRate < 6 || s.sol.BitRate > 10):
		return s, refused("bit rate")
	}
	if c := cfg.Capabilities; c != nil {
		if c.Types&^0x37 != 0 || c.Login > 0x1f {
			return s, refused("capabilities")
		}
		s.types, s.login = c.Types, c.Login
	}
	if err := s.offer(cfg.Suites); err != nil {
		return s, err
	}
	return s, s.addCommands(cfg)
}

func (s *settings) offer(suites []Suite) error {
	if len(suites) == 0 {
		suites = []Suite{{ID: 3}, {ID: 17}}
	}
	var seen [256]bool
	for _, o := range suites {
		suite, ok := rmcp.LookupSuite(o.ID)
		switch {
		case !ok || !rmcp.Serves(suite):
			return refused("cipher suite")
		case seen[o.ID]:
			return refused("cipher suite twice")
		case o.Limit > ipmi.PrivilegeOEM:
			return refused("cipher suite limit")
		}
		seen[o.ID] = true
		s.suites = append(s.suites, offered{suite, o.Limit})
		start := len(s.records)
		s.records = suite.AppendRecord(s.records)
		s.algorithms = append(s.algorithms, s.records[start+2:]...) // the record's three algorithms, as it names them
	}
	slices.Sort(s.algorithms)
	s.algorithms = slices.Compact(s.algorithms)
	return nil
}

// addCommands adds the Handlers to the engine's own commands, and then sets the levels that are overridden.
func (s *settings) addCommands(cfg Config) error {
	s.commands = maps.Clone(ownCommands)
	if cfg.Table != nil {
		for _, served := range []map[ipmi.Command]entry{tableCommands, deviceCommands, chassisCommands, bootCommands,
			sensorCommands, inventoryCommands, lanCommands} {
			maps.Copy(s.commands, served)
		}
		if cfg.SEL {
			maps.Copy(s.commands, logCommands)
		}
		if s.sol != nil {
			maps.Copy(s.commands, solCommands)
		}
		if !cfg.WarmReset {
			delete(s.commands, ipmi.Command{NetFn: netFnApp, Number: cmdWarmReset})
		}
	}
	for k, h := range cfg.Handlers {
		if _, taken := s.commands[k]; taken || !ipmi.IsRequest(k.NetFn) || h.Run == nil || h.Level > ipmi.PrivilegeOEM {
			return refused("handler")
		}
		s.commands[k] = entry{h.Level, adapt(h)}
	}
	for k, level := range cfg.Levels {
		if level < ipmi.PrivilegeCallback || level > ipmi.PrivilegeOEM || k.Sessionless() {
			return refused("command level")
		}
		if e, ok := s.commands[k]; ok {
			s.commands[k] = entry{level, e.run}
		}
	}
	return nil
}
