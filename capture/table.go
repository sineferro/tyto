// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/sanitize"
)

// onResume is what a resume does with a flag that gives a setting.
type onResume int

const (
	resumeRefused onResume = iota // the first run's value stands: the flag is refused
	resumeRaised                  // a cap: the flag may raise it
	resumeTaken                   // given afresh, as a flag, from the environment or from the file
)

// row is one setting of the command: its flag, what a resume does with it, how a run reads it and, if the journal
// records it, how.
type row struct {
	config.Flag
	resume   onResume
	required bool
	// key is the setting's name in the journal, which is not always its flag's; none is a setting it does not record.
	key string
	// load reads the text of the setting into the run; none is a setting the run does not hold.
	load func(r *Run, text string) error
	// stale is what a journal whose text load refuses is refused with, when its words are not load's.
	stale string
	// save is the text the journal records.
	save func(r *Run) string
	// raise takes text as the cap of the run if it is no lower than the one it holds; lower says whether a's is below b's.
	raise func(r *Run, text string) bool
	lower func(a, b *Run) bool
}

func (rw row) inFile() row               { rw.Where = config.Config; return rw }
func (rw row) fixed() row                { rw.Where = config.Default; return rw }
func (rw row) alone() row                { rw.Where = config.Alone; return rw }
func (rw row) resumeAs(p onResume) row   { rw.resume = p; return rw }
func (rw row) needed() row               { rw.required = true; return rw }
func (rw row) recordedAs(key string) row { rw.key = key; return rw }

// loaded reads text into r, with the journal's own words for a journal that does not read.
func (rw row) loaded(r *Run, text string, fromJournal bool) error {
	err := rw.load(r, text)
	if err != nil && fromJournal && rw.stale != "" {
		return exit.Usagef("%s", rw.stale)
	}
	return err
}

// text is a setting of the run that is any text.
func text(name, def, help string, to func(*Run) *string) row {
	return row{Flag: config.Flag{Name: name, Default: def, Type: "string", Help: help}, key: name,
		load: func(r *Run, v string) error { *to(r) = v; return nil },
		save: func(r *Run) string { return *to(r) }}
}

// limit is a load-contract setting, held in the run's Limits and recorded as format makes of it. parse gives the value
// text means, or the words of its refusal.
func limit[T cmp.Ordered](name, def, help, typ string, to func(*Limits) *T, parse func(string) (T, string),
	format func(T) string) row {
	read := func(v string) (T, error) {
		n, bad := parse(v)
		if bad != "" {
			return n, exit.Usagef("--%s is %s", name, bad)
		}
		return n, nil
	}
	return row{Flag: config.Flag{Name: name, Default: def, Type: typ, Help: help}, key: name,
		load: func(r *Run, v string) error {
			n, err := read(v)
			if err == nil {
				*to(&r.Limits) = n
			}
			return err
		},
		save: func(r *Run) string { return format(*to(&r.Limits)) },
		raise: func(r *Run, v string) bool {
			n, err := read(v)
			if err != nil || n < *to(&r.Limits) {
				return false
			}
			*to(&r.Limits) = n
			return true
		},
		lower: func(a, b *Run) bool { return *to(&a.Limits) < *to(&b.Limits) }}
}

// count is a decimal count of at least least.
func count(name, def, help string, least int, to func(*Limits) *int) row {
	words := "a count of zero or more"
	if least > 0 {
		words = "a count above zero"
	}
	return limit(name, def, help, "count", to, func(v string) (int, string) {
		n, err := strconv.Atoi(v)
		if err != nil || n < least {
			return 0, words
		}
		return n, ""
	}, strconv.Itoa)
}

const (
	durationOrMore = "a duration of zero or more"
	durationAbove  = "a duration above zero"
)

// duration is a Go duration; neg and zero are the words of the refusal of a negative one and of zero, which is no
// refusal when zero is empty.
func duration(name, def, help, neg, zero string, to func(*Limits) *time.Duration) row {
	return limit(name, def, help, "duration", to, func(v string) (time.Duration, string) {
		d, err := time.ParseDuration(v)
		switch {
		case err != nil || d < 0:
			return 0, neg
		case d == 0:
			return 0, zero
		}
		return d, ""
	}, time.Duration.String)
}

