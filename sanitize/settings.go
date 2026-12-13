// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"cmp"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/logx"
)

// The ceilings' defaults, as the flags write them.
var (
	maxInputDefault = strconv.Itoa(capdir.DefaultTotal)
	maxBodyDefault  = strconv.Itoa(capdir.DefaultBody)
)

// settings are a run's settings once every source is read and each value is checked.
type settings struct {
	in, out, roost, key, rules, denylist, waivers, report, emitMap, mapIn string
	trace, traceOut, metrics, metricsOut                                  string
	keepLogs, replaceOUI, dropETags                                       bool
	shift                                                                 time.Duration
	lim                                                                   limits
	eff                                                                   config.Effective
}

// notRequired is the refusal of a setting or a settings file the command cmd cannot take.
func notRequired(cmd string) error {
	return exit.Usagef("a setting or the settings file is not as required: see %s --help", cmd)
}

// readSettings reads the settings of flags from them, the variables they name, the file --config names and the
// defaults, in that order. A setting the table has no row for stays as it is at rest. It refuses with a message that
// names no value.
func readSettings(cmd string, flags []config.Flag, getenv func(string) (string, bool),
	set map[string]string) (*settings, error) {
	eff, err := config.Settings(flags, set, getenv)
	if errors.Is(err, config.ErrFile) {
		return nil, exit.Usagef("%v", config.ErrFile)
	}
	if err != nil {
		return nil, notRequired(cmd)
	}
	s := &settings{eff: eff}
	for name, v := range map[string]*string{"in": &s.in, "out": &s.out, "roost": &s.roost, "key": &s.key, "rules": &s.rules,
		"denylist": &s.denylist, "waivers": &s.waivers, "report": &s.report, "emit-map": &s.emitMap, "map-in": &s.mapIn,
		"trace": &s.trace, "trace-out": &s.traceOut, "metrics": &s.metrics, "metrics-out": &s.metricsOut} {
		*v = eff[name].Val
	}
	for name, v := range map[string]*bool{"keep-logs": &s.keepLogs, "replace-oui": &s.replaceOUI, "drop-etags": &s.dropETags} {
		if *v, err = strconv.ParseBool(cmp.Or(eff[name].Val, "false")); err != nil {
			return nil, notRequired(cmd)
		}
	}
	if s.shift, err = time.ParseDuration(cmp.Or(eff["time-shift"].Val, "0s")); err != nil {
		return nil, notRequired(cmd)
	}
	if s.lim, err = ceilings(eff["max-input"].Val, eff["max-body"].Val); err != nil {
		return nil, err
	}
	if s.key == "" && s.mapIn != "" {
		return nil, exit.Usagef("--map-in requires --key")
	}
	return s, nil
}

// dump logs every setting with its value and where it came from, once the settings are known to be good.
func (s *settings) dump(log io.Writer, clk clock.Clock) {
	attrs := make([]slog.Attr, 0, len(Flags))
	for _, f := range Flags {
		if f.Where == config.Alone {
			continue
		}
		v := s.eff[f.Name]
		attrs = append(attrs, slog.Group(f.Name, "value", cmp.Or(v.Val, f.Default), "source", cmp.Or(v.From, "default")))
	}
	logx.New(log, clk, "sanitize", "local", "sanitize", nil).Info("config", "settings", slog.GroupValue(attrs...))
	s.noteOwnKey(log, clk)
}

// noteOwnKey says that a run given no key draws its own, whose pseudonyms no later run can match.
func (s *settings) noteOwnKey(log io.Writer, clk clock.Clock) {
	if s.key == "" {
		logx.New(log, clk, "sanitize", "local", "sanitize", nil).Info(OwnKey)
	}
}

// OwnKey is what a run given no key logs.
const OwnKey = "sanitizing with a key of its own"