// size is a count of bytes, KiB or MiB, above zero, of at most ceiling bytes if that is given: a bound of zero holds
// nothing, and only makes a run that cannot finish.
func size(name, def, help string, ceiling int64, to func(*Limits) *int64) row {
	return limit(name, def, help, "bytes", to, func(v string) (int64, string) {
		n, ok := parseSize(v)
		switch {
		case !ok:
			return 0, "a count of bytes, KiB or MiB"
		case n == 0:
			return 0, "a count of bytes, KiB or MiB above zero"
		case ceiling > 0 && n > ceiling:
			return 0, fmt.Sprintf("at most %dMiB", ceiling>>20)
		}
		return n, ""
	}, func(n int64) string { return strconv.FormatInt(n, 10) })
}

// settings are capture's, in the order of its help and its dump. A setting that is a first run's alone is refused with a
// resume; the sanitize phase's own are sanitize's.
var settings = slices.Concat([]row{
	{Flag: config.Flag{Name: "target", Type: "string", Help: "https://host[:port] of the BMC; required"}, required: true,
		resume: resumeTaken, key: "target",
		load: func(r *Run, v string) (err error) { r.Target, err = parseTarget(v); return },
		save: func(r *Run) string { return r.Target.String() }},
	text("label", "", "the label of the run, one path element; required", func(r *Run) *string { return &r.Platform }).
		needed().recordedAs("platform"),
	text("controller", "bmc", "the controller's role", func(r *Run) *string { return &r.Role }).recordedAs("role"),
	text("note", "", "an operator note", func(r *Run) *string { return &r.Note }),
	{Flag: config.Flag{Name: "state", Type: "string",
		Help: "the named states the capture shows, comma-separated: at most 8 ids of lower-case words joined by hyphens"},
		key: "state", stale: "the journal's state is no list of states",
		load: func(r *Run, v string) error {
			r.States = nil
			if v == "" {
				return nil
			}
			if r.States = strings.Split(v, ","); !capdir.ValidStates(r.States) {
				return exit.Usagef("--state is at most 8 different ids, each of lower-case words joined by hyphens")
			}
			return nil
		},
		save: func(r *Run) string { return strings.Join(r.States, ",") }},
	{Flag: config.Flag{Name: "unit", Type: "string",
		Help: "the opaque label of the unit the capture is of: lower-case, at most 32 characters"},
		key: "unit", stale: "the journal's unit is no label",
		load: func(r *Run, v string) error {
			if r.Unit = v; v != "" && !capdir.ValidUnit(v) {
				return exit.Usagef("--unit is a lower-case label of at most 32 characters")
			}
			return nil
		},
		save: func(r *Run) string { return r.Unit }},
	{Flag: config.Flag{Name: "out", Type: "string",
		Help: "the output directory: the sanitized capture, or with --raw the raw one; default: in the roost"}},
	{Flag: config.Flag{Name: "auth", Default: "session", Type: "string", Help: "session or basic"}, key: "auth",
		stale: "the journal's auth is neither session nor basic",
		load: func(r *Run, v string) error {
			if v != "session" && v != "basic" {
				return exit.Usagef("--auth is session or basic")
			}
			r.Auth.Basic = v == "basic"
			return nil
		},
		save: func(r *Run) string { return r.Auth.name() }},
	{Flag: config.Flag{Name: "tls-fingerprint", Type: "string",
		Help: "SHA-256 of the expected leaf certificate, in hex, colons allowed"}, resume: resumeTaken,
		load: func(r *Run, v string) (err error) { r.Pin, err = parseFingerprint(v); return }},
	row{Flag: config.Flag{Name: "ca", Type: "string",
		Help: "a PEM file of the CAs that verify the target when nothing pins its certificate; default: the system's"},
		resume: resumeTaken}.inFile(),
	duration("interval", "250ms", "least time between request starts", durationOrMore, "",
		func(l *Limits) *time.Duration { return &l.Interval }).inFile(),
	duration("timeout", "60s", "time allowed to each request", durationOrMore, durationAbove,
		func(l *Limits) *time.Duration { return &l.Timeout }).inFile(),
	size("max-body", "64MiB", "largest body kept, in bytes, KiB or MiB; above zero", maxBodyCeiling,
		func(l *Limits) *int64 { return &l.MaxBody }).inFile(),
	duration("backoff-base", "5s", "first wait after a failure", durationOrMore, "",
		func(l *Limits) *time.Duration { return &l.BackoffBase }).fixed(),
	duration("backoff-cap", "5m", "longest wait after a failure", durationOrMore, "",
		func(l *Limits) *time.Duration { return &l.BackoffCap }).fixed(),
	count("retries", "3", "times a failed request is retried", 0, func(l *Limits) *int { return &l.Retries }).fixed(),
	count("error-run", "5", "error answers in a row that set off a back-off wait and a health check", 1,
		func(l *Limits) *int { return &l.ErrorRun }).fixed(),
	count("max-requests", "50000", "requests after which the run stops", 0,
		func(l *Limits) *int { return &l.MaxRequests }).resumeAs(resumeRaised),
	duration("max-runtime", "2h", "time after which the run stops", durationOrMore, "",
		func(l *Limits) *time.Duration { return &l.MaxRuntime }).resumeAs(resumeRaised),
	duration("relogin-window", "60s", "time after a login within which a 401 sets off no other", durationOrMore, "",
		func(l *Limits) *time.Duration { return &l.ReloginWindow }).fixed(),
	count("latency-factor", "1", "times the previous request's time to wait after its end; 0 turns it off", 0,
		func(l *Limits) *int { return &l.LatencyFactor }).fixed(),
	count("health-fails", "3", "failed health checks in a row that stop the run", 1,
		func(l *Limits) *int { return &l.HealthFails }).fixed(),
	duration("max-unhealthy", "10m", "cumulative unhealthy time that stops the run", durationAbove, durationAbove,
		func(l *Limits) *time.Duration { return &l.MaxUnhealthy }).fixed(),
	duration("probe-timeout", "270s", "time allowed to each probe", durationAbove, durationAbove,
		func(l *Limits) *time.Duration { return &l.ProbeTimeout }).fixed(),
	{Flag: config.Flag{Name: "no-probes", Default: "false", Type: "bool", Bare: "true", Help: "send no probe"},
		key: "no-probes", stale: "the journal's no-probes is no boolean",
		load: func(r *Run, v string) error {
			off, err := strconv.ParseBool(v)
			if err != nil {
				return exit.Usagef("--no-probes is a boolean")
			}
			r.Probes = !off
			return nil
		},
		save: func(r *Run) string { return strconv.FormatBool(!r.Probes) }},
	text("family", "", "the platform family, of the roost or tyto's own: its seeds are added and its relay systems named",
		func(r *Run) *string { return &r.FamilyName }),
	{Flag: config.Flag{Name: "roost", Env: "TYTO_ROOST", Type: "string",
		Help: "the roost the run is for; read on each run, never recorded in the capture"}, resume: resumeTaken},
	count("log-pages", "2", "pages fetched after the first, per log entry collection", 0,
		func(l *Limits) *int { return &l.LogPages }).inFile(),
	count("log-entries", "20", "entry resources fetched per log entry collection", 0,
		func(l *Limits) *int { return &l.LogEntries }).inFile(),
	count("max-members", strconv.Itoa(redfish.DefaultMaxMembers),
		"members followed per collection over all its pages, but for log entry collections, Registries and JsonSchemas", 0,
		func(l *Limits) *int { return &l.MaxMembers }).inFile(),
	count("max-links", strconv.Itoa(redfish.DefaultMaxLinks), "links the crawl holds before the run stops; above zero", 1,
		func(l *Limits) *int { return &l.MaxLinks }).inFile(),
	size("max-link-bytes", strconv.Itoa(redfish.DefaultMaxLinkBytes>>20)+"MiB",
		"bytes of link text the crawl holds before the run stops, in bytes, KiB or MiB; above zero", 0,
		func(l *Limits) *int64 { return &l.MaxLinkBytes }).inFile(),
	{Flag: config.Flag{Name: "pass2", Default: "default", Type: "string",
		Help: "what the second pass fetches again: default, all or none"}, key: "pass2",
		stale: "the journal's pass2 is not default, all or none",
		load: func(r *Run, v string) error {
			p, known := pass2Modes[v]
			if !known {
				return exit.Usagef("--pass2 is default, all or none")
			}
			r.Pass2 = p
			return nil
		},
		save: func(r *Run) string { return r.Pass2.String() }},
	duration("pass2-delay", "60s", "wait before the second pass", durationOrMore, "",
		func(l *Limits) *time.Duration { return &l.Pass2Delay }).inFile(),
	count("pass2-changes", strconv.Itoa(redfish.DefaultPass2Changes), "changes kept per resource in volatile.json", 1,
		func(l *Limits) *int { return &l.Pass2Changes }).fixed(),
	{Flag: config.Flag{Name: "user", Env: "TYTO_USER", Secret: true}},
	{Flag: config.Flag{Name: "password", Env: "TYTO_PASSWORD", Secret: true}},
}, sanitizeSettings(), []row{
	row{Flag: config.Flag{Name: "raw", Type: "bool", Bare: "true",
		Help: "write the raw capture only, and sanitize nothing"}}.alone(),
	row{Flag: config.Flag{Name: "insecure", Type: "bool", Bare: "true",
		Help: "take the target's certificate unverified when nothing pins it"}}.alone(),
	row{Flag: config.Flag{Name: "config", Help: "YAML file of flag values"}}.alone(),
	row{Flag: config.Flag{Name: "resume",
		Help: "a capture directory to go on with; only the caps, the pin and the sanitize settings may be given with it",
	}}.alone(),
})

// Flags are capture's settings, each read from its flag or the --config file, the roost, the key and the credentials
// from the environment too, and --config, --resume, --raw and --insecure, read from the command line alone: a directory
// named in the environment or a file would go on with a capture the operator did not ask for, and only the operator
// skips sanitizing or verifying.
var Flags = func() []config.Flag {
	flags := make([]config.Flag, len(settings))
	for i, rw := range settings {
		flags[i] = rw.Flag
	}
	return flags
}()

// sanitizeSettings are sanitize's own rows of the settings a run sanitizes with, so their help and their sources are
// written once. A resume takes the key and the rules afresh.
func sanitizeSettings() []row {
	var rows []row
	for _, f := range sanitize.Flags {
		switch f.Name {
		case "key":
			rows = append(rows, row{Flag: f, resume: resumeTaken})
		case "rules":
			f.Help += "; those the --family file names come first"
			rows = append(rows, row{Flag: f, resume: resumeTaken})
		case "denylist", "waivers":
			rows = append(rows, row{Flag: f})
		}
	}
	return rows
}

// rowOf is the setting called name, if capture has one.
func rowOf(name string) (row, bool) {
	i := slices.IndexFunc(settings, func(rw row) bool { return rw.Name == name })
	if i < 0 {
		return row{}, false
	}
	return settings[i], true
}

// inLimits says whether rw is a load-contract setting, held in the run's Limits: the only kind a resume can raise.
func (rw row) inLimits() bool { return rw.raise != nil }

// DefaultLimits are the limits a run has when no setting is given.
func DefaultLimits() Limits {
	var r Run
	for _, rw := range settings {
		if rw.inLimits() {
			_ = rw.load(&r, rw.Default) // a default is valid: the table's test reads each
		}
	}
	return r.Limits
}

// load reads the settings of eff into r: the ones the journal records if it is the journal's, else every one the run
// holds. A refusal names the first, in the order of the table.
func (r *Run) load(eff config.Effective, fromJournal bool) error {
	for _, rw := range settings {
		if rw.load == nil || fromJournal && rw.key == "" {
			continue
		}
		if err := rw.loaded(r, eff[rw.Name].Val, fromJournal); err != nil {
			return err
		}
	}
	return nil
}

// journalKeys are the run's settings by journal key, as the journal records them.
func (r *Run) journalKeys() map[string]string {
	keys := map[string]string{}
	for _, rw := range settings {
		if rw.key != "" {
			keys[rw.key] = rw.save(r)
		}
	}
	return keys
}

// effective is the settings of a journal as the configuration's values, by flag name, which the journal is their source of.
func effective(journal map[string]string) config.Effective {
	eff := config.Effective{}
	for _, rw := range settings {
		if v, ok := journal[rw.key]; ok && rw.key != "" {
			eff[rw.Name] = config.Value{Val: v, From: "journal"}
		}
	}
	return eff
}

// journaled is the run a journal's settings describe, but for its target, which a resume is given.
func journaled(journal map[string]string) (*Run, error) {
	r := &Run{}
	if err := r.load(effective(journal), true); err != nil {
		return nil, err
	}
	r.Target = nil
	return r, nil
}
